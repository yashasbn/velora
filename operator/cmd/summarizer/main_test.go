package main

import (
	"context"
	"errors"
	"strings"
	"testing"

	vv1 "github.com/yashasbn/velora/api/v1alpha1"
	"github.com/yashasbn/velora/internal/airflow"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func TestOfflineSummaryReportsLastErrorLine(t *testing.T) {
	logs := `[2026-12-18] INFO - Starting transform
Traceback (most recent call last):
  File "/opt/airflow/run.py", line 10, in <module>
psycopg2.errors.UndefinedTable: relation "raw_transactions" does not exist
[2026-12-18] INFO - Marking task as FAILED.`

	got := offlineSummary(logs)
	if !strings.Contains(got, "UndefinedTable") {
		t.Fatalf("summary does not mention the failure: %q", got)
	}

	got = offlineSummary("psycopg2.errors.UndefinedTable: relation \"raw_transactions\" does not exist\nINFO - done")
	if !strings.Contains(got, "raw_transactions") {
		t.Fatalf("summary should prefer the error line over the trailing info line: %q", got)
	}
}

func TestFailureEvidencePreservesExceptionBeforeLongPodDump(t *testing.T) {
	client := airflow.NewFakeClient()
	client.LogsContent = "[base] psycopg2.errors.UndefinedTable: relation \"table_that_does_not_exist\" does not exist\n" +
		strings.Repeat("pod specification details\n", 4000) + " 'reason': 'Error',\n" +
		"airflow.exceptions.AirflowException: Pod broken returned a failure.\n"
	dp := &vv1.DataPipeline{}
	dp.Name = "broken"
	dp.Status.LastRunID = "run"
	dp.Status.LastRunState = "failed"

	evidence, err := failureEvidence(context.Background(), client, dp)
	if err != nil {
		t.Fatal(err)
	}
	if len(evidence) > maxPromptLogBytes {
		t.Fatalf("evidence is too long: %d bytes", len(evidence))
	}
	if got := offlineSummary(evidence); !strings.Contains(got, "table_that_does_not_exist") {
		t.Fatalf("summary lost the actual error: %s", got)
	}
}

type failingLogsClient struct {
	airflow.Client
}

func (c failingLogsClient) GetTaskLogs(context.Context, string, string, string, int) (string, error) {
	return "", errors.New("temporary Airflow failure")
}

type testK8sClient struct {
	client.Client
	pipeline *vv1.DataPipeline
}

func (c *testK8sClient) List(_ context.Context, list client.ObjectList, _ ...client.ListOption) error {
	list.(*vv1.DataPipelineList).Items = []vv1.DataPipeline{*c.pipeline.DeepCopy()}
	return nil
}

func (c *testK8sClient) Status() client.SubResourceWriter {
	return testStatusWriter{pipeline: c.pipeline}
}

type testStatusWriter struct {
	client.SubResourceWriter
	pipeline *vv1.DataPipeline
}

func (w testStatusWriter) Patch(_ context.Context, obj client.Object, _ client.Patch, _ ...client.SubResourcePatchOption) error {
	w.pipeline.Status = obj.(*vv1.DataPipeline).Status
	return nil
}

func TestRunScanRetriesFailedLogFetch(t *testing.T) {
	ctx := context.Background()
	dp := &vv1.DataPipeline{
		ObjectMeta: metav1.ObjectMeta{Name: "broken", Namespace: "default"},
		Status: vv1.DataPipelineStatus{
			Phase: vv1.PhaseFailed, LastRunID: "run", LastRunState: "failed",
		},
	}
	k8sClient := &testK8sClient{pipeline: dp}
	airflowClient := airflow.NewFakeClient()
	airflowClient.LogsContent = "ValueError: actual failure"
	if err := runScan(ctx, k8sClient, failingLogsClient{airflowClient}, llmConfig{}); err != nil {
		t.Fatal(err)
	}
	if dp.Status.FailureSummary != "" {
		t.Fatalf("temporary fetch failure was saved as a summary: %s", dp.Status.FailureSummary)
	}
	if err := runScan(ctx, k8sClient, airflowClient, llmConfig{}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(dp.Status.FailureSummary, "actual failure") {
		t.Fatalf("summary was not generated after retry: %s", dp.Status.FailureSummary)
	}
}

func TestOfflineSummaryWithoutLogs(t *testing.T) {
	if got := offlineSummary("  \n"); !strings.Contains(got, "without log output") {
		t.Fatalf("unexpected summary for empty logs: %q", got)
	}
}
