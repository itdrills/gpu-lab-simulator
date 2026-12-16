#!/usr/bin/env bash
# Join the NEW simulation VM to the verified RKE2 test cluster as an agent.
# Touches only the VM reached via GPU_SIM_SSH_TARGET; never existing nodes.
#
# Required (in .gpu-sim-target.env or environment):
#   GPU_SIM_SSH_TARGET            user@host of the new VM (key auth, sudo)
#   GPU_SIM_JOIN_SERVER           e.g. https://192.0.2.10:9345
#   GPU_SIM_NODE_IP               node IP of the VM
#   GPU_SIM_APPROVE_RKE2_INSTALL  must be "yes" (operator approval)
# The join token must already exist on the VM at /etc/rancher/rke2/join-token
# (root, mode 0600), placed by the operator. This script never reads it.
#
# Usage: scripts/join-sim-node.sh [--dry-run]
# shellcheck source=scripts/lib.sh
source "$(dirname "$0")/lib.sh"
require_tools kubectl jq ssh
DRY_RUN=no; [[ "${1:-}" == "--dry-run" ]] && DRY_RUN=yes
export GPU_SIM_ALLOW_MISSING_TARGET=yes
load_target
verify_target
for v in GPU_SIM_SSH_TARGET GPU_SIM_JOIN_SERVER GPU_SIM_NODE_IP; do
  [[ -n "${!v:-}" ]] || die "BLOCKED: $v is not set"
