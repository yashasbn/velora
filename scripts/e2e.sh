#!/usr/bin/env bash
# =============================================================================
# scripts/e2e.sh
# End-to-end self-test against a running Velora cluster. It proves that:
#   1. a sample pipeline really runs: CronJob → Airflow DAG → Postgres query →
#      CSV in MinIO, and the DataPipeline status records the successful run;
#   2. a broken pipeline is detected: Phase=Failed and the summarizer writes
#      a failureSummary based on the real task error.
#
# Usage: ./scripts/e2e.sh        (exits non-zero on any failure)
# =============================================================================
set -euo pipefail

export PATH="$PATH:/usr/local/go/bin:$HOME/go/bin:/snap/bin:/usr/local/bin"
export KUBECONFIG="${KUBECONFIG:-$HOME/.kube/velora-config}"
REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
NS="default"
RUN_TIMEOUT="${E2E_RUN_TIMEOUT:-900}"

RED='\033[0;31m'; GREEN='\033[0;32m'; CYAN='\033[0;36m'; BOLD='\033[1m'; NC='\033[0m'
info()    { echo -e "${CYAN}[e2e]${NC}   $*"; }
success() { echo -e "${GREEN}[PASS]${NC}  $*"; }
fail()    { echo -e "${RED}[FAIL]${NC}  $*" >&2; exit 1; }

field() { kubectl -n "$NS" get datapipeline "$1" -o "jsonpath=$2" 2>/dev/null || true; }

