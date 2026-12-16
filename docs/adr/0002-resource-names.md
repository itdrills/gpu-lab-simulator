# ADR 0002: Resource names and NVIDIA compatibility mode

Status: accepted (Phase 0) · Date: 2026-12-12

## Decision
- Default extended resource: `simulator.itdrills.com/gpu` (configurable; the
  final public project domain must be confirmed before release).
- Compatibility mode advertises `nvidia.com/gpu`. It is only accepted when the
  inventory sets `compatibilityMode: true` *and* uses exactly
  `nvidia.com/gpu`; any other `nvidia.com/*` name is rejected.
- One plugin instance advertises exactly one resource name. Both names are
  never registered for the same simulated GPUs at the same time: `deploy.sh`
  refuses a mode switch while the release or the other resource's capacity
  still exists on the node.
- Before compatibility mode is used, `verify_no_nvidia` must find no NVIDIA
  device plugin, GPU Operator, NVIDIA CRDs/RuntimeClasses and no node already
  reporting `nvidia.com/gpu`. Otherwise M13 is reported BLOCKED, never forced.
- Node labels use the project domain: `simulator.itdrills.com/enabled=true`,
  `simulator.itdrills.com/model=h100`; optional taint
  `simulator.itdrills.com/gpu=true:NoSchedule`.

## Consequences
Unmodified workloads requesting `nvidia.com/gpu` can be scheduled in an
isolated lab, but will not get CUDA. That limitation is documented everywhere
the mode is mentioned.
