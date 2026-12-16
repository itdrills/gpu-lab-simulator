#!/usr/bin/env bash
# Install or upgrade the device plugin on the verified simulation worker.
# Usage: scripts/deploy.sh native|nvidia [--metrics]
#   --metrics  also run the DCGM exporter for the simulated GPUs (ADR 0009). Never
#              creates ServiceMonitor, PrometheusRule or dashboard objects.
# shellcheck source=scripts/lib.sh
source "$(dirname "$0")/lib.sh"
require_tools kubectl helm jq
mode="${1:-}"
[[ "$mode" == "native" || "$mode" == "nvidia" ]] || die "usage: $0 native|nvidia [--metrics]"
[[ -z "${2:-}" || "$2" == "--metrics" ]] || die "unknown argument: $2"
metrics="${2:-}"
load_target
verify_target
verify_target_node
[[ -n "${GPU_SIM_IMAGE_REPO:-}" ]] || die "GPU_SIM_IMAGE_REPO is not set"

if [[ "$mode" == "nvidia" ]]; then
  this_res="nvidia.com/gpu"; other_res="simulator.itdrills.com/gpu"
  values="$REPO_ROOT/config/helm/values-nvidia-compat.yaml"
else
  this_res="simulator.itdrills.com/gpu"; other_res="nvidia.com/gpu"
  values="$REPO_ROOT/config/helm/values-native.yaml"
fi

# Never register both resource names for the same simulated GPUs.
installed_res="$(h get values "$GPU_SIM_RELEASE" -n "$GPU_SIM_NAMESPACE" -a -o json 2>/dev/null | jq -r '.inventory.resourceName // empty' || true)"
if [[ -n "$installed_res" && "$installed_res" != "$this_res" ]]; then
  die "release is installed with $installed_res; run 'make cleanup-test' and wait for capacity to converge before switching modes"
fi
# The kubelet never deletes a removed device-plugin resource from the node; it
# zeroes capacity after its grace period (~5 min). Only non-zero blocks.
other_cap="$(node_resource "$GPU_SIM_TARGET_NODE" capacity "$other_res")"
if [[ -n "$other_cap" && "$other_cap" != "0" ]]; then
  die "$GPU_SIM_TARGET_NODE still reports $other_res capacity $other_cap; wait for kubelet convergence (0) before switching modes"
fi
if [[ "$mode" == "nvidia" && -z "$installed_res" ]]; then
  verify_no_nvidia
fi

if ! k get namespace "$GPU_SIM_NAMESPACE" >/dev/null 2>&1; then
  k create namespace "$GPU_SIM_NAMESPACE"
fi
owner="$(k get namespace "$GPU_SIM_NAMESPACE" -o jsonpath='{.metadata.labels.app\.kubernetes\.io/managed-by}')"
[[ -z "$owner" || "$owner" == "gpu-lab-simulator" ]] || die "namespace $GPU_SIM_NAMESPACE is managed by '$owner', refusing"
# hostPath (kubelet device-plugin dir) requires the privileged PSA level for
# this infrastructure namespace only. Participant namespaces stay restricted.
k label namespace "$GPU_SIM_NAMESPACE" --overwrite \
  app.kubernetes.io/managed-by=gpu-lab-simulator \
  pod-security.kubernetes.io/enforce=privileged \
  pod-security.kubernetes.io/warn=baseline >/dev/null

# Helm installs crds/ only on the first install, never on upgrade: apply our
# labelled CRD explicitly so upgrades (0.1.0 -> 0.2.0, schema changes) work.
crd=gpusimnodes.simulator.itdrills.com
crd_owner="$(k get crd "$crd" -o jsonpath='{.metadata.labels.app\.kubernetes\.io/managed-by}' 2>/dev/null || true)"
if k get crd "$crd" >/dev/null 2>&1 && [[ "$crd_owner" != "gpu-lab-simulator" ]]; then
  die "CRD $crd exists but is not labelled managed-by=gpu-lab-simulator; refusing to change it"
fi
k apply --server-side --field-manager=gpu-lab-simulator-deploy -f "$REPO_ROOT/charts/gpu-lab-simulator/crds/" >/dev/null

args=(--namespace "$GPU_SIM_NAMESPACE" -f "$values" --set "image.repository=$GPU_SIM_IMAGE_REPO")
[[ -n "${GPU_SIM_IMAGE_TAG:-}" ]] && args+=(--set "image.tag=$GPU_SIM_IMAGE_TAG")
[[ -n "${GPU_SIM_IMAGE_DIGEST:-}" ]] && args+=(--set "image.digest=$GPU_SIM_IMAGE_DIGEST")
[[ -n "${GPU_SIM_KUBELET_DEVICE_PLUGIN_PATH:-}" ]] && args+=(--set "kubelet.devicePluginPath=$GPU_SIM_KUBELET_DEVICE_PLUGIN_PATH")
[[ -n "$metrics" ]] && args+=(--set metrics.enabled=true)
info "helm upgrade --install $GPU_SIM_RELEASE ($mode, $this_res)"
h upgrade --install "$GPU_SIM_RELEASE" "$REPO_ROOT/charts/gpu-lab-simulator" "${args[@]}" --wait --timeout 3m
k -n "$GPU_SIM_NAMESPACE" rollout status "daemonset/$GPU_SIM_RELEASE-device-plugin" --timeout=120s
[[ -z "$metrics" ]] || k -n "$GPU_SIM_NAMESPACE" rollout status "daemonset/$GPU_SIM_RELEASE-dcgm-exporter" --timeout=120s
info "deployed; node $GPU_SIM_TARGET_NODE $this_res capacity=$(node_resource "$GPU_SIM_TARGET_NODE" capacity "$this_res") allocatable=$(node_resource "$GPU_SIM_TARGET_NODE" allocatable "$this_res")"
