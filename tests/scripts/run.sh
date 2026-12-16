#!/usr/bin/env bash
# Offline tests for pure helper functions in scripts/lib.sh (no cluster access).
set -euo pipefail
# shellcheck source=scripts/lib.sh
source "$(dirname "$0")/../../scripts/lib.sh"

fails=0
check() { # check NAME EXPECTED ACTUAL
  if [[ "$2" == "$3" ]]; then echo "PASS $1"; else echo "FAIL $1: want '$2' got '$3'"; fails=$((fails + 1)); fi
}

rc() { # rc NAME HANDLER RELEASE RELEASE_NS
  jq -n --arg n "$1" --arg h "$2" --arg r "$3" --arg ns "$4" '{
    metadata: {name: $n, annotations: ({}
      + (if $r == "" then {} else {"meta.helm.sh/release-name": $r} end)
      + (if $ns == "" then {} else {"meta.helm.sh/release-namespace": $ns} end))},
    handler: $h}'
}
list() { jq -s '{items: .}'; }
no_pods=''
pod_using() { printf '\n%s\n\n' "$1"; } # as printed by the jsonpath in verify_no_nvidia

rke2_defaults="$( { rc nvidia nvidia rke2-runtimeclasses kube-system
                    rc nvidia-experimental nvidia-experimental rke2-runtimeclasses kube-system
                    rc crun crun rke2-runtimeclasses kube-system; } | list)"

check "rke2 defaults tolerated, crun ignored" \
  "WARN nvidia rke2-runtimeclasses
WARN nvidia-experimental rke2-runtimeclasses" \
  "$(classify_nvidia_runtimeclasses "$rke2_defaults" "$no_pods")"

check "default in use by a pod blocks" \
  "BLOCK nvidia used-by-pods
WARN nvidia-experimental rke2-runtimeclasses" \
  "$(classify_nvidia_runtimeclasses "$rke2_defaults" "$(pod_using nvidia)")"

check "same name from GPU Operator blocks" \
  "BLOCK nvidia not-from-rke2-runtimeclasses,release-namespace-not-kube-system" \
  "$(classify_nvidia_runtimeclasses "$(rc nvidia nvidia gpu-operator gpu-operator | list)" "$no_pods")"

check "unannotated nvidia blocks" \
  "BLOCK nvidia not-from-rke2-runtimeclasses,release-namespace-not-kube-system" \
  "$(classify_nvidia_runtimeclasses "$(rc nvidia nvidia "" "" | list)" "$no_pods")"

check "other nvidia name blocks even from rke2 release" \
  "BLOCK nvidia-cdi name-not-rke2-default,handler-mismatch" \
  "$(classify_nvidia_runtimeclasses "$(rc nvidia-cdi nvidia rke2-runtimeclasses kube-system | list)" "$no_pods")"

check "handler mismatch blocks" \
  "BLOCK nvidia handler-mismatch" \
  "$(classify_nvidia_runtimeclasses "$(rc nvidia nvidia-cdi rke2-runtimeclasses kube-system | list)" "$no_pods")"

check "innocent name with nvidia handler blocks" \
  "BLOCK gpu name-not-rke2-default,handler-mismatch" \
  "$(classify_nvidia_runtimeclasses "$(rc gpu nvidia rke2-runtimeclasses kube-system | list)" "$no_pods")"

check "no RuntimeClasses" "" "$(classify_nvidia_runtimeclasses '{"items":[]}' "$no_pods")"

nf() { if is_not_found "$1" "$2"; then echo yes; else echo no; fi; }
check "NotFound from failed kubectl" yes \
  "$(nf 1 'Error from server (NotFound): gpusimnodes.simulator.itdrills.com "n1" not found')"
check "object still present" no "$(nf 0 'NAME   PLUGIN    RESOURCE')"
check "API error is not NotFound" no "$(nf 1 'Unable to connect to the server: dial tcp: i/o timeout')"
check "NotFound text with rc 0 is not NotFound" no "$(nf 0 '(NotFound)')"

((fails == 0)) || { echo "$fails failure(s)"; exit 1; }
echo "all script tests passed"
