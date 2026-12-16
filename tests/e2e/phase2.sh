#!/usr/bin/env bash
# Live Phase 2 acceptance tests P2-01..P2-13 against the VERIFIED test cluster
# (native resource name). Strictly sequential; mutates only own resources:
# the release, its GPUSimNode, the e2e namespace and one labelled RoleBinding.
# Usage: tests/e2e/phase2.sh
# Evidence: evidence/raw/phase2-<timestamp>/ (results.tsv + logs).
# shellcheck source=scripts/lib.sh
source "$(dirname "$0")/../../scripts/lib.sh"
require_tools kubectl helm jq go
set +e # individual tests record their own failures

load_target
verify_target || exit 1
verify_target_node || exit 1
[[ "${GPU_SIM_TEST_IMAGE:-}" == *@sha256:* ]] || die "GPU_SIM_TEST_IMAGE must be set and pinned by digest"
[[ -n "${GPU_SIM_IMAGE_REPO:-}" && "${GPU_SIM_IMAGE_DIGEST:-}" == sha256:* ]] ||
  die "GPU_SIM_IMAGE_REPO and GPU_SIM_IMAGE_DIGEST must be set (the smi pods run the plugin image)"

RES="simulator.itdrills.com/gpu"
NS="$GPU_SIM_E2E_NAMESPACE"
NODE="$GPU_SIM_TARGET_NODE"
SIMNS="$GPU_SIM_NAMESPACE"
DS="$GPU_SIM_RELEASE-device-plugin"
PLUGIN_IMAGE="$GPU_SIM_IMAGE_REPO@$GPU_SIM_IMAGE_DIGEST"
SMI_SA="gpu-sim-e2e-smi"
SMI_BINDING="gpu-sim-e2e-smi-viewer"
RUN_ID="$(date -u +%Y%m%dT%H%M%SZ)"
OUT="$REPO_ROOT/evidence/raw/phase2-$RUN_ID"
RESULTS="$OUT/results.tsv"
mkdir -p "$OUT"
printf 'id\tresult\tdetail\n' >"$RESULTS"

record() { printf '%s\t%s\t%s\n' "$1" "$2" "$3" >>"$RESULTS"; log "$2" "$1: $3"; }

capture() { # capture NAME: logs, events and state before any cleanup
  local d="$OUT/capture-$1"; mkdir -p "$d"
  k -n "$SIMNS" logs "ds/$DS" --all-containers --tail=500 >"$d/plugin.log" 2>&1
  k -n "$SIMNS" get pods -o wide >"$d/plugin-pods.txt" 2>&1
  k -n "$SIMNS" get gpusimnode "$NODE" -o yaml >"$d/gpusimnode.yaml" 2>&1
  k -n "$NS" get pods -o wide >"$d/e2e-pods.txt" 2>&1
  k -n "$NS" get events --sort-by=.lastTimestamp >"$d/e2e-events.txt" 2>&1
  k get node "$NODE" -o json | jq '{capacity: .status.capacity, allocatable: .status.allocatable}' >"$d/node-resources.json" 2>&1
}
trap 'capture exit' EXIT

# gpu-sim CLI built from this commit, using the verified kubeconfig/context.
GS_BIN="$OUT/gpu-sim"
(cd "$REPO_ROOT" && CGO_ENABLED=0 go build -o "$GS_BIN" ./cmd/gpu-sim) || die "cannot build gpu-sim"
gs() { "$GS_BIN" --kubeconfig "$GPU_SIM_KUBECONFIG" --context "$GPU_SIM_CONTEXT" -n "$SIMNS" "$@"; }
gsn() { k -n "$SIMNS" get gpusimnode "$NODE" -o json; }
dev() { gsn | jq -r --arg id "$1" ".status.devices[] | select(.id == \$id) | $2"; } # dev ID JQ-EXPR
status_row() { gs status "$NODE" | awk -v id="$1" '$2 == id'; } # INDEX ID UUID HEALTH TEMP MEMUSED MEMTOTAL FAULTS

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
      command: ["sh", "-c", "echo \"SIM_GPU_IDS=\${SIM_GPU_IDS:-<unset>}\"; echo \"SIM_GPU_UUIDS=\${SIM_GPU_UUIDS:-<unset>}\"; exec sleep 3600"]
      securityContext:
        allowPrivilegeEscalation: false
        readOnlyRootFilesystem: true
        capabilities: {drop: ["ALL"]}
      resources:
        requests: {cpu: 5m, memory: 8Mi}
        $limits
