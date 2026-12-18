#!/usr/bin/env bash
# =============================================================================
# scripts/install-argocd.sh
# Installs ArgoCD via Helm, applies repo credentials, and applies the App-of-Apps.
#
# Usage:
#   ./scripts/install-argocd.sh
#
# Environment:
#   GITHUB_REPO          Git repository Argo CD syncs from
#                        (default: https://github.com/yashasbn/velora.git)
#   VELORA_GIT_REVISION  Branch, tag, or commit SHA to deploy (default: main).
#                        It must already be pushed to GITHUB_REPO.
# =============================================================================
set -euo pipefail

export PATH="$PATH:/usr/local/go/bin:$HOME/go/bin:/snap/bin:/usr/local/bin"
export KUBECONFIG="${KUBECONFIG:-$HOME/.kube/velora-config}"

RED='\033[0;31m'; GREEN='\033[0;32m'; YELLOW='\033[1;33m'
CYAN='\033[0;36m'; NC='\033[0m'

info()    { echo -e "${CYAN}[INFO]${NC}  $*"; }
success() { echo -e "${GREEN}[OK]${NC}    $*"; }
warn()    { echo -e "${YELLOW}[WARN]${NC}  $*"; }
fatal()   { echo -e "${RED}[FAIL]${NC}  $*"; exit 1; }

ARGOCD_NAMESPACE="argocd"
ARGOCD_CHART_VERSION="${ARGOCD_CHART_VERSION:-10.2.2}"
GITHUB_REPO="${GITHUB_REPO:-https://github.com/yashasbn/velora.git}"
VELORA_GIT_REVISION="${VELORA_GIT_REVISION:-main}"
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$SCRIPT_DIR/.." && pwd)"

