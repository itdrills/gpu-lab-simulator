#!/usr/bin/env bash
# Offline Helm chart tests: lint, render, schema validation and guardrails.
# shellcheck disable=SC2015 # pass() only echoes and cannot fail
set -euo pipefail
cd "$(dirname "$0")/../.."
chart=charts/gpu-lab-simulator
fail=0
pass() { echo "PASS $*"; }
bad()  { echo "FAIL $*"; fail=1; }
render() { helm template t "$chart" -n gpu-lab-simulator --set image.repository=registry.example/gls "$@"; }

helm lint --strict "$chart" --set image.repository=registry.example/gls >/dev/null && pass lint || bad lint
for v in config/helm/values-native.yaml config/helm/values-nvidia-compat.yaml; do
  out="$(render -f "$v")" || { bad "render $v"; continue; }
  if command -v kubeconform >/dev/null; then
    kubeconform -strict -summary <<<"$out" >/dev/null && pass "kubeconform $v" || bad "kubeconform $v"
  fi
done

out="$(render)"
ds="$(yq 'select(.kind == "DaemonSet")' <<<"$out")"
y() { yq -r "$1" <<<"$ds"; }
[[ "$(y '.spec.template.spec.nodeSelector["simulator.itdrills.com/enabled"]')" == "true" ]] && pass nodeSelector || bad nodeSelector
[[ "$(y '.spec.template.spec.containers[0].securityContext.privileged')" == "false" ]] && pass "not privileged" || bad privileged
[[ "$(y '.spec.template.spec.containers[0].securityContext.readOnlyRootFilesystem')" == "true" ]] && pass "read-only rootfs" || bad rootfs
[[ "$(y '.spec.template.spec.containers[0].securityContext.capabilities.drop[0]')" == "ALL" ]] && pass "caps dropped" || bad caps
[[ "$(y '.spec.template.spec.hostNetwork')" == "false" ]] && pass "no hostNetwork" || bad hostNetwork
[[ "$(y '[.spec.template.spec.volumes[] | select(.hostPath)] | length')" == "1" ]] && pass "single hostPath" || bad hostPath
[[ "$(y '.spec.template.spec.volumes[] | select(.hostPath) | .hostPath.path')" == "/var/lib/kubelet/device-plugins" ]] && pass "hostPath scope" || bad "hostPath scope"
kinds_of() { yq -r '.kind' <<<"$1" | grep -v '^---$' | sort | xargs; }

