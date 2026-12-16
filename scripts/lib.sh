#!/usr/bin/env bash
# Shared helpers for cluster scripts. Source it; do not execute it.
# Every cluster call goes through k(), which pins the approved kubeconfig.
# Nothing in here mutates the cluster.

set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
TARGET_ENV="${GPU_SIM_TARGET_ENV:-$REPO_ROOT/.gpu-sim-target.env}"

log()  { printf '%s [%s] %s\n' "$(date -u +%H:%M:%SZ)" "${1}" "${*:2}" >&2; }
info() { log INFO "$@"; }
warn() { log WARN "$@"; }
die()  { log FAIL "$@"; exit 1; }

load_target() {
  [[ -f "$TARGET_ENV" ]] || die "target definition $TARGET_ENV missing (copy scripts/target.env.example, fill in, chmod 600)"
  local perms
  perms="$(stat -f '%Lp' "$TARGET_ENV" 2>/dev/null || stat -c '%a' "$TARGET_ENV")"
  [[ "$perms" == "600" || "$perms" == "400" ]] || die "$TARGET_ENV must be mode 600 (is $perms)"
  # shellcheck disable=SC1090
  source "$TARGET_ENV"
  local v
  for v in GPU_SIM_KUBECONFIG GPU_SIM_CONTEXT GPU_SIM_EXPECTED_SERVER GPU_SIM_EXPECTED_CLUSTER_UID \
           GPU_SIM_NODE_ALLOWLIST GPU_SIM_TARGET_NODE; do
    [[ -n "${!v:-}" ]] || die "$v is not set in $TARGET_ENV"
  done
  : "${GPU_SIM_NAMESPACE:=gpu-lab-simulator}"
  : "${GPU_SIM_E2E_NAMESPACE:=gpu-sim-e2e}"
  : "${GPU_SIM_RELEASE:=gpu-sim}"
  [[ -f "$GPU_SIM_KUBECONFIG" ]] || die "kubeconfig $GPU_SIM_KUBECONFIG not found"
  perms="$(stat -f '%Lp' "$GPU_SIM_KUBECONFIG" 2>/dev/null || stat -c '%a' "$GPU_SIM_KUBECONFIG")"
  [[ "$perms" == "600" || "$perms" == "400" ]] || die "kubeconfig must be mode 600 (is $perms)"
  # Never inherit another kubeconfig or context from the environment.
  unset KUBECONFIG
  # Pin the context: a shared kubeconfig may hold several clusters.
  kubectl --kubeconfig "$GPU_SIM_KUBECONFIG" config get-contexts -o name | grep -qx "$GPU_SIM_CONTEXT" \
    || die "context $GPU_SIM_CONTEXT not found in $GPU_SIM_KUBECONFIG"
  export GPU_SIM_KUBECONFIG GPU_SIM_CONTEXT GPU_SIM_NAMESPACE GPU_SIM_E2E_NAMESPACE GPU_SIM_RELEASE GPU_SIM_TARGET_NODE
}

k() { kubectl --kubeconfig "$GPU_SIM_KUBECONFIG" --context "$GPU_SIM_CONTEXT" --request-timeout=30s "$@"; }
h() { helm --kubeconfig "$GPU_SIM_KUBECONFIG" --kube-context "$GPU_SIM_CONTEXT" "$@"; }

# verify_target fails closed unless endpoint, cluster identity and the exact
# node set match the operator-approved definition.
verify_target() {
  local server uid want got
  server="$(k config view --minify -o jsonpath='{.clusters[0].cluster.server}')"
  [[ "$server" == "$GPU_SIM_EXPECTED_SERVER" ]] \
    || die "API server mismatch: kubeconfig points to a different endpoint than approved"
  uid="$(k get namespace kube-system -o jsonpath='{.metadata.uid}')"
  [[ "$uid" == "$GPU_SIM_EXPECTED_CLUSTER_UID" ]] \
    || die "cluster identity mismatch (kube-system UID differs from approved value)"
  want="$(tr ' ' '\n' <<<"$GPU_SIM_NODE_ALLOWLIST" | sed '/^$/d' | sort)"
  got="$(k get nodes -o jsonpath='{range .items[*]}{.metadata.name}{"\n"}{end}' | sort)"
  if [[ "${GPU_SIM_ALLOW_MISSING_TARGET:-no}" == "yes" ]]; then
    # Preflight before the new worker joined: compare without the target node.
    want="$(grep -vx "$GPU_SIM_TARGET_NODE" <<<"$want" || true)"
  fi
  [[ "$got" == "$want" ]] || die "node set differs from allowlist. unexpected: [$(comm -13 <(echo "$want") <(echo "$got") | xargs)] missing: [$(comm -23 <(echo "$want") <(echo "$got") | xargs)]"
  grep -qx "$GPU_SIM_TARGET_NODE" <<<"$want" || [[ "${GPU_SIM_ALLOW_MISSING_TARGET:-no}" == "yes" ]] \
    || die "target node $GPU_SIM_TARGET_NODE not in allowlist"
  info "target verified: endpoint, cluster UID and node allowlist match"
}

# verify_target_node checks that the simulation worker is labelled and is the
# only node selected by the plugin's nodeSelector.
verify_target_node() {
  local selected
  selected="$(k get nodes -l simulator.itdrills.com/enabled=true -o jsonpath='{range .items[*]}{.metadata.name}{"\n"}{end}')"
  [[ "$selected" == "$GPU_SIM_TARGET_NODE" ]] \
    || die "nodes labelled simulator.itdrills.com/enabled=true must be exactly [$GPU_SIM_TARGET_NODE], got [$(echo "$selected" | xargs)]"
  info "only $GPU_SIM_TARGET_NODE carries simulator.itdrills.com/enabled=true"
}