# Pre-flight check
command -v kubectl &>/dev/null || fatal "'kubectl' not found in PATH."
command -v helm &>/dev/null || fatal "'helm' not found in PATH."
[[ "$GITHUB_REPO" =~ ^https://[A-Za-z0-9._/-]+$ ]] || fatal "GITHUB_REPO must be an https:// Git URL."
[[ "$VELORA_GIT_REVISION" =~ ^[A-Za-z0-9._/-]+$ ]] || fatal "VELORA_GIT_REVISION contains unsupported characters."
kubectl cluster-info &>/dev/null || fatal "Kubernetes cluster is not reachable. Ensure Kind cluster is running."

info "Installing ArgoCD (chart v${ARGOCD_CHART_VERSION})..."

# Keep the chart archive in a project-specific cache independent of Helm's OS-specific paths.
CHART_CACHE_DIR="${XDG_CACHE_HOME:-$HOME/.cache}/velora/charts"
mkdir -p "$CHART_CACHE_DIR"
CHART_FILE="${CHART_CACHE_DIR}/argo-cd-${ARGOCD_CHART_VERSION}.tgz"
if [[ ! -f "$CHART_FILE" ]]; then
  info "Pre-fetching Helm chart argo-cd-${ARGOCD_CHART_VERSION} to local cache..."
  helm pull argo-cd --repo https://argoproj.github.io/argo-helm \
    --version "$ARGOCD_CHART_VERSION" --destination "$CHART_CACHE_DIR"
  success "Chart cached at ${CHART_FILE}"
else
  success "Chart already cached at ${CHART_FILE}"
fi

kubectl apply -f "$REPO_ROOT/gitops/argocd/install/namespace.yaml"
kubectl apply -f "$REPO_ROOT/gitops/argocd/install/repo-secret.yaml"

# Airflow remote-logging credentials: one random password shared by the MinIO
# user (created by the MinIO chart) and the Airflow connection. Created before
# Argo CD syncs because both charts reference the Secrets; reused on re-runs.
for ns in airflow minio; do
  kubectl get namespace "$ns" &>/dev/null || kubectl create namespace "$ns" >/dev/null
done
LOGS_PASSWORD="$(kubectl -n minio get secret velora-airflow-logs -o 'jsonpath={.data.secret-key}' 2>/dev/null | base64 --decode 2>/dev/null || true)"
[[ -n "$LOGS_PASSWORD" ]] || LOGS_PASSWORD="$(head -c 24 /dev/urandom | od -An -tx1 | tr -d ' \n')"
LOGS_CONNECTION="{\"conn_type\":\"aws\",\"login\":\"velora-airflow-logs\",\"password\":\"${LOGS_PASSWORD}\",\"extra\":{\"endpoint_url\":\"http://minio.minio.svc.cluster.local:9000\",\"region_name\":\"us-east-1\"}}"
LOGS_TMP="$(mktemp -d)"; chmod 700 "$LOGS_TMP"
printf '%s' "$LOGS_PASSWORD" > "$LOGS_TMP/secret-key"
printf '%s' "$LOGS_CONNECTION" > "$LOGS_TMP/connection"
kubectl -n minio create secret generic velora-airflow-logs --from-file="$LOGS_TMP/secret-key" \
  --dry-run=client -o yaml | kubectl apply -f - >/dev/null
kubectl -n airflow create secret generic velora-airflow-logs --from-file="$LOGS_TMP/connection" \
  --dry-run=client -o yaml | kubectl apply -f - >/dev/null
rm -rf "$LOGS_TMP"
success "Airflow remote-logging credentials ready."

# Pre-apply monitoring TLS secret and Grafana dashboard ConfigMap
kubectl create namespace monitoring 2>/dev/null || true
kubectl apply -f "$REPO_ROOT/gitops/apps/prometheus-stack/admission-secret.yaml" 2>/dev/null || true
kubectl apply -f "$REPO_ROOT/gitops/apps/prometheus-stack/grafana-dashboard.yaml" 2>/dev/null || true

MAX_HELM_ATTEMPTS=3
for attempt in $(seq 1 $MAX_HELM_ATTEMPTS); do
  info "  Helm install attempt ${attempt}/${MAX_HELM_ATTEMPTS}..."
  if helm upgrade --install argocd "$CHART_FILE" \
    --namespace "$ARGOCD_NAMESPACE" \
    --values "$REPO_ROOT/gitops/argocd/install/values.yaml" \
    --wait \
    --timeout 10m; then
    success "ArgoCD installed on attempt ${attempt}."
    break
  fi

  if [[ $attempt -eq $MAX_HELM_ATTEMPTS ]]; then
    fatal "ArgoCD Helm install failed after ${MAX_HELM_ATTEMPTS} attempts. Check: kubectl get pods -n argocd"
  fi

  warn "  Attempt ${attempt} failed. Cleaning up before retry..."
  kubectl delete jobs -n "$ARGOCD_NAMESPACE" --all --ignore-not-found 2>/dev/null || true
  sleep 10
done

# Register GitHub repo and apply App-of-Apps
info "Registering GitHub repo with ArgoCD..."
kubectl wait --for=condition=available deployment/argocd-server \
  -n "$ARGOCD_NAMESPACE" --timeout=180s

# Argo CD deploys from the remote, so an unpushed branch would sync nothing.
if [[ ! "$VELORA_GIT_REVISION" =~ ^[0-9a-f]{40}$ ]] && command -v git &>/dev/null; then
  if git ls-remote --exit-code "$GITHUB_REPO" "refs/heads/$VELORA_GIT_REVISION" "refs/tags/$VELORA_GIT_REVISION" &>/dev/null; then
    success "Revision '${VELORA_GIT_REVISION}' found in ${GITHUB_REPO}."
  else
    fatal "Revision '${VELORA_GIT_REVISION}' was not found in ${GITHUB_REPO}. Push it first or set VELORA_GIT_REVISION."
  fi
fi

APP_OF_APPS="$REPO_ROOT/gitops/argocd/apps/velora-app-of-apps.yaml"
sed -e "s#repoURL: .*#repoURL: ${GITHUB_REPO}#" \
    -e "s#targetRevision: .*#targetRevision: ${VELORA_GIT_REVISION}#" \
    -e "s#revision: .*#revision: ${VELORA_GIT_REVISION}#" \
    "$APP_OF_APPS" | kubectl apply -f -
success "App-of-Apps applied for ${GITHUB_REPO}@${VELORA_GIT_REVISION} — ArgoCD will now sync all workloads."

# Credentials & Access Info
echo ""
echo -e "${GREEN}================================================================${NC}"
echo -e "${GREEN}  Velora — ArgoCD Installation Complete!${NC}"
echo -e "${GREEN}================================================================${NC}"
echo ""
echo "  ArgoCD UI:        http://localhost:30080"
echo "  ArgoCD login:     admin / admin"
echo ""
echo "  Or use port-forward:"
echo "    ./scripts/port-forward.sh argocd"
echo ""
