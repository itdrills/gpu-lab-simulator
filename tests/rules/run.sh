#!/usr/bin/env bash
# Checks and unit-tests the alert rules with the pinned promtool (needs docker).
set -euo pipefail
cd "$(dirname "$0")/../.."
PROMETHEUS=docker.io/prom/prometheus@sha256:efd719c99d83b060d9daefdcf00360461adf279f45ef5391f8d111892118753e # v3.15.0
# Streamed instead of bind-mounted: works with a remote docker daemon too.
tar -cf - -C charts/gpu-lab-simulator/files alerts.yaml -C "$PWD/tests/rules" alerts_test.yaml |
  docker run --rm -i --network none --entrypoint sh "$PROMETHEUS" -ec \
    'cd /tmp && tar -xf - && promtool check rules alerts.yaml && promtool test rules alerts_test.yaml'
