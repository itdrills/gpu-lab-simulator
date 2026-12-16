#!/usr/bin/env bash
# Live MVP acceptance tests against the VERIFIED test cluster.
# Usage: tests/e2e/run.sh native|nvidia
#
# Runs sequentially: deploy, M01-M08, M10 (native only), M11 (uninstall).
# M09 (kubelet restart) is a separate, explicitly approved script.
# Evidence: evidence/raw/e2e-<timestamp>-<mode>/ (results.tsv + logs).
# shellcheck source=scripts/lib.sh
source "$(dirname "$0")/../../scripts/lib.sh"
require_tools kubectl helm jq
set +e # individual tests record their own failures

MODE="${1:-}"
case "$MODE" in
  native) RES="simulator.itdrills.com/gpu" ;;
  nvidia) RES="nvidia.com/gpu" ;;
  *) die "usage: $0 native|nvidia" ;;
esac
load_target
verify_target || exit 1
verify_target_node || exit 1
[[ -n "${GPU_SIM_TEST_IMAGE:-}" ]] || die "GPU_SIM_TEST_IMAGE is not set"
[[ "$GPU_SIM_TEST_IMAGE" == *@sha256:* ]] || die "GPU_SIM_TEST_IMAGE must be pinned by digest"

NS="$GPU_SIM_E2E_NAMESPACE"
NODE="$GPU_SIM_TARGET_NODE"
DS="$GPU_SIM_RELEASE-device-plugin"
RUN_ID="$(date -u +%Y%m%dT%H%M%SZ)"
OUT="$REPO_ROOT/evidence/raw/e2e-$RUN_ID-$MODE"
RESULTS="$OUT/results.tsv"
EXPECTED_IDS="$(seq 0 7 | sed 's/^/sim-h100-/')"
mkdir -p "$OUT"
printf 'id\tresult\tdetail\n' >"$RESULTS"

record() { printf '%s\t%s\t%s\n' "$1" "$2" "$3" >>"$RESULTS"; log "$2" "$1: $3"; }

capture() { # capture NAME: logs and events before any cleanup
  local d="$OUT/capture-$1"; mkdir -p "$d"
  k -n "$GPU_SIM_NAMESPACE" logs "ds/$DS" --all-containers --tail=500 >"$d/plugin.log" 2>&1
  k -n "$GPU_SIM_NAMESPACE" get pods -o wide >"$d/plugin-pods.txt" 2>&1
  k -n "$NS" get pods -o wide >"$d/e2e-pods.txt" 2>&1
  k -n "$NS" get events --sort-by=.lastTimestamp >"$d/e2e-events.txt" 2>&1
  k get node "$NODE" -o json | jq '{capacity: .status.capacity, allocatable: .status.allocatable}' >"$d/node-resources.json" 2>&1
  k describe node "$NODE" | sed -n '/Allocated resources:/,/Events:/p' >"$d/node-allocated.txt" 2>&1
}
trap 'capture exit' EXIT

pod_yaml() { # pod_yaml NAME GPUS
  local limits="limits: {cpu: 50m, memory: 16Mi}"
  [[ "$2" -gt 0 ]] && limits="limits: {cpu: 50m, memory: 16Mi, $RES: $2}"
  cat <<YAML
apiVersion: v1
kind: Pod
metadata:
  name: $1
  namespace: $NS
  labels: {app.kubernetes.io/part-of: gpu-sim-e2e, gpu-sim-e2e/run: "$RUN_ID"}
spec:
  restartPolicy: Never
  terminationGracePeriodSeconds: 1
  automountServiceAccountToken: false
  enableServiceLinks: false
  nodeSelector: {simulator.itdrills.com/enabled: "true"}
  tolerations:
    - {key: simulator.itdrills.com/gpu, operator: Equal, value: "true", effect: NoSchedule}
  securityContext:
    runAsNonRoot: true
    runAsUser: 65534
    runAsGroup: 65534
    seccompProfile: {type: RuntimeDefault}
  containers:
    - name: test
      image: $GPU_SIM_TEST_IMAGE
      imagePullPolicy: IfNotPresent
      command: ["sh", "-c", "echo \"SIM_GPU_IDS=\${SIM_GPU_IDS:-<unset>}\"; echo \"SIM_GPU_VARS=\$(env | grep -c '^SIM_GPU_')\"; echo 'simulated GPU only: no CUDA, no hardware'; exec sleep 3600"]
      securityContext:
        allowPrivilegeEscalation: false
        readOnlyRootFilesystem: true
        capabilities: {drop: ["ALL"]}
      resources:
        requests: {cpu: 5m, memory: 8Mi}
        $limits
YAML
}

