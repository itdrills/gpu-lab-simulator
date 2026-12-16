# ADR 0005: Fail-closed target verification for cluster operations

Status: accepted (Phase 0) · Date: 2026-12-12

## Decision
All cluster scripts source `scripts/lib.sh` and call `verify_target` first:
- dedicated kubeconfig (mode 600) from `.gpu-sim-target.env` (git-ignored,
  mode 600); `KUBECONFIG` from the environment is unset;
- API server URL must equal the approved value;
- `kube-system` namespace UID must equal the approved cluster identity;
- the cluster's node set must equal the approved allowlist exactly;
- only the target node may carry `simulator.itdrills.com/enabled=true`.
Any mismatch aborts before a mutating call. Cleanup only deletes namespaces
labelled `app.kubernetes.io/managed-by=gpu-lab-simulator[-e2e]` and the
project's own Helm release. M09 (kubelet restart) additionally requires
`GPU_SIM_APPROVE_KUBELET_RESTART=yes` and an SSH hostname check.