YAML
}

smi_pod_yaml() { # smi_pod_yaml NAME GPUS ARG... : runs /gpu-sim-smi from the plugin image
  local name="$1" gpus="$2" args="" a
  shift 2
  for a in "$@"; do args+="\"$a\", "; done
  local limits="limits: {cpu: 50m, memory: 32Mi}"
  [[ "$gpus" -gt 0 ]] && limits="limits: {cpu: 50m, memory: 32Mi, $RES: $gpus}"
  cat <<YAML
apiVersion: v1
kind: Pod
metadata:
  name: $name
  namespace: $NS
  labels: {app.kubernetes.io/part-of: gpu-sim-e2e, gpu-sim-e2e/run: "$RUN_ID"}
spec:
  restartPolicy: Never
  serviceAccountName: $SMI_SA
  automountServiceAccountToken: true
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
    - name: smi
      image: $PLUGIN_IMAGE
      imagePullPolicy: IfNotPresent
      command: ["/gpu-sim-smi", ${args%, }]
      env:
        - name: NODE_NAME
          valueFrom: {fieldRef: {fieldPath: spec.nodeName}}
        - name: GPU_SIM_NAMESPACE
          value: $SIMNS
      securityContext:
        allowPrivilegeEscalation: false
        readOnlyRootFilesystem: true
        capabilities: {drop: ["ALL"]}
      resources:
        requests: {cpu: 5m, memory: 16Mi}
        $limits
YAML
}

create_pod() { pod_yaml "$1" "$2" | tee "$OUT/pod-$1.yaml" | k apply -f - >/dev/null; }
create_smi_pod() { smi_pod_yaml "$@" | tee "$OUT/pod-$1.yaml" | k apply -f - >/dev/null; }
wait_phase() { k -n "$NS" wait --for=jsonpath='{.status.phase}'="$2" "pod/$1" --timeout="${3:-120}s" >/dev/null 2>&1; }
pod_env() { # pod_env POD VAR: value printed by the test pod, retried until present
  local v
  for _ in $(seq 1 15); do
    v="$(k -n "$NS" logs "$1" 2>/dev/null | sed -n "s/^$2=//p")"
    [[ -n "$v" ]] && { echo "$v"; return 0; }
    sleep 2
  done
  return 1
}
pods_in_phase() { k -n "$NS" get pods -l "gpu-sim-e2e/run=$RUN_ID" -o json | jq -r --arg p "$1" '.items[] | select(.status.phase == $p) | .metadata.name'; }
delete_e2e_pods() {
  local left
  k -n "$NS" delete pods -l app.kubernetes.io/part-of=gpu-sim-e2e --wait=true --timeout=90s >/dev/null || true
  left="$(k -n "$NS" get pods -l app.kubernetes.io/part-of=gpu-sim-e2e -o name)" || die "cannot list test pods in $NS"
  [[ -z "$left" ]] || die "test pods still present after delete: $left"
}
res_pair() { echo "$(node_resource "$NODE" capacity "$RES")/$(node_resource "$NODE" allocatable "$RES")"; }
wait_res() { # wait_res EXPECTED(cap/alloc) TIMEOUT
  local deadline=$((SECONDS + $2))
  while ((SECONDS < deadline)); do [[ "$(res_pair)" == "$1" ]] && return 0; sleep 2; done
  return 1
}
plugin_pod() { k -n "$SIMNS" get pods -l app.kubernetes.io/component=device-plugin,app.kubernetes.io/instance="$GPU_SIM_RELEASE" --field-selector=status.phase=Running -o jsonpath='{.items[0].metadata.name}'; }
plugin_restarts() { k -n "$SIMNS" get pod "$1" -o jsonpath='{.status.containerStatuses[0].restartCount}'; }
reset_faults() { # every test starts from no faults and 8/8
  gs fault clear --node "$NODE" --all >>"$OUT/reset.log" 2>&1
  wait_res "8/8" 90 || warn "reset: resources $(res_pair), want 8/8"
}

