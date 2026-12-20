#!/usr/bin/env bash
# =============================================================================
# scripts/fix-inotify.sh
# Raises the kernel inotify limits that Kind multi-node clusters need
# (https://kind.sigs.k8s.io/docs/user/known-issues/#pod-errors-due-to-too-many-open-files).
#
# The change is applied through a short-lived privileged container, so it hits
# the kernel Docker actually uses: the Docker Desktop / Colima VM on macOS and
# Windows, or the host kernel on Linux. It lasts until that VM/host restarts;
# see docs/troubleshooting.md for making it permanent.
# =============================================================================
set -euo pipefail

INSTANCES=512
WATCHES=524288

current="$(docker run --rm alpine:3.20 cat /proc/sys/fs/inotify/max_user_instances /proc/sys/fs/inotify/max_user_watches)"
cur_instances="$(echo "$current" | sed -n 1p)"
cur_watches="$(echo "$current" | sed -n 2p)"
[[ "$cur_instances" -gt "$INSTANCES" ]] && INSTANCES="$cur_instances"
[[ "$cur_watches" -gt "$WATCHES" ]] && WATCHES="$cur_watches"

echo "Setting fs.inotify.max_user_instances=$INSTANCES fs.inotify.max_user_watches=$WATCHES in the Docker kernel..."
docker run --rm --privileged alpine:3.20 sh -c \
  "sysctl -w fs.inotify.max_user_instances=$INSTANCES fs.inotify.max_user_watches=$WATCHES"
echo "Done. This resets when Docker / the VM restarts; re-run 'make fix-inotify' if preflight flags it again."
