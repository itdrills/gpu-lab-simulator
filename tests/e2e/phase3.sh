#!/usr/bin/env bash
# Live Phase 3 acceptance tests P3-01..P3-10 (ADR 0009) against the VERIFIED
# test cluster: DCGM metrics, alerts and dashboards driven by GPUSimNode.
# Strictly sequential. Creates the release (native, --metrics), the e2e
# namespace and a temporary monitoring namespace; removes all of them.
# Existing monitoring is neither changed nor read: the stack brings its own
# kube-state-metrics with a temporary ClusterRole (list/watch nodes and pods).
# Usage: tests/e2e/phase3.sh
# Evidence: evidence/raw/phase3-<timestamp>/ (results.tsv + logs).
# shellcheck source=scripts/lib.sh
source "$(dirname "$0")/../../scripts/lib.sh"
require_tools kubectl helm jq go
set +e # individual tests record their own failures

load_target
verify_target || exit 1
verify_target_node || exit 1
[[ "${GPU_SIM_TEST_IMAGE:-}" == *@sha256:* ]] || die "GPU_SIM_TEST_IMAGE must be set and pinned by digest"

RES="simulator.itdrills.com/gpu"
NODE="$GPU_SIM_TARGET_NODE"
SIMNS="$GPU_SIM_NAMESPACE"
NS="$GPU_SIM_E2E_NAMESPACE"
MON="${GPU_SIM_MONITORING_NAMESPACE:-gpu-sim-monitoring}"
PLUGIN_DS="$GPU_SIM_RELEASE-device-plugin"
EXP_DS="$GPU_SIM_RELEASE-dcgm-exporter"
RUN_ID="$(date -u +%Y%m%dT%H%M%SZ)"
OUT="$REPO_ROOT/evidence/raw/phase3-$RUN_ID"
RESULTS="$OUT/results.tsv"
mkdir -p "$OUT"
printf 'id\tresult\tdetail\n' >"$RESULTS"
git -C "$REPO_ROOT" describe --always --dirty >"$OUT/commit.txt"

record() { printf '%s\t%s\t%s\n' "$1" "$2" "$3" >>"$RESULTS"; log "$2" "$1: $3"; }
capture() { # capture NAME: logs and state before any cleanup
  local d="$OUT/capture-$1"; mkdir -p "$d"
  k -n "$SIMNS" logs "ds/$EXP_DS" --all-containers --prefix --tail=300 >"$d/exporter.log" 2>&1
  k -n "$SIMNS" logs "ds/$PLUGIN_DS" --tail=200 >"$d/plugin.log" 2>&1
  k -n "$SIMNS" get pods,ds -o wide >"$d/pods.txt" 2>&1
  k -n "$SIMNS" get gpusimnode "$NODE" -o yaml >"$d/gpusimnode.yaml" 2>&1
  k -n "$MON" logs deploy/prometheus --tail=100 >"$d/prometheus.log" 2>&1
  k -n "$MON" logs deploy/grafana --tail=100 >"$d/grafana.log" 2>&1
  prom_api "alerts" >"$d/alerts.json" 2>&1
  k -n "$SIMNS" get events --sort-by=.lastTimestamp >"$d/events.txt" 2>&1
}
trap 'capture exit' EXIT

GS_BIN="$OUT/gpu-sim"
(cd "$REPO_ROOT" && CGO_ENABLED=0 go build -o "$GS_BIN" ./cmd/gpu-sim) || die "cannot build gpu-sim"
gs() { "$GS_BIN" --kubeconfig "$GPU_SIM_KUBECONFIG" --context "$GPU_SIM_CONTEXT" -n "$SIMNS" "$@"; }
inject() { gs fault inject --node "$NODE" "$@" >>"$OUT/faults.log" 2>&1; }
clear_all() { gs fault clear --node "$NODE" --all >>"$OUT/faults.log" 2>&1; }
res_pair() { echo "$(node_resource "$NODE" capacity "$RES")/$(node_resource "$NODE" allocatable "$RES")"; }

