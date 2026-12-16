#!/usr/bin/env bash
# Builds the gpu-sim CLI for macOS and Linux, packages the chart and writes
# checksums. Publishes nothing. Usage: scripts/release-assets.sh VERSION
set -euo pipefail
cd "$(dirname "$0")/.."
version="${1:-}"
[[ "$version" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] || { echo "usage: $0 X.Y.Z" >&2; exit 1; }
out=dist/release
rm -rf "$out"
mkdir -p "$out"
for target in darwin/arm64 darwin/amd64 linux/amd64 linux/arm64; do
  os="${target%/*}" arch="${target#*/}"
  CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" go build -trimpath \
    -ldflags "-s -w -X main.version=$version" -o "$out/gpu-sim-$os-$arch" ./cmd/gpu-sim
done
helm package charts/gpu-lab-simulator --destination "$out" >/dev/null
cd "$out"
if command -v sha256sum >/dev/null; then sha256sum -- * >SHA256SUMS; else shasum -a 256 -- * >SHA256SUMS; fi
ls -l
