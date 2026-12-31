#!/usr/bin/env bash
# Move an installed fake-gpu from the bundled Prometheus and Grafana to
# kube-prometheus-stack. Works on the current kubectl context.
#
#   GRAFANA_ADMIN_PASSWORD  password of the new Grafana (default fake-gpu)
#   FAKE_GPU_CHART          chart to install, default the published release
set -euo pipefail
ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
source "$ROOT/scripts/release.env"

# First, because it brings the ServiceMonitor CRD the fake-gpu chart then uses.
helm upgrade --install monitoring oci://ghcr.io/prometheus-community/charts/kube-prometheus-stack \
    --version 92.0.0 --namespace monitoring --create-namespace \
    --values "$ROOT/deploy/metrics-exporter/monitoring-values.yaml" \
    --set-file grafana.adminPassword=<(printf %s "${GRAFANA_ADMIN_PASSWORD:-fake-gpu}") \
    --wait --timeout 10m

# Keeps the profile, allocator and anything else set at install time.
helm upgrade --install fake-gpu "${FAKE_GPU_CHART:-oci://$IMAGE_REGISTRY/fake-gpu}" \
    --version "$CHART_VERSION" --namespace fake-gpu --create-namespace --reset-then-reuse-values \
    --set monitoring.enabled=false \
    --set metricsExporter.enabled=true --set metricsExporter.serviceMonitor.enabled=true \
    --set metricsExporter.dashboard.enabled=true --set prometheus.serviceMonitor.enabled=true \
    --wait --timeout 10m

echo "Grafana: kubectl -n monitoring port-forward svc/monitoring-grafana 3000:80"
