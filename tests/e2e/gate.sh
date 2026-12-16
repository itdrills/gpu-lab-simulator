#!/usr/bin/env bash
# Full live MVP gate sequence on the verified target, strictly serialized:
#   native E2E (M01-M08, M10, M11) -> deploy native -> M09 -> cleanup
#   -> wait for kubelet convergence -> nvidia E2E (M13: M01-M08, M11) -> cleanup
#   -> wait for convergence -> Phase 2 (P2-01..P2-13, ends with --purge-crd)
# Refuses to run from a dirty working tree so evidence maps to one commit.
# M09 restarts rke2-agent on the sim node only and needs
# GPU_SIM_APPROVE_KUBELET_RESTART=yes.
set -euo pipefail
# shellcheck source=scripts/lib.sh
source "$(dirname "$0")/../../scripts/lib.sh"
require_tools kubectl helm jq git

[[ -z "$(git -C "$REPO_ROOT" status --porcelain --untracked-files=no)" ]] ||
  die "working tree has uncommitted changes; commit first so evidence maps to one commit"
[[ "${GPU_SIM_APPROVE_KUBELET_RESTART:-}" == "yes" ]] ||
  die "BLOCKED: gate includes M09; set GPU_SIM_APPROVE_KUBELET_RESTART=yes after operator approval"
load_target
verify_target
verify_target_node
info "gate on commit $(git -C "$REPO_ROOT" rev-parse --short HEAD)"

wait_capacity() { # wait_capacity RESOURCE WANT(cap) TIMEOUT
  local deadline=$((SECONDS + $3)) c
  while ((SECONDS < deadline)); do
    c="$(node_resource "$GPU_SIM_TARGET_NODE" capacity "$1")"
    [[ "$c" == "$2" || ("$2" == "0" && -z "$c") ]] && { info "$1 capacity=$c"; return 0; }
    sleep 10
  done
  die "$1 capacity did not reach $2 within $3s (last: '${c:-}')"
}

"$REPO_ROOT/tests/e2e/run.sh" native
"$REPO_ROOT/scripts/deploy.sh" native
wait_capacity simulator.itdrills.com/gpu 8 120
"$REPO_ROOT/tests/e2e/m09-kubelet-restart.sh"
"$REPO_ROOT/scripts/cleanup.sh"
wait_capacity simulator.itdrills.com/gpu 0 600
"$REPO_ROOT/tests/e2e/run.sh" nvidia
"$REPO_ROOT/scripts/cleanup.sh"
wait_capacity nvidia.com/gpu 0 600
"$REPO_ROOT/tests/e2e/phase2.sh"
info "gate sequence finished; see evidence/raw/ for this commit"
