#!/usr/bin/env bash
# Temporary Prometheus and Grafana for the simulated GPUs, in an own namespace
# on the simulation node. Does not touch existing monitoring; it only reads the
# metrics of an existing kube-state-metrics.
# A NetworkPolicy there can block that; SimGPUNotAllocatable, SimGPUShortage and
# the scheduler panels then stay empty.
#   --with-ksm  run an own kube-state-metrics instead. Needs a temporary
#               ClusterRole (list/watch nodes and pods); "down" removes it.
# Usage: scripts/monitoring.sh up [--with-ksm] | down
# shellcheck source=scripts/lib.sh
source "$(dirname "$0")/lib.sh"
require_tools kubectl yq
action="${1:-}"
[[ "$action" == "up" || "$action" == "down" ]] || die "usage: $0 up [--with-ksm] | down"
[[ -z "${2:-}" || "$1 $2" == "up --with-ksm" ]] || die "unexpected argument: $2"
with_ksm="${2:-}"
load_target
verify_target
NS="${GPU_SIM_MONITORING_NAMESPACE:-gpu-sim-monitoring}"
[[ -z "$with_ksm" ]] || GPU_SIM_KSM_TARGET="kube-state-metrics.$NS.svc:8080"
KSM_TARGET="${GPU_SIM_KSM_TARGET:-kube-prometheus-stack-kube-state-metrics.monitoring.svc:8080}"
owner="$(k get namespace "$NS" --ignore-not-found -o jsonpath='{.metadata.labels.app\.kubernetes\.io/managed-by}')"
exists="$(k get namespace "$NS" --ignore-not-found -o name)"
[[ -z "$exists" || "$owner" == "gpu-lab-simulator" ]] || die "namespace $NS is not ours, refusing"

if [[ "$action" == "down" ]]; then
  k delete clusterrolebinding,clusterrole -l app.kubernetes.io/part-of=gpu-sim-monitoring --ignore-not-found
  [[ -n "$exists" ]] || { info "namespace $NS does not exist"; exit 0; }
  k delete namespace "$NS" --wait=false
  for _ in $(seq 1 40); do
    [[ -z "$(k get namespace "$NS" --ignore-not-found -o name)" ]] && { info "namespace $NS deleted"; exit 0; }
    sleep 3
  done
  die "namespace $NS still exists after 120s"
fi

verify_target_node
src="$REPO_ROOT/examples/monitoring"
files="$REPO_ROOT/charts/gpu-lab-simulator/files"
apply_cm() { k -n "$NS" create configmap "$@" --dry-run=client -o yaml | k apply -f - >/dev/null; }
[[ -n "$exists" ]] || k create namespace "$NS" >/dev/null
k label namespace "$NS" --overwrite app.kubernetes.io/managed-by=gpu-lab-simulator \
  pod-security.kubernetes.io/enforce=restricted >/dev/null
prom="$(sed -e "s|@EXPORTER_HOST@|$GPU_SIM_RELEASE-dcgm-exporter.$GPU_SIM_NAMESPACE.svc|" \
  -e "s|@KSM_TARGET@|$KSM_TARGET|" "$src/prometheus-config.yml")"
apply_cm prometheus --from-literal=prometheus.yml="$prom" --from-file="$files/alerts.yaml"
apply_cm grafana-provisioning --from-file="$src/grafana"
apply_cm grafana-dashboards --from-file="$files/dashboards"
k -n "$NS" apply -f "$src/prometheus.yaml" -f "$src/grafana.yaml" >/dev/null
deployments=(prometheus grafana)
if [[ -n "$with_ksm" ]]; then
  sed -e "s|\"gpu-sim-monitoring\"|\"$NS\"|" -e "s|\"gpu-sim-monitoring-ksm\"|\"$NS-ksm\"|" "$src/kube-state-metrics.yaml" | yq 'explode(.)' | k apply -f - >/dev/null
  deployments=(kube-state-metrics "${deployments[@]}")
fi
for d in "${deployments[@]}"; do
  kubectl --kubeconfig "$GPU_SIM_KUBECONFIG" --context "$GPU_SIM_CONTEXT" -n "$NS" rollout status "deployment/$d" --timeout=180s
done
info "Grafana:    kubectl -n $NS port-forward svc/grafana 3000, then http://localhost:3000/d/gpu-sim-fleet"
info "Prometheus: kubectl -n $NS port-forward svc/prometheus 9090, then http://localhost:9090/alerts"
