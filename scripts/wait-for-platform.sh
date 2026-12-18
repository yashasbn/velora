#!/usr/bin/env bash
# =============================================================================
# scripts/wait-for-platform.sh
# Waits until every Argo CD Application is Synced + Healthy and the core
# deployments are available. Prints progress so a slow first start does not
# look like a hang.
#
# Usage: ./scripts/wait-for-platform.sh [timeout-seconds]   (default 1500)
# =============================================================================
set -uo pipefail

export PATH="$PATH:/usr/local/go/bin:$HOME/go/bin:/snap/bin:/usr/local/bin"
export KUBECONFIG="${KUBECONFIG:-$HOME/.kube/velora-config}"
TIMEOUT="${1:-1500}"
EXPECTED_APPS="velora-apps airflow minio prometheus-stack velora-operator"

GREEN='\033[0;32m'; RED='\033[0;31m'; CYAN='\033[0;36m'; NC='\033[0m'

waited=0
while :; do
  status="$(kubectl -n argocd get applications \
    -o 'jsonpath={range .items[*]}{.metadata.name}={.status.sync.status}/{.status.health.status}{"\n"}{end}' 2>/dev/null)"
  pending=""
  for app in $EXPECTED_APPS; do
    line="$(echo "$status" | grep "^${app}=" || true)"
    [[ "$line" == "${app}=Synced/Healthy" ]] || pending="$pending ${line:-$app=missing}"
  done
  if [[ -z "$pending" ]]; then
    echo -e "${GREEN}[OK]${NC}    All Argo CD applications are Synced and Healthy."
    break
  fi
  if [[ $waited -ge $TIMEOUT ]]; then
    echo -e "${RED}[FAIL]${NC}  Timed out after ${TIMEOUT}s. Still waiting on:${pending}" >&2
    echo "        Inspect with: kubectl -n argocd get applications; make doctor" >&2
    exit 1
  fi
  echo -e "${CYAN}[WAIT]${NC}  ${waited}s — waiting on:${pending}"
  sleep 20; waited=$((waited + 20))
done

for target in airflow/airflow-webserver airflow/airflow-scheduler minio/minio velora-system/velora-operator; do
  ns="${target%%/*}"; deploy="${target#*/}"
  kubectl -n "$ns" rollout status "deploy/$deploy" --timeout=300s >/dev/null \
    || { echo -e "${RED}[FAIL]${NC}  deployment $target is not available" >&2; exit 1; }
done
echo -e "${GREEN}[OK]${NC}    Airflow, MinIO, and the Velora operator are available."
