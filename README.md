# Velora — GitOps Data Platform

Declarative data pipeline provisioning and reconciliation on Kubernetes.

## Developer Experience

**Before Velora**
1. Create and test an Apache Airflow DAG in Python.
2. Manually provision target storage buckets (e.g. S3, GCS, MinIO).
3. Securely share connection secrets (e.g., PostgreSQL credentials) to the DAG.
4. Manually configure retry parameters, schedules, and timeouts.
5. Set up dashboard metrics, alerts, and SLOs.
6. Deploy the DAG to shared volume / Git repository.
7. Verify all components are wired correctly.

**After Velora**
```bash
kubectl apply -f pipeline.yaml
```

Applying this single file handles bucket provisioning, configuration propagation, scheduling, and monitoring automatically.

---

## Tech Stack
- **Cluster**: `kind` (Kubernetes in Docker) for local development, `GKE` for cloud.
- **IaC**: Terraform to provision local `kind` and cloud-optional infrastructure.
- **GitOps**: ArgoCD to manage Git-to-cluster synchronization.
- **Operator**: Custom Go operator built with `kubebuilder` (v4).
- **Orchestration**: Apache Airflow driven programmatically via REST API (KubernetesExecutor).
- **Storage**: MinIO (S3-compatible, self-hosted) for pipeline outputs.
- **Observability**: Prometheus + Grafana stack with custom metrics.

---

## Architecture

```mermaid
graph TD
    %% Define styles/colors
    classDef git fill:#F05032,stroke:#333,stroke-width:2px,color:#fff;
    classDef k8s fill:#326CE5,stroke:#333,stroke-width:2px,color:#fff;
    classDef operator fill:#00ADD8,stroke:#333,stroke-width:2px,color:#fff;
    classDef workload fill:#F5A623,stroke:#333,stroke-width:2px,color:#fff;
    classDef obs fill:#E6522C,stroke:#333,stroke-width:2px,color:#fff;

    %% Nodes
    GitPush["Git Push"] --> Github["GitHub Repository"]:::git
    Github --> ArgoCD["ArgoCD Sync"]:::git
    ArgoCD --> K8sAPI["Kubernetes API Server"]:::k8s
    K8sAPI --> CRD["DataPipeline CRD"]:::k8s
    CRD --> Operator["Velora Operator"]:::operator

    subgraph Provisioning ["Platform Reconciliation (Operator Loop)"]
        Operator --> MinIO["MinIO Buckets"]:::workload
        Operator --> Config["ConfigMaps / Secrets"]:::workload
        Operator --> Cron["CronJob / Airflow REST API"]:::workload
    end

    subgraph Runtime ["Pipeline Execution"]
        Cron --> AirflowRun["Airflow Pipeline Run"]:::workload
        Config --> AirflowRun
        MinIO --> AirflowRun
    end

    subgraph Telemetry ["Observability Stack"]
        Operator --> PromMetrics["Prometheus Metrics"]:::obs
        AirflowRun --> PromMetrics
        PromMetrics --> Grafana["Grafana Dashboard"]:::obs
        PromMetrics --> Alertmanager["Alertmanager Alerts"]:::obs
    end

    subgraph AI ["AI Root Cause Analysis"]
        AirflowRun -- "On Failure" --> FailureSvc["Failure Summarizer Service"]:::obs
        FailureSvc --> LLM["LLM (Gemini / Ollama)"]
        LLM --> UpdateStatus["Update status.failureSummary"]:::k8s
        UpdateStatus --> CRD
    end
```

---


## Requirements

Run every command from the repository root in a Bash terminal.

| Host | Where to run Velora | Container runtime |
|------|---------------------|-------------------|
| macOS (Intel or Apple silicon) | macOS terminal | Docker Desktop, or Colima (`colima start --cpu 4 --memory 12 --disk 60`) |
| Linux | Linux terminal | Docker Engine (your user in the `docker` group) |
| Windows 10/11 | Ubuntu under WSL2 — not PowerShell, CMD, or Git Bash | Docker Desktop with WSL2 integration enabled for Ubuntu |

**Resources available to Docker:** at least 4 CPUs, 8 GiB memory (12 GiB recommended), and 25 GiB free disk. Stop other local clusters first; they compete for the same CPU.

