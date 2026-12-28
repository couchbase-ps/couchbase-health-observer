#!/usr/bin/env bash
# Unit-tests the alert rules the chart renders, with promtool. Needs Helm and Docker.
set -euo pipefail
HERE="$(cd "$(dirname "$0")" && pwd)"
CHART="$HERE/../../charts/couchbase-health-observer"
IMAGE="prom/prometheus:v3.5.0"

WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT
chmod 755 "$WORK" # the image runs as nobody

# A Prometheus rule file is the content of .spec.
helm template observer "$CHART" --set monitoring.prometheusRule.enabled=true \
  --show-only templates/prometheusrule.yaml |
  sed -e '1,/^spec:$/d' -e 's/^  //' > "$WORK/rules.yaml"
cp "$HERE/alerts_test.yaml" "$WORK/"

docker run --rm -v "$WORK:/work:ro" -w /work --entrypoint promtool "$IMAGE" test rules alerts_test.yaml