# ---------------------------------------------------------------- deploy + P2-01
info "phase2 run $RUN_ID evidence=$OUT"
{ git -C "$REPO_ROOT" rev-parse HEAD
  if [[ -n "$(git -C "$REPO_ROOT" status --porcelain --untracked-files=no)" ]]; then echo "dirty: uncommitted changes to tracked files"; else echo "clean"; fi
} >"$OUT/commit.txt" 2>/dev/null
if ! "$REPO_ROOT/scripts/deploy.sh" native >"$OUT/deploy.log" 2>&1; then
  record P2-01 FAIL "deploy failed, see deploy.log"; exit 1
fi
synced_obj=0
for _ in $(seq 1 30); do
  if [[ "$(gsn 2>/dev/null | jq '(.status.observedGeneration // -1) >= .metadata.generation and ([.status.devices[]? | select(.health == "Healthy")] | length) == 8')" == true ]]; then
    synced_obj=1; break
  fi
  sleep 2
done
gsn >"$OUT/P2-01-gpusimnode.json" 2>&1
gs list >"$OUT/P2-01-list.txt" 2>&1
uuids_ok="$(jq '[.status.devices[].uuid] | (unique | length) == 8 and all(test("^GPU-[0-9a-f]{8}-"))' "$OUT/P2-01-gpusimnode.json")"
owner="$(jq -r '.metadata.ownerReferences[0].kind + "/" + .metadata.ownerReferences[0].name' "$OUT/P2-01-gpusimnode.json")"
synced="$(awk -v n="$NODE" '$1 == n {print $NF}' "$OUT/P2-01-list.txt")"
if ((synced_obj)) && [[ "$uuids_ok" == true && "$synced" == true && "$owner" == "DaemonSet/$DS" ]] && wait_res "8/8" 60; then
  record P2-01 PASS "GPUSimNode/$NODE: 8 Healthy, 8 unique UUIDs, owner $owner, gpu-sim list SYNCED=true, $RES $(res_pair)"
else
  record P2-01 FAIL "synced_obj=$synced_obj uuids_ok=$uuids_ok list_synced=$synced owner=$owner res=$(res_pair)"; exit 1
fi

# ---------------------------------------------------------------- e2e namespace
if k get namespace "$NS" >/dev/null 2>&1; then
  ns_owner="$(k get ns "$NS" -o jsonpath='{.metadata.labels.app\.kubernetes\.io/managed-by}')"
  [[ "$ns_owner" == "gpu-lab-simulator-e2e" ]] || die "namespace $NS exists but is not ours (managed-by='$ns_owner')"
else
  k create namespace "$NS" >/dev/null
fi
k label namespace "$NS" --overwrite app.kubernetes.io/managed-by=gpu-lab-simulator-e2e \
  pod-security.kubernetes.io/enforce=restricted >/dev/null
delete_e2e_pods
k -n "$NS" create serviceaccount "$SMI_SA" --dry-run=client -o yaml | k apply -f - >/dev/null
k -n "$NS" label serviceaccount "$SMI_SA" --overwrite app.kubernetes.io/part-of=gpu-sim-e2e >/dev/null
cat <<YAML | k apply -f - >/dev/null
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata:
  name: $SMI_BINDING
  namespace: $SIMNS
  labels: {app.kubernetes.io/part-of: gpu-sim-e2e}
roleRef: {apiGroup: rbac.authorization.k8s.io, kind: Role, name: $GPU_SIM_RELEASE-viewer}
subjects:
  - {kind: ServiceAccount, name: $SMI_SA, namespace: $NS}
YAML

# ---------------------------------------------------------------- P2-02
gs fault inject --node "$NODE" --device sim-h100-7 --type unhealthy --reason "e2e P2-02" >"$OUT/P2-02-inject.txt" 2>&1
rc=$?
t0=$SECONDS
if wait_res "8/7" 30; then dt=$((SECONDS - t0)); else dt=timeout; fi
row="$(status_row sim-h100-7)"; echo "$row" >"$OUT/P2-02-status-row.txt"
if [[ $rc == 0 && "$dt" != timeout && "$(awk '{print $4}' <<<"$row")" == Unhealthy ]]; then
  record P2-02 PASS "inject exit 0; $RES $(res_pair) after ${dt}s; gpu-sim status: sim-h100-7 Unhealthy"
