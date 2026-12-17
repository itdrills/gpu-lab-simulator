# MVP test report: gpu-lab-simulator 0.1.0

Date: 2026-12-12 · Gate commit: `559b522275661875f04141d7634570748c28f7b0` (clean working tree,
recorded in each run's `commit.txt`) · Scope: M01–M13 in [testing.md](testing.md).

Commit IDs in this report refer to the development history before publication and cannot be resolved here.
Raw evidence is kept by the maintainer.

All tests below ran live against the dedicated RKE2 test cluster, with no GPU hardware anywhere.
Nothing executes CUDA or touches real GPUs: the plugin only advertises simulated devices and
injects `SIM_GPU_*` environment variables.

## Environment

| Item | Value |
|---|---|
| Cluster | RKE2 v1.36.5+rke2r1, containerd 2.3.4-k3s1, Cilium 1.20.2, amd64; 3 control-plane + 3 CPU workers (unchanged) |
| Simulation node | `gpu-sim-worker-01` (new VM, Ubuntu 24.04.5, 4 vCPU / 8 GiB, no GPU, no NVIDIA driver) |
| Node config | label `simulator.itdrills.com/enabled=true`, taint `simulator.itdrills.com/gpu=true:NoSchedule`, kubelet socket `/var/lib/kubelet/device-plugins/kubelet.sock` |
| Simulated inventory | 8 × "NVIDIA H100", 81920 MiB, IDs `sim-h100-0..7` |
| Plugin image | `docker.io/gpu-lab-simulator/device-plugin@sha256:f323dd0011988002b7775a72fae5df4de88f577644829bbf045db126da050c4e` (linux/amd64, FROM scratch, 4.6 MB archive); imported into the sim node's containerd, not pushed to any registry |
| Test image | `docker.io/library/busybox:1.36.1@sha256:b7f3d86d6e84fc17718c48bcde1450807faa2d56704205c697b4bd5df7b9e29f` (amd64 manifest), imported the same way |
| Toolchain | Go 1.27.5, Helm v4.3.0, kubectl v1.37.1, k8s.io/kubelet v0.37.4, grpc v1.86.0 |

## Results

Raw evidence lives under `evidence/raw/` (git-ignored; local to the operator workstation).

| ID | Test | Result | Evidence (gate commit) | Observation |
|---|---|---|---|---|
| M01 | Plugin Ready + registered on CPU-only node | PASS | `e2e-20261212T125856Z-native` | Ready within ~16 s, log `registered with kubelet` |
| M02 | 8/8 capacity/allocatable | PASS | same | `simulator.itdrills.com/gpu` 8/8 |
| M03 | 8 GPU pods Running, unique IDs | PASS | same | IDs `sim-h100-0..7`, no duplicates |
| M04 | 9th pod Pending for insufficient GPU | PASS | same | `FailedScheduling: … 1 Insufficient simulator.itdrills.com/gpu …` |
| M05 | 9th pod scheduled after freeing a slot | PASS | same | Running 12 s after delete, received the freed ID |
| M06 | Pod with 2 GPUs gets 2 distinct IDs | PASS | same | e.g. `sim-h100-0,sim-h100-7` |
| M07 | Pod without GPU gets no `SIM_GPU_*` | PASS | same | 0 variables |
| M08 | Plugin pod restart: re-register, stable IDs, running pods unaffected | PASS | same | 8/8 stable for 30 s; existing 2-GPU pod kept running |
| M09 | Kubelet (`rke2-agent`) restart on sim node | PASS | `m09-20261212T131548Z` | Registrations 1→2 in the **same** pod (restarts 0→0), 8/8 |
| M10 | Invalid configuration rejected | PASS | `e2e-20261212T125856Z-native` | Helm schema rejects `count: 0`; plugin rejects `nvidia.com/gpu` without `compatibilityMode`; nothing registered; rollback restores 8/8. Unit tests cover 20 further invalid cases |
| M11 | Uninstall leaves nothing behind | PASS | same | No own objects; allocatable 0 after 9 s; new GPU pod Pending `Insufficient`; capacity zeroed after ~280 s |
| M12 | Build, lint, tests, security checks | PASS | `make ci` on gate commit | gofmt, vet, golangci-lint 0 issues, race tests, Helm (21 checks + kubeconform), shellcheck, script tests, govulncheck: none. Image scan (trivy, amd64): 0 HIGH/CRITICAL; SBOM: 12 Go packages, no OS packages. GitHub CI not run (no push authorised) |
| M13 | `nvidia.com/gpu` compatibility mode, sequentially | PASS | `e2e-20261212T130712Z-nvidia` | Started only after `simulator.itdrills.com/gpu` was 0. M01–M08 and M11 PASS with `nvidia.com/gpu` (M10 native only, NOT RUN in this mode by design). Guard logged two tolerated RKE2 default RuntimeClasses (ADR 0006) |

The first milestone (8 Running, 9th Pending for `Insufficient`, then scheduled after freeing a
slot) holds in both modes.

### Earlier runs (superseded)

Runs `e2e-20261212T120751Z`, `…120832Z`, `…121329Z`, `…122507Z` (native), `…124007Z` (nvidia),
`…125026Z` (native) and `m09-20261212T123340Z` are kept as evidence of the fixes below. Some of
them ran with test-script changes that were not yet committed. The gate results above come only
from the clean commit.

## Phase 2 gate re-run (branch `phase2`)

Full sequence `tests/e2e/gate.sh` on commit `c6b4e45` (clean tree), 2026-12-12 17:11–17:41Z.
All results are PASS. M10 runs in native mode only (NOT RUN in nvidia mode by design).

| Run | Tests | Evidence |
|---|---|---|
| Native | M01–M08, M10, M11 PASS | `evidence/raw/e2e-20261212T171152Z-native` |
| Kubelet restart (approved) | M09 PASS | `evidence/raw/m09-20261212T172011Z` |
| `nvidia.com/gpu` compatibility (M13) | M01–M08, M11 PASS | `evidence/raw/e2e-20261212T172610Z-nvidia` |
| Phase 2 | P2-01..P2-13 PASS | `evidence/raw/phase2-20261212T173403Z` |

Defect found on the way: P2-13 reported a missed garbage collection (runs `phase2-20261212T161326Z`,
`…T164114Z`) although the GPUSimNode was gone. `kubectl … 2>&1 | grep -q '(NotFound)'` never matches under
`pipefail` because the pipeline keeps kubectl's exit code 1. Fixed in `9fd8a5e` (`is_not_found` helper with
offline tests). The SIGPIPE-prone `kubectl logs | grep -q` in M10 was replaced in the same commit.

