# ADR 0004: Deployment, mounts and security boundaries

Status: accepted (Phase 0) · Date: 2026-12-12

## Decision
- Helm chart with a DaemonSet that runs only on nodes matching a non-empty
  `nodeSelector` (`simulator.itdrills.com/enabled=true`), tolerating the
  simulation taint. Template and schema refuse an empty selector.
- Single host mount: the kubelet device-plugin directory (hostPath
  `type: Directory`, default `/var/lib/kubelet/device-plugins`, to be verified
  on RKE2 before installation). No Docker socket, no hostNetwork/PID/IPC.
- Container runs as UID 0 because the directory is root-owned (0755), but is
  **not privileged**: all capabilities dropped, no privilege escalation,
  read-only root filesystem, `RuntimeDefault` seccomp. Root without
  `CAP_DAC_OVERRIDE` can still write to a directory it owns.
- No Kubernetes API access: ServiceAccount without token, no Role/ClusterRole.
  (Superseded for the default `state.mode=crd` by [ADR 0007](0007-state-crd.md):
  namespaced Role only; `state.mode=none` keeps this posture.)
- Readiness via exec probe (`probe -ready-file`) on a memory emptyDir; no port
  is opened at all in the MVP.
- Image `FROM scratch` with a static binary; builder pinned by digest.
- Infrastructure namespace `gpu-lab-simulator` uses PSA `privileged` (needed
  for hostPath) with `warn=baseline`. Participant/test namespaces use PSA
  `restricted`; test pods run as UID 65534 with all capabilities dropped.

## Consequences
The plugin can only affect the device-plugin directory on dedicated nodes. A
dedicated worker is still not a full security boundary inside the cluster.
