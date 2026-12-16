#!/usr/bin/env bash
# Import locally built single-platform OCI archives into the containerd image
# store of the approved simulator node (no registry). Touches only
# GPU_SIM_SSH_TARGET, which must report the hostname GPU_SIM_TARGET_NODE.
#
# Usage: scripts/import-images.sh <archive>=<repo:tag> [...]
#   e.g. dist/busybox.oci.tar=docker.io/library/busybox:1.36.1
#
# Besides <repo:tag>, a <repo>@<manifest-digest> record is created so the CRI
# reports a RepoDigest and digest-pinned pod images resolve locally
# (imagePullPolicy IfNotPresent, nothing is pulled).
set -euo pipefail
# shellcheck source=scripts/lib.sh
source "$(dirname "$0")/lib.sh"

[[ $# -ge 1 ]] || die "usage: $0 <archive>=<repo:tag>..."
require_tools skopeo shasum jq
load_target
verify_target
[[ -n "${GPU_SIM_SSH_TARGET:-}" ]] || die "GPU_SIM_SSH_TARGET is not set"

remote_host=$(sim_ssh hostname)
[[ "$remote_host" == "$GPU_SIM_TARGET_NODE" ]] ||
  die "SSH target reports hostname '$remote_host', expected '$GPU_SIM_TARGET_NODE'"

CTR='sudo -n /var/lib/rancher/rke2/bin/ctr --address /run/k3s/containerd/containerd.sock -n k8s.io'
CRICTL='sudo -n /var/lib/rancher/rke2/bin/crictl --runtime-endpoint unix:///run/k3s/containerd/containerd.sock'
ref_re='^[a-z0-9.-]+(:[0-9]+)?/[a-z0-9._/-]+:[A-Za-z0-9._-]+$'

for spec in "$@"; do
  archive=${spec%%=*}
  ref=${spec#*=}
  [[ "$archive" != "$spec" && -f "$archive" ]] || die "bad spec or missing archive: $spec"
  [[ "$ref" =~ $ref_re ]] || die "reference must be fully qualified <registry>/<repo>:<tag>: $ref"
  repo=${ref%:*}

  media=$(skopeo inspect --raw "oci-archive:$archive" | jq -r '.mediaType // empty')
  [[ "$media" == "application/vnd.oci.image.manifest.v1+json" ]] ||
    die "$archive must contain a single-platform image manifest (got '${media:-unknown}')"
  digest="sha256:$(skopeo inspect --raw "oci-archive:$archive" | shasum -a 256 | cut -d' ' -f1)"

  log INFO "importing $archive as $ref ($digest) on $GPU_SIM_TARGET_NODE"
  # Streamed via stdin; nothing besides the image store is written on the VM.
  # shellcheck disable=SC2029 # remote command is intentionally built locally
  sim_ssh "$CTR images import --platform linux/amd64 -" <"$archive" >/dev/null
  # shellcheck disable=SC2029
  sim_ssh "$CTR images tag --force '$ref' '$repo@$digest'" >/dev/null
  # shellcheck disable=SC2029
  sim_ssh "$CRICTL inspecti '$repo@$digest'" 2>/dev/null | jq -e --arg d "$repo@$digest" \
    '.status.repoDigests | index($d) != null' >/dev/null ||
    die "CRI does not resolve $repo@$digest after import"
  log INFO "OK  $ref and $repo@$digest resolvable by the CRI"
done
