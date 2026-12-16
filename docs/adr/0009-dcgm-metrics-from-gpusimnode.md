# ADR 0009: DCGM metrics driven by GPUSimNode

Status: accepted (operator approval 2026-12-16) · Date: 2026-12-16 · Steps 1 and 2 done, see "Proof result"

## Context
Phase 3 needs metrics, alerts and dashboards. ADR 0008 showed that the
unmodified `dcgm-exporter` runs on NVIDIA's mock `libnvidia-ml.so` in an unprivileged
pod. What is missing is the link: a `GPUSimNode` fault does not reach the DCGM metrics,
and a fault set in nvml-mock does not reach the scheduler.

## Decision
`GPUSimNode` stays the only place where faults are set. A small bridge translates its
**status** into the files nvml-mock reads. No own `gpu_sim_*` exporter is written.

```
gpu-sim fault inject ─> GPUSimNode.spec ─> device plugin ─┬─> kubelet: allocatable drops
                                                          └─> GPUSimNode.status
                                                                   │ watch
                        Prometheus <─ dcgm-exporter <─ mock NVML <─ bridge (files in emptyDir)
```

The bridge reads `status`, not `spec`, so the rules in `state.Compute` exist once and
the metrics show what `gpu-sim status` shows.

### Deployment
- A second DaemonSet in the existing chart, `metrics.enabled=false` by default, same
  node selector and toleration. It is separate from the plugin pod because that one runs
  as root with a hostPath, and an exporter crash must not affect GPU registration.
- Pod contents:
  1. init container: copies the mock library from the nvml-mock image into an `emptyDir`;
  2. init container `gpu-sim-dcgm-bridge init`: waits until the status matches the inventory,
     writes `config.yaml` and the first `overrides.yaml`;
  3. container `gpu-sim-dcgm-bridge run`: watches the status, rewrites `overrides.yaml`;
  4. container `dcgm-exporter`, unmodified, with an own counter list.
- Every container meets Pod Security `restricted`. Both NVIDIA images are pinned by digest
  and pulled from NVIDIA, not rebuilt or redistributed. The nvml-mock chart is not used.
- Own ServiceAccount: get/list/watch on `gpusimnodes` in the release namespace only. Only
  the bridge container mounts the token.
- Requires `state.mode=crd`; the chart rejects the combination with `none`.

### Mapping
`config.yaml` holds the identity (index, UUID, model, memory, power limit), taken from the
plugin's inventory file. The bridge accepts a status only if it shows the same devices, so
an old status right after an upgrade is never used. DCGM and `gpu-sim-smi` report the same
UUIDs, and presets nvml-mock does not ship (RTX 3090/3060) work too.

`overrides.yaml` always carries absolute values for every device. A bridge that starts during
a fault therefore cannot mistake faulted values for the baseline. Values are fixed, without
nvml-mock's random variation.

| GPUSimNode | Override | Scheduling | Metrics |
|---|---|---|---|
| no fault | idle values | allocatable | idle values from status |
| `OverTemperature` | temperature 95 °C | not allocatable | temperature 95 |
| `MemoryPressure` | memory used and free | allocatable | 95 % used |
| `Unhealthy` | `ecc_uncorrectable` + Xid 48 | not allocatable | ECC counter above 0, Xid 48 |
| `pluginOutage` | unchanged | allocatable 0 | unchanged: the GPUs are fine, the plugin is not |

`Unhealthy` maps to Xid 48 because that worked in the spike. The lost-GPU mode is left
out: Xid 79 was not seen in two attempts. It would need a new fault type and its own test.
ECC is enabled for every model, also for those without ECC in reality (RTX 3060).

### Writing the files
- Write to a temporary file in the same directory, then rename, so the mock never reads half
  a file. Skip the write when the content is unchanged.
- If the API is unreachable, the last file stays in place and the bridge retries.

### Alerts
- `DCGM_FI_DEV_XID_ERROR` keeps the last Xid until the exporter restarts. An alert on its
  value would never resolve. The unhealthy alert therefore uses
  `DCGM_FI_DEV_ECC_DBE_VOL_TOTAL > 0`: the counter returns to 0 on recovery. This is a lesson
  in the course, not something to hide. `DCGM_EXP_XID_ERRORS_TOTAL` counts the occurrences.