uri() { jq -rn --arg q "$1" '$q | @uri'; }
prom_api() { k get --raw "/api/v1/namespaces/$MON/services/prometheus:9090/proxy/api/v1/$1"; }
q() { prom_api "query?query=$(uri "$1")" | jq -r '.data.result[0].value[1] // "none"'; } # first value or "none"
graf() { k get --raw "/api/v1/namespaces/$MON/services/grafana:3000/proxy/api/$1"; }
gq() { graf "datasources/proxy/uid/gpu-sim/api/v1/query?query=$(uri "$1")"; }
firing() { echo "count(ALERTS{alertstate=\"firing\",alertname=\"$1\"${2:+,$2}}) or vector(0)"; }

W="" # seconds the last wait took, or its last value on timeout
wait_for() { # wait_for TIMEOUT WANT COMMAND...: command output must equal WANT
  local t0=$SECONDS want="$2" limit="$1" v=""
  shift 2
  while ((SECONDS - t0 < limit)); do
    v="$("$@" 2>/dev/null)"
    [[ "$v" == "$want" ]] && { W="$((SECONDS - t0))s"; return 0; }
    sleep 2
  done
  W="timeout, last '$v', want '$want'"
  return 1
}
STEPS="" # human-readable trail of the current test
ok=1
step() { # step LABEL TIMEOUT WANT COMMAND...
  local label="$1"; shift
  if wait_for "$@"; then STEPS+="$label after $W; "; else STEPS+="$label FAILED ($W); "; ok=0; fi
}
check() { # check LABEL GOT WANT
  if [[ "$2" == "$3" ]]; then STEPS+="$1 $2; "; else STEPS+="$1 '$2' want '$3' FAILED; "; ok=0; fi
}
KSM=1      # 0: kube-state-metrics unreachable from the temporary Prometheus
BLOCKED="" # steps of the current test that need it
ksm_step() { # like step, but BLOCKED instead of FAIL without kube-state-metrics
  if [[ $KSM == 1 ]]; then step "$@"; else BLOCKED+="$1; "; fi
}
begin() { ok=1; STEPS=""; BLOCKED=""; }
finish() {
  record "$1" "$([[ $ok == 1 ]] && echo PASS || echo FAIL)" "${STEPS%; }"
  [[ -z "$BLOCKED" ]] || record "$1-ksm" BLOCKED "no kube-state-metrics: ${BLOCKED%; }"
}
no_dcgm_alerts() { q "count(ALERTS{alertstate=\"firing\",alertname=~\"SimGPU(MemoryErrors|HighTemperature|MemoryPressure|ExporterDown|MetricsMissing)\"}) or vector(0)"; }
reset_all() {
  clear_all
  wait_for 90 "8/8" res_pair || warn "reset: $W"
  wait_for 120 0 q 'count(ALERTS{simulated="true",alertstate="firing"}) or vector(0)' || warn "reset: alerts still firing: $W"
}
T='DCGM_FI_DEV_GPU_TEMP_CELSIUS{simulated="true"}'

# ---------------------------------------------------------------- deploy
"$REPO_ROOT/scripts/deploy.sh" native --metrics >"$OUT/deploy.log" 2>&1 || { cat "$OUT/deploy.log" >&2; die "deploy failed"; }
"$REPO_ROOT/scripts/monitoring.sh" up --with-ksm >"$OUT/monitoring-up.log" 2>&1 || { cat "$OUT/monitoring-up.log" >&2; die "monitoring failed"; }
k create namespace "$NS" --dry-run=client -o yaml | k apply -f - >/dev/null
k label namespace "$NS" --overwrite app.kubernetes.io/managed-by=gpu-lab-simulator-e2e pod-security.kubernetes.io/enforce=restricted >/dev/null
wait_for 120 8 q "count($T)" || warn "metrics not in Prometheus: $W"
wait_for 60 8 q 'sum(kube_node_status_capacity{resource="simulator_itdrills_com_gpu"})' ||
  { KSM=0; warn "kube-state-metrics not scraped, its checks are BLOCKED: $W"; }
reset_all

# ---------------------------------------------------------------- P3-01
begin
k -n "$SIMNS" get gpusimnode "$NODE" -o json |
  jq -r '.status.devices[] | [.index, .uuid, .model, .memoryMiB, .temperatureC, .powerDrawW] | @tsv' >"$OUT/P3-01-status.tsv"
