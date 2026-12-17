# gpu-lab-simulator. Cluster targets read .gpu-sim-target.env and refuse to
# run unless endpoint, cluster UID and node allowlist match (scripts/lib.sh).
SHELL := /usr/bin/env bash
.SHELLFLAGS := -euo pipefail -c

VERSION        ?= 0.4.0
IMAGE          ?= gpu-lab-simulator/device-plugin
PLATFORMS      ?= linux/amd64,linux/arm64
CONTAINER_TOOL ?= docker
MODE           ?= native
GOLANGCI_LINT  := go run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.16.0
GOVULNCHECK    := go run golang.org/x/vuln/cmd/govulncheck@v1.11.0

.PHONY: all ci build fmt fmt-check vet lint test test-race test-contract test-rules monitoring-up monitoring-down test-phase3 test-quickstart helm-lint shellcheck test-scripts vuln \
        image image-push sbom scan preflight deploy-test join-sim-node import-images test-e2e test-phase2 test-m09 test-gate cleanup-test

all: ci

ci: fmt-check vet lint test-race build helm-lint shellcheck test-scripts vuln

build:
	CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=$(VERSION)" -o bin/gpu-sim-device-plugin ./cmd/device-plugin
	CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=$(VERSION)" -o bin/gpu-sim ./cmd/gpu-sim
	CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=$(VERSION)" -o bin/gpu-sim-smi ./cmd/gpu-sim-smi
	CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=$(VERSION)" -o bin/gpu-sim-dcgm-bridge ./cmd/dcgm-bridge
	CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=$(VERSION)" -o bin/gpu-sim-amd-exporter ./cmd/amd-exporter

fmt:
	gofmt -w cmd internal

fmt-check:
	@test -z "$$(gofmt -l cmd internal)" || { gofmt -l cmd internal; echo "run make fmt"; exit 1; }

vet:
	go vet ./...

lint:
	$(GOLANGCI_LINT) run ./...

test:
	go test -count=1 ./...

test-race:
	go test -race -count=1 ./...

# Bridge output against the real nvml-mock and dcgm-exporter images (needs docker).
test-contract:
	tests/contract/dcgm.sh

# Alert rules: promtool check and unit tests (needs docker).
test-rules:
	tests/rules/run.sh

helm-lint:
	tests/helm/run.sh

shellcheck:
	shellcheck -x -P SCRIPTDIR scripts/*.sh tests/e2e/*.sh tests/helm/run.sh tests/scripts/run.sh tests/contract/*.sh tests/rules/*.sh

test-scripts:
	tests/scripts/run.sh

vuln:
	$(GOVULNCHECK) ./...

image:
	$(CONTAINER_TOOL) buildx build --platform $(PLATFORMS) --build-arg VERSION=$(VERSION) -t $(IMAGE):$(VERSION) .

image-push:
	$(CONTAINER_TOOL) buildx build --platform $(PLATFORMS) --build-arg VERSION=$(VERSION) -t $(IMAGE):$(VERSION) --push .

sbom:
	mkdir -p dist
	syft $(IMAGE):$(VERSION) -o spdx-json=dist/sbom.spdx.json

scan:
	trivy image --exit-code 1 --severity HIGH,CRITICAL $(IMAGE):$(VERSION)

# ---- cluster targets (all guarded by scripts/lib.sh verify_target) ----
preflight:
	scripts/preflight.sh $(PREFLIGHT_ARGS)

deploy-test:
	scripts/deploy.sh $(MODE)

test-e2e:
	tests/e2e/run.sh $(MODE)

# Live Phase 2 tests (P2-01..P2-13, native). Ends with uninstall + --purge-crd.
test-phase2:
	tests/e2e/phase2.sh

# Live Phase 3 tests (P3-01..P3-10): DCGM metrics, alerts, dashboards. Ends with uninstall.
test-phase3:
	tests/e2e/phase3.sh

# Runs the commands of docs/quickstart.md in a local kind cluster (needs docker, kind).
test-quickstart:
	tests/e2e/quickstart.sh

# Temporary Prometheus and Grafana in an own namespace (existing monitoring untouched).
monitoring-up:
	scripts/monitoring.sh up

monitoring-down:
	scripts/monitoring.sh down

# Full serialized live gate (native, M09, nvidia, Phase 2). Needs a clean tree and
# GPU_SIM_APPROVE_KUBELET_RESTART=yes.
test-gate:
	tests/e2e/gate.sh

join-sim-node:
	scripts/join-sim-node.sh $(JOIN_ARGS)

# Import local OCI archives into the sim node's containerd (no registry).
# IMPORT_IMAGES = <archive>=<registry/repo:tag> ...
import-images:
	scripts/import-images.sh $(IMPORT_IMAGES)

test-m09:
	tests/e2e/m09-kubelet-restart.sh

cleanup-test:
	scripts/cleanup.sh
