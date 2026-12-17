# syntax=docker/dockerfile:1
# Builder pinned by digest (golang:1.27.5-alpine, multi-arch index).
FROM --platform=$BUILDPLATFORM golang:1.27.5-alpine@sha256:116c17d8c68fa18fe4d06e6701246279c4640780f2b45d91282fa33b3bc8e3b1 AS build
ARG TARGETOS
ARG TARGETARCH
ARG VERSION=dev
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download && go mod verify
COPY cmd/ cmd/
COPY api/ api/
COPY internal/ internal/
RUN for c in device-plugin:gpu-sim-device-plugin gpu-sim:gpu-sim gpu-sim-smi:gpu-sim-smi dcgm-bridge:gpu-sim-dcgm-bridge amd-exporter:gpu-sim-amd-exporter; do \
      CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
      go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" \
      -o /out/${c#*:} ./cmd/${c%%:*} || exit 1; \
    done

# Only the CLI, for the workstation:
# docker build --target cli --platform local --output bin .
FROM scratch AS cli
COPY --from=build /out/gpu-sim /

# Empty base image: no shell, no package manager, nothing to patch.
FROM scratch
LABEL org.opencontainers.image.title="gpu-lab-simulator-device-plugin" \
      org.opencontainers.image.description="Kubernetes device plugin advertising SIMULATED GPUs (no CUDA, no hardware)" \
      org.opencontainers.image.licenses="Apache-2.0"
# The CLI (gpu-sim) and the smi mock (gpu-sim-smi) ship in the same image so a
# lab can run them with kubectl exec/run; neither needs root. The bridge
# (gpu-sim-dcgm-bridge) and the AMD exporter serve the optional metrics, also without root.
COPY --from=build /out/gpu-sim-device-plugin /out/gpu-sim /out/gpu-sim-smi /out/gpu-sim-dcgm-bridge /out/gpu-sim-amd-exporter /
# Runs as root only because the kubelet device-plugin directory is root-owned;
# the Helm chart drops all capabilities and uses a read-only root filesystem.
USER 0:0
ENTRYPOINT ["/gpu-sim-device-plugin"]
CMD ["run"]
