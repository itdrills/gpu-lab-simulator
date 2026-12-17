# Security

## Reporting
Please use "Report a vulnerability" in the Security tab of this repository.
Do not open public issues for security bugs.

## Boundaries
- The device plugin needs write access to the kubelet device-plugin directory
  only. It runs as UID 0 (directory is root-owned) but **not privileged**, with
  all capabilities dropped, no privilege escalation, a read-only root
  filesystem and `RuntimeDefault` seccomp.
- Kubernetes API access only in `state.mode=crd` (default since 0.2.0): a
  namespaced Role limited to `gpusimnodes` (get/list/watch/create/update),
  `gpusimnodes/status` and `get pods` in the release namespace; never a
  ClusterRole ([ADR 0007](docs/adr/0007-state-crd.md)). `state.mode=none`
  keeps the MVP posture: no token, no RBAC. No network listener, no
  hostNetwork, no Docker/containerd socket.
- `load.enabled=true` (off by default) adds a **read-only** mount of the kubelet's
  pod-resources directory. The plugin learns from it which pod holds which simulated GPU and
  writes pod names into `GPUSimNode.status` ([ADR 0010](docs/adr/0010-load-simulation.md)).
- `metrics.enabled=true` adds an unprivileged exporter that listens on port 9400 (DCGM) or
  5000 (AMD) without authentication, like the originals. Restrict access with a NetworkPolicy.
- The plugin never mounts `/dev/nvidia*` or any device node and never sets
  `NVIDIA_VISIBLE_DEVICES`.
- Participant workloads stay unprivileged (PSA `restricted` in test namespaces).
- A dedicated simulation worker is not a complete security boundary inside a
  shared cluster. Untrusted cluster-admin users need separate clusters/VMs.
- Fault control goes only through the Kubernetes API (GPUSimNode spec), so
  authentication, RBAC authorization, CRD schema validation and the API audit
  log apply. There is no separate fault-control endpoint. The operator Role
  ships without a binding; grant it deliberately.
- Never commit kubeconfigs, join tokens, SSH keys or registry credentials;
  `.gitignore` excludes the local target definition and common secret files.
