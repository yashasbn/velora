#!/usr/bin/env bash
# =============================================================================
# scripts/bootstrap.sh
# Kept for compatibility; equivalent to `make up`. Environment variables such
# as GITHUB_REPO, VELORA_GIT_REVISION, and TF_VAR_worker_count are passed on.
# =============================================================================
set -euo pipefail
REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
exec make -C "$REPO_ROOT" up
