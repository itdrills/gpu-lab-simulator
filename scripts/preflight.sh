#!/usr/bin/env bash
# Phase 0 preflight: READ-ONLY inventory of the approved test cluster.
# Usage: scripts/preflight.sh [--allow-missing-target]
#   --allow-missing-target  run before the simulation worker has joined
# shellcheck source=scripts/lib.sh
source "$(dirname "$0")/lib.sh"
require_tools kubectl jq
[[ "${1:-}" == "--allow-missing-target" ]] && export GPU_SIM_ALLOW_MISSING_TARGET=yes
load_target
verify_target

out="$REPO_ROOT/evidence/raw/preflight-$(date -u +%Y%m%dT%H%M%SZ)"
mkdir -p "$out"
info "writing read-only inventory to $out"

k version -o json >"$out/version.json"
k get nodes -o wide >"$out/nodes-wide.txt"
k get nodes -o json | jq '[.items[] | {
    name: .metadata.name,
    roles: ([.metadata.labels | to_entries[] | select(.key | startswith("node-role.kubernetes.io/")) | .key | sub("node-role.kubernetes.io/"; "")]),
    kubelet: .status.nodeInfo.kubeletVersion,
    runtime: .status.nodeInfo.containerRuntimeVersion,
    os: .status.nodeInfo.osImage, kernel: .status.nodeInfo.kernelVersion,
    arch: .status.nodeInfo.architecture,
    taints: (.spec.taints // []),
    simLabels: ([.metadata.labels | to_entries[] | select(.key | startswith("simulator.itdrills.com/"))] | from_entries),
    extendedCapacity: ([.status.capacity | to_entries[] | select(.key | contains("/"))] | from_entries)
  }]' >"$out/nodes-summary.json"
k get daemonsets -A -o json | jq -r '.items[] | "\(.metadata.namespace)/\(.metadata.name)\t\([.spec.template.spec.containers[].image] | join(","))"' >"$out/daemonsets.tsv"
k get runtimeclass -o name >"$out/runtimeclasses.txt" 2>&1 || true
k get crd -o name | grep -Ei 'nvidia|gpu|resource.k8s.io' >"$out/gpu-related-crds.txt" || true
k get priorityclass -o name >"$out/priorityclasses.txt"
k get ns -o json | jq -r '.items[] | "\(.metadata.name)\t\(.metadata.labels["pod-security.kubernetes.io/enforce"] // "-")"' >"$out/namespaces-psa.tsv"
for verb in "create namespaces" "create daemonsets.apps -n $GPU_SIM_NAMESPACE" "create pods -n $GPU_SIM_E2E_NAMESPACE" "get nodes" "list events -n $GPU_SIM_E2E_NAMESPACE"; do
  # shellcheck disable=SC2086
  printf '%s\t%s\n' "$verb" "$(k auth can-i $verb 2>&1 || true)"
done >"$out/rbac-can-i.tsv"

if [[ -n "${GPU_SIM_SSH_TARGET:-}" ]]; then
  info "inspecting kubelet device-plugin directory on $GPU_SIM_SSH_TARGET (read-only)"
  # Print only --root-dir from the kubelet command line; never the full args.
  # shellcheck disable=SC2016 # expanded on the remote host on purpose
  sim_ssh '
    set -e
    echo "kubelet root-dir flag: $(pgrep -a kubelet | tr " " "\n" | grep -E "^--root-dir" || echo "(not set -> /var/lib/kubelet)")"
    for d in /var/lib/kubelet/device-plugins; do sudo -n ls -la "$d" 2>&1 || ls -la "$d" 2>&1; done
    command -v nvidia-smi >/dev/null && echo "WARNING: nvidia-smi present" || echo "no nvidia-smi (expected)"
    ls /dev/nvidia* 2>/dev/null && echo "WARNING: /dev/nvidia* present" || echo "no /dev/nvidia* (expected)"
  ' >"$out/sim-node-kubelet.txt" 2>&1 || warn "SSH inspection failed; see $out/sim-node-kubelet.txt"
fi

info "summary:"
jq -r '.[] | "  \(.name)\t\(.roles|join(","))\t\(.kubelet)\t\(.runtime)\t\(.arch)\t\(.extendedCapacity|tostring)"' "$out/nodes-summary.json" >&2
info "daemonsets with GPU/NVIDIA hints: $(grep -Eic 'nvidia|gpu' "$out/daemonsets.tsv" || true)"
echo "$out"