# Triggers the pipeline's CronJob once and prints the Airflow run ID it created.
trigger() {
  local pipeline="$1" job
  job="e2e-$(date +%s)-$RANDOM"
  kubectl -n "$NS" create job "$job" --from="cronjob/${pipeline}-pipeline-cron" >/dev/null
  if ! kubectl -n "$NS" wait --for=condition=complete "job/$job" --timeout=300s >/dev/null 2>&1; then
    kubectl -n "$NS" logs "job/$job" --tail=50 >&2 || true
    kubectl -n "$NS" delete job "$job" --ignore-not-found >/dev/null
    fail "Trigger job for $pipeline did not complete (logs above)."
  fi
  local run_id
  run_id="$(kubectl -n "$NS" logs "job/$job" | sed -n 's/.*runID="\([^"]*\)".*/\1/p' | tail -1)"
  kubectl -n "$NS" delete job "$job" --ignore-not-found >/dev/null
  [[ -n "$run_id" ]] || fail "Could not read the Airflow run ID from the trigger job of $pipeline."
  echo "$run_id"
}

# Waits until the operator reports a finished state for run_id; prints it.
wait_for_run() {
  local pipeline="$1" run_id="$2" waited=0 id state
  while [[ $waited -lt $RUN_TIMEOUT ]]; do
    id="$(field "$pipeline" '{.status.lastRunID}')"
    state="$(field "$pipeline" '{.status.lastRunState}')"
    if [[ "$id" == "$run_id" && ( "$state" == "success" || "$state" == "failed" ) ]]; then
      echo "$state"; return 0
    fi
    sleep 10; waited=$((waited + 10))
  done
  fail "Timed out after ${RUN_TIMEOUT}s waiting for $pipeline run $run_id (last state: ${state:-none}). Try: make doctor"
}

wait_for_dag() {
  local dag_id="$1" waited=0
  while [[ $waited -lt 300 ]]; do
    if kubectl -n airflow exec deploy/airflow-scheduler -c scheduler -- \
        airflow dags details "$dag_id" >/dev/null 2>&1; then
      return 0
    fi
    sleep 10; waited=$((waited + 10))
  done
  fail "Airflow did not load DAG $dag_id within 300s. Check: kubectl -n airflow logs deploy/airflow-scheduler -c scheduler"
}

echo -e "\n${BOLD}${CYAN}[velora]${NC} End-to-end test\n"

info "Ensuring the sample environment is installed..."
"$REPO_ROOT/scripts/setup-samples.sh" >/dev/null || fail "setup-samples.sh failed; run it directly to see why."
success "Samples installed and Ready."

# --- 1. Successful run -------------------------------------------------------
PIPELINE="daily-sales-etl"
info "Triggering $PIPELINE..."
wait_for_dag "daily_sales_etl"
RUN_ID="$(trigger "$PIPELINE")"
info "Airflow run $RUN_ID started; waiting for it to finish (this takes a few minutes)..."
STATE="$(wait_for_run "$PIPELINE" "$RUN_ID")"
[[ "$STATE" == "success" ]] || fail "$PIPELINE run $RUN_ID ended in state '$STATE'. Summary: $(field "$PIPELINE" '{.status.failureSummary}')"
success "$PIPELINE run $RUN_ID succeeded."

OBJECT="analytics-warehouse/${PIPELINE}/$(echo "$RUN_ID" | sed 's/[^A-Za-z0-9._-]/_/g').csv"
info "Checking s3://$OBJECT in MinIO..."
ROWS="$(kubectl -n minio exec deploy/minio -- sh -c '
  export MC_CONFIG_DIR="$(mktemp -d)"; trap "rm -rf \"$MC_CONFIG_DIR\"" EXIT
  mc alias set local http://localhost:9000 "$MINIO_ROOT_USER" "$MINIO_ROOT_PASSWORD" >/dev/null
  mc cat "local/$1"' sh "$OBJECT" | wc -l | tr -d ' ')" || fail "Output object s3://$OBJECT was not found."
[[ "$ROWS" -gt 1 ]] || fail "Output object s3://$OBJECT has no data rows."
success "Output written: s3://$OBJECT ($((ROWS - 1)) data rows)."

PHASE="$(field "$PIPELINE" '{.status.phase}')"
[[ "$PHASE" == "Ready" ]] || fail "$PIPELINE phase is '$PHASE' after a successful run (expected Ready)."
success "$PIPELINE status: phase=Ready, lastRunState=success."

# --- 2. Failure detection ------------------------------------------------------
BROKEN="velora-e2e-broken-$(date +%s)"
cleanup() {
  kubectl -n "$NS" delete datapipeline "$BROKEN" --ignore-not-found --wait=false >/dev/null 2>&1 || true
  kubectl -n "$NS" delete configmap "${BROKEN}-sql" --ignore-not-found >/dev/null 2>&1 || true
}
trap cleanup EXIT

info "Creating deliberately broken pipeline $BROKEN..."
kubectl -n "$NS" create configmap "${BROKEN}-sql" \
  --from-literal=broken.sql='SELECT * FROM table_that_does_not_exist;' >/dev/null
kubectl apply -f - >/dev/null <<EOF
apiVersion: velora.dev/v1alpha1
kind: DataPipeline
metadata:
  name: ${BROKEN}
  namespace: ${NS}
spec:
  schedule: "0 0 1 1 *"
  image:
    repository: apache/airflow
    tag: "2.9.3"
  source:
    type: postgres
    secretRef: sales-db-creds
  destination:
    type: minio
    bucket: analytics-warehouse
  transform: sql
  transformRef: ${BROKEN}-sql/broken.sql
  retries: 0
  timeout: 10m
EOF

waited=0
until kubectl -n "$NS" get cronjob "${BROKEN}-pipeline-cron" >/dev/null 2>&1; do
  [[ $waited -lt 120 ]] || fail "Operator did not create the CronJob for $BROKEN."
  sleep 5; waited=$((waited + 5))
done
wait_for_dag "$(echo "$BROKEN" | tr '-' '_')"
RUN_ID="$(trigger "$BROKEN")"
info "Airflow run $RUN_ID started; waiting for it to fail..."
STATE="$(wait_for_run "$BROKEN" "$RUN_ID")"
[[ "$STATE" == "failed" ]] || fail "Broken pipeline run ended in state '$STATE' (expected failed)."

waited=0; SUMMARY=""
while [[ $waited -lt 180 ]]; do
  PHASE="$(field "$BROKEN" '{.status.phase}')"
  SUMMARY="$(field "$BROKEN" '{.status.failureSummary}')"
  [[ "$PHASE" == "Failed" && -n "$SUMMARY" ]] && break
  sleep 5; waited=$((waited + 5))
done
[[ "$PHASE" == "Failed" ]] || fail "Broken pipeline phase is '$PHASE' (expected Failed)."
[[ -n "$SUMMARY" ]] || fail "Summarizer did not write a failureSummary within 180s."
echo "$SUMMARY" | grep -qiE 'table_that_does_not_exist|UndefinedTable|does not exist' \
  || fail "failureSummary does not mention the real error: $SUMMARY"
success "Failure detected: phase=Failed, summary: $(echo "$SUMMARY" | head -c 200)"

echo -e "\n${GREEN}${BOLD}All end-to-end checks passed.${NC}\n"