# state.mode=crd (default): namespaced RBAC only, token mounted, node identity env.
kinds="$(kinds_of "$out")"
[[ "$kinds" == "ConfigMap DaemonSet Role Role Role RoleBinding ServiceAccount" ]] && pass "crd mode kinds ($kinds)" || bad "crd mode kinds: $kinds"
[[ -z "$(yq -r 'select(.kind == "ClusterRole" or .kind == "ClusterRoleBinding") | .kind' <<<"$out")" ]] && pass "no cluster-scoped RBAC" || bad "cluster-scoped RBAC present"
[[ "$(y '.spec.template.spec.automountServiceAccountToken')" == "true" ]] && pass "crd mode token" || bad "crd mode token"
for e in NODE_NAME POD_NAMESPACE POD_NAME; do
  [[ -n "$(y ".spec.template.spec.containers[0].env[] | select(.name == \"$e\") | .valueFrom.fieldRef.fieldPath")" ]] && pass "env $e" || bad "env $e"
done
[[ "$(y '.spec.template.spec.containers[0].args[]' | grep -c '^-state=crd$')" == "1" ]] && pass "arg -state=crd" || bad "arg -state=crd"
rules() { yq -o=json -I=0 "select(.kind == \"Role\" and .metadata.name == \"$1\") | .rules" <<<"$out"; }
want_plugin='[{"apiGroups":["simulator.itdrills.com"],"resources":["gpusimnodes"],"verbs":["get","list","watch","create","update"]},{"apiGroups":["simulator.itdrills.com"],"resources":["gpusimnodes/status"],"verbs":["get","update","patch"]},{"apiGroups":[""],"resources":["pods"],"verbs":["get"]}]'
[[ "$(rules t-device-plugin)" == "$want_plugin" ]] && pass "plugin Role verbs" || bad "plugin Role verbs: $(rules t-device-plugin)"
[[ "$(rules t-operator)" == '[{"apiGroups":["simulator.itdrills.com"],"resources":["gpusimnodes"],"verbs":["get","list","watch","update","patch"]}]' ]] && pass "operator Role verbs" || bad "operator Role verbs: $(rules t-operator)"
[[ "$(rules t-viewer)" == '[{"apiGroups":["simulator.itdrills.com"],"resources":["gpusimnodes"],"verbs":["get","list","watch"]}]' ]] && pass "viewer Role verbs" || bad "viewer Role verbs: $(rules t-viewer)"
[[ "$(yq -r 'select(.kind == "RoleBinding") | .subjects[0].name + " " + .roleRef.name' <<<"$out")" == "t-device-plugin t-device-plugin" ]] && pass "plugin RoleBinding" || bad "plugin RoleBinding"
[[ "$(kinds_of "$(render --set rbac.operatorRole.create=false --set rbac.viewerRole.create=false)")" == "ConfigMap DaemonSet Role RoleBinding ServiceAccount" ]] && pass "optional Roles can be disabled" || bad "optional Roles toggle"

# state.mode=none: MVP behaviour, no API access at all.
none="$(render --set state.mode=none)"
[[ "$(kinds_of "$none")" == "ConfigMap DaemonSet ServiceAccount" ]] && pass "none mode: no RBAC objects" || bad "none mode kinds: $(kinds_of "$none")"
[[ "$(yq -r 'select(.kind == "DaemonSet") | .spec.template.spec.automountServiceAccountToken' <<<"$none")" == "false" ]] && pass "none mode: no SA token" || bad "none mode token"
[[ "$(render --set inventory.devices.preset=a100-40gb | yq -r 'select(.kind == "ConfigMap") | .data["inventory.yaml"]' | grep -c 'preset: a100-40gb')" == "1" ]] && pass "preset in inventory" || bad "preset in inventory"
[[ "$(render --set "image.digest=sha256:$(printf 'a%.0s' {1..64})" | yq -r 'select(.kind=="DaemonSet") | .spec.template.spec.containers[0].image')" == *"@sha256:"* ]] && pass "digest pinning" || bad digest

# CRD (crds/ is installed by Helm once, never templated or deleted).
crd="$chart/crds/gpusimnodes.yaml"
# kubeconform ships no schema for CustomResourceDefinition; structure and enums are
# covered by api/v1alpha1 tests, API-server validation by the live deploy.
[[ "$(yq -r '.spec.scope' "$crd")" == "Namespaced" ]] && pass "CRD namespaced" || bad "CRD scope"
[[ "$(yq -r '.metadata.labels["app.kubernetes.io/managed-by"]' "$crd")" == "gpu-lab-simulator" ]] && pass "CRD managed-by label" || bad "CRD label"
[[ "$(yq -r '.spec.versions[0].subresources.status | type' "$crd")" == "!!map" ]] && pass "CRD status subresource" || bad "CRD status subresource"

# metrics (ADR 0009): off by default, unprivileged, no monitoring objects unless asked.
[[ "$(grep -c dcgm <<<"$out")" == "0" ]] && pass "metrics off by default" || bad "metrics objects rendered by default"
met="$(render --set metrics.enabled=true)"
[[ "$(kinds_of "$met")" == "ConfigMap ConfigMap DaemonSet DaemonSet Role Role Role Role RoleBinding RoleBinding Service ServiceAccount ServiceAccount" ]] && pass "metrics kinds, no ServiceMonitor/PrometheusRule" || bad "metrics kinds: $(kinds_of "$met")"
if command -v kubeconform >/dev/null; then kubeconform -strict <<<"$met" >/dev/null && pass "kubeconform metrics" || bad "kubeconform metrics"; fi
mds="$(yq 'select(.kind == "DaemonSet" and .metadata.name == "t-dcgm-exporter") | explode(.)' <<<"$met")"
z() { yq -r "$1" <<<"$mds"; }
[[ "$(z '[.spec.template.spec.volumes[] | select(.hostPath)] | length')" == "0" ]] && pass "metrics: no hostPath" || bad "metrics hostPath"
[[ "$(z '.spec.template.spec.securityContext.runAsNonRoot')" == "true" ]] && pass "metrics: non-root" || bad "metrics non-root"
[[ "$(z '[(.spec.template.spec.initContainers + .spec.template.spec.containers)[] | select(.securityContext.allowPrivilegeEscalation == false and .securityContext.readOnlyRootFilesystem == true and .securityContext.capabilities.drop[0] == "ALL")] | length')" == "4" ]] && pass "metrics: all 4 containers restricted" || bad "metrics container securityContext"
[[ "$(z '[(.spec.template.spec.initContainers + .spec.template.spec.containers)[] | select(.volumeMounts[].name == "token") | .name] | join(" ")')" == "bridge-init bridge" ]] && pass "metrics: token only in the bridge" || bad "metrics token mounts"
[[ "$(z '.spec.template.spec.automountServiceAccountToken')" == "false" ]] && pass "metrics: no automounted token" || bad "metrics automount"
[[ "$(z '.spec.template.spec.nodeSelector["simulator.itdrills.com/enabled"]')" == "true" ]] && pass "metrics: nodeSelector" || bad "metrics nodeSelector"
[[ "$(yq -o=json -I=0 'select(.kind == "Role" and .metadata.name == "t-dcgm-exporter") | .rules' <<<"$met")" == '[{"apiGroups":["simulator.itdrills.com"],"resources":["gpusimnodes"],"verbs":["get","list","watch"]}]' ]] && pass "metrics Role is read-only" || bad "metrics Role"
mon="$(render --set metrics.enabled=true --set metrics.serviceMonitor.enabled=true --set metrics.prometheusRule.enabled=true --set metrics.dashboards.enabled=true)"
[[ "$(yq -r 'select(.kind == "ServiceMonitor") | .spec.endpoints[0].relabelings[0].targetLabel' <<<"$mon")" == "simulated" ]] && pass "ServiceMonitor adds simulated label" || bad "ServiceMonitor label"
[[ "$(yq -o=json -I=0 'select(.kind == "PrometheusRule") | .spec.groups' <<<"$mon")" == "$(yq -o=json -I=0 '.groups' "$chart/files/alerts.yaml")" ]] && pass "PrometheusRule equals tested rules" || bad "PrometheusRule content"
for d in fleet device amd; do
  [[ "$(yq -r "select(.kind == \"ConfigMap\" and .metadata.name == \"t-dcgm-exporter-dashboards\") | .data[\"$d.json\"]" <<<"$mon" | jq -r .uid)" == "gpu-sim-$d" ]] && pass "dashboard $d" || bad "dashboard $d"
done
# Every DCGM query must be limited to simulated GPUs.
[[ -z "$(jq -r '.. | .expr? // empty' "$chart"/files/dashboards/*.json | grep -oE '(DCGM_[A-Z_]+|gpu_[a-z_]+)(\{[^}]*)?' | grep -v 'simulated="true"' || true)" ]] && pass "dashboard queries only match simulated GPUs" || bad "dashboard query without simulated label"

# Load simulation (ADR 0010): off by default, one more read-only host mount.
ld="$(render --set load.enabled=true | yq 'select(.kind == "DaemonSet")')"
[[ "$(yq -r '[.spec.template.spec.volumes[] | select(.hostPath) | .hostPath.path] | sort | join(" ")' <<<"$ld")" == "/var/lib/kubelet/device-plugins /var/lib/kubelet/pod-resources" ]] && pass "load: host mounts" || bad "load host mounts"
[[ "$(yq -r '.spec.template.spec.containers[0].volumeMounts[] | select(.name == "pod-resources") | .readOnly' <<<"$ld")" == "true" ]] && pass "load: mount is read-only" || bad "load mount"
[[ "$(yq -r '.spec.template.spec.containers[0].args[]' <<<"$ld" | grep -c '^-load-interval=10s$')" == "1" ]] && pass "load: interval" || bad "load interval"

# AMD presets (ADR 0011): own exporter, no NVIDIA image.
amd="$(render --set metrics.enabled=true --set inventory.devices.preset=mi300x)"
[[ "$(grep -ciE 'nvcr|nvml|dcgm' <<<"$amd")" == "0" ]] && pass "amd: no NVIDIA parts" || bad "amd: NVIDIA parts rendered"
[[ "$(yq -r 'select(.kind == "Service") | .metadata.name + " " + (.spec.ports[0].port | tostring)' <<<"$amd")" == "t-amd-exporter 5000" ]] && pass "amd: service" || bad "amd service"
if command -v kubeconform >/dev/null; then kubeconform -strict <<<"$amd" >/dev/null && pass "kubeconform amd" || bad "kubeconform amd"; fi

expect_fail() { local name="$1"; shift; if helm template t "$chart" "$@" >/dev/null 2>&1; then bad "$name accepted"; else pass "$name rejected"; fi; }
expect_fail "missing image"   
expect_fail "count=0"         --set image.repository=x --set inventory.devices.count=0
expect_fail "count=65"        --set image.repository=x --set inventory.devices.count=65
expect_fail "unknown field"   --set image.repository=x --set inventory.devices.vram=1
expect_fail "bad prefix"      --set image.repository=x --set inventory.devices.idPrefix=BAD
expect_fail "null selector"   --set image.repository=x --set nodeSelector=null
expect_fail "kubelet.sock"    --set image.repository=x --set socketName=kubelet.sock
expect_fail "bad digest"      --set image.repository=x --set image.digest=latest
expect_fail "bad state mode"  --set image.repository=x --set state.mode=etcd
expect_fail "metrics without crd state" --set image.repository=x --set metrics.enabled=true --set state.mode=none
expect_fail "load without crd state" --set image.repository=x --set load.enabled=true --set state.mode=none
expect_fail "rules without metrics" --set image.repository=x --set metrics.prometheusRule.enabled=true
expect_fail "unpinned exporter" --set image.repository=x --set metrics.exporterImage=nvcr.io/nvidia/k8s/dcgm-exporter:latest
expect_fail "unknown preset"  --set image.repository=x --set inventory.devices.preset=v100
exit $fail
