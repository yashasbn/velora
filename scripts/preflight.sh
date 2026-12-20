#!/usr/bin/env bash
# =============================================================================
# scripts/preflight.sh
# Checks that this machine can run Velora before anything is created.
# Works on macOS, Linux, and Windows (inside WSL2).
#
# Usage: ./scripts/preflight.sh
# Exit code is non-zero when a blocking problem is found.
# =============================================================================
set -uo pipefail

export PATH="$PATH:/usr/local/go/bin:$HOME/go/bin:/snap/bin:/usr/local/bin"
CLUSTER="${CLUSTER_NAME:-velora}"
PROBE_IMAGE="alpine:3.20"

MIN_CPUS=4
MIN_MEM_GIB=8
REC_MEM_GIB=12
MIN_DISK_GIB=25
MIN_INOTIFY_INSTANCES=512
MIN_INOTIFY_WATCHES=524288

RED='\033[0;31m'; GREEN='\033[0;32m'; YELLOW='\033[1;33m'; CYAN='\033[0;36m'; BOLD='\033[1m'; NC='\033[0m'
FAILS=0; WARNS=0
ok()   { echo -e "  ${GREEN}✔${NC}  $*"; }
warn() { echo -e "  ${YELLOW}!${NC}  $*"; WARNS=$((WARNS + 1)); }
bad()  { echo -e "  ${RED}✘${NC}  $*"; FAILS=$((FAILS + 1)); }
hint() { echo -e "       ${CYAN}→${NC} $*"; }

echo -e "\n${BOLD}${CYAN}[velora]${NC} Preflight checks\n"

# --- Platform ------------------------------------------------------------------
OS="$(uname -s)"
case "$OS" in
  Darwin) ok "Platform: macOS ($(uname -m))" ;;
  Linux)
    if grep -qi microsoft /proc/version 2>/dev/null; then ok "Platform: Windows / WSL2 ($(uname -m))"
    else ok "Platform: Linux ($(uname -m))"; fi ;;
  MINGW*|MSYS*|CYGWIN*)
    bad "Git Bash / MSYS is not supported."
    hint "On Windows, run Velora inside WSL2 (Ubuntu). See README → Windows." ;;
  *) warn "Untested platform: $OS" ;;
esac

# --- Tools ---------------------------------------------------------------------------
need_tool() {
  if command -v "$1" >/dev/null 2>&1; then ok "$1 found"; else bad "$1 is not installed"; hint "$2"; fi
}
need_tool docker    "Install Docker Desktop, Colima, or Docker Engine (see README → Requirements)."
need_tool kind      "https://kind.sigs.k8s.io/docs/user/quick-start/#installation"
need_tool kubectl   "https://kubernetes.io/docs/tasks/tools/"
need_tool helm      "https://helm.sh/docs/intro/install/"
need_tool terraform "https://developer.hashicorp.com/terraform/install"
need_tool go        "https://go.dev/dl/ (needed to build the Velora images)"
need_tool git       "https://git-scm.com/downloads"
need_tool make      "macOS: xcode-select --install · Ubuntu/WSL: sudo apt install make"

if ! command -v docker >/dev/null 2>&1; then
  echo -e "\n${RED}${BOLD}Preflight failed${NC}: Docker is required for the remaining checks.\n"
  exit 1
fi
if ! docker info >/dev/null 2>&1; then
  bad "Docker daemon is not running"
  hint "Start Docker Desktop (or 'colima start --cpu 4 --memory 12') and re-run."
  echo -e "\n${RED}${BOLD}Preflight failed${NC} (${FAILS} problem(s)).\n"
  exit 1
fi
ok "Docker daemon is running ($(docker version --format '{{.Server.Version}}' 2>/dev/null))"

# --- Resources available to Docker -----------------------------------------------------
cpus="$(docker info --format '{{.NCPU}}' 2>/dev/null || echo 0)"
mem_bytes="$(docker info --format '{{.MemTotal}}' 2>/dev/null || echo 0)"
# Round to the nearest GiB: VMs report slightly less than their configured size.
mem_gib=$(((mem_bytes + 536870912) / 1073741824))
RESOURCE_HINT="Docker Desktop: Settings → Resources · Colima: colima start --cpu 4 --memory 12 --disk 60 · WSL2: .wslconfig memory=12GB"
if [[ "$cpus" -ge $MIN_CPUS ]]; then ok "Docker CPUs: $cpus"
else bad "Docker has $cpus CPUs; at least $MIN_CPUS are required"; hint "$RESOURCE_HINT"; fi
if [[ "$mem_gib" -ge $REC_MEM_GIB ]]; then ok "Docker memory: ${mem_gib} GiB"
elif [[ "$mem_gib" -ge $MIN_MEM_GIB ]]; then warn "Docker memory is ${mem_gib} GiB; ${REC_MEM_GIB} GiB is recommended (Airflow may be slow or restart)"; hint "$RESOURCE_HINT"
else bad "Docker has ${mem_gib} GiB memory; at least ${MIN_MEM_GIB} GiB is required"; hint "$RESOURCE_HINT"; fi

if ! docker image inspect "$PROBE_IMAGE" >/dev/null 2>&1; then
  docker pull -q "$PROBE_IMAGE" >/dev/null 2>&1 || true
