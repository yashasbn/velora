# Velora — Troubleshooting & Known Issues

This document captures every error encountered during the initial bootstrap of Velora, and the fix that resolved it. Use this as a reference if you hit the same issues.

---

## First Steps

1. Run `make preflight`. It checks the most common causes of failed installs and prints the fix for each.
2. Run `make doctor`. It writes `velora-doctor-<timestamp>.txt` with node, pod, Argo CD, and Velora status plus recent logs (no secret values). Attach it when reporting a problem.

## Teardown / Stop Everything

```bash
make down                    # deletes the velora cluster, its kubeconfig, and Terraform state
./scripts/clean-images.sh    # optional: also remove cached Velora images
```

Your source code and other clusters are untouched. Recreate the platform with `make up`.

---

## Known Issues & Fixes

---

### ❌ Issue 1: `chmod` not recognized in PowerShell

**Symptom**
```
chmod : The term 'chmod' is not recognized as the name of a cmdlet...
```

**Root Cause**  
The bootstrap script was run from **Windows PowerShell** instead of WSL2. `chmod` is a POSIX command that does not exist in PowerShell.

**Fix**  
All scripts must be run from inside the **WSL2 Ubuntu terminal**, not PowerShell or CMD.

```bash
# Open WSL2 from Windows Terminal or PowerShell:
wsl -d Ubuntu

# Navigate to the project
cd /mnt/c/Projects/velora

# Then run scripts
chmod +x scripts/*.sh
./scripts/bootstrap.sh
```

---

### ❌ Issue 2: `'kind' not found in PATH`

**Symptom**
```
[FAIL]  'kind' not found in PATH
```

**Root Cause**  
`kind` was installed via `go install sigs.k8s.io/kind@latest`, which places the binary in `$HOME/go/bin`. This directory is only added to `PATH` in **interactive login shells** (via `~/.bashrc`). When the bootstrap script is invoked non-interactively from Windows, the PATH is not sourced.

**Fix**  
The bootstrap script now explicitly exports the Go binary paths at the top:

```bash
export PATH=$PATH:/usr/local/go/bin:$HOME/go/bin
```

This was added to `scripts/bootstrap.sh` so it works in any shell context.

---

### ❌ Issue 3: `'helm' not found in PATH`

**Symptom**
```
[FAIL]  'helm' not found in PATH
```

**Root Cause**  
Same root cause as Issue 2 — the script was run from a non-login shell without the full PATH.

**Fix**  
Same fix: the `export PATH` line at the top of `bootstrap.sh` covers this. Helm is installed at `/usr/local/bin/helm` via the official installer script, which is always in PATH once the script adds `/usr/local/go/bin` explicitly.

---

### ❌ Issue 4: Terraform checksum verification failure

**Symptom**
```
Error: Failed to install provider
the current package for registry.terraform.io/tehcyx/kind 0.5.1 doesn't
match any of the checksums previously recorded in the dependency lock file
```

**Root Cause**  
A `.terraform.lock.hcl` file was checked in to the repository with placeholder checksums that did not match the real provider package hashes for the Linux/AMD64 platform.

**Fix**  
Delete the lock file and let Terraform regenerate it with the correct platform checksums:

```bash
cd /mnt/c/Projects/velora/infra/terraform
rm -f .terraform.lock.hcl
terraform init -upgrade
```

Terraform will regenerate `.terraform.lock.hcl` with the correct checksums for your OS/architecture. **Commit this file** so future runs don't hit the same issue:

```bash
git add infra/terraform/.terraform.lock.hcl
git commit -m "fix(infra): add correct terraform provider lock file for linux/amd64"
```

---

### ❌ Issue 5: Redundant `provider "kind" {}` warning in Terraform

**Symptom**
```
Warning: Redundant empty provider block
  on modules/kind/main.tf line 11:
  provider "kind" {}
```

**Root Cause**  
An empty `provider "kind" {}` block was left in the child module `modules/kind/main.tf`. This was valid in older Terraform but is deprecated in Terraform >= 1.6.

