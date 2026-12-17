# Changelog

## [0.4.0] - 2026-12-17
### Added
- Load simulation (`load.enabled`, off by default): profiles `training`, `inference` and `leak`
  act while a pod holds the GPU. Utilization, memory, power, clock and temperature change over
  time, differ per device, and an overheated GPU throttles (ADR 0010).
- `gpu-sim load set|clear`; `gpu-sim status` shows pod, load and clock when load is enabled.
- Simulated AMD Instinct MI300X (`preset: mi300x`), optional resource name `amd.com/gpu`, and
  an exporter with AMD metric names, alerts and a dashboard (ADR 0011).
- Alerts: a single node without GPU metrics, a GPU pod that fits on no node, no free GPU of a model.
- SM clock and memory utilization in DCGM metrics, dashboard and `gpu-sim-smi`
  (`clocks.sm`, `utilization.memory`).

### Changed
- Local cluster files moved from `course/` to `examples/kind/`; the cluster is now called
  `gpu-lab`, and `make test-course` is now `make test-quickstart`.

### Upgrade notes (0.3.0 → 0.4.0)
- Apply the CRD first: `kubectl apply --server-side -f charts/gpu-lab-simulator/crds/`,
  then `helm upgrade` with `--reset-then-reuse-values`.
- The example Prometheus configuration keeps one more metric, `kube_pod_status_unschedulable`.
  The new pod alerts need it.

## [0.3.0]
### Added
- Optional DCGM metrics (`metrics.enabled`): unmodified `dcgm-exporter` fed from
  `GPUSimNode` by an unprivileged bridge (ADR 0009), alert rules, Grafana dashboards.
- Quickstart for a local kind cluster with two GPU models (`docs/quickstart.md`).

### Fixed
- Status and fault changes could arrive up to 30 s late after an idle period
  (watch started at an outdated resourceVersion).

## [0.2.0] - not published
### Added
- Namespaced `GPUSimNode` CRD (`simulator.itdrills.com/v1alpha1`) as the shared,
  versioned state: spec = desired faults, status = observed devices (ADR 0007).
- Simulated faults: `unhealthy`, `overtemp` (95 °C), `mempressure` (95 % memory),
  `plugin-outage`. Health is updated via ListAndWatch, unhealthy devices are rejected
  in Allocate, and there is no eviction. Fail-closed start and persistence across restarts.
- Model presets (`h100-80gb`, `a100-80gb`, `a100-40gb`, `l40s`, `rtx-3090`,
  `rtx-3060`) and stable UUIDv5 device UUIDs (`SIM_GPU_UUIDS`).
- `gpu-sim` CLI (`list`, `status`, `fault inject|clear`; exit codes 0/1/2) and
  the `gpu-sim-smi` mock (`-L`, `--query-gpu`, CSV), both shipped in the image.
- Chart 0.2.0: `state.mode` (`crd` default, `none` = MVP posture), namespaced
  plugin Role, operator/viewer Roles without bindings, node identity env.
- `scripts/cleanup.sh --purge-crd` (labelled CRD only), examples for RBAC,
  ResourceQuota and gpu-sim-smi.

### Changed
- In `state.mode=crd` the plugin mounts a ServiceAccount token and uses a
  namespaced Role (previously no API access).
- Chart default is `preset: h100-80gb`. `SIM_GPU_MODEL` is now
  `NVIDIA H100 80GB HBM3` (was `NVIDIA H100`).
- `Allocate` rejects unhealthy device IDs (`FailedPrecondition`); the Allocate
  log line includes device UUIDs.

### Upgrade notes (0.1.0 → 0.2.0)
- Apply the CRD before `helm upgrade` (Helm never installs CRDs on upgrade):
  `kubectl apply --server-side -f charts/gpu-lab-simulator/crds/`. Without it
  the plugin stays unregistered and logs that the CRD is not installed.
- Use `--reset-then-reuse-values` (not `--reuse-values`); set `preset: null`
  if you keep custom `model`/`memoryMiB`.

## [0.1.0] - 2026-12-12 - not published
### Added
- Inventory schema with strict parsing and validation, deterministic IDs.
- Device plugin (Device Plugin API v1beta1): registration, ListAndWatch,
  Allocate (env vars only), re-registration with backoff, readiness file.
- `gpu-sim-device-plugin` binary with `run`, `validate`, `probe`, `version`.
- Helm chart (DaemonSet, ConfigMap, ServiceAccount, values schema).
- Guarded preflight/deploy/cleanup scripts, live E2E runner (M01–M11).
- CI workflow, ADRs 0001–0005.
- Registry-free image import into the simulator node (`scripts/import-images.sh`).
- Serialized live gate (`make test-gate`), offline script tests (`make test-scripts`).
- ADR 0006: narrowly tolerate unused RKE2 default `nvidia` RuntimeClasses.
- MVP test report (`docs/test-report.md`): M01–M13 PASS on a live RKE2 cluster.

### Fixed
- Guards and E2E checks treat a zeroed device-plugin resource (kubelet leaves
  `<resource>: 0` after plugin removal) as absent.