## Phase 3: DCGM metrics, alerts, dashboards (branch `phase3`)

Commit `3fd2355`, clean tree, 2026-12-16, evidence `evidence/raw/phase3-20261216T082155Z`. Plugin image 0.3.0
`sha256:a547b122e5badeb6c42bcc75cd13c0f633a9522164ab3dd5e9f33be661209514`, built from `62d649b` (later commits
changed only chart files, scripts, tests and docs), trivy 0 HIGH/CRITICAL.

| ID | Result | Observation |
|---|---|---|
| P3-01 | PASS | 8 GPUs; UUID, model, memory, temperature and power identical in status and DCGM |
| P3-02 | PASS | `OverTemperature`: 8/7, 95 °C, temperature and not-allocatable alerts fire, all back after clear |
| P3-03 | PASS | `Unhealthy`, two rounds: ECC alert fires and resolves, Xid events 1 then 2 |
| P3-04 | PASS | `MemoryPressure`: alert after 39 s, stays 8/8, no not-allocatable alert |
| P3-05 | PASS | plugin outage: allocatable 0, not-allocatable alert after 33 s, DCGM still shows 8 idle GPUs |
| P3-06 | PASS | exporter removed: missing-metrics alert after 45 s, plugin pod and 8/8 unaffected |
| P3-07 | PASS | exporter pod replaced during a fault: lowest sample of the new pod is 95 °C |
| P3-08 | PASS | CLI and Grafana agree for 8 GPUs; all 30 panel queries return data; dashboards viewed |
| P3-10 | PASS | 8-GPU pod Running, 1-GPU pod Pending, shortage alert after 39 s, resolves after delete |
| P3-09 | PASS | no ServiceMonitor/PrometheusRule of ours; namespaces, ClusterRole and CRD gone |

The test stack runs its own kube-state-metrics (`scripts/monitoring.sh up --with-ksm`) with a temporary ClusterRole
(list/watch nodes and pods). Reason: the monitoring already
present in the test cluster is not shared with other namespaces; it was left alone. The previous run `…T075050Z` without it recorded those checks as BLOCKED.

**Phase 2 repeated with image 0.3.0:** P2-01..P2-13 PASS, evidence `evidence/raw/phase2-20261216T081445Z`. The watch fix
below is in code shared with the device plugin.

Other runs of the day: `…T072251Z` and `…T072604Z` stopped at the deployment, `…T073143Z` is invalid because the
script was edited while it ran. Defects they showed, all fixed:
- Watches started at the object's own resourceVersion. For an idle object the API server answers "too old
  resource version", so changes arrived only with the reconnect backoff (up to 30 s). Regression test
  `TestWatchStartsAtCollectionResourceVersion`.
- Exporter probes used `/health`, which does not exist there. The contract test now requests the probe paths.
- Dashboards: duplicate series after an exporter restart, 7 of 8 GPUs visible, missing scheduler data shown green.

NOT RUN: `nvidia` mode with metrics, more than one sim node, M01–M13 with image 0.3.0.

