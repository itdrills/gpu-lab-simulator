#!/usr/bin/env bash
# Runs the commands of docs/quickstart.md exactly as printed, in a
# local kind cluster, then installs the second GPU model and checks scheduler,
# metrics and alerts for both nodes. Deletes the cluster at the end.
# Uses its own kubeconfig; the user's kubeconfig is not touched.
# Usage: tests/e2e/quickstart.sh [--keep] [--build]
#   --build  test this checkout: build image and CLI instead of downloading the release
# shellcheck disable=SC2317,SC2329 # functions are called through trap and wait_for
set -euo pipefail
cd "$(dirname "$0")/../.."
keep="" build=""
for a in "$@"; do
  case "$a" in
    --keep) keep=1 ;;
    --build) build=1 ;;
    *) echo "unknown option: $a" >&2; exit 2 ;;
  esac
done
doc=docs/quickstart.md
for t in docker kind kubectl helm jq; do command -v "$t" >/dev/null || { echo "missing: $t" >&2; exit 1; }; done
# Never delete or reuse a cluster that this run did not create.
if kind get clusters 2>/dev/null | grep -qx gpu-lab; then echo "kind cluster gpu-lab already exists, refusing" >&2; exit 1; fi
tmp="$(mktemp -d)"
export KUBECONFIG="$tmp/kubeconfig"
cleanup() {
  local rc=$?
  ((rc == 0)) || { kubectl get pods -A -o wide; kubectl get events -A --sort-by=.lastTimestamp | tail -30; } || true
  if [[ -n "$keep" ]]; then
    echo "kept; KUBECONFIG=$KUBECONFIG"
  else
    kind delete cluster --name gpu-lab || true
    rm -rf "$tmp"
  fi
}
trap cleanup EXIT

# All bash blocks from part 1 to the first port-forward.
blocks="$(awk '/^## 1\. / {part=1} part && /^```bash$/ {on=1; next} /^```$/ {on=0} on' "$doc" | sed '/port-forward/,$d')"
[[ "$(wc -l <<<"$blocks")" -ge 15 ]] || { echo "only few commands found in $doc" >&2; exit 1; }
# The guide prints the download for Apple silicon; use the file for this machine.
arch="$(uname -m)"
case "$arch" in x86_64) arch=amd64 ;; aarch64) arch=arm64 ;; esac
blocks="${blocks//gpu-sim-darwin-arm64/gpu-sim-$(uname -s | tr '[:upper:]' '[:lower:]')-$arch}"
if [[ -n "$build" ]]; then
  version="$(sed -n 's/^  tag: //p' examples/kind/h100.yaml)"
  image="$(sed -n 's/^  repository: //p' examples/kind/h100.yaml):$version"
  docker build --build-arg VERSION="$version" -t "$image" .
  docker build --target cli --platform local --build-arg VERSION="$version" --output bin .
fi
while IFS= read -r cmd; do
  if [[ -n "$build" && "$cmd" == curl* ]]; then echo "skipped (--build): $cmd"; continue; fi
  echo "+ $cmd"
  eval "$cmd" </dev/null
  if [[ -n "$build" && "$cmd" == "kind create cluster"* ]]; then kind load docker-image "$image" --name gpu-lab; fi
done <<<"$blocks"

fail=0
wait_for() { # wait_for LABEL WANT COMMAND...
  local label="$1" want="$2" got=""
  shift 2
  for _ in $(seq 1 60); do
    got="$("$@" 2>/dev/null || true)"
    [[ "$got" == "$want" ]] && { echo "PASS $label: $got"; return 0; }
    sleep 3
  done
  echo "FAIL $label: got '$got', want '$want'"
  fail=1
}
alloc() { kubectl get node "$1" -o json | jq -r '.status.allocatable["simulator.itdrills.com/gpu"] // "none"'; }
q() {
  kubectl get --raw "/api/v1/namespaces/gpu-sim-monitoring/services/prometheus:9090/proxy/api/v1/query?query=$(jq -rn --arg q "$1" '$q|@uri')" |
    jq -r '.data.result[0].value[1] // "none"'
}
sim() { gpu-sim -n gpu-lab-simulator "$@"; }