prom_api "query?query=$(uri "{__name__=~\"DCGM_FI_DEV_(GPU_TEMP_CELSIUS|FB_CAPACITY_BYTES|BOARD_POWER_WATTS)\",hostname=\"$NODE\"}")" |
  jq -r '.data.result | group_by(.metric.gpu | tonumber)[] | . as $g
    | ($g[0].metric) as $m | ($g | map({(.metric.__name__): (.value[1] | tonumber)}) | add) as $v
    | [$m.gpu, $m.UUID, $m.modelName, $v.DCGM_FI_DEV_FB_CAPACITY_BYTES / 1048576, $v.DCGM_FI_DEV_GPU_TEMP_CELSIUS, $v.DCGM_FI_DEV_BOARD_POWER_WATTS] | @tsv' >"$OUT/P3-01-dcgm.tsv"
check "devices" "$(wc -l <"$OUT/P3-01-dcgm.tsv" | tr -d ' ')" 8
check "UUID, model, memory, temperature, power" "$(diff "$OUT/P3-01-status.tsv" "$OUT/P3-01-dcgm.tsv" >"$OUT/P3-01.diff" && echo identical)" identical
finish P3-01

# ---------------------------------------------------------------- P3-02
begin
inject --device sim-h100-1 --type overtemp
step "allocatable 7" 30 "8/7" res_pair
step "95 C" 30 95 q "DCGM_FI_DEV_GPU_TEMP_CELSIUS{gpu=\"1\"}"
step "temperature alert" 90 1 q "$(firing SimGPUHighTemperature 'gpu="1"')"
ksm_step "not-allocatable alert" 120 1 q "$(firing SimGPUNotAllocatable)"
check "other GPUs above idle:" "$(q "count($T > 33) or vector(0)")" 1
clear_all
step "recovered: 8/8" 30 "8/8" res_pair
step "33 C" 30 33 q "DCGM_FI_DEV_GPU_TEMP_CELSIUS{gpu=\"1\"}"
step "alerts resolved" 60 0 q 'count(ALERTS{simulated="true",alertstate="firing"}) or vector(0)'
finish P3-02
reset_all

# ---------------------------------------------------------------- P3-03
begin
for round in 1 2; do
  inject --device sim-h100-3 --type unhealthy
  step "round $round: allocatable 7" 30 "8/7" res_pair
  step "ECC alert" 60 1 q "$(firing SimGPUMemoryErrors 'gpu="3"')"
  step "Xid events $round" 30 "$round" q 'DCGM_EXP_XID_ERRORS_TOTAL{gpu="3"}'
  clear_all
  step "recovered: 8/8" 30 "8/8" res_pair
  step "ECC alert resolved" 60 0 q "$(firing SimGPUMemoryErrors)"
done
check "last Xid still latched" "$(q 'DCGM_FI_DEV_XID_ERROR{gpu="3"}')" 48
finish P3-03
reset_all

# ---------------------------------------------------------------- P3-04
begin
inject --device sim-h100-2 --type mempressure
step "memory alert" 90 1 q "$(firing SimGPUMemoryPressure 'gpu="2"')"
check "resources" "$(res_pair)" "8/8"
ksm_step "no not-allocatable alert" 5 0 q "$(firing SimGPUNotAllocatable)"
clear_all
step "alert resolved" 60 0 q "$(firing SimGPUMemoryPressure)"
finish P3-04
reset_all

# ---------------------------------------------------------------- P3-05
begin
inject --type plugin-outage
step "allocatable 0" 60 "0" node_resource "$NODE" allocatable "$RES"
ksm_step "not-allocatable alert" 120 1 q "$(firing SimGPUNotAllocatable)"
check "GPUs in DCGM" "$(q "count($T == 33)")" 8
check "DCGM alerts" "$(no_dcgm_alerts)" 0
clear_all
step "recovered: 8/8" 90 "8/8" res_pair
ksm_step "not-allocatable alert resolved" 60 0 q "$(firing SimGPUNotAllocatable)"
finish P3-05
reset_all