## Defects found and fixed during live testing

All of them were in test or guard scripts. The plugin and chart did not change during live testing.

| Found by | Defect | Fix |
|---|---|---|
| Run 1 | Empty alternative in a bash regex is invalid under macOS; e2e namespace adoption accepted any unlabelled namespace | Ownership requires our label unless the run created it |
| Run 2 (API outage from workstation) | Test pod cleanup swallowed errors; unset variable crashed the runner | Cleanup verifies no pods remain; variable initialised |
| Run 3 | M11 probed the scheduler before the kubelet published unhealthy devices (upstream bind/admission race, `UnexpectedAdmissionError`); expected capacity removal although the kubelet zeroes it | Wait for allocatable 0; accept `0` |
| Mode switch | `deploy.sh` blocked forever on the zeroed other resource | Block only on non-zero capacity |
| Clean confirmation | M10 and `verify_no_nvidia` failed on the `nvidia.com/gpu: 0` left by M13 | Treat zero as absent |
| Guard (offline) | Full pod list exceeded jq's argument limit | Pass only used RuntimeClass names |

## Deviations from the plan

- No registry: images are imported into the sim node's containerd via SSH (`scripts/import-images.sh`).
- RKE2 default RuntimeClasses `nvidia` / `nvidia-experimental` are tolerated with a warning under narrow conditions (ADR 0006).

## Upstream behaviour observed (documented, not worked around)

- After the plugin is removed, the kubelet sets allocatable to 0 within seconds and capacity to 0
  after about 5 minutes. The resource name stays on the node with value 0 and is never deleted. As a
  result, `simulator.itdrills.com/gpu: 0` and `nvidia.com/gpu: 0` remain on `gpu-sim-worker-01`.
  Node status was never patched.
- A GPU pod created in the seconds between plugin removal and the node status update can be bound
  and then rejected with `UnexpectedAdmissionError`.

## Security review

- Changes to the cluster were limited to the new VM, our two namespaces (`gpu-lab-simulator`,
  `gpu-sim-e2e`, both labelled `app.kubernetes.io/managed-by`) and the Helm release `gpu-sim`. The
  existing nodes, cluster-wide policies, RuntimeClasses and host firewalls were not
  touched. There was no SSH access to existing nodes. The operator copied the join token.
- Every mutating script fails closed on the API endpoint, kube-system UID, exact node allowlist and
  pinned context. Only the target node may carry the simulator label. The SSH target must report
  the target hostname.
- The join token was never read, printed or committed. The local
  target file is git-ignored, mode 0600, and contains no secrets.
- Plugin pod: UID 0 (needed for the kubelet socket directory), not privileged, all capabilities
  dropped, read-only root filesystem, seccomp RuntimeDefault, no hostNetwork/PID/IPC, a single
  hostPath (`/var/lib/kubelet/device-plugins`), no RBAC, no ServiceAccount token. The plugin
  socket is mode 0600 and no port is opened. PSA `privileged` applies only to the plugin namespace.
  Test pods run under PSA `restricted` as UID 65534.
- Allocate returns environment variables only: no device nodes, mounts, CDI or
  `NVIDIA_VISIBLE_DEVICES`.
- Approved disruptive actions that were performed: RKE2 agent install on the new VM, and
  `systemctl restart rke2-agent` on the sim node only (twice: initial M09 and the gate re-run).

## Cleanup

```bash
make cleanup-test        # release + own namespaces only
# remove the sim node entirely (operator action; not performed):
#   kubectl drain gpu-sim-worker-01 --ignore-daemonsets && kubectl delete node gpu-sim-worker-01
#   on the VM: sudo /usr/local/bin/rke2-uninstall.sh
```

Cluster state after the gate (13:16Z): both namespaces gone, no `gpu-sim` objects, all 7 nodes Ready.

## Version 0.4.0 (local kind cluster, no live cluster)

2026-12-17, GitHub Actions on Linux amd64, kind with Kubernetes v1.37.0, commands of
[quickstart.md](quickstart.md) with an image built from the branch (`make test-quickstart` checks the same):

| Result | Observation |
|---|---|
| PASS | 8 H100 and 2 RTX 3060 allocatable, DCGM metrics for both, fault and alert on one node only |
| PASS | load: no activity without a pod; exactly one busy GPU with the pod name, also in DCGM; idle after the pod |
| PASS | 4 MI300X allocatable, AMD metric names in Prometheus, alert for an unhealthy AMD GPU |
| PASS | alert for one node whose metrics are gone while the other node still reports |

The alerts for a pod that fits on no node and for an exhausted GPU model have unit tests only.
NOT RUN: 0.4.0 on the RKE2 cluster, `amd.com/gpu` compatibility mode in a cluster, AMD's original exporter,
Windows (WSL 2), Intel Mac.