# verify_no_nvidia fails if anything NVIDIA-related could collide with the
# compatibility mode. Real plugins/operators or foreign nvidia.com/gpu => BLOCKED.
verify_no_nvidia() {
  local hits
  hits="$(k get daemonsets,deployments -A -o json | jq -r '
    .items[] | select(
      ([.spec.template.spec.containers[].image] | join(" ") | test("nvidia|gpu-operator|k8s-device-plugin"; "i"))
      or (.metadata.name | test("nvidia|gpu-operator"; "i")))
    | "\(.kind)/\(.metadata.namespace)/\(.metadata.name)"')"
  [[ -z "$hits" ]] || die "BLOCKED: NVIDIA components present: $hits"
  hits="$(k get crd -o name 2>/dev/null | grep -i 'nvidia' || true)"
  [[ -z "$hits" ]] || die "BLOCKED: NVIDIA CRDs present: $(echo "$hits" | xargs)"
  # A zeroed entry is what the kubelet leaves behind after a device plugin is
  # removed (e.g. an earlier compatibility-mode run); only non-zero blocks.
  hits="$(k get nodes -o json | jq -r '.items[]
    | select((.status.capacity["nvidia.com/gpu"] // "0") != "0") | .metadata.name')"
  [[ -z "$hits" ]] || die "BLOCKED: nodes already report nvidia.com/gpu: $(echo "$hits" | xargs)"
  local rcs used verdicts
  rcs="$(k get runtimeclass -o json)" || die "cannot list RuntimeClasses"
  used="$(k get pods -A -o jsonpath='{range .items[*]}{.spec.runtimeClassName}{"\n"}{end}')" ||
    die "cannot list pods"
  verdicts="$(classify_nvidia_runtimeclasses "$rcs" "$used")" || die "cannot classify RuntimeClasses"
  hits="$(awk '$1=="BLOCK"{print $2" ("$3")"}' <<<"$verdicts")"
  [[ -z "$hits" ]] || die "BLOCKED: nvidia RuntimeClass present: $(echo "$hits" | xargs)"
  while read -r _ name reason; do
    warn "tolerated RuntimeClass $name ($reason): RKE2 default, unused, no NVIDIA resources (ADR 0006)"
  done < <(awk '$1=="WARN"' <<<"$verdicts")
  info "no NVIDIA plugins, operators, CRDs, blocking RuntimeClasses or nvidia.com/gpu capacity found"
}

# classify_nvidia_runtimeclasses RC_LIST_JSON USED_NAMES (newline-separated
# runtimeClassName values of all pods)
# Prints "<WARN|BLOCK> <name> <reason>" per RuntimeClass whose name or handler
# mentions nvidia. Only the RKE2 defaults nvidia / nvidia-experimental, owned by
# the Helm release rke2-runtimeclasses in kube-system, with handler == name and
# not referenced by any pod, are tolerated (WARN). Everything else is BLOCK.
classify_nvidia_runtimeclasses() {
  jq -nr --argjson rcs "$1" --arg used "$2" '
    ($used | split("\n") | map(select(. != ""))) as $used
    | $rcs.items[]
    | select((.metadata.name + " " + (.handler // "")) | test("nvidia"; "i"))
    | .metadata as $m
    | ($m.annotations // {}) as $a
    | [ (if ($m.name | IN("nvidia", "nvidia-experimental")) then empty else "name-not-rke2-default" end),
        (if .handler == $m.name then empty else "handler-mismatch" end),
        (if $a["meta.helm.sh/release-name"] == "rke2-runtimeclasses" then empty else "not-from-rke2-runtimeclasses" end),
        (if $a["meta.helm.sh/release-namespace"] == "kube-system" then empty else "release-namespace-not-kube-system" end),
        (if ($used | index($m.name)) == null then empty else "used-by-pods" end)
      ] as $why
    | if ($why | length) == 0 then "WARN \($m.name) rke2-runtimeclasses"
      else "BLOCK \($m.name) \($why | join(","))" end'
}

# node_resource NODE FIELD RESOURCE -> integer or empty.
# is_not_found RC OUTPUT: true only for a failed kubectl call that reported
# NotFound. Takes the captured exit code and output instead of a pipeline,
# because under pipefail 'kubectl ... | grep -q' carries kubectl's failure.
is_not_found() { [[ "$1" -ne 0 && "$2" == *"(NotFound)"* ]]; }

node_resource() {
  k get node "$1" -o json | jq -r --arg f "$2" --arg r "$3" '.status[$f][$r] // empty'
}

# sim_ssh runs a command on the simulation VM ONLY. Key auth, no agent
# forwarding, no password prompts. A new VM's host key is trusted on first use
# (accept-new) and pinned in known_hosts afterwards; a changed key fails.
sim_ssh() {
  [[ -n "${GPU_SIM_SSH_TARGET:-}" ]] || die "BLOCKED: GPU_SIM_SSH_TARGET is not set"
  local opts=(-o BatchMode=yes -o ConnectTimeout=10 -o StrictHostKeyChecking=accept-new
              -o ForwardAgent=no -o IdentitiesOnly=yes)
  if [[ -n "${GPU_SIM_SSH_KEY:-}" ]]; then
    [[ -f "$GPU_SIM_SSH_KEY" ]] || die "SSH key $GPU_SIM_SSH_KEY not found"
    opts+=(-i "$GPU_SIM_SSH_KEY")
  fi
  # shellcheck disable=SC2029 # callers pass remote commands intentionally
  ssh "${opts[@]}" "$GPU_SIM_SSH_TARGET" "$@"
}

require_tools() {
  local t
  for t in "$@"; do command -v "$t" >/dev/null || die "required tool missing: $t"; done
}
