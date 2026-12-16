# ADR 0007: Shared state in a namespaced GPUSimNode CRD

Status: accepted (Phase 2) · Date: 2026-12-12 · Supersedes parts of ADR 0003 and 0004

## Context
Phase 2 needs simulated health changes (faults), a CLI that shows the same
state as the plugin, and persistence across plugin restarts. The state must be
versioned, safe under concurrent writers and auditable, and it must not need a
new network endpoint (fault control is never exposed publicly).

## Decision
- **Store:** one `GPUSimNode` (`simulator.itdrills.com/v1alpha1`, namespaced)
  per simulation node, named after the node, in the release namespace. The
  state lives in etcd, so it survives plugin restarts, upgrades and node reboots.
- **Split ownership:** `spec` (desired faults, `pluginOutage`) is written by
  people via the API (`gpu-sim`, `kubectl`). `status` (devices with UUID,
  health, telemetry, `observedGeneration`, `pluginState`, conditions) is written
  only by the plugin, through the `status` subresource.
- **Fail-closed start:** the plugin registers with the kubelet only after it has
  read the object once and applied the computed health. It never advertises a
  faulted device as healthy after a restart. While the API is unreachable it
  stays unregistered and retries every 2 s.
- **Concurrency:** all writes use optimistic concurrency (`resourceVersion`)
  with `RetryOnConflict`. Fault entries are a list-map keyed by
  `(device, type)`. Inject and clear are idempotent; a no-op does not write and
  does not bump `generation`.
- **Health semantics:** `unhealthy` and `overtemp` (95 °C) make the device
  unhealthy in `ListAndWatch`, so the kubelet stops assigning it, and `Allocate`
  rejects it. `mempressure` stays healthy (95 % memory shown). `pluginOutage`
  closes the gRPC server and removes the socket, so allocatable drops to 0.
  **No eviction:** running pods keep their devices. This mirrors kubelet
  behaviour and keeps the simulator from deleting workloads.
- **Validation:** the CRD schema enforces types, patterns, lengths and
  `maxItems: 64`. Faults that name a non-existent device are ignored by the plugin
  and reported as condition `InvalidFault=True/UnknownDevice`. The CLI rejects
  them up front with exit code 2.
- **Lifecycle:** the object carries an ownerReference to the plugin
  DaemonSet, so `helm uninstall` garbage-collects it. The CRD lives in the
  chart's `crds/` directory (installed once, never upgraded or deleted by Helm;
`scripts/deploy.sh` applies it server-side before every upgrade, and a missing CRD
is logged explicitly). The plugin
  watches its object, resyncs every 30 s and re-creates the object if it was
  deleted.
- **Stable IDs:** kubelet device IDs stay `sim-h100-N`. Each device also gets a
  UUIDv5 `GPU-…` derived from node name, ID prefix and index, exposed in status,
  in `SIM_GPU_UUIDS` and by `gpu-sim-smi`.

## Consequences
- In the default `state.mode=crd` the plugin now **needs a ServiceAccount
  token and API access**: a namespaced Role (gpusimnodes get/list/watch/create/
  update, gpusimnodes/status get/update/patch, pods get). There is still no
  ClusterRole, no network listener and no new host access. `state.mode=none`
  restores the MVP posture (no token, static healthy devices).
- Access to faults is ordinary Kubernetes RBAC: the chart ships
  `<release>-operator` and `<release>-viewer` Roles **without bindings**. All
  changes appear in the API audit log.
- `status.pluginState` is observed: `Starting` until the kubelet registration
  succeeded, `Serving` while registered, `Outage` while `pluginOutage` is set.
- If the API server is unavailable, running devices keep their last health.
  A restarting plugin stays unregistered until it can read the state. This is a
  deliberate availability-for-correctness trade.
- Removing the CRD (`scripts/cleanup.sh --purge-crd`) deletes every
  GPUSimNode object. It is opt-in and limited to the labelled CRD.

## Alternatives rejected
- ConfigMap per node: no status subresource, no schema validation, and status
  writes would conflict with spec writes.
- A private HTTP fault API in the plugin: a new endpoint to secure and audit,
  and its state would be lost on restart.
- Cluster-scoped CRD: it needs cluster-wide RBAC, which conflicts with
  "only manage own namespaces".
