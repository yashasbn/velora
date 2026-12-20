#!/usr/bin/env bash
# =============================================================================
# scripts/setup-samples.sh
# Deploys the demo Postgres database and the two sample DataPipelines so they
# can actually run end to end (Postgres -> SQL transform -> MinIO).
#
# Usage: ./scripts/setup-samples.sh            (idempotent; safe to re-run)
# =============================================================================
set -euo pipefail

export KUBECONFIG="${KUBECONFIG:-$HOME/.kube/velora-config}"
REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
NAMESPACE="default"

RED='\033[0;31m'; GREEN='\033[0;32m'; CYAN='\033[0;36m'; NC='\033[0m'
info()    { echo -e "${CYAN}[INFO]${NC}  $*"; }
success() { echo -e "${GREEN}[OK]${NC}    $*"; }
fatal()   { echo -e "${RED}[FAIL]${NC}  $*" >&2; exit 1; }

kubectl get crd datapipelines.velora.dev >/dev/null 2>&1 \
  || fatal "DataPipeline CRD not found. Run 'make up' (or scripts/install-argocd.sh) first."

info "Waiting for the Velora operator..."
kubectl -n velora-system rollout status deploy/velora-operator --timeout=300s >/dev/null \
  || fatal "Velora operator is not ready. Check: kubectl -n velora-system get pods"

if ! kubectl -n "$NAMESPACE" get secret demo-postgres-admin >/dev/null 2>&1; then
  info "Creating demo Postgres admin password..."
  TMP_FILE="$(mktemp)"; chmod 600 "$TMP_FILE"
  trap 'rm -f "$TMP_FILE"' EXIT
  head -c 24 /dev/urandom | od -An -tx1 | tr -d ' \n' > "$TMP_FILE"
  kubectl -n "$NAMESPACE" create secret generic demo-postgres-admin --from-file=password="$TMP_FILE" >/dev/null
fi

info "Deploying demo Postgres (sales + events sample data)..."
kubectl apply -f "$REPO_ROOT/examples/demo-postgres.yaml" >/dev/null
kubectl -n "$NAMESPACE" rollout status deploy/postgres --timeout=300s >/dev/null \
  || fatal "Demo Postgres did not become ready. Check: kubectl logs deploy/postgres"
success "Demo Postgres is ready."

info "Applying source credentials and SQL transforms..."
kubectl apply -f "$REPO_ROOT/pipelines/sample-secrets.yaml" >/dev/null
kubectl -n "$NAMESPACE" create configmap transforms \
  --from-file="$REPO_ROOT/examples/transforms" --dry-run=client -o yaml | kubectl apply -f - >/dev/null

"$REPO_ROOT/scripts/setup-pipeline-namespace.sh" "$NAMESPACE" analytics-warehouse events-warehouse

info "Applying sample DataPipelines..."
kubectl apply -f "$REPO_ROOT/pipelines/daily-sales-etl.yaml" -f "$REPO_ROOT/pipelines/hourly-events-etl.yaml" >/dev/null
for p in daily-sales-etl hourly-events-etl; do
  kubectl -n "$NAMESPACE" wait --for=condition=Ready "datapipeline/$p" --timeout=180s >/dev/null 2>&1 \
    || fatal "Pipeline $p is not Ready. Check: kubectl describe datapipeline $p"
done
success "Sample pipelines are Ready."
echo ""
echo "  Run a pipeline now:  kubectl create job --from=cronjob/daily-sales-etl-pipeline-cron manual-\$(date +%s)"
echo "  Watch its status:    kubectl get datapipelines -w"
echo "  Full self-test:      make e2e"
