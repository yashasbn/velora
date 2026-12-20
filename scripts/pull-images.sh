#!/usr/bin/env bash
# =============================================================================
# scripts/pull-images.sh
# Downloads and caches all required Velora container images on the Docker host.
# Run this once upfront to guarantee fast, zero-failure deployments.
#
# Usage:
#   ./scripts/pull-images.sh
# =============================================================================
set -euo pipefail

CYAN='\033[0;36m'
GREEN='\033[0;32m'
YELLOW='\033[1;33m'
RED='\033[0;31m'
NC='\033[0m'

info()    { echo -e "${CYAN}[INFO]${NC}  $*"; }
success() { echo -e "${GREEN}[OK]${NC}    $*"; }
warn()    { echo -e "${YELLOW}[WARN]${NC}  $*"; }
fatal()   { echo -e "${RED}[FAIL]${NC}  $*"; exit 1; }

# ---------------------------------------------------------------------------
# Image list
# ---------------------------------------------------------------------------
IMAGES=(
  # ArgoCD components
  "quay.io/argoproj/argocd:v2.14.11"
  "ghcr.io/dexidp/dex:v2.41.1"
  "redis:7.2.4-alpine"

  # MinIO storage
  "cgr.dev/chainguard/minio:latest"
  "pgsty/mc:latest"

  # Airflow & Database
  "apache/airflow:2.9.3"
  "postgres:16-alpine"
  "docker.io/bitnami/postgresql:latest"

  # Prometheus stack & Grafana
  "quay.io/prometheus/prometheus:v2.53.0"
  "docker.io/grafana/grafana:11.0.0"
  "quay.io/kiwigrid/k8s-sidecar:1.26.1"
  "quay.io/prometheus-operator/prometheus-operator:v0.75.0"
  "quay.io/prometheus-operator/prometheus-config-reloader:v0.75.0"
  "quay.io/prometheus/alertmanager:v0.27.0"
  "quay.io/prometheus/node-exporter:v1.8.1"
  "registry.k8s.io/kube-state-metrics/kube-state-metrics:v2.12.0"
)

TOTAL=${#IMAGES[@]}
FAILED=()

echo -e "${CYAN}================================================================${NC}"
echo -e "${CYAN}  Velora — Pre-downloading all ${TOTAL} required Docker images${NC}"
echo -e "${CYAN}================================================================${NC}"
echo ""

index=1
for img in "${IMAGES[@]}"; do
  # Skip if already present locally
  if docker image inspect "$img" &>/dev/null; then
    success "[$index/$TOTAL] $img — cached"
    ((index++)) || true
    continue
  fi

  info "[$index/$TOTAL] Pulling $img ..."
  if docker pull "$img"; then
    success "[$index/$TOTAL] $img ready."
  else
    warn "[$index/$TOTAL] FAILED $img"
    FAILED+=("$img")
  fi
  echo ""
  ((index++)) || true
done

echo ""
echo -e "${CYAN}================================================================${NC}"
if [ ${#FAILED[@]} -eq 0 ]; then
  success "All $TOTAL images pulled successfully!"
  echo ""
  echo "Next step: provision the Kind cluster with:"
  echo "  ./scripts/create-cluster.sh"
else
  warn "The following images failed to pull:"
  for f in "${FAILED[@]}"; do
    echo "  - $f"
  done
  echo ""
  fatal "Re-run: ./scripts/pull-images.sh"
fi