else
  record P2-02 FAIL "rc=$rc res=$(res_pair) dt=$dt row=[$row]"
fi

# ---------------------------------------------------------------- P2-03
for i in 01 02 03 04 05 06 07 08; do create_pod "gpu-p2-$i" 1; done
for _ in $(seq 1 60); do [[ "$(pods_in_phase Running | grep -c .)" -ge 7 ]] && break; sleep 2; done
sleep 5
running="$(pods_in_phase Running)"; pending="$(pods_in_phase Pending)"
msg=""
if [[ "$(grep -c . <<<"$pending")" == 1 ]]; then
  for _ in $(seq 1 30); do
    msg="$(k -n "$NS" get events --field-selector "involvedObject.name=$pending,reason=FailedScheduling" -o json | jq -r '.items[-1].message // empty')"
    [[ -n "$msg" ]] && break; sleep 2
  done
fi
: >"$OUT/P2-03-ids.txt"
for p in $running; do echo "$p $(pod_env "$p" SIM_GPU_IDS)" >>"$OUT/P2-03-ids.txt"; done
ids="$(awk '{print $2}' "$OUT/P2-03-ids.txt" | sort)"
printf 'running=%s\npending=%s\nmsg=%s\n' "$(xargs <<<"$running")" "$pending" "$msg" >"$OUT/P2-03-scheduling.txt"
if [[ "$(grep -c . <<<"$running")" == 7 && "$(sort -u <<<"$ids" | grep -c .)" == 7 ]] && ! grep -qx sim-h100-7 <<<"$ids" \
   && [[ "$msg" == *"Insufficient $RES"* ]]; then
  record P2-03 PASS "7 Running with IDs $(xargs <<<"$ids") (none sim-h100-7); $pending Pending: $msg"
else
  record P2-03 FAIL "see P2-03-scheduling.txt / P2-03-ids.txt"
fi

# ---------------------------------------------------------------- P2-04
gs fault clear --node "$NODE" --device sim-h100-7 >"$OUT/P2-04-clear.txt" 2>&1
rc=$?
if [[ $rc == 0 && -n "$pending" ]] && wait_res "8/8" 60 && wait_phase "$pending" Running 120; then
  pid="$(pod_env "$pending" SIM_GPU_IDS)"
  if [[ "$pid" == sim-h100-7 ]]; then
    record P2-04 PASS "clear exit 0; $RES $(res_pair); $pending Running on sim-h100-7"
  else
    record P2-04 FAIL "$pending got '$pid', want sim-h100-7"
  fi
else
  record P2-04 FAIL "rc=$rc res=$(res_pair) pending=$pending phase=$(k -n "$NS" get pod "$pending" -o jsonpath='{.status.phase}' 2>/dev/null)"
fi
capture after-P2-04

# ---------------------------------------------------------------- P2-05
victim="$(head -1 <<<"$running")"; vid="$(pod_env "$victim" SIM_GPU_IDS)"
other="$(sed -n 2p <<<"$running")"; oid="$(pod_env "$other" SIM_GPU_IDS)"
rc0="$(k -n "$NS" get pod "$victim" -o jsonpath='{.status.containerStatuses[0].restartCount}')"
gs fault inject --node "$NODE" --device "$vid" --type unhealthy --reason "e2e P2-05 allocated" >"$OUT/P2-05-inject.txt" 2>&1
rc=$?
wait_res "8/7" 30; alloc_after="$(res_pair)"
stable=1; : >"$OUT/P2-05-victim.tsv"
for s in $(seq 0 5 60); do
  ph="$(k -n "$NS" get pod "$victim" -o jsonpath='{.status.phase}')"
  rcn="$(k -n "$NS" get pod "$victim" -o jsonpath='{.status.containerStatuses[0].restartCount}')"
  printf '%s\t%s\t%s\n' "$s" "$ph" "$rcn" >>"$OUT/P2-05-victim.tsv"
  [[ "$ph" == Running && "$rcn" == "$rc0" ]] || stable=0
  sleep 5
