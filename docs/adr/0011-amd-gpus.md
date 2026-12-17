# ADR 0011: Simulated AMD GPUs

Status: accepted · Date: 2026-12-17

## Context
Mixed clusters need a second vendor. The plugin itself is vendor neutral; metrics are not. For
NVIDIA the unmodified `dcgm-exporter` runs on a mock library (ADR 0009). AMD's Device Metrics
Exporter needs AMD's own libraries, and no mock was found that could follow `GPUSimNode`.

## Decision
- Preset `mi300x`. Presets starting with `mi` select the AMD exporter; a unit test keeps chart
  and Go code in step.
- A small own exporter, `gpu-sim-amd-exporter`, serves `GPUSimNode.status` under the names of AMD's
  exporter 1.5.4 (`gpu_gfx_activity`, `gpu_used_vram`, ...) on its port 5000. This is an exception to
  ADR 0009, which avoids own exporters.
- Help texts start with `SIMULATED:`. The label `simulated="true"` is added while scraping, as for DCGM.
- `amd.com/gpu` only with `compatibilityMode: true`, under the same rules as `nvidia.com/gpu`.

## Consequences
- Only eight metrics and the most important labels exist. Dashboards made for AMD's exporter may
  need more.
- `gpu_health` is 1 for healthy and 0 for unhealthy. AMD documents it only as a "computed GPU
  health flag", so this meaning is an assumption.
- AMD's exporter itself is not tested by this project, unlike `dcgm-exporter`.
- Memory is passed on in MiB, while AMD documents MB.
