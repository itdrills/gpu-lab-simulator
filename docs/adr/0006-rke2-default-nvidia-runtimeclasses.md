# ADR 0006: Tolerate RKE2 default `nvidia` RuntimeClasses in the compatibility-mode guard

- Status: accepted (2026-12-12)
- Context: M13 (`nvidia.com/gpu` compatibility mode), guard `verify_no_nvidia` in `scripts/lib.sh`

## Context

Before the plugin is deployed with `resourceName: nvidia.com/gpu`, the guard must make sure no
real NVIDIA stack could advertise or consume the same resource. Otherwise simulated and real
GPUs could be confused.

The guard originally blocked on *any* RuntimeClass containing `nvidia`. Every RKE2 installation,
however, ships the Helm release `rke2-runtimeclasses` (namespace `kube-system`), which creates the
RuntimeClasses `crun`, `nvidia` and `nvidia-experimental`. A RuntimeClass only names a containerd
handler. It advertises no resources and has no effect on scheduling for `nvidia.com/gpu`. On a node
without the matching handler, a pod using it fails with "handler not found".

On the test cluster (2026-12-12) no pod uses any RuntimeClass, the sim node's containerd only has
`runc`, and there is no `nvidia-container-runtime`. With the original rule, M13 could never run on
a stock RKE2 cluster.

## Decision

A RuntimeClass whose name or handler mentions `nvidia` produces a **warning** only if **all** of
these hold:

1. its name is `nvidia` or `nvidia-experimental`,
2. `handler` equals its name,
3. annotation `meta.helm.sh/release-name` is `rke2-runtimeclasses`,
4. annotation `meta.helm.sh/release-namespace` is `kube-system`,
5. no pod in the cluster references it via `runtimeClassName`.

Any other such RuntimeClass still **blocks**. All other checks remain hard blockers and are
unchanged: NVIDIA/GPU-operator DaemonSets and Deployments, NVIDIA CRDs, and any node that already
reports `nvidia.com/gpu`.

The classification is a pure function (`classify_nvidia_runtimeclasses`) covered by offline tests
in `tests/scripts/run.sh` (`make test-scripts`, part of `make ci`).

## Alternatives considered

- Keep the blocker: M13 permanently BLOCKED on stock RKE2. Rejected.
- Downgrade every `nvidia` RuntimeClass to a warning: a GPU Operator-created RuntimeClass would
  slip through. Rejected.
- Delete the RuntimeClasses: a cluster-wide change outside our scope, which the RKE2 Helm controller
  would revert anyway. Rejected.

## Consequences

- M13 can run on stock RKE2. The tolerated RuntimeClasses are logged as `WARN` and recorded in the
  test evidence.
- Residual risk: an NVIDIA stack installed so that it reuses only the RKE2 default RuntimeClasses,
  without DaemonSets, Deployments, CRDs or `nvidia.com/gpu` capacity, would not be detected. We
  consider this acceptable for a dedicated test cluster. Operators of shared clusters should review
  the warnings.
