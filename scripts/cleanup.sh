#!/usr/bin/env bash
# Remove ONLY resources owned by this project from the verified test cluster.
# Usage: scripts/cleanup.sh [--keep-namespace] [--purge-crd]
#   --purge-crd  also delete the GPUSimNode CRD (and with it every GPUSimNode),
#                only if it carries app.kubernetes.io/managed-by=gpu-lab-simulator.
#                Helm never deletes CRDs from crds/ on uninstall.
# shellcheck source=scripts/lib.sh
source "$(dirname "$0")/lib.sh"
require_tools kubectl helm jq
keep_ns=0 purge_crd=0
for a in "$@"; do
  case "$a" in
    --keep-namespace) keep_ns=1 ;;
    --purge-crd) purge_crd=1 ;;
    *) die "unknown argument: $a (want --keep-namespace, --purge-crd)" ;;
  esac
done
load_target
verify_target

owned_ns() {
  [[ "$(k get namespace "$1" -o jsonpath='{.metadata.labels.app\.kubernetes\.io/managed-by}' 2>/dev/null)" == "$2" ]]
}

if owned_ns "$GPU_SIM_E2E_NAMESPACE" gpu-lab-simulator-e2e; then
  info "deleting e2e namespace $GPU_SIM_E2E_NAMESPACE"
  k delete namespace "$GPU_SIM_E2E_NAMESPACE" --wait=true --timeout=120s
elif k get namespace "$GPU_SIM_E2E_NAMESPACE" >/dev/null 2>&1; then
  warn "namespace $GPU_SIM_E2E_NAMESPACE exists but is not ours; left untouched"
fi

if h status "$GPU_SIM_RELEASE" -n "$GPU_SIM_NAMESPACE" >/dev/null 2>&1; then
  info "uninstalling release $GPU_SIM_RELEASE"
  h uninstall "$GPU_SIM_RELEASE" -n "$GPU_SIM_NAMESPACE" --wait --timeout 2m
fi

if (( ! keep_ns )) && owned_ns "$GPU_SIM_NAMESPACE" gpu-lab-simulator; then
  info "deleting namespace $GPU_SIM_NAMESPACE"
  k delete namespace "$GPU_SIM_NAMESPACE" --wait=true --timeout=120s
fi
crd=gpusimnodes.simulator.itdrills.com
if (( purge_crd )); then
  owner="$(k get crd "$crd" -o jsonpath='{.metadata.labels.app\.kubernetes\.io/managed-by}' 2>/dev/null || true)"
  if [[ "$owner" == "gpu-lab-simulator" ]]; then
    info "deleting CRD $crd (all GPUSimNode objects go with it)"
    k delete crd "$crd" --wait=true --timeout=120s
  elif k get crd "$crd" >/dev/null 2>&1; then
    warn "CRD $crd is not labelled managed-by=gpu-lab-simulator; left untouched"
  fi
elif k get crd "$crd" >/dev/null 2>&1; then
  info "CRD $crd kept (Helm never removes CRDs); use --purge-crd to delete it"
fi
info "cleanup done. Node capacity converges asynchronously (kubelet); check with:"
info "  kubectl get node $GPU_SIM_TARGET_NODE -o jsonpath='{.status.capacity}'"
