# GPU Lab Simulator

A Kubernetes **device plugin that advertises simulated GPUs** on CPU-only
nodes. Real control plane, real kubelet, real scheduler: only the GPU hardware
is simulated. Use it to learn and test GPU scheduling, resource scarcity and
troubleshooting without physical GPUs.

> **Simulation only.** No CUDA, no NVML, no driver, no device nodes, no
> VRAM reservation. A real GPU container (e.g. vLLM) will **not** run on these
> devices. All values are simulation metadata and are labelled as such.

Status: 0.4.0, for learning and test clusters. Test results: [docs/test-report.md](docs/test-report.md), ideas: [ROADMAP.md](ROADMAP.md).

## How it works

```mermaid
flowchart LR
    I[inventory.yaml] --> P[gpu-sim device plugin<br/>DaemonSet on sim worker]
    P <-->|gRPC Device Plugin API v1beta1| K[real kubelet]
    K -->|capacity: 8 x simulator.itdrills.com/gpu| A[Kubernetes API]
    A --> S[real scheduler]
    S --> W[CPU-only pod<br/>env SIM_GPU_IDS=sim-h100-3]
```

The plugin registers with the kubelet, reports eight stable IDs
(`sim-h100-0` … `sim-h100-7`) as healthy, and on `Allocate` injects only
harmless environment variables (`SIM_GPU_IDS`, `SIM_GPU_UUIDS`, `SIM_GPU_MODEL`,
`SIM_GPU_MEMORY_MIB`, `SIM_GPU_SIMULATED=true`, …).

### Simulated faults and shared state

Each simulation node has one namespaced `GPUSimNode` object. `spec` holds the
desired faults, written by people through the Kubernetes API; `status` holds
what the plugin observed, written only by the plugin.

```bash
gpu-sim list                                                     # all sim nodes
gpu-sim status <node>                                            # per-device view
gpu-sim fault inject --node <node> --device sim-h100-3 --type unhealthy --reason "lab 4"
gpu-sim fault clear  --node <node> --device sim-h100-3
gpu-sim-smi --query-gpu=index,uuid,temperature.gpu --format=csv  # inside a lab pod
```

Fault types: `unhealthy` (the kubelet stops assigning the device), `overtemp`
(unhealthy and 95 °C), `mempressure` (stays healthy, 95 % memory shown) and
`plugin-outage` (the plugin deregisters, so allocatable drops to 0). Running pods
are never evicted. Faults survive plugin restarts because they are stored in etcd.
See [docs/cli.md](docs/cli.md) and [ADR 0007](docs/adr/0007-state-crd.md).

### Simulated load (optional)

`load.enabled=true` lets utilization, memory, power, clock and temperature follow the pods.
A profile acts only while a pod holds the GPU:

```bash
gpu-sim load set --node <node> --all --profile training   # or inference, leak
gpu-sim load clear --node <node> --all
```

As on real GPUs, the card warms up slowly, devices differ by a few degrees, and an overheated
GPU lowers its clock while utilization stays high. The numbers come from a simple model, not
from measurements ([ADR 0010](docs/adr/0010-load-simulation.md)).

### GPU metrics, alerts and dashboards (optional)

`metrics.enabled=true` adds a second, unprivileged DaemonSet: the unmodified NVIDIA
`dcgm-exporter` reading a mock NVML library. A small bridge feeds it from `GPUSimNode`, so a
fault injected with `gpu-sim` shows up in the scheduler and in the `DCGM_FI_DEV_*` metrics.

```bash
scripts/deploy.sh native --metrics   # plugin plus exporter
scripts/monitoring.sh up --with-ksm  # temporary Prometheus, Grafana, kube-state-metrics
scripts/monitoring.sh down
```

**Raw `/metrics` output looks like real GPUs**: names and model strings are the original ones.
The label `simulated="true"` is added while scraping, by the chart's `ServiceMonitor` or by the
example Prometheus. The chart creates no `ServiceMonitor`, `PrometheusRule` or dashboard unless
asked. See [ADR 0009](docs/adr/0009-dcgm-metrics-from-gpusimnode.md).

With the AMD preset `mi300x`, a small exporter of this project serves the same state under the
metric names of AMD's Device Metrics Exporter ([ADR 0011](docs/adr/0011-amd-gpus.md)).

`--with-ksm` creates a temporary ClusterRole that may list nodes and pods; `down` removes it.

## Quickstart on your own machine

A local `kind` cluster with one node of 8 simulated H100 and one of 2 simulated RTX 3060 or 4 simulated MI300X. No GPU needed.

Commands: [docs/quickstart.md](docs/quickstart.md). `make test-quickstart` runs them and checks both nodes.

## Quickstart (test cluster)

Prerequisites: a dedicated worker labelled `simulator.itdrills.com/enabled=true`
(optionally tainted `simulator.itdrills.com/gpu=true:NoSchedule`), access to
`ghcr.io`, and the device-plugin directory verified on that node (default `/var/lib/kubelet/device-plugins`).

```bash
kubectl create namespace gpu-lab-simulator
kubectl label node <sim-node> simulator.itdrills.com/enabled=true
kubectl label namespace gpu-lab-simulator pod-security.kubernetes.io/enforce=privileged
helm install gpu-sim charts/gpu-lab-simulator -n gpu-lab-simulator \
  --set image.repository=ghcr.io/itdrills/gpu-lab-simulator/device-plugin
kubectl get node <sim-node> -o jsonpath='{.status.allocatable}'
kubectl create namespace gpu-sim-e2e
kubectl apply -f examples/workloads/gpu-test-pod.yaml
```