create_pod() { pod_yaml "$1" "$2" | tee "$OUT/pod-$1.yaml" | k apply -f - >/dev/null; }
wait_running() { k -n "$NS" wait --for=jsonpath='{.status.phase}'=Running "pod/$1" --timeout="${2:-120}s" >/dev/null 2>&1; }
pod_ids() { # IDs printed by the pod, retried until the log line is present
  local i ids
  for i in $(seq 1 15); do
    ids="$(k -n "$NS" logs "$1" 2>/dev/null | sed -n 's/^SIM_GPU_IDS=//p')"
    [[ -n "$ids" ]] && { echo "$ids"; return 0; }
    sleep 2
  done
  return 1
}
delete_e2e_pods() { # must leave no test pods behind, otherwise later tests are invalid
  local left
  k -n "$NS" delete pods -l app.kubernetes.io/part-of=gpu-sim-e2e --wait=true --timeout=90s >/dev/null || true
  left="$(k -n "$NS" get pods -l app.kubernetes.io/part-of=gpu-sim-e2e -o name)" || die "cannot list test pods in $NS"
  [[ -z "$left" ]] || die "test pods still present after delete: $left"
}
res_pair() { echo "$(node_resource "$NODE" capacity "$RES")/$(node_resource "$NODE" allocatable "$RES")"; }
wait_res() { # wait_res EXPECTED(cap/alloc) TIMEOUT
  local deadline=$((SECONDS + $2))
  while ((SECONDS < deadline)); do [[ "$(res_pair)" == "$1" ]] && return 0; sleep 3; done
  return 1
}
plugin_pod() { k -n "$GPU_SIM_NAMESPACE" get pods -l app.kubernetes.io/component=device-plugin,app.kubernetes.io/instance="$GPU_SIM_RELEASE" -o jsonpath='{.items[0].metadata.name}'; }

# ---------------------------------------------------------------- deploy + M01
info "run $RUN_ID mode=$MODE resource=$RES evidence=$OUT"
{ git -C "$REPO_ROOT" rev-parse HEAD
  if [[ -n "$(git -C "$REPO_ROOT" status --porcelain --untracked-files=no)" ]]; then echo "dirty: uncommitted changes to tracked files"; else echo "clean"; fi
} >"$OUT/commit.txt" 2>/dev/null
k version -o json >"$OUT/cluster-version.json"
if ! "$REPO_ROOT/scripts/deploy.sh" "$MODE" >"$OUT/deploy.log" 2>&1; then
  record M01 FAIL "deploy failed, see deploy.log"; exit 1
fi
pp="$(plugin_pod)"
k -n "$GPU_SIM_NAMESPACE" get pod "$pp" -o wide >"$OUT/M01-plugin-pod.txt"
pnode="$(k -n "$GPU_SIM_NAMESPACE" get pod "$pp" -o jsonpath='{.spec.nodeName}')"
ready="$(k -n "$GPU_SIM_NAMESPACE" get pod "$pp" -o jsonpath='{.status.conditions[?(@.type=="Ready")].status}')"
k -n "$GPU_SIM_NAMESPACE" logs "$pp" >"$OUT/M01-plugin.log" 2>&1
if [[ "$pnode" == "$NODE" && "$ready" == "True" ]] && grep -q 'registered with kubelet' "$OUT/M01-plugin.log"; then
  record M01 PASS "plugin pod $pp Ready on $NODE and registered (CPU-only node, no NVIDIA driver required)"
else
  record M01 FAIL "pod=$pp node=$pnode ready=$ready"; exit 1
fi

# ---------------------------------------------------------------- M02
if wait_res "8/8" 60; then
  record M02 PASS "capacity/allocatable $RES = $(res_pair)"
else
  record M02 FAIL "capacity/allocatable $RES = $(res_pair), want 8/8"; exit 1
fi
k get node "$NODE" -o json | jq '{capacity: .status.capacity, allocatable: .status.allocatable}' >"$OUT/M02-node-resources.json"

