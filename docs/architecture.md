# Velora — Architecture & Design Decisions

This document outlines the architectural blueprints, components, workflows, and core design decisions of the Velora GitOps Data Platform.

---

## Platform architecture

```mermaid
flowchart TB
    User["User"] -->|make up| Terraform["Terraform"]
    Git["Git repository"] -->|platform configuration| Argo["Argo CD"]
    User -->|kubectl apply| DP["DataPipeline resource"]
    Git -.->|optional pipeline manifests| Argo

    subgraph K8s["Kubernetes: Kind by default"]
        Terraform -->|create cluster| Argo
        Argo -->|deploy| Operator["Velora operator"]
        Argo -->|deploy| Airflow["Airflow"]
        Argo -->|deploy| MinIO["MinIO"]
        Argo -->|deploy| Summarizer["Failure summarizer"]
        Argo -->|deploy| Prom["Prometheus"]
        Prom --> Grafana["Grafana"]
        Operator -->|metrics| Prom
        DP -->|reconcile| Operator
        Operator -->|ensure bucket| MinIO
        Operator -->|create or update| Config["Pipeline ConfigMap"]
        Operator -->|create or update| Cron["CronJob"]
        Cron -->|dag-trigger REST request| Airflow
        DP -->|discover pipelines| Airflow
        Airflow -->|launch| Task["Pipeline task pod"]
        Secret["Source and MinIO Secrets"] -->|mount| Task
        Transform["SQL transform ConfigMap"] -->|mount| Task
        Task -->|CSV output| MinIO
        Airflow -->|remote task logs| MinIO
        Operator -->|observe run status| Airflow
        Summarizer -->|read failed task logs| Airflow
        Summarizer -->|write failure summary| DP
    end
    Source["PostgreSQL source"] -->|read-only SQL query| Task
    Summarizer -.->|optional| LLM["Gemini or Ollama"]
```

The operator-generated pipeline ConfigMap records pipeline configuration. The task pod separately mounts the SQL transform ConfigMap and existing source and MinIO writer Secrets. Airflow's DAG factory discovers `DataPipeline` resources and creates one DAG per pipeline.

## Pipeline execution and failure analysis

```mermaid
sequenceDiagram
    actor User
    participant K as Kubernetes API
    participant O as Velora operator
    participant C as CronJob / dag-trigger
    participant A as Airflow
    participant T as Task pod
    participant P as PostgreSQL
    participant M as MinIO
    participant S as Failure summarizer

    User->>K: Apply DataPipeline and its dependencies
    O->>K: Reconcile pipeline ConfigMap and CronJob
    O->>M: Ensure destination bucket exists
    A->>K: Discover DataPipeline and create its DAG
    C->>A: Trigger DAG run through REST API
    A->>T: Start transform task pod
    T->>P: Execute read-only SQL
    alt Successful run
        T->>M: Write CSV output
    else Failed run
        T-->>A: Report task failure and logs
    end
    A->>M: Store remote task logs
    O->>A: Poll latest DAG run state
    O->>K: Update DataPipeline status
    opt Failed pipeline
        S->>K: Find failed pipeline without a summary
        alt Airflow run failed
            S->>A: Fetch failed task logs
        else Reconciliation failed
            S->>K: Read condition error
        end
        S->>K: Write status.failureSummary
    end
```

By default, the summarizer uses offline analysis; Gemini and Ollama are optional providers. The bundled example task supports PostgreSQL sources, SQL transforms, and MinIO destinations.

---

## Core Components

1. **GitHub & ArgoCD (GitOps Engine)**:
   Argo CD monitors the configured Git revision and applies the platform configuration. Users can apply `DataPipeline` resources directly or manage them through GitOps.
2. **Velora Custom Operator**:
   A Kubernetes controller built using Go and the `kubebuilder` framework. It reconciles the state of `DataPipeline` resources by ensuring dependencies (like MinIO buckets) are provisioned, and launching the required cron schedules.
3. **Apache Airflow**:
   The workflow engine that coordinates source-to-destination pipelines. It uses the `KubernetesExecutor` to isolate executions.
4. **MinIO (S3-Compatible Storage)**:
   Acts as the data warehouse destination where transformed data is parked.
5. **Observability Stack**:
   Prometheus scrapes custom metrics exported by the operator's reconcile loop, while Grafana visualizes the operational health.
6. **AI Failure Summarizer**:
   An independent controller that watches for failed pipeline states, grabs target logs from Airflow, and annotates the `DataPipeline` status with plain-English diagnostics.

---

## Architecture Design Decisions & Tradeoffs

### 1. Programmatic Airflow Triggering vs. Shared Volume DAG Files
*   **The Anti-pattern**: In standard deployments, developers mount a shared filesystem (like NFS, EFS, or Git-Sync sidecars) to sync Python DAG files into Airflow's DAG folder. This introduces volume locking issues, replication delays, and execution drifts.
*   **Velora's Design**: A DAG factory discovers `DataPipeline` resources and creates a DAG for each pipeline. The operator reconciles a pipeline ConfigMap and a scheduled CronJob. The CronJob invokes Airflow's REST API, and the task pod mounts the referenced SQL transform and Secrets.
*   **Tradeoff**: This requires the operator/CronJob to authenticate with Airflow, but significantly improves operational decoupling and scaling.

### 2. Decoupled AI Failure Summarizer
*   **The Design**: The AI service runs as a completely separate pod and reconcile loop.
*   **Rationale**: The operator's reconcile loop must be fast, lightweight, and deterministic. Blocking reconciliation to invoke a third-party LLM (like Gemini or Ollama) violates Kubernetes controller design principles and could lead to reconcile time-outs.
*   **Tradeoff**: Requires running a second process in the cluster, but isolates dependencies cleanly.

### 3. Status Subresource with Conditions
*   **The Design**: Utilizes `metav1.Condition` objects (`Ready`, `BucketCreated`, `DAGSynced`) within the status block.
*   **Rationale**: Exposing fine-grained conditions allows automated scripts and operators to act on transition phases cleanly, instead of relying on a single, coarse `phase` string.

### 4. Kubernetes-Native Finalizer Flow
*   **The Design**: When a `DataPipeline` is deleted, the operator blocks garbage collection using a finalizer until the managed CronJob and ConfigMaps are successfully removed. MinIO buckets are preserved by default to prevent catastrophic data loss.
