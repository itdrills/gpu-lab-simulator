# ADR 0001: Kubernetes Device Plugin API v1beta1 via gRPC

Status: accepted (Phase 0) · Date: 2026-12-12

## Context
Simulated GPUs must appear to the real kubelet and scheduler exactly like
other extended resources, without hardware, drivers or CUDA.

## Decision
- Implement the kubelet Device Plugin API `v1beta1` using the official Go types
  from `k8s.io/kubelet/pkg/apis/deviceplugin/v1beta1` (pinned v0.37.4; the
  `v1beta1` API is the only version kubelets of all supported releases accept,
  `SupportedVersions = ["v1beta1"]`).
- Serve on our own Unix socket in the kubelet device-plugin directory, then
  call `Registration.Register` on `kubelet.sock`.
- Implement `GetDevicePluginOptions`, `ListAndWatch`, `Allocate`. Optional RPCs
  (`GetPreferredAllocation`, `PreStartContainer`) are not advertised.
- `Allocate` validates IDs and returns only environment variables
  (`SIM_GPU_IDS`, `SIM_GPU_COUNT`, `SIM_GPU_MODEL`, `SIM_GPU_MEMORY_MIB`,
  `SIM_GPU_RESOURCE_NAME`, `SIM_GPU_SIMULATED=true`). No device nodes, mounts or
  CDI devices. `NVIDIA_VISIBLE_DEVICES` is deliberately NOT set so that no
  NVIDIA container runtime hook can react to simulated devices.
- No own scheduling or bookkeeping: the kubelet assigns device IDs, the
  scheduler places pods.
- Re-registration: a watch loop (2 s) detects removal of our socket (kubelet
  restart deletes plugin sockets) or a new `kubelet.sock` inode, tears the
  server down and registers again. Failures retry with capped exponential
  backoff (1 s → 30 s); readiness is false while unregistered.

## Alternatives
- Dynamic Resource Allocation (DRA): version-dependent, more moving parts;
  backlog item for later evaluation.
- fsnotify-based watching: an extra dependency for little gain over polling a
  single directory every 2 s.

## Consequences
Works on any kubelet with the standard device manager. Health changes
(Phase 2) will be pushed via the open `ListAndWatch` stream.