# ---------------------------------------------------------------- e2e namespace
# Adopt an existing namespace only if it carries our managed-by label; an
# unlabelled one is accepted only when this run created it.
if k get namespace "$NS" >/dev/null 2>&1; then
  ns_owner="$(k get ns "$NS" -o jsonpath='{.metadata.labels.app\.kubernetes\.io/managed-by}')"
  [[ "$ns_owner" == "gpu-lab-simulator-e2e" ]] || die "namespace $NS exists but is not ours (managed-by='$ns_owner')"
else
  k create namespace "$NS" >/dev/null
fi
k label namespace "$NS" --overwrite app.kubernetes.io/managed-by=gpu-lab-simulator-e2e \
  pod-security.kubernetes.io/enforce=restricted >/dev/null
delete_e2e_pods

# ---------------------------------------------------------------- M03
for i in 01 02 03 04 05 06 07 08; do create_pod "gpu-test-$i" 1; done
m03_ok=1
for i in 01 02 03 04 05 06 07 08; do wait_running "gpu-test-$i" 120 || m03_ok=0; done
: >"$OUT/M03-ids.txt"
for i in 01 02 03 04 05 06 07 08; do echo "gpu-test-$i $(pod_ids "gpu-test-$i")" >>"$OUT/M03-ids.txt"; done
k -n "$NS" get pods -o wide >"$OUT/M03-pods.txt"
ids="$(awk '{print $2}' "$OUT/M03-ids.txt" | sort)"
if ((m03_ok)) && [[ "$(sort -u <<<"$ids" | wc -l | tr -d ' ')" == 8 && "$ids" == "$(sort <<<"$EXPECTED_IDS")" ]]; then
  record M03 PASS "8 pods Running with unique IDs: $(echo "$ids" | xargs)"
else
  record M03 FAIL "running=$m03_ok ids=[$(echo "$ids" | xargs)]"
fi

# ---------------------------------------------------------------- M04
create_pod gpu-test-09 1
msg=""
for _ in $(seq 1 30); do
  msg="$(k -n "$NS" get events --field-selector involvedObject.name=gpu-test-09,reason=FailedScheduling -o json | jq -r '.items[-1].message // empty')"
  [[ -n "$msg" ]] && break; sleep 2
done
phase="$(k -n "$NS" get pod gpu-test-09 -o jsonpath='{.status.phase}')"
cond="$(k -n "$NS" get pod gpu-test-09 -o jsonpath='{.status.conditions[?(@.type=="PodScheduled")].reason}')"
printf 'phase=%s\nPodScheduled.reason=%s\nFailedScheduling=%s\n' "$phase" "$cond" "$msg" >"$OUT/M04-scheduling.txt"
if [[ "$phase" == "Pending" && "$cond" == "Unschedulable" && "$msg" == *"1 Insufficient $RES"* ]]; then
  record M04 PASS "Pending/Unschedulable: $msg"
else
  record M04 FAIL "phase=$phase reason=$cond msg=$msg"
fi

# ---------------------------------------------------------------- M05
freed="$(awk '$1=="gpu-test-01"{print $2}' "$OUT/M03-ids.txt")"
t0=$SECONDS
k -n "$NS" delete pod gpu-test-01 --wait=true --timeout=60s >/dev/null
if wait_running gpu-test-09 180; then
  dt=$((SECONDS - t0)); id9="$(pod_ids gpu-test-09)"
  others="$(for i in 02 03 04 05 06 07 08; do pod_ids "gpu-test-$i"; done | sort)"
  echo "freed=$freed gpu-test-09=$id9 seconds=$dt" >"$OUT/M05-reschedule.txt"
  if [[ -n "$id9" ]] && ! grep -qx "$id9" <<<"$others" && grep -qx "$id9" <<<"$EXPECTED_IDS"; then
    record M05 PASS "gpu-test-09 Running ${dt}s after freeing $freed (timeout 180s), got $id9"
  else
    record M05 FAIL "gpu-test-09 got '$id9' which collides or is unknown"
  fi
else
  record M05 FAIL "gpu-test-09 not Running within 180s"
fi
capture after-M05
delete_e2e_pods