done
evict="$(k -n "$NS" get events --field-selector "involvedObject.name=$victim" -o json | jq -r '[.items[] | select(.reason | test("Evict|Preempt|Killing"))] | length')"
k -n "$NS" delete pod "$victim" "$other" --wait=true --timeout=60s >/dev/null
create_pod gpu-p2-repl 1
repl=""; wait_phase gpu-p2-repl Running 120 && repl="$(pod_env gpu-p2-repl SIM_GPU_IDS)"
echo "victim=$victim/$vid other=$other/$oid res_after_fault=$alloc_after stable=$stable evict_events=$evict replacement=$repl" >"$OUT/P2-05-result.txt"
if [[ $rc == 0 && "$alloc_after" == "8/7" && $stable == 1 && "$evict" == 0 && -n "$repl" && "$repl" != "$vid" && "$repl" == "$oid" ]]; then
  record P2-05 PASS "fault on allocated $vid: $victim stayed Running (restarts $rc0) for 60s, no eviction, $RES 8/7; replacement got $repl, never $vid"
else
  record P2-05 FAIL "see P2-05-result.txt"
fi
capture after-P2-05
delete_e2e_pods
reset_faults

# ---------------------------------------------------------------- P2-06
gs fault inject --node "$NODE" --device sim-h100-1 --type overtemp --reason "e2e P2-06" >"$OUT/P2-06-inject.txt" 2>&1; r1=$?
wait_res "8/7" 30; after_ot="$(res_pair)"
gs fault inject --node "$NODE" --device sim-h100-2 --type mempressure --reason "e2e P2-06" >>"$OUT/P2-06-inject.txt" 2>&1; r2=$?
sleep 6; after_mp="$(res_pair)"
row1="$(status_row sim-h100-1)"; row2="$(status_row sim-h100-2)"
printf '%s\n%s\n' "$row1" "$row2" >"$OUT/P2-06-status-rows.txt"
create_smi_pod gpu-p2-smi 0 --query-gpu=index,temperature.gpu,memory.used --format=csv
smi_ok=0
if wait_phase gpu-p2-smi Succeeded 90; then
  k -n "$NS" logs gpu-p2-smi >"$OUT/P2-06-smi.csv" 2>&1
  grep -qx '1, 95, 0 MiB' "$OUT/P2-06-smi.csv" && grep -qx '2, 33, 77824 MiB' "$OUT/P2-06-smi.csv" && smi_ok=1
else
  k -n "$NS" logs gpu-p2-smi >"$OUT/P2-06-smi.csv" 2>&1
fi
if [[ $r1 == 0 && $r2 == 0 && "$after_ot" == "8/7" && "$after_mp" == "8/7" ]] \
   && [[ "$(awk '{print $4, $5}' <<<"$row1")" == "Unhealthy 95" && "$(awk '{print $4, $6, $7}' <<<"$row2")" == "Healthy 77824 81920" ]] && ((smi_ok)); then
  record P2-06 PASS "overtemp: sim-h100-1 Unhealthy 95C, $RES 8/7; mempressure: sim-h100-2 Healthy 77824/81920 MiB (95%), allocatable unchanged; gpu-sim-smi CSV matches"
else
  record P2-06 FAIL "r1=$r1 r2=$r2 ot=$after_ot mp=$after_mp row1=[$row1] row2=[$row2] smi_ok=$smi_ok"
fi
delete_e2e_pods
reset_faults

