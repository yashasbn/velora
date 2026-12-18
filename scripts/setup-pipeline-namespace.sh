#!/usr/bin/env bash
# =============================================================================
# scripts/setup-pipeline-namespace.sh
# Prepares a namespace to run DataPipelines with least-privilege credentials.
#
# Usage:
#   ./scripts/setup-pipeline-namespace.sh <namespace> <bucket> [bucket...]
#
# Creates or refreshes, in <namespace>:
#   velora-airflow-config   ConfigMap  Airflow URL for the trigger CronJobs
#   velora-airflow-creds    Secret     Airflow user with the "User" role (can
#                                      trigger DAGs; cannot manage Airflow)
#   velora-minio-writer     Secret     MinIO user limited to the given buckets
#   velora-pipeline-runner  ServiceAccount for task pods, without an API token
#   velora-airflow-task-runner Role/RoleBinding letting Airflow start task pods
#
# Passwords are random, stored only in Kubernetes Secrets, and kept when the
# script is re-run. Re-run it with the full bucket list after adding buckets.
# =============================================================================
set -euo pipefail

export KUBECONFIG="${KUBECONFIG:-$HOME/.kube/velora-config}"

RED='\033[0;31m'; GREEN='\033[0;32m'; CYAN='\033[0;36m'; NC='\033[0m'
info()    { echo -e "${CYAN}[INFO]${NC}  $*"; }
success() { echo -e "${GREEN}[OK]${NC}    $*"; }
fatal()   { echo -e "${RED}[FAIL]${NC}  $*" >&2; exit 1; }