# ---------------------------------------------------------------- M06
mids=""
create_pod gpu-test-multi 2
if wait_running gpu-test-multi 120; then
  mids="$(pod_ids gpu-test-multi)"; echo "$mids" >"$OUT/M06-ids.txt"
  n="$(tr ',' '\n' <<<"$mids" | sort -u | grep -c .)"
  if [[ "$n" == 2 ]]; then record M06 PASS "two distinct IDs: $mids"; else record M06 FAIL "ids=$mids"; fi
else
  record M06 FAIL "pod not Running"
fi

# ---------------------------------------------------------------- M07
create_pod no-gpu 0
if wait_running no-gpu 120; then
  sleep 2; k -n "$NS" logs no-gpu >"$OUT/M07-no-gpu.log" 2>&1
  if grep -qx 'SIM_GPU_IDS=<unset>' "$OUT/M07-no-gpu.log" && grep -qx 'SIM_GPU_VARS=0' "$OUT/M07-no-gpu.log"; then
    record M07 PASS "no SIM_GPU_* variables injected"
  else
    record M07 FAIL "$(tr '\n' ' ' <"$OUT/M07-no-gpu.log")"
  fi
else
  record M07 FAIL "pod not Running"
fi
k -n "$NS" delete pod no-gpu --wait=true >/dev/null 2>&1

# ---------------------------------------------------------------- M08
old="$(plugin_pod)"
k -n "$GPU_SIM_NAMESPACE" delete pod "$old" --wait=true --timeout=60s >/dev/null
k -n "$GPU_SIM_NAMESPACE" rollout status "ds/$DS" --timeout=120s >/dev/null
new="$(plugin_pod)"
k -n "$GPU_SIM_NAMESPACE" wait --for=condition=Ready "pod/$new" --timeout=60s >/dev/null
k -n "$GPU_SIM_NAMESPACE" logs "$new" >"$OUT/M08-plugin-new.log" 2>&1
stable=1; : >"$OUT/M08-samples.tsv"
for _ in $(seq 1 10); do
  pair="$(res_pair)"; printf '%s\t%s\n' "$(date -u +%H:%M:%S)" "$pair" >>"$OUT/M08-samples.tsv"
  [[ "$pair" == "8/8" ]] || stable=0; sleep 3
done
multi_phase="$(k -n "$NS" get pod gpu-test-multi -o jsonpath='{.status.phase}')"
create_pod gpu-test-after-restart 1
wait_running gpu-test-after-restart 120; aid="$(pod_ids gpu-test-after-restart)"
echo "old=$old new=$new res=$(res_pair) stable=$stable multi=$multi_phase/$mids after=$aid" >"$OUT/M08-restart.txt"
if [[ "$new" != "$old" && "$stable" == 1 && "$multi_phase" == Running ]] \
   && grep -q 'registered with kubelet' "$OUT/M08-plugin-new.log" \
   && grep -qx "$aid" <<<"$EXPECTED_IDS" && ! tr ',' '\n' <<<"$mids" | grep -qx "$aid"; then
  record M08 PASS "re-registered ($old -> $new), capacity/allocatable stayed 8/8, IDs stable, new pod got $aid"
else
  record M08 FAIL "see M08-restart.txt"
fi
capture after-M08
delete_e2e_pods

