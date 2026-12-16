# ADR 0008: Scope compared with fake-gpu-operator and nvml-mock

Status: accepted · Date: 2026-12-15

## Context
Other projects already simulate GPUs in Kubernetes. Before starting Phase 3 we
compared them with this project. The comparison is based on reading source and
documentation; a later spike ran nvml-mock (see "Spike result").

**Run:ai fake-gpu-operator** (commit `af4ff6d`, 2026-10-14). It targets scheduling and
scale: node pools, MIG resources, DRA, compute domains, KWOK nodes, NUMA
topology. In its default `fake` backend:
- The device plugin has a health channel, but nothing writes to it, and the code
  notes that there is no recovery from `Unhealthy`.
- It exports three DCGM-named metrics (utilization, framebuffer used and free).
- Its `nvidia-smi` prints a fixed view without `-L` or `--query-gpu`.

Its opt-in `mock` backend delegates to nvml-mock.

**NVIDIA nvml-mock** (`NVIDIA/k8s-test-infra`, v0.9.0, 2026-12-09). It provides a mock
`libnvidia-ml.so`, so the real device plugin, `dcgm-exporter` and `nvidia-smi` run
against simulated GPUs. It **does** support fault injection: ECC errors, lost
GPU, Xid events, and temperature/power/memory overrides at runtime
(`nvml-mock-ctl`). It also has a Prometheus/Grafana demo with fault triggers. It
runs a privileged DaemonSet and writes driver files to host paths.

## Decision
- This project stays independent. fake-gpu-operator is **not** used as a
  dependency or base, and no code is copied from either project.
- The focus is teaching the Kubernetes side of GPU failures with a small,
  inspectable system:
  - faults are desired state in a namespaced API object, so they are covered by
    RBAC, the audit log and `kubectl`, and they survive plugin restarts;
  - the full cycle fault → allocatable drops → recovery is covered by live tests;
  - no privileged container, no driver files on the host;
  - simulated devices are named as such by default.
- Non-goals: KWOK scale simulation, NUMA topology, compute domains, NVML or driver
  emulation.
- Phase 5 is reduced, see [ROADMAP.md](../../ROADMAP.md).

## Consequences
- Fault injection and GPU fault metrics are **not** unique to this project. Public
  documentation must not claim that they are.
- Learners who need real NVIDIA components (`dcgm-exporter`, DCGM metric names, GPU
  Operator) are better served by nvml-mock. README says so.
- Phase 3 must be re-scoped before it starts: decide between own `gpu_sim_*` metrics
  and nvml-mock with the real `dcgm-exporter` for the monitoring course. Own metrics
  only pay off if they add alert rules with tests and scenarios tied to `GPUSimNode`.
- The comparison ages quickly, as both projects are active. Re-check it before a
  public release.

## Not a difference
The plugin needs a hostPath to the kubelet device-plugin directory and runs as
root. Its namespace therefore also needs Pod Security level `privileged`, as
fake-gpu-operator's does.

## Spike result: nvml-mock with dcgm-exporter (2026-12-15)
One pod on the sim node, without the nvml-mock chart: an init container copied the
mock library (v0.9.0) into an `emptyDir`, and the unmodified `dcgm-exporter` 4.10.0
loaded it. The namespace enforced Pod Security `restricted`: non-root, no hostPath,
no capabilities. The chart itself was avoided because its defaults reconfigure and
restart containerd, load RDMA modules and tolerate every node.

| Check | Result |
|---|---|
| Baseline | 8 H100, 19 `DCGM_FI_DEV_*` metrics, values vary over time |
| Pin GPU 0 to 90 °C | visible after 16 s, GPU 1 unaffected; normal again after reset (not yet after 12 s) |
| Xid 48 on GPU 3 | `DCGM_FI_DEV_XID_ERROR` after 16 s; stays latched after recovery until the exporter restarts |
| GPU 5 `fallen_off_bus` + Xid 79 | GPU 5 temperature series disappears; Xid 79 **not** seen within 75 s; GPU back without restart within about 2 min of clearing |

Correction (2026-12-16): the interval setting of this spike used a wrong variable name, so the
exporter sampled every 30 s instead of the intended 5 s. The delays above are sampling delays.
ADR 0009 has the repeated measurement.

Not tested: Prometheus scrape, alert rules, pod attribution, `nvidia.com/gpu`
allocation. The spike has no link to scheduling: a fault in nvml-mock does not change
allocatable, and a `GPUSimNode` fault does not change DCGM metrics.

Evidence: `evidence/raw/nvml-spike-20261215T210531Z` (local only).
