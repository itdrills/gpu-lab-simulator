# Test specification and how to run it

Simulation only: none of these tests implies CUDA or hardware execution.

## Levels

| Level | Command | Scope |
|---|---|---|
| Unit | `make test` | inventory validation, presets, UUIDs, Allocate, options, fault computation, GPUSimNode store (fake dynamic client), controller, `gpu-sim` CLI, `gpu-sim-smi` formats (golden files) |
| Race | `make test-race` | concurrent ListAndWatch/Allocate, re-registration, shutdown |
| Integration | part of `make test` | real Unix sockets + gRPC against a fake kubelet: register, ListAndWatch, kubelet restart → re-register, late kubelet, shutdown cleanup |
| Contract | `make test-contract` | files rendered by the DCGM bridge → pinned nvml-mock library and unmodified `dcgm-exporter`; needs docker, no cluster |
| Helm | `make helm-lint` | lint, kubeconform, hardening assertions, schema/guard negatives |
| Static | `make fmt-check vet lint shellcheck vuln` | gofmt, go vet, golangci-lint (incl. gosec), shellcheck, govulncheck |
| Live E2E | `make test-e2e MODE=native\|nvidia` | M01–M08, M10, M11 on the verified RKE2 test cluster |
| Live Phase 2 | `make test-phase2` | P2-01–P2-13 (faults, CLI, smi, quota, uninstall), native mode |
| Live M09 | `GPU_SIM_APPROVE_KUBELET_RESTART=yes make test-m09` | kubelet restart, approved window only |
| Live gate | `GPU_SIM_APPROVE_KUBELET_RESTART=yes make test-gate` | full serialized sequence below; refuses a dirty working tree |
| Scripts | `make test-scripts` | offline tests of guard helpers (RuntimeClass classification, ADR 0006) |

## MVP acceptance → implementation

| ID | How it is verified | Pass criterion |
|---|---|---|
| M01 | deploy; plugin pod on target node Ready; log `registered with kubelet` | Ready on CPU-only node, no NVIDIA driver |
| M02 | node `.status.capacity/allocatable[<res>]` | both `8` |
| M03 | 8 pods × 1 GPU, logs print `SIM_GPU_IDS` | all Running, IDs = {sim-h100-0..7}, unique |
| M04 | 9th pod; PodScheduled condition + `FailedScheduling` event | Pending, `Unschedulable`, message contains `1 Insufficient <res>` |
| M05 | delete one of the 8, time until 9th Running | Running ≤ 180 s, non-colliding ID |
| M06 | pod requesting 2 GPUs | two distinct IDs |
| M07 | pod on sim node without GPU request | `SIM_GPU_IDS=<unset>`, zero `SIM_GPU_*` vars |
| M08 | delete plugin pod while a 2-GPU pod runs | new pod re-registers, 8/8 stable for 30 s (no 16), old pod keeps running, new allocation does not collide |
| M09 | restart `rke2-agent` on the sim VM (approved) | new registration in same plugin pod, 8/8 |
| M10 | helm schema rejects `count=0`; live upgrade with `nvidia.com/gpu` without `compatibilityMode` | plugin logs `rejecting configuration`, no `nvidia.com/gpu` appears, rollback restores 8/8 |
| M11 | helm uninstall | no own objects left; new GPU pod Pending `Insufficient`; waits for allocatable 0 before probing (avoids upstream bind/admission race); capacity convergence to removed or `0` observed (never patched) for ≤ 480 s |
| M12 | `make ci` | all green |
| M13 | `make cleanup-test`, wait for convergence, `make test-e2e MODE=nvidia` | M02–M05 pass with `nvidia.com/gpu`; no leftover `simulator.itdrills.com/gpu`; BLOCKED if any NVIDIA component exists, except unused RKE2 default RuntimeClasses (warning, ADR 0006) |

## Phase 2 acceptance → implementation