# ---------------------------------------------------------------- M10 (native)
if [[ "$MODE" == native ]]; then
  # Offline: chart schema rejects invalid values before anything is applied.
  if ! h template x "$REPO_ROOT/charts/gpu-lab-simulator" --set image.repository=x \
       --set inventory.devices.count=0 >"$OUT/M10-helm-schema.txt" 2>&1 \
     && grep -q "minimum" "$OUT/M10-helm-schema.txt"; then schema_ok=1; else schema_ok=0; fi
  # Live: schema-valid but semantically invalid (nvidia.com/gpu without
  # compatibilityMode) must be rejected by the plugin itself.
  h upgrade "$GPU_SIM_RELEASE" "$REPO_ROOT/charts/gpu-lab-simulator" -n "$GPU_SIM_NAMESPACE" --reuse-values \
    --set inventory.resourceName=nvidia.com/gpu --set inventory.compatibilityMode=false >"$OUT/M10-upgrade.log" 2>&1
  rejected=0
  for _ in $(seq 1 30); do
    bad="$(plugin_pod)"
    # Capture first: under pipefail an early-exiting grep -q can SIGPIPE kubectl.
    if [[ "$(k -n "$GPU_SIM_NAMESPACE" logs "$bad" 2>/dev/null)" == *"rejecting configuration"* ]]; then
      k -n "$GPU_SIM_NAMESPACE" logs "$bad" >"$OUT/M10-rejection.log" 2>&1; rejected=1; break
    fi
    sleep 3
  done
  nvidia_cap="$(node_resource "$NODE" capacity nvidia.com/gpu)"
  h rollback "$GPU_SIM_RELEASE" -n "$GPU_SIM_NAMESPACE" --wait --timeout 2m >>"$OUT/M10-upgrade.log" 2>&1
  k -n "$GPU_SIM_NAMESPACE" rollout status "ds/$DS" --timeout=120s >/dev/null
  if ((schema_ok && rejected)) && [[ -z "$nvidia_cap" || "$nvidia_cap" == "0" ]] && wait_res "8/8" 120; then
    record M10 PASS "schema rejected count=0; plugin rejected nvidia.com/gpu without compatibilityMode; no nvidia.com/gpu registered; rollback restored 8/8"
  else
    record M10 FAIL "schema_ok=$schema_ok rejected=$rejected nvidia_cap='$nvidia_cap' res=$(res_pair)"
  fi
else
  record M10 "NOT RUN" "executed in native mode only"
fi

# ---------------------------------------------------------------- M11
capture before-M11
h uninstall "$GPU_SIM_RELEASE" -n "$GPU_SIM_NAMESPACE" --wait --timeout 2m >"$OUT/M11-uninstall.log" 2>&1
# Plugin pods terminate asynchronously after the DaemonSet is gone: poll.
for _ in $(seq 1 30); do
  left="$(k -n "$GPU_SIM_NAMESPACE" get all,configmap,serviceaccount,role,rolebinding -l app.kubernetes.io/instance="$GPU_SIM_RELEASE" -o name 2>/dev/null)"
  [[ -z "$left" ]] && break
  sleep 3
done
# The kubelet marks the devices unhealthy (allocatable 0) shortly after the
# plugin socket disappears. A pod created before that node status update can be
# bound and then rejected with UnexpectedAdmissionError (upstream behaviour, not
# a plugin defect), so wait for allocatable 0 before probing the scheduler.
alloc_zero=""
for i in $(seq 1 40); do
  [[ "$(node_resource "$NODE" allocatable "$RES")" =~ ^0?$ ]] && { alloc_zero="$((i * 3))s"; break; }
  sleep 3
done
echo "allocatable_zero_after=${alloc_zero:-no}" >"$OUT/M11-allocatable.txt"
create_pod gpu-test-after-uninstall 1
sleep 20
phase="$(k -n "$NS" get pod gpu-test-after-uninstall -o jsonpath='{.status.phase}')"
msg="$(k -n "$NS" get events --field-selector involvedObject.name=gpu-test-after-uninstall,reason=FailedScheduling -o json | jq -r '.items[-1].message // empty')"
# Observe (never patch) node status convergence for up to 8 minutes.
: >"$OUT/M11-convergence.tsv"
t0=$SECONDS; converged=""
while ((SECONDS - t0 < 480)); do
  pair="$(res_pair)"; printf '%s\t%s\n' "$((SECONDS - t0))" "$pair" >>"$OUT/M11-convergence.tsv"
  # Converged: capacity removed or zeroed by the kubelet (observed: 0/0).
  [[ "$pair" == "/" || "$pair" == "0/0" ]] && { converged="$((SECONDS - t0))s ($pair)"; break; }
  sleep 15
done
echo "left=[$left] allocatable_zero_after=${alloc_zero:-no} phase=$phase msg=$msg converged=${converged:-no}" >"$OUT/M11-result.txt"
if [[ -z "$left" && -n "$alloc_zero" && "$phase" == Pending && "$msg" == *"Insufficient $RES"* ]]; then
  record M11 PASS "own resources removed; allocatable 0 after $alloc_zero; new GPU pod Pending ($msg); capacity converged after ${converged:-not within 480s (see M11-convergence.tsv)}"
else
  record M11 FAIL "see M11-result.txt"
fi
delete_e2e_pods

info "results ($RESULTS):"
column -t -s $'\t' "$RESULTS" >&2
! grep -q $'\tFAIL\t' "$RESULTS"