# ---------------------------------------------------------------- P2-07
pp="$(plugin_pod)"
regs0="$(k -n "$SIMNS" logs "$pp" | grep -c 'registered with kubelet')"
gs fault inject --node "$NODE" --type plugin-outage --reason "e2e P2-07" >"$OUT/P2-07-inject.txt" 2>&1; r1=$?
t0=$SECONDS; zero=""
for _ in $(seq 1 30); do [[ "$(node_resource "$NODE" allocatable "$RES")" =~ ^0?$ ]] && { zero="$((SECONDS - t0))s"; break; }; sleep 2; done
state_out="$(gsn | jq -r '.status.pluginState')"; res_out="$(res_pair)"
gs fault clear --node "$NODE" --type plugin-outage >"$OUT/P2-07-clear.txt" 2>&1; r2=$?
t0=$SECONDS; back=""
wait_res "8/8" 90 && back="$((SECONDS - t0))s"
regs1="$(k -n "$SIMNS" logs "$pp" | grep -c 'registered with kubelet')"
state_back="$(gsn | jq -r '.status.pluginState')"
echo "outage: alloc0_after=${zero:-no} res=$res_out state=$state_out; clear: 8/8_after=${back:-no} state=$state_back registrations=$regs0->$regs1" >"$OUT/P2-07-result.txt"
if [[ $r1 == 0 && $r2 == 0 && -n "$zero" && "$state_out" == Outage && -n "$back" && "$state_back" == Serving && "$regs1" -gt "$regs0" ]]; then
  record P2-07 PASS "outage: allocatable 0 after $zero ($res_out), status Outage; clear: re-registered ($regs0->$regs1), 8/8 after $back"
else
  record P2-07 FAIL "see P2-07-result.txt"
fi
reset_faults

# ---------------------------------------------------------------- P2-08
gs fault inject --node "$NODE" --device sim-h100-3 --type unhealthy --reason "e2e P2-08" >"$OUT/P2-08-inject.txt" 2>&1; r1=$?
wait_res "8/7" 30
old="$(plugin_pod)"
k -n "$SIMNS" delete pod "$old" --wait=false >/dev/null
saw8=0; : >"$OUT/P2-08-samples.tsv"
for s in $(seq 0 2 90); do
  pair="$(res_pair)"; printf '%s\t%s\n' "$s" "$pair" >>"$OUT/P2-08-samples.tsv"
  [[ "$pair" == "8/8" ]] && saw8=1
  sleep 2
done
k -n "$SIMNS" rollout status "ds/$DS" --timeout=120s >/dev/null
new="$(plugin_pod)"
k -n "$SIMNS" wait --for=condition=Ready "pod/$new" --timeout=60s >/dev/null
final="$(res_pair)"; h3="$(dev sim-h100-3 .health)"
echo "old=$old new=$new saw_8/8=$saw8 final=$final sim-h100-3=$h3" >"$OUT/P2-08-result.txt"
if [[ $r1 == 0 && "$new" != "$old" && $saw8 == 0 && "$final" == "8/7" && "$h3" == Unhealthy ]]; then
  record P2-08 PASS "plugin restart ($old -> $new): allocatable never 8 in 46 samples/2s, final 8/7, sim-h100-3 still Unhealthy (fault persisted in etcd)"
else
  record P2-08 FAIL "see P2-08-result.txt / P2-08-samples.tsv"
fi
reset_faults

# ---------------------------------------------------------------- P2-09
gs fault inject --node "$NODE" --device sim-h100-4 --type unhealthy --reason "e2e P2-09 a" >"$OUT/P2-09-a.txt" 2>&1 &
pa=$!
gs fault inject --node "$NODE" --device sim-h100-5 --type unhealthy --reason "e2e P2-09 b" >"$OUT/P2-09-b.txt" 2>&1 &
pb=$!
wait "$pa"; ra=$?; wait "$pb"; rb=$?
wait_res "8/6" 30
gsn >"$OUT/P2-09-gpusimnode.json"
spec_ok="$(jq '[.spec.faults[].device] | sort == ["sim-h100-4", "sim-h100-5"]' "$OUT/P2-09-gpusimnode.json")"
status_ok="$(jq '[.status.devices[] | select(.health == "Unhealthy") | .id] | sort == ["sim-h100-4", "sim-h100-5"]' "$OUT/P2-09-gpusimnode.json")"
if [[ $ra == 0 && $rb == 0 && "$spec_ok" == true && "$status_ok" == true && "$(res_pair)" == "8/6" ]]; then
  record P2-09 PASS "two concurrent injects (exit $ra/$rb): both faults in spec and status, $RES 8/6"
else
  record P2-09 FAIL "ra=$ra rb=$rb spec_ok=$spec_ok status_ok=$status_ok res=$(res_pair)"
fi
reset_faults