# ---------------------------------------------------------------- P3-06
begin
plugin_before="$(k -n "$SIMNS" get pods -l app.kubernetes.io/component=device-plugin -o json | jq -c '[.items[] | {uid: .metadata.uid, r: .status.containerStatuses[0].restartCount}]')"
# No node matches: the DaemonSet controller removes the exporter pod.
k -n "$SIMNS" patch ds "$EXP_DS" --type merge -p '{"spec":{"template":{"spec":{"nodeSelector":{"gpu-sim-e2e/none":"true"}}}}}' >/dev/null
step "missing-metrics alert" 180 1 q "$(firing SimGPUMetricsMissing)"
check "resources" "$(res_pair)" "8/8"
check "plugin pod" "$(k -n "$SIMNS" get pods -l app.kubernetes.io/component=device-plugin -o json | jq -c '[.items[] | {uid: .metadata.uid, r: .status.containerStatuses[0].restartCount}]')" "$plugin_before"
k -n "$SIMNS" patch ds "$EXP_DS" --type json -p '[{"op":"remove","path":"/spec/template/spec/nodeSelector/gpu-sim-e2e~1none"}]' >/dev/null
step "metrics back" 120 8 q "count($T)"
step "alert resolved" 60 0 q "$(firing SimGPUMetricsMissing)"
finish P3-06
reset_all

# ---------------------------------------------------------------- P3-07
begin
inject --device sim-h100-5 --type overtemp
step "95 C" 30 95 q 'DCGM_FI_DEV_GPU_TEMP_CELSIUS{gpu="5"}'
old="$(k -n "$SIMNS" get pods -l app.kubernetes.io/component=dcgm-exporter -o jsonpath='{.items[0].metadata.name}')"
k -n "$SIMNS" delete pod "$old" --wait=true --timeout=60s >/dev/null 2>&1
k -n "$SIMNS" rollout status "ds/$EXP_DS" --timeout=20s >/dev/null 2>&1
new_ip="$(k -n "$SIMNS" get pods -l app.kubernetes.io/component=dcgm-exporter --field-selector=status.phase=Running -o jsonpath='{.items[0].status.podIP}')"
I="gpu=\"5\",instance=\"$new_ip:9400\""
step "new pod reports 95 C" 60 95 q "DCGM_FI_DEV_GPU_TEMP_CELSIUS{$I}"
sleep 15
check "lowest sample of the new pod" "$(q "min_over_time(DCGM_FI_DEV_GPU_TEMP_CELSIUS{$I}[5m])")" 95
clear_all
step "recovery followed" 30 33 q "DCGM_FI_DEV_GPU_TEMP_CELSIUS{$I}"
finish P3-07
reset_all

# ---------------------------------------------------------------- P3-10 (shortage) and P3-08 (Grafana)
pod() { # pod NAME GPUS
  cat <<YAML
apiVersion: v1
kind: Pod
metadata: {name: $1, namespace: $NS, labels: {app.kubernetes.io/part-of: gpu-sim-e2e}}
spec:
  restartPolicy: Never
  terminationGracePeriodSeconds: 1
  automountServiceAccountToken: false
  nodeSelector: {simulator.itdrills.com/enabled: "true"}
  tolerations: [{key: simulator.itdrills.com/gpu, operator: Equal, value: "true", effect: NoSchedule}]
  securityContext: {runAsNonRoot: true, runAsUser: 65534, runAsGroup: 65534, seccompProfile: {type: RuntimeDefault}}
  containers:
    - name: test
      image: $GPU_SIM_TEST_IMAGE
      imagePullPolicy: IfNotPresent
      command: [sleep, "3600"]
      securityContext: {allowPrivilegeEscalation: false, readOnlyRootFilesystem: true, capabilities: {drop: ["ALL"]}}
      resources: {requests: {cpu: 5m, memory: 8Mi}, limits: {cpu: 50m, memory: 16Mi, $RES: $2}}
YAML
}
phase() { k -n "$NS" get pod "$1" -o jsonpath='{.status.phase}'; }
begin
pod gpu-p3-a 8 | k apply -f - >/dev/null
step "8-GPU pod running" 90 Running phase gpu-p3-a
ksm_step "no shortage alert" 5 0 q "$(firing SimGPUShortage)"
pod gpu-p3-b 1 | k apply -f - >/dev/null
ksm_step "shortage alert" 120 1 q "$(firing SimGPUShortage)"
step "second pod Pending" 30 Pending phase gpu-p3-b
k -n "$NS" delete pod gpu-p3-b --wait=true --timeout=60s >/dev/null
ksm_step "shortage alert resolved" 90 0 q "$(firing SimGPUShortage)"
finish P3-10

