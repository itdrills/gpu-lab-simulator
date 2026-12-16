#!/usr/bin/env bash
# M09: kubelet restart on the simulation worker ONLY, inside an approved window.
# Requires: GPU_SIM_APPROVE_KUBELET_RESTART=yes, GPU_SIM_SSH_TARGET set, plugin deployed.
# On RKE2 the kubelet is a child of rke2-agent; restarting the agent restarts it.
# shellcheck source=scripts/lib.sh
source "$(dirname "$0")/../../scripts/lib.sh"
require_tools kubectl jq ssh
[[ "${GPU_SIM_APPROVE_KUBELET_RESTART:-}" == "yes" ]] \
  || die "BLOCKED: M09 needs explicit operator approval (GPU_SIM_APPROVE_KUBELET_RESTART=yes)"
RES="${1:-simulator.itdrills.com/gpu}"
load_target
verify_target
verify_target_node
[[ -n "${GPU_SIM_SSH_TARGET:-}" ]] || die "BLOCKED: GPU_SIM_SSH_TARGET not set"
ssh_host="$(sim_ssh hostname)"
[[ "$ssh_host" == "$GPU_SIM_TARGET_NODE" ]] || die "SSH target hostname '$ssh_host' is not $GPU_SIM_TARGET_NODE; refusing"

OUT="$REPO_ROOT/evidence/raw/m09-$(date -u +%Y%m%dT%H%M%SZ)"; mkdir -p "$OUT"
{ git -C "$REPO_ROOT" rev-parse HEAD
  if [[ -n "$(git -C "$REPO_ROOT" status --porcelain --untracked-files=no)" ]]; then echo "dirty: uncommitted changes to tracked files"; else echo "clean"; fi
} >"$OUT/commit.txt" 2>/dev/null
sel="app.kubernetes.io/component=device-plugin,app.kubernetes.io/instance=$GPU_SIM_RELEASE"
pp="$(k -n "$GPU_SIM_NAMESPACE" get pods -l "$sel" -o jsonpath='{.items[0].metadata.name}')"
restarts0="$(k -n "$GPU_SIM_NAMESPACE" get pod "$pp" -o jsonpath='{.status.containerStatuses[0].restartCount}')"
regs0="$(k -n "$GPU_SIM_NAMESPACE" logs "$pp" | grep -c 'registered with kubelet')"
echo "before: pod=$pp restarts=$restarts0 registrations=$regs0 res=$(node_resource "$GPU_SIM_TARGET_NODE" capacity "$RES")/$(node_resource "$GPU_SIM_TARGET_NODE" allocatable "$RES")" | tee "$OUT/before.txt"

info "restarting rke2-agent on $GPU_SIM_TARGET_NODE (approved)"
sim_ssh 'sudo -n systemctl restart rke2-agent' 2>&1 | tee "$OUT/restart.log"
k wait --for=condition=Ready "node/$GPU_SIM_TARGET_NODE" --timeout=300s

deadline=$((SECONDS + 180)); regs1=$regs0
while ((SECONDS < deadline)); do
  regs1="$(k -n "$GPU_SIM_NAMESPACE" logs "$pp" 2>/dev/null | grep -c 'registered with kubelet' || true)"
  ((regs1 > regs0)) && break; sleep 5
done
sleep 10
restarts1="$(k -n "$GPU_SIM_NAMESPACE" get pod "$pp" -o jsonpath='{.status.containerStatuses[0].restartCount}')"
pair="$(node_resource "$GPU_SIM_TARGET_NODE" capacity "$RES")/$(node_resource "$GPU_SIM_TARGET_NODE" allocatable "$RES")"
k -n "$GPU_SIM_NAMESPACE" logs "$pp" >"$OUT/plugin.log" 2>&1
echo "after: restarts=$restarts1 registrations=$regs1 res=$pair" | tee "$OUT/after.txt"
if ((regs1 > regs0)) && [[ "$pair" == "8/8" && "$restarts1" == "$restarts0" ]]; then
  echo -e "M09\tPASS\tplugin re-registered after kubelet restart without pod restart (restarts $restarts0->$restarts1), $RES 8/8" | tee "$OUT/result.tsv"
else
  echo -e "M09\tFAIL\tregistrations $regs0->$regs1 restarts $restarts0->$restarts1 res=$pair" | tee "$OUT/result.tsv"; exit 1
fi