To use your own build, push it with `make image-push IMAGE=<registry>/gpu-lab-simulator/device-plugin`.

Without a registry, `make import-images IMPORT_IMAGES="<oci-archive>=<registry/repo:tag> ..."`
streams single-platform OCI archives over SSH into the sim node's containerd
(`k8s.io` namespace) and adds a `repo@digest` record so digest-pinned images
resolve with `imagePullPolicy: IfNotPresent`.

The guarded scripts (`make preflight|deploy-test|test-e2e|test-gate|cleanup-test`)
verify the API endpoint, cluster UID and node allowlist from a local
`.gpu-sim-target.env` (template: `scripts/target.env.example`) before any
change. See [docs/testing.md](docs/testing.md).

## Configuration

```yaml
resourceName: simulator.itdrills.com/gpu   # or nvidia.com/gpu, amd.com/gpu + compatibilityMode: true
devices:
  count: 8            # 1..64
  preset: h100-80gb   # or a100-80gb, a100-40gb, l40s, rtx-3090, rtx-3060, mi300x
  # model/memoryMiB override the preset (metadata only, nothing is reserved)
  idPrefix: sim-h100  # IDs: sim-h100-0..7, stable across restarts
```

Invalid configuration is rejected with a clear error
(`gpu-sim-device-plugin validate -config FILE`).

Compatibility mode is only for isolated test clusters without any real GPUs, vendor
device plugin or GPU Operator
([ADR 0002](docs/adr/0002-resource-names.md)).

## Upgrade

Helm installs the CRD from `crds/` only on the first install, never on
`helm upgrade`. Apply it explicitly before every upgrade. From 0.3.0 to 0.4.0 it adds the load
fields; without it the API server drops them. From 0.1.0 to 0.2.0 it is required, otherwise the plugin stays unregistered (fail-closed) and logs
`CRD gpusimnodes.simulator.itdrills.com is not installed`:

```bash
kubectl apply --server-side -f charts/gpu-lab-simulator/crds/
helm upgrade gpu-sim charts/gpu-lab-simulator -n gpu-lab-simulator --reset-then-reuse-values ...
```
`scripts/deploy.sh` does this automatically. Do not use plain `--reuse-values` from
0.1.0: the new `state` key would be missing. A 0.1.0 values file that sets
`model`/`memoryMiB` keeps them, but also set `preset: null` (or the
matching preset), otherwise H100 telemetry is shown.

## Uninstall

```bash
helm uninstall gpu-sim -n gpu-lab-simulator
kubectl delete namespace gpu-lab-simulator
# Optional: Helm never deletes CRDs. Remove the GPUSimNode CRD explicitly:
kubectl delete crd gpusimnodes.simulator.itdrills.com
```
GPUSimNode objects are owned by the DaemonSet and are garbage-collected on
uninstall. `scripts/cleanup.sh --purge-crd` deletes the CRD only if it carries
the project's `managed-by` label.
The kubelet marks the devices unhealthy when the plugin stops (allocatable
drops to 0 within seconds). After its grace period (observed: ~5 min on
Kubernetes v1.36) it sets capacity to 0. The resource name stays on the node
with value 0; this is upstream kubelet behaviour and harmless. Do not patch
node status manually.

A GPU pod created in the few seconds between plugin removal and the node status
update can be bound and then fail with `UnexpectedAdmissionError` (upstream
race). Recreate it after allocatable has dropped to 0.

## Related projects
This project teaches the Kubernetes side of GPU scheduling and failures with a
small, inspectable system. Other simulators fit other goals better:

- [fake-gpu-operator](https://github.com/run-ai/fake-gpu-operator): scheduler and
  scale tests, MIG, DRA, KWOK nodes, NUMA topology.
- [nvml-mock](https://github.com/NVIDIA/k8s-test-infra/tree/main/deployments/nvml-mock):
  real NVIDIA components (device plugin, `dcgm-exporter`, `nvidia-smi`) against
  a mock NVML library, including fault injection. Its Helm chart runs a privileged DaemonSet.

The optional metrics use the mock library of nvml-mock with the unmodified
`dcgm-exporter`; both images are pulled from their publishers. Reasons and non-goals: [ADR 0008](docs/adr/0008-scope-vs-existing-simulators.md).

## Security
See [SECURITY.md](SECURITY.md) and [ADR 0004](docs/adr/0004-deployment-and-security.md):
one narrow hostPath, not privileged, all capabilities dropped, no network
port, and in the default `state.mode=crd` only a namespaced Role for its own
GPUSimNode objects (no ClusterRole). `load.enabled=true` adds one read-only hostPath, the
kubelet's pod-resources socket, and writes the names of pods that hold a GPU into `GPUSimNode`.

## Courses
The simulator is free and works on its own, without an account or a course. If you want guided,
hands-on material on Kubernetes and GPU infrastructure, see the courses at
[itdrills.com](https://itdrills.com/).

## License
Apache-2.0, see [LICENSE](LICENSE). NVIDIA and AMD product names are trademarks of their owners; this
project is not affiliated with NVIDIA or AMD.
