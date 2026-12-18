#!/usr/bin/env bash
# =============================================================================
# scripts/doctor.sh
# Collects a diagnostics report to attach to bug reports.
# Secret values are never collected.
#
# Usage: ./scripts/doctor.sh   → writes velora-doctor-<timestamp>.txt
# =============================================================================
set -uo pipefail

export PATH="$PATH:/usr/local/go/bin:$HOME/go/bin:/snap/bin:/usr/local/bin"
export KUBECONFIG="${KUBECONFIG:-$HOME/.kube/velora-config}"
REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
CLUSTER="${CLUSTER_NAME:-velora}"
OUT="${1:-$REPO_ROOT/velora-doctor-$(date +%Y%m%d-%H%M%S).txt}"

section() { printf '\n===== %s =====\n' "$*"; }
run() { printf '\n$ %s\n' "$*"; "$@" 2>&1 | tail -n 300; }

{
  section "Environment"
  run uname -a
  run git -C "$REPO_ROOT" rev-parse --abbrev-ref HEAD
  run git -C "$REPO_ROOT" log -1 --oneline
  run docker version --format 'client={{.Client.Version}} server={{.Server.Version}}'
  run docker info --format 'cpus={{.NCPU}} mem={{.MemTotal}} os={{.OperatingSystem}} arch={{.Architecture}}'
  run kind version
  run kubectl version --client
  run helm version --short
  run terraform version

  section "Preflight"
  run "$REPO_ROOT/scripts/preflight.sh"

  section "Cluster"
  run kind get clusters
  run kind get nodes --name "$CLUSTER"
  run kubectl get nodes -o wide
  run kubectl get pods -A -o wide
  run kubectl get applications -n argocd
  run kubectl get datapipelines -A -o wide
  run kubectl get cronjobs,jobs -A
  run kubectl get events -A --sort-by=.lastTimestamp

  section "Unhealthy pods"
  kubectl get pods -A --no-headers 2>/dev/null | awk '$4 != "Running" && $4 != "Completed" {print $1, $2}' | \
    while read -r ns pod; do
      run kubectl -n "$ns" describe pod "$pod"
      run kubectl -n "$ns" logs "$pod" --all-containers --tail=100
    done

  section "Argo CD application status"
  run kubectl -n argocd get applications -o 'jsonpath={range .items[*]}{.metadata.name}{"\t"}{.status.sync.status}{"\t"}{.status.health.status}{"\t"}{.status.conditions}{"\n"}{end}'

  section "Velora logs"
  run kubectl -n velora-system logs deploy/velora-operator --tail=200
  run kubectl -n velora-system logs deploy/velora-summarizer --tail=200
  run kubectl -n airflow logs deploy/airflow-scheduler -c scheduler --tail=200
} > "$OUT" 2>&1

echo "Diagnostics written to: $OUT"
echo "Review it before sharing; it contains pod names and logs but no secret values."