**Fix**  
Removed the empty `provider "kind" {}` block from `modules/kind/main.tf`. The `required_providers` block in `terraform {}` is sufficient.

---

### ❌ Issue 6: Docker permission denied in WSL2

**Symptom**
```
permission denied while trying to connect to the Docker daemon socket at unix:///var/run/docker.sock
```

**Root Cause**  
The user account was not in the `docker` group, so Docker API calls required `sudo`.

**Fix**
```bash
sudo usermod -aG docker $USER
sudo apt install util-linux-extra   # provides newgrp
newgrp docker                       # activate the group membership immediately
```

Verify with:
```bash
docker ps   # should work without sudo
```

---

### ❌ Issue 7: Wrong WSL distribution (docker-desktop)

**Symptom**  
Tools like `go`, `kind`, `kubectl` installed correctly but not found, or you find yourself in a minimal shell with no package manager.

**Root Cause**  
You were inside the `docker-desktop` WSL2 distribution (Docker's internal Linux VM) instead of the `Ubuntu` distribution where you installed your tools.

**Fix**  
Always explicitly open the Ubuntu distribution:

```bash
# From Windows PowerShell or Terminal:
wsl -d Ubuntu
```

Set Ubuntu as the default if needed:
```bash
wsl --set-default Ubuntu
```

---

### ❌ Issue 8: ArgoCD SSL certificate error connecting to GitHub

**Symptom**
```
Failed to load target state: tls: failed to verify certificate:
x509: certificate is valid for localhost, not github.com
```

**Root Cause**  
A network-level TLS inspection tool (e.g., Lenovo Vantage, corporate proxy, or antivirus) on the host machine intercepts HTTPS traffic and presents its own certificate. Your WSL2 shell trusts this via the system CA store, but Docker containers (and thus pods inside kind) do not trust the intercepted certificate.

**Fix — Option A: Register the repo as insecure in ArgoCD**

Apply a repository configuration secret that tells ArgoCD to skip TLS verification for this specific repository:

```bash
kubectl apply -f gitops/argocd/install/repo-secret.yaml
```

The secret (`gitops/argocd/install/repo-secret.yaml`) contains:
```yaml
apiVersion: v1
kind: Secret
metadata:
  name: velora-repo-config
  namespace: argocd
  labels:
    argocd.argoproj.io/secret-type: repository
type: Opaque
stringData:
  url: https://github.com/yashasbn/velora.git
  insecure: "true"
  type: git
```

**Fix — Option B: Disable TLS interception in Docker Desktop**  
In Docker Desktop → Settings → Resources → Proxies → disable "Manual proxy configuration" if enabled, or add `github.com` to the no-proxy list.

**Fix — Option C: Add GitHub's IP directly to CoreDNS**

If redirects are looping (error: `Maximum (20) redirects followed`), the DNS resolution inside the cluster may be affected. Add GitHub's IP directly:

```bash
# Edit CoreDNS config
kubectl -n kube-system edit configmap coredns
```

Add inside the `Corefile` data, before the final `}`:
```
hosts {
    140.82.112.4 github.com
    140.82.112.4 api.github.com
    fallthrough
}
```

Then restart CoreDNS:
```bash
kubectl -n kube-system rollout restart deployment coredns
```

---

## Environment Architecture (for reference)

```
Windows
│
├── Docker Desktop
│      │
│      └── docker-desktop (WSL2 distro)
│              └── Docker Engine ◄─────────────────────────────┐
│                                                               │
└── Ubuntu (WSL2 distro)                                       │
       ├── Go 1.26.12  (/usr/local/go/bin)                     │
       ├── kubectl      (/snap/bin/kubectl)                     │
       ├── kind         ($HOME/go/bin/kind)  ─── creates ──► Docker containers
       ├── Terraform    (/snap/bin/terraform)                   │
       ├── Helm         (/usr/local/bin/helm)                   │
       └── /mnt/c/Projects/velora  (project root)
```

> **Key rule**: All scripts (`bootstrap.sh`, `port-forward.sh`, `verify-phase.sh`) must be run from the **Ubuntu WSL2** shell, not from Windows PowerShell.

---

### ❌ Issue 9: Terraform control plane node error

**Symptom**
```
Error: could not locate any control plane nodes for cluster named 'velora'. Use the --name option to select a different cluster
```

**Root Cause**  
Terraform's local state (`terraform.tfstate`) believes the `velora` cluster exists, but the Docker containers for the cluster were deleted (e.g., via a Docker prune, reboot, or manual deletion). 

**Fix**  
Delete the local Terraform state to force a fresh cluster creation:
```bash
cd /mnt/c/Projects/velora/infra/terraform
rm -f terraform.tfstate terraform.tfstate.backup
```
Then re-run `./scripts/bootstrap.sh`.

---

### ❌ Issue 10: Helm timeout during ArgoCD install

**Symptom**
```
Error: failed pre-install: 1 error occurred:
        * timed out waiting for the condition
```

**Root Cause**  
Helm uses a 5-minute timeout (`--timeout 5m`) by default for the ArgoCD installation. When installing on a fresh cluster with a slower internet connection, downloading the large ArgoCD container images from `quay.io` can take longer than 5 minutes, causing Helm's pre-install hook (`argocd-redis-secret-init` job) to time out while stuck in `ContainerCreating` (Pulling image).

**Fix**  
The image pull actually continues in the background. Wait a few more minutes for the pull to finish, and simply re-run `./scripts/bootstrap.sh`. Since the image will now be cached on the cluster node, the installation will proceed instantly.

---

### ❌ Issue 11: `quay.io` TLS handshake timeout during image pull

**Symptom**
```
Error response from daemon: Get "https://quay.io/v2/": net/http: TLS handshake timeout
```

**Root Cause**  
WSL2 running in standard NAT mode inherits dual-stack IPv4/IPv6 DNS records from the Windows host, but lacks a valid outbound IPv6 route. Go/Docker's Happy Eyeballs algorithm attempts the unroutable IPv6 addresses first, causing connection attempts to `quay.io` to hang until the client timeout triggers.

**Fix**  
`scripts/pull-images.sh` reports registry failures without changing host DNS, IPv6, or Docker settings. Check the registry connection from your Docker environment, then rerun the pull. Where supported, WSL2 users can opt into mirrored networking in `%UserProfile%\.wslconfig`:
```ini
[wsl2]
networkingMode=mirrored
```

---

### ❌ Issue 12: Kind worker nodes fail to join (`kubeadm join` timeout)

**Symptom**  
`make up` / `create-cluster.sh` fails while joining `velora-worker`, and the node's kubelet log contains `Failed to create control group inotify object: Too many open files`.

**Root Cause**  
Each Kind node runs a full systemd and kubelet, and they share the kernel's inotify limits. Docker Desktop, Colima, and many Linux distributions default to `fs.inotify.max_user_instances=128`, which is too low for three nodes ([Kind known issue](https://kind.sigs.k8s.io/docs/user/known-issues/#pod-errors-due-to-too-many-open-files)).

**Fix**  
```bash
make fix-inotify
make down && make up
```
`make fix-inotify` sets `max_user_instances=512` and `max_user_watches=524288` in the kernel Docker uses. It resets when Docker or its VM restarts. To make it permanent:

- **Linux / WSL2 with Docker Engine:** add `fs.inotify.max_user_instances=512` and `fs.inotify.max_user_watches=524288` to `/etc/sysctl.d/99-kind.conf`, then `sudo sysctl --system`.
- **Colima:** add the `sysctl -w` commands to a `provision` script in `~/.colima/default/colima.yaml`.
- **Docker Desktop:** re-run `make fix-inotify` after restarting Docker Desktop.

Alternatively, run a single-node cluster: `TF_VAR_worker_count=0 make up`.

---

### ❌ Issue 13: Argo CD apps stay `Unknown` / `ComparisonError ... connection refused`

**Symptom**  
`kubectl -n argocd get applications` shows `Unknown` or `OutOfSync` for a long time, and `argocd-repo-server` is in `CrashLoopBackOff` with liveness-probe timeouts.

**Root Cause**  
The Docker VM is CPU-starved. This usually happens when other clusters or Compose stacks are running at the same time. `make preflight` warns when the load average is above twice the CPU count.

**Fix**  
Stop other clusters/containers (`docker ps`, `kind get clusters`) or give Docker more CPUs. Velora's Argo CD values already use longer probe timeouts; once load drops, the pods recover without intervention.

---

### ❌ Issue 14: `Revision '<branch>' was not found` from `install-argocd.sh`

**Root Cause**  
Argo CD deploys from GitHub, not from your local files. The branch or tag in `VELORA_GIT_REVISION` (default `main`) does not exist in `GITHUB_REPO`.

**Fix**  
Push the branch first, or set `VELORA_GIT_REVISION` to one that exists. Local edits to `gitops/` or `helm/` only take effect after they are pushed.

---

### ❌ Issue 15: `ErrImageNeverPull` for the operator, summarizer, or trigger pods

**Root Cause**  
Velora's own images are built locally and are not pulled from a registry. They are missing from the Kind nodes, usually because the cluster was recreated without rebuilding them.

**Fix**  
```bash
make images
```

---

### ❌ Issue 16: `make e2e` fails

| Message | Cause | Fix |
|---------|-------|-----|
| `Airflow did not load DAG ...` | The scheduler has not parsed the Velora DAG file, or cannot list `DataPipeline` objects | `kubectl -n airflow logs deploy/airflow-scheduler -c scheduler`; confirm the `airflow` Argo CD app is Synced (it applies `gitops/apps/airflow/manifests`) |
| `Trigger job ... did not complete` | Wrong Airflow credentials or URL in the pipeline namespace | Re-run `./scripts/setup-pipeline-namespace.sh default analytics-warehouse events-warehouse` |
| `run ... ended in state 'failed'` for `daily-sales-etl` | The task pod could not reach Postgres or MinIO, or the image could not start | `kubectl get datapipeline daily-sales-etl -o jsonpath='{.status.failureSummary}'`, then `make samples` |
| `Timed out ... waiting for ... run` | The cluster is too slow to schedule the task pod | See Issue 13; raise the timeout with `E2E_RUN_TIMEOUT=1800 make e2e` |
| `Summarizer did not write a failureSummary` | The summarizer is not running or cannot reach Airflow | `kubectl -n velora-system logs deploy/velora-summarizer` |
| `failureSummary does not mention the real error` (summary says `Could not read served logs`) | Airflow cannot upload task logs to MinIO, so the log is lost when the task pod is deleted | See Issue 18 |

---

### ❌ Issue 17: Very slow builds or file operations on Windows

**Root Cause**  
The repository is cloned under `/mnt/c/...`, so every file access crosses the Windows/Linux boundary.

**Fix**  
Clone inside the WSL2 filesystem (for example `~/velora`) and run all commands from the Ubuntu terminal.

---

### ❌ Issue 18: Airflow task logs show `Could not read served logs` / clusters installed before remote logging

**Root Cause**  
Each Airflow task runs in a pod that is deleted when it finishes, so its logs must be uploaded to `s3://velora-logs/airflow` in MinIO. This needs the `velora-airflow-logs` Secrets (created by `scripts/install-argocd.sh`) and the matching MinIO user (created by the MinIO chart). Clusters installed before this change have neither, and still have the MinIO chart's default `console` admin user with a publicly known password.

**Fix**
```bash
VELORA_GIT_REVISION=<your-branch> ./scripts/install-argocd.sh   # creates the Secrets; Argo CD then creates the MinIO user
kubectl -n argocd annotate application minio argocd.argoproj.io/refresh=hard --overwrite
kubectl -n airflow rollout restart deploy/airflow-webserver deploy/airflow-scheduler
# Remove the old default admin user
kubectl -n minio exec deploy/minio -- sh -c 'export MC_CONFIG_DIR=$(mktemp -d); mc alias set l http://localhost:9000 "$MINIO_ROOT_USER" "$MINIO_ROOT_PASSWORD" >/dev/null; mc admin user remove l console'
```
Alternatively, recreate the cluster with `make down && make up`.
