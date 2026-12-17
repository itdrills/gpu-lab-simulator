#!/usr/bin/env bash
# Contract test: feeds the files rendered by internal/dcgmbridge (its golden
# files) to the pinned nvml-mock library and an unmodified dcgm-exporter, and
# checks the resulting metrics. Needs docker, no cluster and no GPU.
set -euo pipefail
cd "$(dirname "$0")/../.."
NVML_MOCK=ghcr.io/nvidia/nvml-mock@sha256:48e64df809f095374c6d4d7313a767a8408bc028335b7597376336f0ff4bd9c0 # v0.9.0
EXPORTER=nvcr.io/nvidia/k8s/dcgm-exporter@sha256:6cb85cec88759cd5c71565db2dc9b77588ab3a43981bdc87ac5258589bdee1ed # 4.10.0
data=internal/dcgmbridge/testdata
name="gpu-sim-contract-$$"
fail=0
pass() { echo "PASS $*"; }
bad()  { echo "FAIL $*"; fail=1; }
cleanup() { docker rm -f "$name" "$name-files" >/dev/null 2>&1 || true; docker volume rm -f "$name" >/dev/null 2>&1 || true; }
trap cleanup EXIT

# put SRC DST: temp file + rename, like the bridge.
put() { docker exec -i "$name-files" sh -c "cat > /mock/.tmp && mv /mock/.tmp /mock/$2" <"$1"; }
metrics() { curl -fsS --max-time 5 "http://$addr/metrics" 2>/dev/null || true; }
# expect PRESET WHAT METRIC GPU COMPARISON: waits up to 40 s for the value.
expect() {
  local v=""
  for _ in $(seq 1 20); do
    v="$(awk -v p="$3{gpu=\"$4\"," 'index($0, p) == 1 {print $NF}' <<<"$(metrics)")"
    if [[ -n "$v" ]] && awk -v v="$v" "BEGIN {exit !(v+0 $5)}"; then pass "$1 $2: $3 gpu $4 = $v"; return; fi
    sleep 2
  done
  bad "$1 $2: $3 gpu $4 = '${v}', want $5"
}

check_preset() { # PRESET IDLE_TEMP TOTAL_MIB
  local preset="$1" idle="$2" total=$(($3 * 1048576)) used uuid
  used=$(($3 * 95 / 100)) # whole MiB, as in state.Compute
  used=$((used * 1048576))
  cleanup
  docker volume create "$name" >/dev/null
  docker run -d --name "$name-files" --user 0:0 -p 127.0.0.1::9400 -v "$name:/mock" --entrypoint sh "$NVML_MOCK" \
    -ec 'cp /usr/local/lib/libnvidia-ml.so.1 /mock/; touch /mock/copied; exec sleep 600' >/dev/null
  for _ in $(seq 1 30); do docker exec "$name-files" test -e /mock/copied 2>/dev/null && break; sleep 1; done
  put "$data/$preset.config.yaml" config.yaml
  put "$data/$preset.healthy.yaml" overrides.yaml
  put charts/gpu-lab-simulator/files/dcgm-counters.csv counters.csv
  docker run -d --name "$name" --network "container:$name-files" --user 65534:65534 --cap-drop ALL --read-only \
    --security-opt no-new-privileges -v "$name:/mock:ro" --tmpfs /tmp \
    -e HOME=/tmp -e LD_LIBRARY_PATH=/mock -e MOCK_NVML_CONFIG=/mock/config.yaml \
    -e MOCK_NVML_OVERRIDES=/mock/overrides.yaml -e DCGM_EXPORTER_KUBERNETES=false \
    -e DCGM_EXPORTER_LISTEN=:9400 -e DCGM_EXPORTER_INTERVAL=2000 \
    -e DCGM_EXPORTER_COLLECTORS=/mock/counters.csv "$EXPORTER" >/dev/null

  addr="$(docker port "$name-files" 9400/tcp | head -1)"
  for _ in $(seq 1 30); do [[ "$(metrics)" == *DCGM_FI_DEV_GPU_TEMP_CELSIUS* ]] && break; sleep 1; done
  if [[ "$(metrics)" != *DCGM_FI_DEV_GPU_TEMP_CELSIUS* ]]; then
    bad "$preset: no metrics from the exporter"
    docker logs "$name" 2>&1 | tail -20
    return
  fi

  for path in $(yq 'select(.kind == "DaemonSet" and .metadata.name == "t-dcgm-exporter") | .spec.template.spec.containers[].["livenessProbe", "readinessProbe"].httpGet.path | select(. != null)' <<<"$chart_out"); do
    if curl -fsS --max-time 5 -o /dev/null "http://$addr$path"; then pass "$preset probe $path"; else bad "$preset probe $path"; fi
  done
  expect "$preset" idle DCGM_FI_DEV_GPU_TEMP_CELSIUS 1 "== $idle"
  expect "$preset" idle DCGM_FI_DEV_FB_CAPACITY_BYTES 2 "== $total"
  expect "$preset" idle DCGM_FI_DEV_FB_USED_BYTES 2 "== 0"
  expect "$preset" idle DCGM_FI_DEV_ECC_DBE_VOL_TOTAL 3 "== 0"
  for uuid in $(jq -r '.devices[].uuid' "$data/$preset.config.yaml"); do
    if [[ "$(metrics)" == *"UUID=\"$uuid\""* ]]; then pass "$preset UUID $uuid"; else bad "$preset UUID $uuid missing"; fi
  done
  put "$data/$preset.load.yaml" overrides.yaml
  expect "$preset" load DCGM_FI_DEV_GPU_UTIL_RATIO 0 "== 0.97"
  expect "$preset" load DCGM_FI_DEV_MEMORY_UTIL_RATIO 0 "== 0.58"
  expect "$preset" load DCGM_FI_DEV_SM_CLOCK_HERTZ 0 "== 1900000000"
  expect "$preset" load DCGM_FI_DEV_GPU_UTIL_RATIO 1 "== 0"
  local round
  for round in 1 2; do
    put "$data/$preset.faults.yaml" overrides.yaml
    expect "$preset" "fault round $round" DCGM_FI_DEV_GPU_TEMP_CELSIUS 1 "== 95"
    expect "$preset" "fault round $round" DCGM_FI_DEV_FB_USED_BYTES 2 "== $used"
    expect "$preset" "fault round $round" DCGM_FI_DEV_ECC_DBE_VOL_TOTAL 3 "> 0"
    expect "$preset" "fault round $round" DCGM_FI_DEV_XID_ERROR 3 "== 48"
    expect "$preset" "fault round $round" DCGM_EXP_XID_ERRORS_TOTAL 3 "== $round"
    expect "$preset" "fault round $round" DCGM_FI_DEV_ECC_DBE_VOL_TOTAL 0 "== 0"
    put "$data/$preset.healthy.yaml" overrides.yaml
    expect "$preset" "recovery round $round" DCGM_FI_DEV_GPU_TEMP_CELSIUS 1 "== $idle"
    expect "$preset" "recovery round $round" DCGM_FI_DEV_FB_USED_BYTES 2 "== 0"
    expect "$preset" "recovery round $round" DCGM_FI_DEV_ECC_DBE_VOL_TOTAL 3 "== 0"
  done
  ((fail == 0)) || docker logs "$name" 2>&1 | tail -20
}

chart_out="$(helm template t charts/gpu-lab-simulator --set image.repository=x --set metrics.enabled=true)"
check_preset h100-80gb 33 81920
check_preset rtx-3060 34 12288
exit $fail