| Tool | Min Version | Installation |
|------|-------------|---------------|
| **Docker** | 28+ | [Docker installation](https://docs.docker.com/get-docker/) |
| **Go** | 1.26.12+ | [Go downloads](https://go.dev/dl/) (builds the Velora images) |
| **Terraform** | 1.6+ | [Terraform installation](https://developer.hashicorp.com/terraform/install) |
| **Helm** | 3.x | [Helm installation](https://helm.sh/docs/intro/install/) |
| **kubectl** | 1.30+ | [Kubernetes tools](https://kubernetes.io/docs/tasks/tools/) |
| **kind** | 0.23+ | [kind installation](https://kind.sigs.k8s.io/docs/user/quick-start/#installation) |
| **Make, Git** | — | macOS: `xcode-select --install` · Ubuntu/WSL2: `sudo apt install make git` |

**Windows:** install WSL2 and Ubuntu (`wsl --install -d Ubuntu`), enable *Settings → Resources → WSL integration → Ubuntu* in Docker Desktop, give WSL2 enough memory in `%UserProfile%\.wslconfig` (`[wsl2]` / `memory=12GB`), then clone this repository **inside the Ubuntu filesystem** (for example `~/velora`, not `/mnt/c/...`) and run everything from the Ubuntu terminal.

---

## Quick Start

```bash
make preflight   # checks tools, Docker CPU/memory/disk, kernel limits, and ports
make up          # creates the cluster and deploys everything (~15–30 min the first time)
make e2e         # proves a pipeline really runs and a failure is really diagnosed
```

`make preflight` stops with an exact fix for anything that would break the install. The most common one is low inotify limits, which make Kind worker nodes fail to join; fix it with `make fix-inotify` (it must be re-run after Docker or the VM restarts). It also fails if another program is using a dashboard port (8080, 8081, 3000, 9000, 9001, 9090); ports held by Velora's own `make ui` are fine, so re-running `make up` is safe.

`make up` runs these steps, each of which can also be run on its own:

| Step | Script | What it does |
|------|--------|--------------|
| 1 | `scripts/pull-images.sh` | Downloads third-party images to the host once, avoiding pull timeouts inside Kind |
| 2 | `scripts/create-cluster.sh` | Creates the `velora` Kind cluster (1 control plane + 2 workers) with Terraform |
| 3 | `scripts/load-images.sh` | Loads the cached images into the cluster nodes |
| 4 | `scripts/build-images.sh` | Builds the operator, DAG-trigger, and summarizer images and loads them into Kind |
| 5 | `scripts/install-argocd.sh` | Installs Argo CD and the app-of-apps, which deploys Airflow, MinIO, Prometheus/Grafana, and the operator |
| 6 | `scripts/wait-for-platform.sh` | Waits until every Argo CD application is Synced and Healthy |
| 7 | `scripts/setup-samples.sh` | Deploys a demo Postgres database and the two sample pipelines |
| 8 | `scripts/verify-phase.sh 5` | Checks every component |

Argo CD deploys from GitHub, not from your local checkout. By default it uses the `main` branch of `https://github.com/yashasbn/velora.git`. To deploy a fork or another branch, push it first and run, for example:

```bash
GITHUB_REPO=https://github.com/<you>/velora.git VELORA_GIT_REVISION=my-branch make up
```

On machines with less memory, `TF_VAR_worker_count=0 make up` creates a single-node cluster instead.

### What `make e2e` verifies

1. Triggers the `daily-sales-etl` pipeline through its CronJob, waits for the Airflow run to succeed, confirms the CSV output exists in MinIO (`analytics-warehouse/daily-sales-etl/<run>.csv`), and checks that the `DataPipeline` status recorded the successful run.
2. Creates a pipeline with broken SQL, waits for it to fail, and checks that the pipeline phase becomes `Failed` and the summarizer writes a `failureSummary` that names the real database error. The temporary pipeline is removed afterwards.

It exits non-zero if anything does not work. If it fails, run `make doctor` and see [docs/troubleshooting.md](docs/troubleshooting.md).

### GitHub Actions checks

Pull requests to `main` and pushes to `main` run two checks in parallel:

- **Linux / three-node E2E:** runs preflight, installs the default Kind cluster, and runs `make e2e` against the checked-out revision. Budget roughly 20–40 minutes.
- **Windows / WSL2 build and smoke:** runs inside Ubuntu on a Windows runner. Checks the Bash scripts, builds the Go binaries, and runs the operator tests. Budget roughly 5–15 minutes. This does not start Docker Desktop or Kind; use the Quick Start in WSL2 to verify the full Windows setup.

### Dashboards

New Kind clusters publish ports only on `127.0.0.1`. Run the port-forwards in a separate terminal:

```bash
make ui
```

| Service | URL | Credentials |
|---------|-----|-------------|
| **Argo CD** | [http://localhost:8080](http://localhost:8080) | `admin` / `admin` |
| **Airflow** | [http://localhost:8081](http://localhost:8081) | `admin` / `admin` (login required) |
| **Grafana** | [http://localhost:3000](http://localhost:3000) | `admin` / `admin` |
| **MinIO Console** | [http://localhost:9001](http://localhost:9001) | `velora` / `velora-minio-secret` |

These are demo credentials for a local cluster; do not expose these ports to a network.

### Running Your Own Pipeline

A `DataPipeline` needs a few objects in its namespace. Create them once per namespace, listing every destination bucket its pipelines use:

```bash
./scripts/setup-pipeline-namespace.sh <namespace> <bucket> [bucket...]
```

This creates a dedicated Airflow user that can only trigger DAGs, a MinIO user that can only read and write the listed buckets, and a task service account without Kubernetes API access. Then provide:

- a Secret with the source connection (`host`, `port`, `username`, `password`, `dbname`), referenced by `spec.source.secretRef`;
- a ConfigMap with the SQL, referenced by `spec.transformRef` as `<configmap>/<key>`.

See `pipelines/` and `examples/` for complete examples. Each pipeline becomes an Airflow DAG automatically (`my-pipeline` → `my_pipeline`). Its status shows the result of the latest Airflow run:

```bash
kubectl get datapipelines
kubectl get datapipeline daily-sales-etl -o jsonpath='{.status.lastRunState}{"\n"}{.status.failureSummary}{"\n"}'
```

### AI Failure Summaries

The summarizer reads the failed task's logs and writes `status.failureSummary`. With no LLM configured it extracts the most relevant error lines. To use an LLM, set one of these Helm values on the `velora-operator` chart:

- `summarizer.ollamaEndpoint` (and optionally `summarizer.ollamaModel`) for a local Ollama server;
- `summarizer.geminiApiKeySecret`: the name of a Secret in `velora-system` with key `api-key`.

### Developing Velora

```bash
make test     # operator unit and integration tests (no Docker or cluster needed)
make images   # rebuild the Velora images and reload them into the running cluster
make samples  # reinstall the demo database and sample pipelines
```

`make test` downloads Kubernetes envtest binaries for your OS and architecture. To use preinstalled binaries, set `KUBEBUILDER_ASSETS`.

For manual `kubectl` use, load the session-only environment (it sets `KUBECONFIG` for the current terminal only):

```bash
source scripts/env.sh
```

---

## Cluster Recovery

If you see `connection refused` errors from `kubectl`:
```
dial tcp 127.0.0.1:XXXXX: connect: connection refused
```

This means the kind cluster is not running. Common causes:
- Docker Desktop was restarted
- WSL2 was rebooted
- The cluster was accidentally deleted

**To fix:**

```bash
# 1. Make sure Docker is running
docker info

# 2. Check if the kind cluster still exists
kind get clusters

# 3a. If "velora" is listed — the cluster exists but may need a restart:
#     Docker restart usually recovers it. Just wait ~30s after Docker starts.
docker restart velora-control-plane 2>/dev/null || true
docker restart velora-worker 2>/dev/null || true
docker restart velora-worker2 2>/dev/null || true
sleep 10
kubectl cluster-info

# 3b. If "velora" is NOT listed — recreate it:
make up
```

---

## Teardown

```bash
make down                    # deletes the velora cluster, its kubeconfig, and Terraform state
./scripts/clean-images.sh    # optional: also remove the cached Velora images from Docker
```

Other clusters, images, and volumes are not touched.

---

## Troubleshooting

Hit an error? See **[docs/troubleshooting.md](docs/troubleshooting.md)** for known issues and fixes:

| Error | Cause | Fix |
|-------|-------|-----|
| `env: $'bash\r': No such file or directory` | CRLF line endings | Fixed via `.gitattributes`. Re-clone or run `dos2unix` on scripts |
| `chmod` not recognized | Running in PowerShell | Switch to WSL2 Ubuntu |
| `kind` / `helm` not found | Missing from PATH | Add `/snap/bin` and `$HOME/go/bin` to PATH |
| `connection refused` on kubectl | Cluster not running | See **Cluster Recovery** above |
| `timed out waiting for the condition` | Image pull timeout | Bootstrap now pre-loads images; re-run `make up` |
| Worker node fails to join (`Too many open files`) | Low inotify limits in Docker VM | `make fix-inotify`, then `make down && make up` |
| Argo CD apps `Unknown`, repo-server restarting | Docker VM CPU-starved | Stop other clusters; see troubleshooting Issue 13 |
| `ErrImageNeverPull` on Velora pods | Velora images not loaded | `make images` |
| `make e2e` fails | See message | Run `make doctor`; see troubleshooting Issue 16 |
| Docker permission denied | User not in docker group | `sudo usermod -aG docker $USER` then re-login |
| ArgoCD SSL certificate error | Repo secret misconfigured | Check `gitops/argocd/install/repo-secret.yaml` has `insecure: "true"` |
| Wrong WSL distro (`docker-desktop`) | Default WSL not Ubuntu | `wsl --set-default Ubuntu` |

---

## Future Work

Planned enhancements and roadmap items for the Velora platform:

- **Multi-Cloud Storage Providers:** Extend `DataPipeline` destination capabilities beyond MinIO to native AWS S3, Google Cloud Storage (GCS), and Azure Blob Storage via pluggable storage drivers.
- **Automated Self-Healing Controller:** Implement an automated remediation operator loop to handle transient data pipeline failures (e.g. exponential backoff connection retries, auto-restart on OOMKilled).
- **Notification Webhooks:** Add Slack, Discord, and PagerDuty alert integrations directly in the AI Failure Summarizer service so engineers receive instant natural-language diagnostics in communication channels.
- **Fine-Grained Multi-Tenancy & RBAC:** Namespace-isolated pipeline definitions with resource quotas, vault-managed secrets injection, and team-based role bindings.
- **Local LLM Offline Fallback:** Native Ollama / vLLM fallback provider within the cluster for air-gapped environments without external internet connectivity.

---

## License

This project is licensed under the **GNU General Public License v3.0 (GPLv3)** — see the [LICENSE](LICENSE) file for details.
