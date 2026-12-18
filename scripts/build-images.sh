#!/usr/bin/env bash
# =============================================================================
# scripts/build-images.sh
# Builds the three Velora images (operator, dag-trigger, summarizer) for the
# host architecture and loads them into the Kind cluster.
#
# Usage: ./scripts/build-images.sh
# =============================================================================
set -euo pipefail

export PATH="$PATH:/usr/local/go/bin:$HOME/go/bin:/snap/bin:/usr/local/bin"
REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
CLUSTER="${CLUSTER_NAME:-velora}"

RED='\033[0;31m'; GREEN='\033[0;32m'; YELLOW='\033[1;33m'; CYAN='\033[0;36m'; NC='\033[0m'
info()    { echo -e "${CYAN}[INFO]${NC}  $*"; }
success() { echo -e "${GREEN}[OK]${NC}    $*"; }
warn()    { echo -e "${YELLOW}[WARN]${NC}  $*"; }
fatal()   { echo -e "${RED}[FAIL]${NC}  $*" >&2; exit 1; }

IMAGES=(
  "ghcr.io/yashasbn/velora-operator:latest"
  "ghcr.io/yashasbn/velora-dag-trigger:latest"
  "ghcr.io/yashasbn/velora-summarizer:latest"
)

info "Building Velora images..."
make -C "$REPO_ROOT/operator" docker-build \
  IMG="${IMAGES[0]}" DAG_TRIGGER_IMG="${IMAGES[1]}" SUMMARIZER_IMG="${IMAGES[2]}"
success "Images built."

if ! nodes=$(kind get nodes --name "$CLUSTER" 2>/dev/null) || [[ -z "$nodes" ]]; then
  warn "Kind cluster '${CLUSTER}' is not running; images were built but not loaded."
  exit 0
fi

load_platform_image() (
  local img="$1" platform archive
  platform=$(docker image inspect --format '{{.Os}}/{{.Architecture}}' "$img")
  archive=$(mktemp "${TMPDIR:-/tmp}/velora-image.XXXXXX")
  trap 'rm -f -- "$archive"' EXIT
  docker image save --platform "$platform" --output "$archive" "$img"
  kind load image-archive "$archive" --name "$CLUSTER"
)

for img in "${IMAGES[@]}"; do
  info "Loading $img into Kind..."
  if ! kind load docker-image "$img" --name "$CLUSTER"; then
    warn "Kind image import failed; retrying with a single-platform archive (Docker 28+)."
    load_platform_image "$img"
  fi
done

# Restart running Velora workloads so they pick up the freshly loaded images.
export KUBECONFIG="${KUBECONFIG:-$HOME/.kube/velora-config}"
for d in velora-operator velora-summarizer; do
  if kubectl -n velora-system get deploy "$d" >/dev/null 2>&1; then
    kubectl -n velora-system rollout restart deploy "$d" >/dev/null
  fi
done
success "Velora images loaded into Kind cluster '${CLUSTER}'."