`tests/e2e/phase2.sh`, native resource name, sim node only. Each test starts
from "no faults, 8/8" (`gpu-sim fault clear --all`).

| ID | Action | Pass criterion |
|---|---|---|
| P2-01 | deploy | GPUSimNode exists, owned by the DaemonSet, 8 Healthy, 8 unique `GPU-…` UUIDs, `gpu-sim list` SYNCED=true, 8/8 |
| P2-02 | `fault inject` unhealthy on free sim-h100-7 | 8/7 within 30 s; `gpu-sim status` shows Unhealthy |
| P2-03 | 8 GPU pods | 7 Running, none on sim-h100-7; 8th Pending with `Insufficient` |
| P2-04 | `fault clear` sim-h100-7 | 8/8; the Pending pod runs on sim-h100-7 |
| P2-05 | fault on an allocated device | pod Running, restartCount unchanged for 60 s, no eviction event, 8/7; replacement pod never gets the faulted ID |
| P2-06 | overtemp + mempressure | CLI and `gpu-sim-smi` CSV: 95 °C, 77824/81920 MiB; mempressure leaves allocatable unchanged |
| P2-07 | plugin-outage, then clear | allocatable 0, status Outage; re-registration, 8/8 |
| P2-08 | fault set, plugin pod deleted | allocatable never 8 (sampled every 2 s for 90 s), device still Unhealthy |
| P2-09 | two concurrent injects | both faults in spec and status, 8/6 |
| P2-10 | 2-GPU pod runs `gpu-sim-smi -L` | 2 lines; UUIDs = Allocate log (`SIM_GPU_UUIDS`) = status |
| P2-11 | invalid inputs | CRD rejects type `Foo`; CLI exit 2 for sim-h100-99; kubectl fault on unknown device → `InvalidFault=True/UnknownDevice`, plugin keeps running |
| P2-12 | ResourceQuota `requests.<res>: 2` | third GPU pod rejected at creation (`exceeded quota`) |
| P2-13 | `helm uninstall`, `cleanup.sh --purge-crd` | GPUSimNode garbage-collected (explicit NotFound), CRD kept until `--purge-crd` removes it |

## Phase 3 acceptance (ADR 0009) → implementation

`tests/e2e/phase3.sh` (`make test-phase3`), native resource name, sim node only. Deploys with
`--metrics` plus a temporary Prometheus and Grafana (`scripts/monitoring.sh`), removes both at the
end. The criteria P3-01..P3-10 are listed in ADR 0009.

`SimGPUNotAllocatable`, `SimGPUShortage` and the scheduler panels need kube-state-metrics. The test
starts its own (`--with-ksm`, temporary ClusterRole). If it cannot be scraped, these checks are
recorded as `P3-xx-ksm BLOCKED`, never as PASS.

Do not edit the script while it runs: bash reads it piece by piece.

Offline: `make test-contract` (bridge output against the real exporter) and `make test-rules`
(`promtool`). Both need docker.

## Evidence
Raw evidence is written to `evidence/raw/` (git-ignored). Redacted summaries go to
`docs/test-report.md`. Results are only reported PASS with observed evidence;
unexecuted tests are NOT RUN or BLOCKED.

## Run order (sequential, never parallel)
```bash
make preflight                       # read-only, verifies target first
make deploy-test MODE=native         # optional; test-e2e deploys itself
make test-e2e MODE=native            # ends with uninstall (M11)
GPU_SIM_APPROVE_KUBELET_RESTART=yes make deploy-test test-m09   # approved window
make cleanup-test                    # then wait until capacity is 0 (~5 min)
make test-e2e MODE=nvidia            # M13
make cleanup-test                    # then wait until nvidia.com/gpu capacity is 0
make test-phase2                     # P2-01..P2-13, ends with uninstall + --purge-crd
```

`make test-phase3` is separate and not part of `test-gate`.

`make test-gate` runs exactly this sequence (after `make preflight`) and stops at the first failure.
