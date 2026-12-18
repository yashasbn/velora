#!/usr/bin/env bash
# =============================================================================
# scripts/teardown.sh
# Deletes the Velora Kind cluster and its Terraform state. Other clusters,
# Docker images, and volumes are left untouched (use scripts/clean-images.sh
# to remove cached Velora images as well).
# =============================================================================
set -euo pipefail

export PATH="$PATH:/usr/local/go/bin:$HOME/go/bin:/snap/bin:/usr/local/bin"
REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
CLUSTER="${CLUSTER_NAME:-velora}"
KUBECONFIG_PATH="${KUBECONFIG_PATH:-$HOME/.kube/velora-config}"

TF_DIR="$REPO_ROOT/infra/terraform"
if [[ -f "$TF_DIR/terraform.tfstate" ]] && command -v terraform >/dev/null 2>&1; then
  echo "Destroying cluster '$CLUSTER' via Terraform..."
  terraform -chdir="$TF_DIR" destroy -auto-approve -input=false \
    -var="cluster_name=${CLUSTER}" -var="kubeconfig_path=${KUBECONFIG_PATH}" || true
fi
if kind get clusters 2>/dev/null | grep -qx "$CLUSTER"; then
  kind delete cluster --name "$CLUSTER"
fi
rm -f "$KUBECONFIG_PATH"
echo "Velora cluster '$CLUSTER' removed."