# ---------------------------------------------------------------- P2-10
create_smi_pod gpu-p2-smi-two 2 -L
lines=""; smi_uuids=""; alloc_uuids=""; status_uuids=""
if wait_phase gpu-p2-smi-two Succeeded 90; then
  k -n "$NS" logs gpu-p2-smi-two >"$OUT/P2-10-smi-L.txt" 2>&1
  lines="$(grep -c '^GPU [0-9]*: ' "$OUT/P2-10-smi-L.txt")"
  smi_uuids="$(grep -o 'GPU-[0-9a-f-]*' "$OUT/P2-10-smi-L.txt" | sort | xargs)"
  k -n "$SIMNS" logs "$(plugin_pod)" >"$OUT/P2-10-plugin.log" 2>&1
  alloc="$(grep '"msg":"Allocate"' "$OUT/P2-10-plugin.log" | tail -1)"
  alloc_uuids="$(jq -r '.uuids[]' <<<"$alloc" | sort | xargs)"
  status_uuids="$(for id in $(jq -r '.ids[]' <<<"$alloc"); do dev "$id" .uuid; done | sort | xargs)"
fi
echo "lines=$lines smi=[$smi_uuids] SIM_GPU_UUIDS(Allocate)=[$alloc_uuids] status=[$status_uuids]" >"$OUT/P2-10-result.txt"
if [[ "$lines" == 2 && -n "$smi_uuids" && "$smi_uuids" == "$alloc_uuids" && "$alloc_uuids" == "$status_uuids" ]]; then
  record P2-10 PASS "gpu-sim-smi -L in a 2-GPU pod: 2 lines; UUIDs equal SIM_GPU_UUIDS (Allocate) and GPUSimNode status: $smi_uuids"
else
  record P2-10 FAIL "see P2-10-result.txt"
fi
delete_e2e_pods

# ---------------------------------------------------------------- P2-11
pp="$(plugin_pod)"; prc0="$(plugin_restarts "$pp")"
bad_type="$(k -n "$SIMNS" patch gpusimnode "$NODE" --type merge -p '{"spec":{"faults":[{"device":"sim-h100-0","type":"Foo"}]}}' 2>&1)"; rt=$?
gs fault inject --node "$NODE" --device sim-h100-99 --type unhealthy >"$OUT/P2-11-cli-unknown.txt" 2>&1; rcli=$?
k -n "$SIMNS" patch gpusimnode "$NODE" --type merge -p '{"spec":{"faults":[{"device":"sim-h100-99","type":"Unhealthy","reason":"e2e P2-11"}]}}' >"$OUT/P2-11-kubectl-unknown.txt" 2>&1; rk=$?
cond=""
for _ in $(seq 1 20); do
  cond="$(gsn | jq -r '.status.conditions[]? | select(.type == "InvalidFault") | .status + "/" + .reason')"
  [[ "$cond" == True/UnknownDevice ]] && break; sleep 2
done
prc1="$(plugin_restarts "$pp")"
ready="$(k -n "$SIMNS" get pod "$pp" -o jsonpath='{.status.conditions[?(@.type=="Ready")].status}')"
printf 'crd_reject_rc=%s\n%s\ncli_rc=%s\nkubectl_rc=%s condition=%s plugin_restarts=%s->%s ready=%s res=%s\n' \
  "$rt" "$bad_type" "$rcli" "$rk" "$cond" "$prc0" "$prc1" "$ready" "$(res_pair)" >"$OUT/P2-11-result.txt"
if [[ $rt != 0 && "$bad_type" == *Unsupported\ value* && $rcli == 2 && $rk == 0 && "$cond" == True/UnknownDevice \
   && "$prc1" == "$prc0" && "$ready" == True && "$(res_pair)" == "8/8" ]]; then
  record P2-11 PASS "CRD rejected type Foo; CLI exit 2 for sim-h100-99; kubectl fault on unknown device -> InvalidFault=True/UnknownDevice, plugin kept running (restarts $prc0), 8/8"
else
  record P2-11 FAIL "see P2-11-result.txt"
fi
reset_faults

