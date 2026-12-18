/*
Copyright 2026 Velora Authors.

This program is free software: you can redistribute it and/or modify
it under the terms of the GNU General Public License as published by
the Free Software Foundation, either version 3 of the License, or
(at your option) any later version.

This program is distributed in the hope that it will be useful,
but WITHOUT ANY WARRANTY; without even the implied warranty of
MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
GNU General Public License for more details.

You should have received a copy of the GNU General Public License
along with this program.  If not, see <https://www.gnu.org/licenses/>.
*/

package airflow

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sync"
	"time"
)

// Client is the interface the reconciler and failure summarizer use to
// interact with Airflow's REST API.
// Defined as an interface so tests can substitute a fake.
type Client interface {
	// TriggerDAGRun triggers a new DAG run for the given DAG ID.
	TriggerDAGRun(ctx context.Context, dagID string, conf map[string]any) (*DAGRun, error)

	// GetDAGRunStatus returns the current state of a DAG run.
	GetDAGRunStatus(ctx context.Context, dagID, runID string) (*DAGRun, error)

	// GetLatestDAGRun returns the most recent run, or nil if there is none.
	GetLatestDAGRun(ctx context.Context, dagID string) (*DAGRun, error)

	// GetFailedTaskInstance returns the task ID and try number of a failed task.
	GetFailedTaskInstance(ctx context.Context, dagID, runID string) (string, int, error)

	// GetTaskLogs returns the log output for a specific task instance.
	// Used by the Failure Summarizer service in Phase 5.
	GetTaskLogs(ctx context.Context, dagID, runID, taskID string, tryNumber int) (string, error)
}

// DAGRun represents an Airflow DAG run response.
type DAGRun struct {
	DAGID       string     `json:"dag_id"`
	DagRunID    string     `json:"dag_run_id"`
	State       string     `json:"state"` // "queued", "running", "success", "failed"
	LogicalDate time.Time  `json:"logical_date"`
	StartDate   *time.Time `json:"start_date,omitempty"`
	EndDate     *time.Time `json:"end_date,omitempty"`
}

// httpClient implements Client via Airflow's REST API.
type httpClient struct {
	baseURL    string
	username   string
	password   string
	httpClient *http.Client
}

// Config holds connection settings for the Airflow client.
type Config struct {
	BaseURL  string // e.g. "http://airflow-webserver.airflow.svc.cluster.local:8080"
	Username string
	Password string
	Timeout  time.Duration
}

// NewClient creates a new Airflow REST API client.
func NewClient(cfg Config) Client {
	timeout := cfg.Timeout
	if timeout == 0 {
		timeout = 30 * time.Second
	}
	return &httpClient{
		baseURL:  cfg.BaseURL,
		username: cfg.Username,
		password: cfg.Password,
		httpClient: &http.Client{
			Timeout: timeout,
		},
	}
}

// TriggerDAGRun triggers a DAG run via POST /api/v1/dags/{dag_id}/dagRuns.
// This is how the Velora operator drives Airflow — it never writes Python
// files to a shared volume.
func (c *httpClient) TriggerDAGRun(ctx context.Context, dagID string, conf map[string]any) (*DAGRun, error) {
	body := map[string]any{
		"dag_run_id": fmt.Sprintf("velora_%s", time.Now().UTC().Format("20060102T150405.000000000Z")),
		"conf":       conf,
	}
	var run DAGRun
	if err := c.doJSON(ctx, http.MethodPost, "/api/v1/dags/"+url.PathEscape(dagID)+"/dagRuns", body, &run); err != nil {
		return nil, fmt.Errorf("triggering dag run: %w", err)
	}
	return &run, nil
}

// GetDAGRunStatus fetches the status of a DAG run via GET /api/v1/dags/{dag_id}/dagRuns/{run_id}.
func (c *httpClient) GetDAGRunStatus(ctx context.Context, dagID, runID string) (*DAGRun, error) {
	var run DAGRun
	path := "/api/v1/dags/" + url.PathEscape(dagID) + "/dagRuns/" + url.PathEscape(runID)
	if err := c.doJSON(ctx, http.MethodGet, path, nil, &run); err != nil {
		return nil, fmt.Errorf("getting dag run status: %w", err)
	}
	return &run, nil
}

// GetLatestDAGRun returns the most recently started run of a DAG, or nil when
// the DAG has no runs or is not registered in Airflow yet.
func (c *httpClient) GetLatestDAGRun(ctx context.Context, dagID string) (*DAGRun, error) {
	var page struct {
		DAGRuns []DAGRun `json:"dag_runs"`
	}
	path := "/api/v1/dags/" + url.PathEscape(dagID) + "/dagRuns?order_by=-start_date&limit=1"
	if err := c.doJSON(ctx, http.MethodGet, path, nil, &page); err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil, nil
		}
		return nil, fmt.Errorf("listing dag runs: %w", err)
	}
	if len(page.DAGRuns) == 0 {
		return nil, nil
	}
	return &page.DAGRuns[0], nil
}