fi
if docker image inspect "$PROBE_IMAGE" >/dev/null 2>&1; then
  # Disk and kernel settings are read from inside Docker, because that is the
  # VM (Docker Desktop, Colima, WSL2) whose limits Kind actually hits.
  probe="$(docker run --rm "$PROBE_IMAGE" sh -c \
    'df -Pk / | awk "NR==2 {print \$4}"; cat /proc/sys/fs/inotify/max_user_instances /proc/sys/fs/inotify/max_user_watches; cut -d" " -f1 /proc/loadavg' 2>/dev/null)"
  disk_kib="$(echo "$probe" | sed -n 1p)"; instances="$(echo "$probe" | sed -n 2p)"; watches="$(echo "$probe" | sed -n 3p)"
  load="$(echo "$probe" | sed -n 4p | cut -d. -f1)"

  if [[ -n "$load" && "$cpus" -gt 0 && "$load" -gt $((cpus * 2)) ]]; then
    warn "Docker VM is already heavily loaded (load average ${load} on ${cpus} CPUs); Velora pods may time out"
    hint "Stop other clusters/containers first (docker ps; kind get clusters)."
  fi
  others="$(kind get clusters 2>/dev/null | grep -vx "$CLUSTER" | tr '\n' ' ')"
  if [[ -n "${others// /}" ]]; then
    warn "Other Kind clusters are running: ${others}— they compete for the same CPU and memory"
    hint "Delete or stop them if Velora is slow: kind delete cluster --name <name>"
  fi

  if [[ -n "$disk_kib" ]]; then
    disk_gib=$((disk_kib / 1024 / 1024))
    # An existing cluster already holds its images, so it only needs headroom.
    kind get clusters 2>/dev/null | grep -qx "$CLUSTER" && MIN_DISK_GIB=5
    if [[ "$disk_gib" -ge $MIN_DISK_GIB ]]; then ok "Docker free disk: ${disk_gib} GiB"
    else bad "Docker has ${disk_gib} GiB free disk; about ${MIN_DISK_GIB} GiB is needed for images"; hint "Free space with 'docker system prune' or increase the Docker disk size."; fi
  fi
  if [[ -n "$instances" && -n "$watches" ]]; then
    if [[ "$instances" -ge $MIN_INOTIFY_INSTANCES && "$watches" -ge $MIN_INOTIFY_WATCHES ]]; then
      ok "inotify limits: instances=$instances watches=$watches"
    else
      bad "inotify limits too low (instances=$instances, watches=$watches); Kind worker nodes will fail to join"
      hint "Run: make fix-inotify   (sets instances=$MIN_INOTIFY_INSTANCES, watches=$MIN_INOTIFY_WATCHES in the Docker VM)"
      hint "Or use one node: TF_VAR_worker_count=0 make up"
    fi
  fi
else
  warn "Could not pull $PROBE_IMAGE; skipped disk and inotify checks (check internet access)."
fi

# --- Ports -------------------------------------------------------------------------
port_in_use() { (exec 3<>"/dev/tcp/127.0.0.1/$1") 2>/dev/null; }
if kind get clusters 2>/dev/null | grep -qx "$CLUSTER"; then
  ok "Kind cluster '$CLUSTER' already exists (ports owned by it; skipping port checks)"
else
  busy=""
  for p in 30080 30081 30090 30091 30300; do port_in_use "$p" && busy="$busy $p"; done
  if [[ -z "$busy" ]]; then ok "Kind host ports free (30080 30081 30090 30091 30300)"
  else bad "Ports already in use:${busy}"; hint "Stop whatever is listening (lsof -i :PORT) or delete an old cluster: kind delete cluster --name $CLUSTER"; fi
fi
PF_PIDS_FILE=/tmp/velora-pf-pids
listener_pids() {
  if command -v lsof >/dev/null 2>&1; then
    lsof -nP -iTCP:"$1" -sTCP:LISTEN -t 2>/dev/null
  elif command -v ss >/dev/null 2>&1; then
    ss -ltnpH "sport = :$1" 2>/dev/null | grep -o 'pid=[0-9]*' | cut -d= -f2
  fi
}
# A port is ours only if every listener is a kubectl port-forward started by
# scripts/port-forward.sh (its parent is recorded in $PF_PIDS_FILE). Unknown owners fail.
owned_by_velora_ui() {
  local pids pid ppid
  [[ -s "$PF_PIDS_FILE" ]] || return 1
  pids="$(listener_pids "$1" | sort -u)"
  [[ -n "$pids" ]] || return 1
  for pid in $pids; do
    ps -o args= -p "$pid" 2>/dev/null | grep -q 'kubectl.*port-forward' || return 1
    ppid="$(ps -o ppid= -p "$pid" 2>/dev/null | tr -d ' ')"
    grep -qx "$ppid" "$PF_PIDS_FILE" || return 1
  done
}
busy=""; ours=""
for p in 8080 8081 3000 9000 9001 9090; do
  if port_in_use "$p"; then
    if owned_by_velora_ui "$p"; then ours="$ours $p"; else busy="$busy $p"; fi
  fi
done
if [[ -n "$busy" ]]; then
  bad "Dashboard ports in use by another program:${busy}"
  hint "Free them before continuing ('make ui' needs them): lsof -nP -iTCP:PORT -sTCP:LISTEN  (Linux/WSL2: ss -ltnp 'sport = :PORT')"
elif [[ -n "$ours" ]]; then ok "Dashboard ports held by Velora's own 'make ui' port-forwards:${ours}"
else ok "Dashboard ports free (8080 8081 3000 9000 9001 9090)"; fi

echo ""
if [[ $FAILS -gt 0 ]]; then
  echo -e "${RED}${BOLD}Preflight failed${NC}: ${FAILS} problem(s), ${WARNS} warning(s). Fix the items marked ✘ and re-run.\n"
  exit 1
fi
echo -e "${GREEN}${BOLD}Preflight passed${NC} (${WARNS} warning(s)).\n"