- Further rules: high temperature, memory pressure, missing metrics, GPU shortage. The
  shortage rule needs kube-state-metrics.
- All rules get `promtool` unit tests, including the resolve case.
- Metric names follow the pinned exporter. 4.10.0 uses unit suffixes such as
  `DCGM_FI_DEV_GPU_TEMP_CELSIUS`; older dashboards use `DCGM_FI_DEV_GPU_TEMP`.

### Keeping simulated data out of real monitoring
- `ServiceMonitor` and `PrometheusRule` are off by default and need an explicit opt-in. The
  operator's Prometheus selects these objects in **all** namespaces, so creating one feeds
  real monitoring and could page someone.
- Live tests use a temporary Prometheus and Grafana in the test namespace.
- The scrape configuration adds `simulated="true"`; dashboards carry a visible notice. The
  raw `/metrics` output has no such label and looks like a real GPU. README must say so.

## Not covered
- **Which pod uses which GPU.** `dcgm-exporter` would need the kubelet pod-resources socket
  (hostPath, root) and GPU UUIDs as kubelet device IDs. Ours are `sim-h100-N`.
  The workload dashboard is limited to pod GPU requests.
- **Load scenarios.** Utilization is always 0, because `GPUSimNode` has no load field. Rising
  load and OOM need an API extension; proposed for after the first gate.
- Loki and an Alertmanager demo.

## Alternatives
- **Own exporter:** full control and clearly simulated names, but learners would not see the
  metric names they meet at work, and we would maintain a second telemetry model.
- **nvml-mock as fault source:** no API object, RBAC or audit log for faults, and the
  scheduler link would have to be built in the other direction.
- **Bridge inside the device plugin:** fewer parts, but ties the exporter to a root pod.

## Proof result (2026-12-16)
One pod on the sim node, Pod Security `restricted`, removed afterwards. Override files were
written by hand the way the bridge writes them. Collect interval 5 s.

| Question | Result |
|---|---|
| Is a small generated config enough? | Yes, but it needs PCIe link data; without it the exporter exits |
| Temperature and memory | visible in the first sample after 7-8 s, back to idle just as fast |
| ECC counter | rises while the fault is active, 0 again in the first sample after recovery |
| Second `Unhealthy` after recovery | counter rises again, `DCGM_EXP_XID_ERRORS_TOTAL` goes to 2 |
| Other fault added meanwhile | ECC counter keeps counting, no second Xid |
| `fallen_off_bus` + Xid 79 | series of the GPU disappears; no Xid 79 within 40 s, GPU not back 60 s after clearing |

Evidence: `evidence/raw/adr0009-proof-20261216T063252Z` (local only).

`make test-contract` repeats the mapping offline: it feeds the files rendered by the bridge to
the pinned mock library and the unmodified exporter, for an H100 and an RTX 3060, two fault
rounds each. It is the guard against format changes in nvml-mock.

Still open: image licenses, to be checked before a public release.

## Acceptance (live run 2026-12-16: PASS)
| ID | Check |
|---|---|
| P3-01 | 8 GPUs in DCGM; UUID, model, memory, temperature equal `gpu-sim status` |
| P3-02 | `OverTemperature`: allocatable 7, metric 95, alert fires; after clear all three return |
| P3-03 | `Unhealthy`: allocatable 7, ECC counter above 0, alert fires and resolves; second round fires again |
| P3-04 | `MemoryPressure`: alert fires, allocatable stays 8 |
| P3-05 | `pluginOutage`: allocatable 0, DCGM metrics unchanged |
| P3-06 | Exporter killed: missing-metrics alert fires; plugin and allocatable unaffected |
| P3-07 | Bridge restarted during a fault: metrics keep the fault |
| P3-08 | Grafana shows the same state as the CLI |
| P3-10 | 8-GPU pod plus 1-GPU pod: second pod Pending, shortage alert fires |
| P3-09 | Uninstall leaves nothing; no `ServiceMonitor`/`PrometheusRule` was created by default |

## Order of work
1. Proof (done) · 2. bridge with unit and contract tests (done) · 3. chart (done) ·
4. rules with `promtool` (done) · 5. dashboards (done) · 6. live gate P3-01..P3-10 (done, see
`docs/test-report.md`).