[[ $# -ge 2 ]] || fatal "Usage: $0 <namespace> <bucket> [bucket...]"
NAMESPACE="$1"; shift
BUCKETS=("$@")

[[ "$NAMESPACE" =~ ^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$ ]] || fatal "Invalid namespace name: $NAMESPACE"
for bucket in "${BUCKETS[@]}"; do
  [[ "$bucket" =~ ^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$ ]] || fatal "Invalid bucket name: $bucket"
done

AIRFLOW_NS="airflow"
MINIO_NS="minio"
AIRFLOW_URL="http://airflow-webserver.airflow.svc.cluster.local:8080"
MINIO_URL="http://minio.minio.svc.cluster.local:9000"
AIRFLOW_USER="velora-trigger-${NAMESPACE}"
MINIO_USER="velora-writer-${NAMESPACE}"
MINIO_POLICY="velora-writer-${NAMESPACE}"

TMP_DIR="$(mktemp -d)"
chmod 700 "$TMP_DIR"
trap 'rm -rf "$TMP_DIR"' EXIT

random_secret() { head -c 24 /dev/urandom | od -An -tx1 | tr -d ' \n'; }

# Reuse a stored password so re-runs do not break running pipelines.
existing_secret_value() {
  kubectl -n "$NAMESPACE" get secret "$1" -o "jsonpath={.data.$2}" 2>/dev/null | base64 --decode 2>/dev/null || true
}

apply_secret() {
  local name="$1"; shift
  local args=()
  local pair key
  for pair in "$@"; do
    key="${pair%%=*}"
    printf '%s' "${pair#*=}" > "$TMP_DIR/$key"
    args+=("--from-file=$key=$TMP_DIR/$key")
  done
  kubectl -n "$NAMESPACE" create secret generic "$name" "${args[@]}" --dry-run=client -o yaml \
    | kubectl apply -f - >/dev/null
  rm -f "$TMP_DIR"/*
}

info "Waiting for Airflow and MinIO..."
kubectl get namespace "$NAMESPACE" >/dev/null 2>&1 || kubectl create namespace "$NAMESPACE" >/dev/null
kubectl -n "$AIRFLOW_NS" rollout status deploy/airflow-webserver --timeout=600s >/dev/null \
  || fatal "Airflow webserver is not ready. Check: kubectl -n airflow get pods"
kubectl -n "$MINIO_NS" rollout status deploy/minio --timeout=300s >/dev/null \
  || fatal "MinIO is not ready. Check: kubectl -n minio get pods"

# --- Airflow trigger user ----------------------------------------------------
AIRFLOW_PASSWORD="$(existing_secret_value velora-airflow-creds password)"
[[ -n "$AIRFLOW_PASSWORD" ]] || AIRFLOW_PASSWORD="$(random_secret)"
info "Ensuring Airflow user '${AIRFLOW_USER}' (role: User)..."
printf '%s\n' "$AIRFLOW_PASSWORD" | kubectl -n "$AIRFLOW_NS" exec -i deploy/airflow-webserver -c webserver -- \
  sh -c 'read -r P; airflow users reset-password -u "$1" -p "$P" >/dev/null 2>&1 \
    || airflow users create -u "$1" -p "$P" -r User -f Velora -l Trigger -e "$1@velora.local" >/dev/null' \
  sh "$AIRFLOW_USER" || fatal "Could not create the Airflow user."
apply_secret velora-airflow-creds "username=$AIRFLOW_USER" "password=$AIRFLOW_PASSWORD"
kubectl -n "$NAMESPACE" create configmap velora-airflow-config \
  --from-literal=airflow.base_url="$AIRFLOW_URL" --dry-run=client -o yaml | kubectl apply -f - >/dev/null
success "Airflow trigger credentials ready."

# --- MinIO writer user ---------------------------------------------------------
MINIO_PASSWORD="$(existing_secret_value velora-minio-writer secret-key)"
[[ -n "$MINIO_PASSWORD" ]] || MINIO_PASSWORD="$(random_secret)"

object_arns=""; bucket_arns=""
for bucket in "${BUCKETS[@]}"; do
  object_arns="${object_arns:+$object_arns,}\"arn:aws:s3:::${bucket}/*\""
  bucket_arns="${bucket_arns:+$bucket_arns,}\"arn:aws:s3:::${bucket}\""
done
POLICY="{\"Version\":\"2012-10-17\",\"Statement\":[{\"Effect\":\"Allow\",\"Action\":[\"s3:PutObject\",\"s3:GetObject\",\"s3:AbortMultipartUpload\"],\"Resource\":[${object_arns}]},{\"Effect\":\"Allow\",\"Action\":[\"s3:ListBucket\",\"s3:GetBucketLocation\"],\"Resource\":[${bucket_arns}]}]}"

info "Ensuring MinIO user '${MINIO_USER}' for buckets: ${BUCKETS[*]}..."
printf '%s\n%s\n' "$MINIO_PASSWORD" "$POLICY" | kubectl -n "$MINIO_NS" exec -i deploy/minio -- sh -c '
  set -e
  read -r PASSWORD
  read -r POLICY
  export MC_CONFIG_DIR="$(mktemp -d)"
  trap "rm -rf \"$MC_CONFIG_DIR\"" EXIT
  printf "%s" "$POLICY" > "$MC_CONFIG_DIR/policy.json"
  mc alias set local http://localhost:9000 "$MINIO_ROOT_USER" "$MINIO_ROOT_PASSWORD" >/dev/null
  mc admin user add local "$1" "$PASSWORD" >/dev/null
  mc admin policy create local "$2" "$MC_CONFIG_DIR/policy.json" >/dev/null
  if ! out="$(mc admin policy attach local "$2" --user "$1" 2>&1)"; then
    case "$out" in *already*) ;; *) echo "$out" >&2; exit 1 ;; esac
  fi
' sh "$MINIO_USER" "$MINIO_POLICY" || fatal "Could not configure the MinIO user."
apply_secret velora-minio-writer "endpoint=$MINIO_URL" "access-key=$MINIO_USER" "secret-key=$MINIO_PASSWORD"
success "MinIO writer credentials ready."

# --- Task pod identity and RBAC -------------------------------------------------
info "Granting Airflow permission to run task pods in '${NAMESPACE}'..."
kubectl apply -f - >/dev/null <<EOF
apiVersion: v1
kind: ServiceAccount
metadata:
  name: velora-pipeline-runner
  namespace: ${NAMESPACE}
automountServiceAccountToken: false
---
apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata:
  name: velora-airflow-task-runner
  namespace: ${NAMESPACE}
rules:
  - apiGroups: [""]
    resources: ["pods"]
    verbs: ["create", "get", "list", "watch", "delete", "patch"]
  - apiGroups: [""]
    resources: ["pods/log"]
    verbs: ["get", "list"]
  - apiGroups: [""]
    resources: ["events"]
    verbs: ["get", "list", "watch"]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata:
  name: velora-airflow-task-runner
  namespace: ${NAMESPACE}
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: Role
  name: velora-airflow-task-runner
subjects:
  - kind: ServiceAccount
    name: airflow-worker
    namespace: ${AIRFLOW_NS}
EOF
success "Namespace '${NAMESPACE}' is ready for DataPipelines."
