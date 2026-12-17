# Quickstart on your own machine

A local kind cluster with simulated GPUs, Prometheus and Grafana. No GPU needed.

Needs Docker, `kind` 0.33 or newer, `kubectl`, `helm` 4, `git`, `curl` and about 10 GB of disk space.
Tested on a Mac with Apple silicon and on Linux (amd64), with at least 4 CPUs and 6 GB RAM for Docker.

```sh
git clone https://github.com/itdrills/gpu-lab-simulator.git
cd gpu-lab-simulator
```

## 1. CLI

Use the file for your machine: `darwin-arm64`, `darwin-amd64`, `linux-amd64` or `linux-arm64`.

```bash
curl -fL --create-dirs -o bin/gpu-sim https://github.com/itdrills/gpu-lab-simulator/releases/download/v0.4.0/gpu-sim-darwin-arm64
chmod +x bin/gpu-sim
export PATH="$PWD/bin:$PATH"
```

## 2. Cluster

```bash
kind create cluster --config examples/kind/cluster.yaml
kubectl wait --for=condition=Ready node --all --timeout=3m
```

## 3. Simulator with 8 H100

```bash
helm install gpu-sim charts/gpu-lab-simulator -n gpu-lab-simulator --create-namespace -f examples/kind/h100.yaml
kubectl -n gpu-lab-simulator rollout status daemonset/gpu-sim-device-plugin --timeout=10m
kubectl -n gpu-lab-simulator rollout status daemonset/gpu-sim-dcgm-exporter --timeout=10m
```

## 4. Monitoring

Wait for each component before starting the next one; small machines stall otherwise.

```bash
kubectl create namespace gpu-sim-monitoring
kubectl -n gpu-sim-monitoring create configmap prometheus --from-file=examples/kind/prometheus.yml --from-file=charts/gpu-lab-simulator/files/alerts.yaml
kubectl -n gpu-sim-monitoring create configmap grafana-provisioning --from-file=examples/monitoring/grafana
kubectl -n gpu-sim-monitoring create configmap grafana-dashboards --from-file=charts/gpu-lab-simulator/files/dashboards
kubectl -n gpu-sim-monitoring apply -f examples/monitoring/kube-state-metrics.yaml
kubectl -n gpu-sim-monitoring rollout status deployment/kube-state-metrics --timeout=10m
kubectl -n gpu-sim-monitoring apply -f examples/monitoring/prometheus.yaml
kubectl -n gpu-sim-monitoring rollout status deployment/prometheus --timeout=10m
kubectl -n gpu-sim-monitoring apply -f examples/monitoring/grafana.yaml
kubectl -n gpu-sim-monitoring rollout status deployment/grafana --timeout=10m
```

## 5. Check

```bash
gpu-sim -n gpu-lab-simulator list
```

Grafana at <http://localhost:3000/d/gpu-sim-fleet>, no login:

```bash
kubectl -n gpu-sim-monitoring port-forward svc/grafana 3000
```

## Simulated load

Load acts only while a pod holds the GPU, as on real hardware:

```bash
gpu-sim -n gpu-lab-simulator load set --node gpu-lab-worker --all --profile training
kubectl create namespace gpu-sim-e2e
kubectl apply -f examples/workloads/gpu-test-pod.yaml
gpu-sim -n gpu-lab-simulator status gpu-lab-worker
```

After about 10 seconds one GPU shows the pod, its utilization, memory, power, clock and a
rising temperature. The values come from a simple model, not from a computation.

## Optional: 2 RTX 3060 on the second worker

```bash
helm install gpu-sim-rtx charts/gpu-lab-simulator -n gpu-lab-simulator -f examples/kind/rtx-3060.yaml
```

To simulate 4 AMD MI300X there instead, remove the RTX 3060 first:

```bash
helm uninstall gpu-sim-rtx -n gpu-lab-simulator
helm install gpu-sim-amd charts/gpu-lab-simulator -n gpu-lab-simulator -f examples/kind/mi300x.yaml
```

Faults and all CLI commands: [cli.md](cli.md).

## Remove

```bash
kind delete cluster --name gpu-lab
```
