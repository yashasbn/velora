"""Velora DAG factory.

Creates one Airflow DAG per DataPipeline custom resource. The DAG ID is the
pipeline name with hyphens replaced by underscores, matching the ID the Velora
operator's CronJob triggers.

Each DAG has a single ``transform`` task that starts a pod in the pipeline's
namespace. The pod mounts, by Kubernetes reference only:

* the source Secret (``spec.source.secretRef``): host, port, username, password, dbname
* the transform ConfigMap (``spec.transformRef`` = ``<configmap>/<key>``)
* the ``velora-minio-writer`` Secret: endpoint, access-key, secret-key

so Airflow itself never reads pipeline credentials. The pod runs the SQL in a
read-only transaction and writes the result as CSV to
``s3://<spec.destination.bucket>/<pipeline>/<run_id>.csv``.
"""

from __future__ import annotations

import logging
import re
from datetime import datetime, timedelta

from airflow import DAG
from airflow.providers.cncf.kubernetes.operators.pod import KubernetesPodOperator
from kubernetes import client as k8s_client
from kubernetes import config as k8s_config
from kubernetes.client import models as k8s

log = logging.getLogger(__name__)

MINIO_SECRET = "velora-minio-writer"
RUNNER_SERVICE_ACCOUNT = "velora-pipeline-runner"

RUNNER = r'''
import csv, io, os, pathlib, re, sys

def read(directory, *keys):
    for key in keys:
        path = pathlib.Path(directory, key)
        if path.exists():
            return path.read_text().strip()
    sys.exit(f"error: key {keys[0]!r} is missing from the Secret mounted at {directory}")

if os.environ["SOURCE_TYPE"] != "postgres":
    sys.exit(f"error: unsupported source type {os.environ['SOURCE_TYPE']!r}; only 'postgres' is supported")
if os.environ["DEST_TYPE"] != "minio":
    sys.exit(f"error: unsupported destination type {os.environ['DEST_TYPE']!r}; only 'minio' is supported")
if os.environ["TRANSFORM"] != "sql":
    sys.exit(f"error: unsupported transform {os.environ['TRANSFORM']!r}; only 'sql' is supported")

import boto3, psycopg2
from botocore.config import Config

sql_path = pathlib.Path("/velora/transform", os.environ["TRANSFORM_KEY"])
if not sql_path.exists():
    sys.exit(f"error: transform key {os.environ['TRANSFORM_KEY']!r} not found in ConfigMap {os.environ['TRANSFORM_CONFIGMAP']!r}")
sql = sql_path.read_text()

src = "/velora/source"
conn = psycopg2.connect(
    host=read(src, "host"),
    port=int(read(src, "port")),
    user=read(src, "username", "user"),
    password=read(src, "password"),
    dbname=read(src, "dbname", "database"),
    connect_timeout=15,
)
conn.set_session(readonly=True)
with conn, conn.cursor() as cur:
    cur.execute(sql)
    columns = [d[0] for d in cur.description]
    rows = cur.fetchall()
conn.close()

buf = io.StringIO()
writer = csv.writer(buf)
writer.writerow(columns)
writer.writerows(rows)

dst = "/velora/destination"
s3 = boto3.client(
    "s3",
    endpoint_url=read(dst, "endpoint"),
    aws_access_key_id=read(dst, "access-key"),
    aws_secret_access_key=read(dst, "secret-key"),
    region_name="us-east-1",
    config=Config(signature_version="s3v4", retries={"max_attempts": 3}),
)
run_id = re.sub(r"[^A-Za-z0-9._-]", "_", os.environ["RUN_ID"])
key = f"{os.environ['PIPELINE_NAME']}/{run_id}.csv"
s3.put_object(Bucket=os.environ["BUCKET"], Key=key, Body=buf.getvalue().encode(), ContentType="text/csv")
print(f"Wrote {len(rows)} rows to s3://{os.environ['BUCKET']}/{key}")
'''


def _parse_duration(value: str | None, default: timedelta) -> timedelta:
    match = re.fullmatch(r"\s*(\d+)\s*([smh])\s*", value or "")
    if not match:
        return default
    amount, unit = int(match.group(1)), match.group(2)
    return {"s": timedelta(seconds=amount), "m": timedelta(minutes=amount), "h": timedelta(hours=amount)}[unit]


def _list_pipelines() -> list[dict]:
    k8s_config.load_incluster_config()
    api = k8s_client.CustomObjectsApi()
    result = api.list_cluster_custom_object("velora.dev", "v1alpha1", "datapipelines", _request_timeout=15)
    return sorted(result.get("items", []), key=lambda p: (p["metadata"]["namespace"], p["metadata"]["name"]))


