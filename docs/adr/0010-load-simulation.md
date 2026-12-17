# ADR 0010: Simulated load

Status: accepted · Date: 2026-12-17

## Context
Up to 0.3.0 every GPU was idle. Dashboards stayed flat, and questions such as "is this GPU used
or only reserved?" could not be practised.

## Decision
- The desired load is part of `GPUSimNode.spec.loads` (device and profile), like faults. The
  plugin computes the values and writes them to `status`. CLI, DCGM and AMD metrics read `status`.
- A profile acts **only while a pod holds the device**. The plugin asks the kubelet through its
  pod-resources API. A reserved but unused GPU (no profile) stays idle.
- Values are a deterministic function of device, pod start and time, with small variations.
  Temperature follows power slowly. Single devices are up to 4 °C warmer or cooler.
- A device with the `OverTemperature` fault lowers its clock: utilization stays high, clock and
  power drop. This is how throttling looks on real GPUs, and why utilization alone is misleading.
- Off by default. The interval is 10 s, so load causes one status write per node and interval.

## Consequences
- A second, **read-only** hostPath (`/var/lib/kubelet/pod-resources`), only with
  `load.enabled=true`. The API lists devices of all pods on the node; the plugin keeps only its own.
- Names and namespaces of pods that hold a GPU appear in `GPUSimNode.status`. Whoever may read
  these objects sees them.
- The model is made up. It does not measure containers and is no basis for capacity planning.
- Clock values per model are approximate figures from public specifications and nvml-mock profiles.