# ---------------------------------------------------------------- P2-12
sed "s/namespace: lab-participant-01/namespace: $NS/" "$REPO_ROOT/examples/workloads/resourcequota.yaml" | k apply -f - >"$OUT/P2-12-quota.txt" 2>&1
create_pod gpu-p2-q1 1; create_pod gpu-p2-q2 1
q_ok=0; wait_phase gpu-p2-q1 Running 120 && wait_phase gpu-p2-q2 Running 120 && q_ok=1
q3="$(pod_yaml gpu-p2-q3 1 | k apply -f - 2>&1)"; r3=$?
q3_exists="$(k -n "$NS" get pod gpu-p2-q3 -o name 2>/dev/null)"
printf 'q1,q2 running=%s\nq3 rc=%s exists=[%s]\n%s\n' "$q_ok" "$r3" "$q3_exists" "$q3" >"$OUT/P2-12-result.txt"
if ((q_ok)) && [[ $r3 != 0 && "$q3" == *"exceeded quota"* && -z "$q3_exists" ]]; then
  record P2-12 PASS "quota requests.$RES=2: two pods Running, third rejected at creation: $(grep -o 'exceeded quota[^,]*' <<<"$q3" | head -1)"
else
  record P2-12 FAIL "see P2-12-result.txt"
fi
k -n "$NS" delete resourcequota simulated-gpu-quota --wait=true >/dev/null 2>&1
delete_e2e_pods

# ---------------------------------------------------------------- P2-13
k -n "$SIMNS" delete rolebinding "$SMI_BINDING" --ignore-not-found >/dev/null
capture before-P2-13
existed="$(gsn 2>/dev/null | jq -r '.metadata.ownerReferences[0].kind // empty')"
owner_uid="$(gsn 2>/dev/null | jq -r '.metadata.ownerReferences[0].uid // empty')"
ds_uid="$(k -n "$SIMNS" get ds "$DS" -o jsonpath='{.metadata.uid}' 2>&1)"
h uninstall "$GPU_SIM_RELEASE" -n "$SIMNS" --wait --timeout 2m >"$OUT/P2-13-uninstall.log" 2>&1
gc=""
t0=$SECONDS
for _ in $(seq 1 45); do
  # Only an explicit NotFound counts; an API/network error must not pass.
  out="$(k -n "$SIMNS" get gpusimnode "$NODE" 2>&1)"; rc=$?
  is_not_found "$rc" "$out" && { gc="$((SECONDS - t0))s"; break; }
  sleep 2
done
if [[ -z "$gc" ]]; then # evidence for a missed GC before cleanup removes it
  d="$OUT/capture-after-P2-13-uninstall"; mkdir -p "$d"
  k -n "$SIMNS" get gpusimnode "$NODE" -o yaml >"$d/gpusimnode.yaml" 2>&1
  k -n "$SIMNS" get ds,pods -o wide >"$d/workloads.txt" 2>&1
  k -n "$SIMNS" get events --sort-by=.lastTimestamp >"$d/events.txt" 2>&1
  h list -n "$SIMNS" >"$d/helm-list.txt" 2>&1
fi
crd_kept=0; k get crd gpusimnodes.simulator.itdrills.com >/dev/null 2>&1 && crd_kept=1
"$REPO_ROOT/scripts/cleanup.sh" --purge-crd >"$OUT/P2-13-cleanup.log" 2>&1; rc=$?
crd_gone=0; k get crd gpusimnodes.simulator.itdrills.com >/dev/null 2>&1 || crd_gone=1
echo "owned_before=$existed owner_uid=$owner_uid ds_uid=$ds_uid gc_after=${gc:-no} crd_kept_after_uninstall=$crd_kept cleanup_rc=$rc crd_gone_after_purge=$crd_gone" >"$OUT/P2-13-result.txt"
if [[ "$existed" == DaemonSet && -n "$gc" && $crd_kept == 1 && $rc == 0 && $crd_gone == 1 ]]; then
  record P2-13 PASS "helm uninstall: GPUSimNode garbage-collected after $gc (ownerReference), CRD kept (crds/ convention); cleanup.sh --purge-crd removed the labelled CRD"
else
  record P2-13 FAIL "see P2-13-result.txt"
fi

trap - EXIT
info "results ($RESULTS):"
column -t -s $'\t' "$RESULTS" >&2
! grep -q $'\tFAIL\t' "$RESULTS"