wait_for "H100 node" 8 alloc gpu-lab-worker
wait_for "second node still empty" none alloc gpu-lab-worker2
helm install gpu-sim-rtx charts/gpu-lab-simulator -n gpu-lab-simulator -f examples/kind/rtx-3060.yaml >/dev/null
kubectl -n gpu-lab-simulator rollout status daemonset/gpu-sim-rtx-dcgm-exporter --timeout=10m
wait_for "RTX 3060 node" 2 alloc gpu-lab-worker2
wait_for "H100 metrics" 8 q 'count(DCGM_FI_DEV_GPU_TEMP_CELSIUS{simulated="true",modelName=~".*H100.*"})'
wait_for "RTX 3060 metrics" 2 q 'count(DCGM_FI_DEV_GPU_TEMP_CELSIUS{simulated="true",modelName=~".*RTX 3060.*"})'
wait_for "scheduler metrics" 10 q 'sum(kube_node_status_allocatable{resource="simulator_itdrills_com_gpu"})'
sim fault inject --node gpu-lab-worker2 --device sim-rtx3060-0 --type overtemp
wait_for "fault: RTX 3060 node" 1 alloc gpu-lab-worker2
wait_for "fault: H100 node unaffected" 8 alloc gpu-lab-worker
wait_for "fault: alert on the RTX 3060 node only" 1 q 'count(ALERTS{alertname="SimGPUHighTemperature",alertstate="firing"}) == count(ALERTS{alertname="SimGPUHighTemperature",alertstate="firing",hostname="gpu-lab-worker2"})'
sim fault clear --node gpu-lab-worker2 --all
wait_for "recovered" 2 alloc gpu-lab-worker2

# Load: only the GPU that a pod holds gets busy, also in the DCGM metrics.
status() { kubectl -n gpu-lab-simulator get gpusimnode "$1" -o json | jq -r "$2"; }
busy='[.status.devices[] | select(.utilizationPercent > 0)]'
sim load set --node gpu-lab-worker --all --profile training
wait_for "load: idle without a pod" 0 status gpu-lab-worker "$busy | length"
kubectl create namespace gpu-sim-e2e
kubectl apply -f examples/workloads/gpu-test-pod.yaml
# The example pod tolerates any simulator node; load is set on the first only.
sim load set --node gpu-lab-worker2 --all --profile training
kubectl -n gpu-sim-e2e wait --for=condition=Ready pod/gpu-test-01 --timeout=3m
node="$(kubectl -n gpu-sim-e2e get pod gpu-test-01 -o jsonpath='{.spec.nodeName}')"
wait_for "load: one busy GPU" "gpu-sim-e2e/gpu-test-01" status "$node" "$busy | map(.pod) | join(\",\")"
wait_for "load: DCGM metrics" 1 q 'count(DCGM_FI_DEV_GPU_UTIL_RATIO{simulated="true"} > 0)'
wait_for "load: clock above idle" 1 q 'count(DCGM_FI_DEV_SM_CLOCK_HERTZ{simulated="true"} > 1e9)'
sim status "$node"
kubectl -n gpu-sim-e2e delete pod gpu-test-01 --wait --timeout=2m
wait_for "load: idle after the pod" 0 status "$node" "$busy | length"

# AMD preset on the second node.
helm uninstall gpu-sim-rtx -n gpu-lab-simulator --wait >/dev/null
helm install gpu-sim-amd charts/gpu-lab-simulator -n gpu-lab-simulator -f examples/kind/mi300x.yaml >/dev/null
kubectl -n gpu-lab-simulator rollout status daemonset/gpu-sim-amd-amd-exporter --timeout=5m
wait_for "MI300X node" 4 alloc gpu-lab-worker2
wait_for "MI300X metrics" 4 q 'count(gpu_junction_temperature{simulated="true",card_series="AMD Instinct MI300X"})'
sim fault inject --node gpu-lab-worker2 --device sim-mi300x-1 --type unhealthy
wait_for "MI300X alert" 1 q 'count(ALERTS{alertname="SimAMDGPUUnhealthy",alertstate="firing",gpu_id="1"})'

# A node whose metrics are gone.
kubectl -n gpu-lab-simulator patch daemonset gpu-sim-amd-amd-exporter -p '{"spec":{"template":{"spec":{"nodeSelector":{"none":"none"}}}}}'
wait_for "silent node alert" 1 q 'count(ALERTS{alertname="SimGPUNodeMetricsMissing",alertstate="firing",node="gpu-lab-worker2"})'
exit "$fail"