// GetFailedTaskInstance returns the ID and try number of a failed task in a run.
func (c *httpClient) GetFailedTaskInstance(ctx context.Context, dagID, runID string) (string, int, error) {
	var page struct {
		TaskInstances []struct {
			TaskID    string `json:"task_id"`
			State     string `json:"state"`
			TryNumber int    `json:"try_number"`
		} `json:"task_instances"`
	}
	path := "/api/v1/dags/" + url.PathEscape(dagID) + "/dagRuns/" + url.PathEscape(runID) + "/taskInstances"
	if err := c.doJSON(ctx, http.MethodGet, path, nil, &page); err != nil {
		return "", 0, fmt.Errorf("listing task instances: %w", err)
	}
	for _, ti := range page.TaskInstances {
		if ti.State == "failed" || ti.State == "upstream_failed" {
			if ti.TryNumber < 1 {
				ti.TryNumber = 1
			}
			return ti.TaskID, ti.TryNumber, nil
		}
	}
	return "", 0, fmt.Errorf("no failed task instance in run %q", runID)
}

// GetTaskLogs fetches task log output via GET /api/v1/dags/{dag_id}/dagRuns/{run_id}/taskInstances/{task_id}/logs/{try_number}.
// Used by the Phase 5 Failure Summarizer.
func (c *httpClient) GetTaskLogs(ctx context.Context, dagID, runID, taskID string, tryNumber int) (string, error) {
	path := fmt.Sprintf("/api/v1/dags/%s/dagRuns/%s/taskInstances/%s/logs/%d",
		url.PathEscape(dagID), url.PathEscape(runID), url.PathEscape(taskID), tryNumber)

	resp, err := c.do(ctx, http.MethodGet, path, nil, "text/plain")
	if err != nil {
		return "", fmt.Errorf("fetching task logs: %w", err)
	}
	defer resp.Body.Close()

	logs, err := io.ReadAll(io.LimitReader(resp.Body, maxLogBytes))
	if err != nil {
		return "", fmt.Errorf("reading log body: %w", err)
	}
	return string(logs), nil
}

// ErrNotFound is returned when Airflow responds with HTTP 404.
var ErrNotFound = errors.New("not found")

// maxLogBytes bounds how much task log output is read into memory.
const maxLogBytes = 1 << 20

func (c *httpClient) do(ctx context.Context, method, path string, body any, accept string) (*http.Response, error) {
	var reader io.Reader
	if body != nil {
		payload, err := json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("marshaling request: %w", err)
		}
		reader = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, reader)
	if err != nil {
		return nil, fmt.Errorf("creating request: %w", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", accept)
	req.SetBasicAuth(c.username, c.password)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		defer resp.Body.Close()
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		if resp.StatusCode == http.StatusNotFound {
			return nil, fmt.Errorf("airflow returned 404: %s: %w", bytes.TrimSpace(b), ErrNotFound)
		}
		return nil, fmt.Errorf("airflow returned %d: %s", resp.StatusCode, bytes.TrimSpace(b))
	}
	return resp, nil
}

func (c *httpClient) doJSON(ctx context.Context, method, path string, body, out any) error {
	resp, err := c.do(ctx, method, path, body, "application/json")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return fmt.Errorf("decoding response: %w", err)
	}
	return nil
}

// ---------------------------------------------------------------------------
// Fake client for testing
// ---------------------------------------------------------------------------

// FakeClient is an in-memory Airflow client for unit tests.
type FakeClient struct {
	mu           sync.Mutex
	TriggerError error
	StatusError  error
	LogsContent  string
	Runs         map[string]*DAGRun
}

// NewFakeClient creates a new FakeClient.
func NewFakeClient() *FakeClient {
	return &FakeClient{Runs: make(map[string]*DAGRun)}
}

// SetRun records the latest run for a DAG.
func (f *FakeClient) SetRun(dagID string, run *DAGRun) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Runs[dagID] = run
}

func (f *FakeClient) TriggerDAGRun(_ context.Context, dagID string, _ map[string]any) (*DAGRun, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.TriggerError != nil {
		return nil, f.TriggerError
	}
	run := &DAGRun{DAGID: dagID, DagRunID: "fake-run-id", State: "queued"}
	f.Runs[dagID] = run
	return run, nil
}

func (f *FakeClient) GetDAGRunStatus(_ context.Context, dagID, _ string) (*DAGRun, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.StatusError != nil {
		return nil, f.StatusError
	}
	if run, ok := f.Runs[dagID]; ok {
		return run, nil
	}
	return nil, fmt.Errorf("run not found")
}

func (f *FakeClient) GetLatestDAGRun(_ context.Context, dagID string) (*DAGRun, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.StatusError != nil {
		return nil, f.StatusError
	}
	return f.Runs[dagID], nil
}

func (f *FakeClient) GetFailedTaskInstance(_ context.Context, _, _ string) (string, int, error) {
	return "transform", 1, nil
}

func (f *FakeClient) GetTaskLogs(_ context.Context, _, _, _ string, _ int) (string, error) {
	return f.LogsContent, nil
}
