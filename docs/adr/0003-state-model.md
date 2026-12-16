# ADR 0003: MVP state model and device IDs

Status: accepted (Phase 0), partially superseded by [ADR 0007](0007-state-crd.md) (runtime state, health, UUIDs) · Date: 2026-12-12

## Decision
- The inventory file (YAML, strict parsing, unknown fields rejected) is the
  single source of truth in the MVP. There is no persisted runtime state.
- Device IDs are deterministic: `<idPrefix>-<index>` (e.g. `sim-h100-0` …
  `sim-h100-7`). The same config always yields the same IDs, so IDs are stable
  across plugin restarts and kubelet re-registration.
- IDs are unique per node, which is what the kubelet requires. Fleet-wide
  UUID-like IDs are a Phase 2 item.
- All devices are `Healthy` in the MVP. Health changes, a shared versioned state
  service and the CLI/exporter that read it are Phase 2/3.
- Invalid configuration is a hard error (exit 1, structured log
  `rejecting configuration`), never a silent default. The Helm values schema
  rejects obvious errors earlier; the binary performs the authoritative
  validation.
- VRAM (`memoryMiB`) is metadata only. Nothing is reserved on the host and the
  scheduler only counts integer devices.