def _build_dag(pipeline: dict) -> DAG:
    meta, spec = pipeline["metadata"], pipeline.get("spec", {})
    name, namespace = meta["name"], meta["namespace"]
    # Optional mounts let the runner fail fast with a clear message instead of
    # the pod waiting in ContainerCreating for a missing Secret or ConfigMap.
    image = spec.get("image", {})
    source = spec.get("source", {})
    destination = spec.get("destination", {})
    resources = spec.get("resources", {})
    timeout = _parse_duration(spec.get("timeout"), timedelta(hours=1))

    transform_configmap, _, transform_key = (spec.get("transformRef") or "").partition("/")

    limits = {k: v for k, v in (("cpu", resources.get("cpu")), ("memory", resources.get("memory"))) if v}

    with DAG(
        dag_id=name.replace("-", "_"),
        description=f"Velora DataPipeline {namespace}/{name}",
        schedule=None,  # The operator's CronJob owns the schedule.
        start_date=datetime(2024, 1, 1),
        catchup=False,
        max_active_runs=1,
        is_paused_upon_creation=False,
        dagrun_timeout=timeout,
        tags=["velora", namespace],
        default_args={
            "retries": int(spec.get("retries", 0)),
            "retry_delay": timedelta(seconds=30),
            "execution_timeout": timeout,
        },
    ) as dag:
        KubernetesPodOperator(
            task_id="transform",
            name=f"velora-{name}",
            namespace=namespace,
            in_cluster=True,
            image=f"{image.get('repository', 'apache/airflow')}:{image.get('tag', '2.9.3')}",
            image_pull_policy=image.get("pullPolicy", "IfNotPresent"),
            cmds=["python", "-c", RUNNER],
            env_vars={
                "PIPELINE_NAME": name,
                "RUN_ID": "{{ run_id }}",
                "SOURCE_TYPE": source.get("type", ""),
                "DEST_TYPE": destination.get("type", ""),
                "BUCKET": destination.get("bucket", ""),
                "TRANSFORM": spec.get("transform", ""),
                "TRANSFORM_CONFIGMAP": transform_configmap,
                "TRANSFORM_KEY": transform_key,
                "PYTHONDONTWRITEBYTECODE": "1",
                "HOME": "/tmp",
            },
            labels={"app.kubernetes.io/managed-by": "velora", "velora.dev/pipeline": name},
            service_account_name=RUNNER_SERVICE_ACCOUNT,
            volumes=[
                k8s.V1Volume(name="source", secret=k8s.V1SecretVolumeSource(secret_name=source.get("secretRef", ""), optional=True)),
                k8s.V1Volume(name="destination", secret=k8s.V1SecretVolumeSource(secret_name=MINIO_SECRET, optional=True)),
                k8s.V1Volume(name="transform", config_map=k8s.V1ConfigMapVolumeSource(name=transform_configmap or "missing-transform-ref", optional=True)),
                k8s.V1Volume(name="tmp", empty_dir=k8s.V1EmptyDirVolumeSource()),
            ],
            volume_mounts=[
                k8s.V1VolumeMount(name="source", mount_path="/velora/source", read_only=True),
                k8s.V1VolumeMount(name="destination", mount_path="/velora/destination", read_only=True),
                k8s.V1VolumeMount(name="transform", mount_path="/velora/transform", read_only=True),
                k8s.V1VolumeMount(name="tmp", mount_path="/tmp"),
            ],
            container_resources=k8s.V1ResourceRequirements(requests=limits, limits=limits),
            security_context=k8s.V1PodSecurityContext(
                run_as_non_root=True,
                run_as_user=50000,
                seccomp_profile=k8s.V1SeccompProfile(type="RuntimeDefault"),
            ),
            container_security_context=k8s.V1SecurityContext(
                allow_privilege_escalation=False,
                read_only_root_filesystem=True,
                capabilities=k8s.V1Capabilities(drop=["ALL"]),
            ),
            get_logs=True,
            on_finish_action="delete_pod",
            startup_timeout_seconds=300,
        )
    return dag


_seen: set[str] = set()
for _pipeline in _list_pipelines():
    _dag_id = _pipeline["metadata"]["name"].replace("-", "_")
    if _dag_id in _seen:
        log.warning(
            "Skipping DataPipeline %s/%s: DAG ID %s is already used by a pipeline in another namespace",
            _pipeline["metadata"]["namespace"], _pipeline["metadata"]["name"], _dag_id,
        )
        continue
    _seen.add(_dag_id)
    globals()[_dag_id] = _build_dag(_pipeline)