done
[[ "$GPU_SIM_JOIN_SERVER" =~ ^https://[0-9a-zA-Z.-]+:9345$ ]] || die "GPU_SIM_JOIN_SERVER must look like https://<host>:9345"
[[ "$DRY_RUN" == yes || "${GPU_SIM_APPROVE_RKE2_INSTALL:-}" == "yes" ]] \
  || die "BLOCKED: set GPU_SIM_APPROVE_RKE2_INSTALL=yes (operator approval)"
if k get node "$GPU_SIM_TARGET_NODE" >/dev/null 2>&1; then
  die "$GPU_SIM_TARGET_NODE is already a cluster member; nothing to do"
fi

# Agent version must equal the cluster version.
RKE2_VERSION="$(k version -o json | jq -r '.serverVersion.gitVersion')"
[[ "$RKE2_VERSION" == *+rke2r* ]] || die "server version '$RKE2_VERSION' is not an RKE2 version"
host="${GPU_SIM_JOIN_SERVER#https://}"; host="${host%:9345}"

OUT="$REPO_ROOT/evidence/raw/join-$(date -u +%Y%m%dT%H%M%SZ)"; mkdir -p "$OUT"

info "remote preflight on $GPU_SIM_SSH_TARGET (read-only)"
sim_ssh bash -s -- "$GPU_SIM_TARGET_NODE" "$host" "$GPU_SIM_NODE_IP" <<'REMOTE' | tee "$OUT/remote-preflight.txt"
set -u
node="$1"; server="$2"; ip="$3"; fail=0
chk() { if eval "$2" >/dev/null 2>&1; then echo "OK   $1"; else echo "FAIL $1"; fail=1; fi; }
chk "hostname is $node"                    "[ \"\$(hostname)\" = \"$node\" ]"
chk "Ubuntu 24.04"                         "grep -q 'VERSION_ID=\"24.04\"' /etc/os-release"
chk "arch x86_64"                          "[ \"\$(uname -m)\" = x86_64 ]"
chk "node IP $ip present"                  "ip -o addr | grep -qw '$ip'"
chk "passwordless sudo"                    "sudo -n true"
chk "no swap active"                       "[ -z \"\$(swapon --noheadings)\" ]"
chk "time synchronised"                    "timedatectl show -p NTPSynchronized --value | grep -qx yes"
chk "rke2 not installed yet"               "! systemctl list-unit-files rke2-agent.service rke2-server.service | grep -q rke2"
chk "join token file present"              "sudo -n test -s /etc/rancher/rke2/join-token"
chk "join token root:root 600"             "[ \"\$(sudo -n stat -c '%U:%G %a' /etc/rancher/rke2/join-token)\" = 'root:root 600' ]"
chk "reach $server:9345"                   "timeout 5 bash -c '</dev/tcp/$server/9345'"
chk "reach $server:6443"                   "timeout 5 bash -c '</dev/tcp/$server/6443'"
chk "no NVIDIA driver (expected)"          "! command -v nvidia-smi && ! ls /dev/nvidia0"
echo "free disk /var: $(df -h --output=avail /var | tail -1)  mem: $(free -g | awk '/Mem/{print $2}')G  cpus: $(nproc)"
exit $fail
REMOTE
[[ "${PIPESTATUS[0]}" == 0 ]] || die "remote preflight failed; see $OUT/remote-preflight.txt"

# Mirrors the kubelet settings of the existing workers (read from their
# rke2.io/node-args annotation), plus simulation labels and taint.
CONFIG="server: $GPU_SIM_JOIN_SERVER
token-file: /etc/rancher/rke2/join-token
node-name: $GPU_SIM_TARGET_NODE
node-ip: $GPU_SIM_NODE_IP
node-label:
  - simulator.itdrills.com/enabled=true
  - simulator.itdrills.com/model=h100
node-taint:
  - simulator.itdrills.com/gpu=true:NoSchedule
kubelet-arg:
  - system-reserved=cpu=500m,memory=1Gi
  - kube-reserved=cpu=250m,memory=768Mi
  - eviction-hard=memory.available<500Mi,nodefs.available<15%,imagefs.available<15%,nodefs.inodesFree<5%
  - eviction-soft=nodefs.available<20%,imagefs.available<20%
  - eviction-soft-grace-period=nodefs.available=2m,imagefs.available=2m
  - image-gc-high-threshold=75
  - image-gc-low-threshold=60"
echo "$CONFIG" >"$OUT/config.yaml"
info "RKE2 agent $RKE2_VERSION, config:"; echo "$CONFIG" >&2
if [[ "$DRY_RUN" == yes ]]; then info "dry run: stopping before any change"; exit 0; fi

info "writing /etc/rancher/rke2/config.yaml and installing rke2-agent $RKE2_VERSION"
sim_ssh "sudo -n install -d -m 0755 /etc/rancher/rke2 && sudo -n tee /etc/rancher/rke2/config.yaml >/dev/null && sudo -n chmod 600 /etc/rancher/rke2/config.yaml" <<<"$CONFIG"
# The official installer verifies the tarball checksum against the release.
sim_ssh "set -e; d=\$(mktemp -d); curl -sfL https://get.rke2.io -o \$d/install.sh
  sudo -n env INSTALL_RKE2_VERSION='$RKE2_VERSION' INSTALL_RKE2_TYPE=agent sh \$d/install.sh
  rm -rf \$d; sudo -n systemctl enable --now rke2-agent.service" 2>&1 | tee "$OUT/install.log"

info "waiting for $GPU_SIM_TARGET_NODE to register and become Ready (max 10 min)"
deadline=$((SECONDS + 600))
until k get node "$GPU_SIM_TARGET_NODE" >/dev/null 2>&1; do
  ((SECONDS < deadline)) || die "node did not register; check 'journalctl -u rke2-agent' on the VM"
  sleep 10
done
k wait --for=condition=Ready "node/$GPU_SIM_TARGET_NODE" --timeout=$((deadline - SECONDS))s
k get node "$GPU_SIM_TARGET_NODE" -o wide | tee "$OUT/node.txt"
k get node "$GPU_SIM_TARGET_NODE" -o json | jq '{labels: (.metadata.labels | with_entries(select(.key|startswith("simulator.")))), taints: .spec.taints, allocatable: .status.allocatable}' | tee "$OUT/node-sim.json"
unset GPU_SIM_ALLOW_MISSING_TARGET
verify_target
verify_target_node
info "join complete; evidence in $OUT"