begin
inject --device sim-h100-1 --type overtemp
inject --device sim-h100-2 --type mempressure
inject --device sim-h100-3 --type unhealthy
step "ECC alert" 60 1 q "$(firing SimGPUMemoryErrors 'gpu="3"')"
step "temperature alert" 90 1 q "$(firing SimGPUHighTemperature 'gpu="1"')"
gs status "$NODE" >"$OUT/P3-08-cli.txt" 2>&1
# index, temperature, memory used (MiB), unhealthy fault; CLI against Grafana
awk '$2 ~ /^sim-h100-/ {gsub(/[^0-9]/, "", $5); gsub(/[^0-9]/, "", $6); print $1, $5, $6, ($8 ~ /Unhealthy/) ? 1 : 0}' "$OUT/P3-08-cli.txt" >"$OUT/P3-08-cli.cmp"
for g in 0 1 2 3 4 5 6 7; do
  s="simulated=\"true\",hostname=\"$NODE\",gpu=\"$g\""
  t="$(gq "DCGM_FI_DEV_GPU_TEMP_CELSIUS{$s}" | jq -r '.data.result[0].value[1]')"
  m="$(gq "DCGM_FI_DEV_FB_USED_BYTES{$s} / 1048576" | jq -r '.data.result[0].value[1]')"
  e="$(gq "DCGM_FI_DEV_ECC_DBE_VOL_TOTAL{$s} > bool 0" | jq -r '.data.result[0].value[1]')"
  echo "$g $t $m $e"
done >"$OUT/P3-08-grafana.cmp"
check "CLI and Grafana for 8 GPUs" "$(diff "$OUT/P3-08-cli.cmp" "$OUT/P3-08-grafana.cmp" >"$OUT/P3-08.diff" && echo identical)" identical
bad=0 total=0
for d in gpu-sim-fleet gpu-sim-device; do
  graf "dashboards/uid/$d" >"$OUT/P3-08-$d.json"
  while IFS= read -r expr; do
    e="${expr//\$node/$NODE}"; e="${e//\$gpu/3}"
    n="$(gq "$e" | jq -r 'if .status == "success" then (.data.result | length) else 0 end')"
    if [[ $KSM == 0 && "$e" == *kube_* && "$e" != *"or vector(0)"* ]]; then BLOCKED+="panel query $e; "; continue; fi
    total=$((total + 1))
    echo "${n:-0}	$e" >>"$OUT/P3-08-panels.tsv"
    [[ "${n:-0}" -gt 0 ]] || bad=$((bad + 1))
  done < <(jq -r '.dashboard.panels[].targets[]?.expr | gsub("\\s+"; " ")' "$OUT/P3-08-$d.json")
done
check "dashboard queries without data (of $total)" "$bad" 0
((total > 20)) || { STEPS+="only $total queries FAILED; "; ok=0; }
finish P3-08
if [[ "${GPU_SIM_PAUSE_AT_DASHBOARD:-}" ]]; then # optional look at the dashboards in this state
  info "pausing until $GPU_SIM_PAUSE_AT_DASHBOARD disappears (max 10 min)"
  touch "$GPU_SIM_PAUSE_AT_DASHBOARD"
  for _ in $(seq 1 300); do [[ -e "$GPU_SIM_PAUSE_AT_DASHBOARD" ]] || break; sleep 2; done
fi
reset_all

# ---------------------------------------------------------------- P3-09
begin
capture before-P3-09
check "ServiceMonitor/PrometheusRule of this release" "$(k get servicemonitors,prometheusrules -A -l "app.kubernetes.io/name=gpu-lab-simulator" -o name | wc -l | tr -d ' ')" 0
"$REPO_ROOT/scripts/monitoring.sh" down >"$OUT/cleanup.log" 2>&1
check "monitoring.sh down rc" "$?" 0
"$REPO_ROOT/scripts/cleanup.sh" --purge-crd >>"$OUT/cleanup.log" 2>&1
check "cleanup.sh rc" "$?" 0
check "namespaces left" "$(k get namespaces -o name | grep -cE "/($SIMNS|$NS|$MON)\$")" 0
check "ClusterRoles/Bindings left" "$(k get clusterroles,clusterrolebindings -l app.kubernetes.io/part-of=gpu-sim-monitoring -o name | wc -l | tr -d ' ')" 0
check "CRD left" "$(k get crd -o name | grep -c gpusimnodes)" 0
finish P3-09

trap - EXIT
info "results ($RESULTS):"
column -t -s $'\t' "$RESULTS" >&2
! grep -q $'\tFAIL\t' "$RESULTS"
