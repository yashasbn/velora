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

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"

	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"

	vv1 "github.com/yashasbn/velora/api/v1alpha1"
	"github.com/yashasbn/velora/internal/airflow"
)

var (
	scheme = runtime.NewScheme()
)

func init() {
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))
	utilruntime.Must(vv1.AddToScheme(scheme))
}

func main() {
	var (
		airflowBaseURL  string
		airflowUsername string
		airflowPassword string
		pollInterval    time.Duration
		llmProvider     string // "gemini", "ollama", or "mock"
		geminiAPIKey    string
		geminiModel     string
		ollamaEndpoint  string
		ollamaModel     string
	)

	flag.StringVar(&airflowBaseURL, "airflow-base-url", "http://airflow-webserver.airflow.svc.cluster.local:8080", "Airflow webserver base URL.")
	flag.StringVar(&airflowUsername, "airflow-username", "admin", "Airflow REST API username.")
	flag.StringVar(&airflowPassword, "airflow-password", "", "Airflow REST API password.")
	flag.DurationVar(&pollInterval, "poll-interval", 15*time.Second, "How often to scan for failed pipelines.")
	flag.StringVar(&llmProvider, "llm-provider", "mock", "LLM provider: 'gemini', 'ollama', or 'mock'")
	flag.StringVar(&geminiAPIKey, "gemini-api-key", "", "API key for Google Gemini")
	flag.StringVar(&geminiModel, "gemini-model", "auto", "Gemini model to use ('auto' selects the cheapest available model for the API key).")
	flag.StringVar(&ollamaEndpoint, "ollama-endpoint", "http://localhost:11434", "Endpoint for local Ollama")
	flag.StringVar(&ollamaModel, "ollama-model", "llama3.2", "Ollama model to use")

	opts := zap.Options{Development: true}
	opts.BindFlags(flag.CommandLine)
	flag.Parse()

	if airflowPassword == "" {
		airflowPassword = os.Getenv("AIRFLOW_PASSWORD")
	}
	if geminiAPIKey == "" {
		geminiAPIKey = os.Getenv("GEMINI_API_KEY")
	}
	if envModel := os.Getenv("GEMINI_MODEL"); envModel != "" {
		geminiModel = envModel
	}
	if envProvider := os.Getenv("LLM_PROVIDER"); envProvider != "" && llmProvider == "mock" {
		llmProvider = envProvider
	}

	ctrl.SetLogger(zap.New(zap.UseFlagOptions(&opts)))
	setupLog := ctrl.Log.WithName("setup")

	setupLog.Info("Starting Velora AI Failure Summarizer Service",
		"llmProvider", llmProvider,
		"pollInterval", pollInterval,
	)

	// Create cluster configuration.
	config, err := rest.InClusterConfig()
	if err != nil {
		// Fallback to local kubeconfig if running outside cluster
		setupLog.Info("Falling back to local kubeconfig")
		config, err = ctrl.GetConfig()
		if err != nil {
			setupLog.Error(err, "Failed to load Kubernetes config")
			os.Exit(1)
		}
	}

	k8sClient, err := client.New(config, client.Options{Scheme: scheme})
	if err != nil {
		setupLog.Error(err, "Failed to build Kubernetes client")
		os.Exit(1)
	}

	// Airflow REST client.
	airflowClient := airflow.NewClient(airflow.Config{
		BaseURL:  airflowBaseURL,
		Username: airflowUsername,
		Password: airflowPassword,
	})

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	llm := llmConfig{
		provider:       llmProvider,
		geminiAPIKey:   geminiAPIKey,
		geminiModel:    geminiModel,
		ollamaEndpoint: ollamaEndpoint,
		ollamaModel:    ollamaModel,
	}

	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			setupLog.Info("Shutting down Failure Summarizer")
			return
		case <-ticker.C:
			if err := runScan(ctx, k8sClient, airflowClient, llm); err != nil {
				setupLog.Error(err, "Error scanning pipelines")
			}
		}
	}
}

// runScan lists all DataPipelines and writes a failure summary for any that are
// in the "Failed" phase and do not have status.failureSummary populated yet.
func runScan(ctx context.Context, k8sClient client.Client, airflowClient airflow.Client, llm llmConfig) error {
	logger := log.FromContext(ctx).WithName("scanner")

	pipelines := &vv1.DataPipelineList{}
	if err := k8sClient.List(ctx, pipelines); err != nil {
		return fmt.Errorf("failed to list pipelines: %w", err)
	}

	for i := range pipelines.Items {
		dp := &pipelines.Items[i]
		if dp.Status.Phase != vv1.PhaseFailed || dp.Status.FailureSummary != "" {
			continue
		}

		logger.Info("Found failed pipeline without summary", "pipeline", dp.Name, "namespace", dp.Namespace)

		evidence, err := failureEvidence(ctx, airflowClient, dp)
		if err != nil {
			logger.Error(err, "Failed to retrieve failure evidence; will retry", "pipeline", dp.Name, "namespace", dp.Namespace)
			continue
		}
		summary := generateSummary(ctx, llm, dp.Name, evidence)

		// The optimistic lock stops a summary for an older run overwriting a
		// status the operator has since moved on to a newer run.
		patch := client.MergeFromWithOptions(dp.DeepCopy(), client.MergeFromWithOptimisticLock{})
		dp.Status.FailureSummary = summary
		if err := k8sClient.Status().Patch(ctx, dp, patch); err != nil {
			logger.Error(err, "Failed to patch pipeline status summary", "pipeline", dp.Name)
			continue
		}
		logger.Info("Wrote failure summary to pipeline status", "pipeline", dp.Name)
	}
	return nil
}

// failureEvidence returns the failed Airflow task's logs, or the reconcile
// error when the pipeline failed before any run happened.
func failureEvidence(ctx context.Context, airflowClient airflow.Client, dp *vv1.DataPipeline) (string, error) {
	if dp.Status.LastRunState == "failed" && dp.Status.LastRunID != "" {
		dagID := sanitizeName(dp.Name)
		taskID, try, err := airflowClient.GetFailedTaskInstance(ctx, dagID, dp.Status.LastRunID)
		if err == nil {
			var logs string
			logs, err = airflowClient.GetTaskLogs(ctx, dagID, dp.Status.LastRunID, taskID, try)
			if err == nil {
				return boundedEvidence(logs), nil
			}
		}
		return "", fmt.Errorf("retrieving task logs for Airflow run %s: %w", dp.Status.LastRunID, err)
	}
	for _, c := range dp.Status.Conditions {
		if c.Type == vv1.ConditionReady && c.Status != "True" {
			return fmt.Sprintf("error: %s", c.Message), nil
		}
	}
	return "error: the pipeline is in the Failed phase but no error details were recorded", nil
}

// maxPromptLogBytes bounds how much log text is sent to an LLM.
const maxPromptLogBytes = 12 << 10

var exceptionLine = regexp.MustCompile(`\b(?:[A-Za-z_][A-Za-z0-9_]*\.)*(?:[A-Za-z_][A-Za-z0-9_]*(?:Error|Exception|Failure)|errors\.[A-Za-z_][A-Za-z0-9_]*):`)

func boundedEvidence(logs string) string {
	if len(logs) <= maxPromptLogBytes {
		return logs
	}
	reason := errorLine(logs)
	if reason == "" || strings.Contains(tail(logs, maxPromptLogBytes), reason) {
		return tail(logs, maxPromptLogBytes)
	}
	if len(reason) > 1000 {
		reason = reason[:1000]
	}
	prefix := "Earlier error: " + reason + "\n"
	return prefix + tail(logs, maxPromptLogBytes-len(prefix))
}

type llmConfig struct {
	provider       string
	geminiAPIKey   string
	geminiModel    string
	ollamaEndpoint string
	ollamaModel    string
}

// generateSummary asks the configured provider for a root-cause summary and
// falls back to an offline, log-derived summary if the provider is unavailable.
func generateSummary(ctx context.Context, llm llmConfig, name, logs string) string {
	prompt := fmt.Sprintf("Analyze these logs for data pipeline '%s' and summarize the root cause of the failure in 1-2 plain English sentences. Do not show code tracebacks or details, keep it brief and actionable.\n\nLogs:\n%s", name, logs)

	var (
		summary string
		label   string
		err     error
	)
	switch llm.provider {
	case "gemini":
		if llm.geminiAPIKey == "" {
			err = fmt.Errorf("GEMINI_API_KEY is not set")
			break
		}
		var model string
		summary, model, err = callGemini(ctx, llm.geminiAPIKey, llm.geminiModel, prompt)
		label = fmt.Sprintf("Gemini AI Analysis (%s)", model)
	case "ollama":
		summary, err = callOllama(ctx, llm.ollamaEndpoint, llm.ollamaModel, prompt)
		label = fmt.Sprintf("Ollama AI Analysis (%s)", llm.ollamaModel)
	default:
		return "[Offline Analysis]: " + offlineSummary(logs)
	}
	if err == nil && summary != "" {
		return fmt.Sprintf("[%s]: %s", label, summary)
	}
	if err == nil {
		err = fmt.Errorf("empty response")
	}
	log.FromContext(ctx).Info("AI provider unavailable, using offline analysis", "provider", llm.provider, "error", err.Error())
	return fmt.Sprintf("[Offline Analysis, %s unavailable]: %s", llm.provider, offlineSummary(logs))
}

func errorLine(logs string) string {
	var lastException, lastWrapper, lastError, lastFailed string
	for _, line := range strings.Split(logs, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		lower := strings.ToLower(line)
		switch {
		case strings.HasPrefix(lower, "traceback"):
		case exceptionLine.MatchString(line) && strings.Contains(line, "AirflowException: Pod ") && strings.Contains(line, " returned a failure"):
			lastWrapper = line
		case exceptionLine.MatchString(line):
			lastException = line
		case strings.Contains(lower, "error") || strings.Contains(lower, "exception") || strings.Contains(lower, "fatal"):
			lastError = line
		case strings.Contains(lower, "failed"):
			lastFailed = line
		}
	}
	if lastException != "" {
		return lastException
	}
	if lastWrapper != "" {
		return lastWrapper
	}
	if lastError != "" {
		return lastError
	}
	return lastFailed
}

// offlineSummary picks the most specific error line from the logs.
func offlineSummary(logs string) string {
	reason := errorLine(logs)
	if reason == "" {
		for _, line := range strings.Split(logs, "\n") {
			if line = strings.TrimSpace(line); line != "" {
				reason = line
			}
		}
	}
	if reason == "" {
		return "The run failed without log output. Check the task in the Airflow UI."
	}
	if len(reason) > 300 {
		reason = reason[:300] + "..."
	}
	return fmt.Sprintf("The run failed with: %s. Check the full task log in Airflow for details.", reason)
}

func tail(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[len(s)-n:]
}

func callOllama(ctx context.Context, endpoint, model, prompt string) (string, error) {
	data, err := json.Marshal(map[string]any{"model": model, "prompt": prompt, "stream": false})
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(endpoint, "/")+"/api/generate", bytes.NewReader(data))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: 60 * time.Second}).Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("ollama returned status %d", resp.StatusCode)
	}
	var out struct {
		Response string `json:"response"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return "", err
	}
	return strings.TrimSpace(out.Response), nil
}

type geminiRequest struct {
	Contents []geminiContent `json:"contents"`
}

type geminiContent struct {
	Parts []geminiPart `json:"parts"`
}

type geminiPart struct {
	Text string `json:"text"`
}

type geminiResponse struct {
	Candidates []struct {
		Content struct {
			Parts []struct {
				Text string `json:"text"`
			} `json:"parts"`
		} `json:"content"`
	} `json:"candidates"`
}

var (
	cachedModel     string
	cachedModelLock sync.Mutex
)

type listModelsResponse struct {
	Models []struct {
		Name                       string   `json:"name"`
		SupportedGenerationMethods []string `json:"supportedGenerationMethods"`
	} `json:"models"`
}

// resolveCheapestModel queries the Gemini ListModels endpoint for the given API key,
// filters for models supporting generateContent, and picks the most cost-effective tier.
func resolveCheapestModel(ctx context.Context, apiKey string) string {
	cachedModelLock.Lock()
	defer cachedModelLock.Unlock()

	if cachedModel != "" {
		return cachedModel
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://generativelanguage.googleapis.com/v1beta/models", nil)
	if err != nil {
		return "gemini-flash-lite-latest"
	}
	req.Header.Set("x-goog-api-key", apiKey)

	client := &http.Client{Timeout: 8 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return "gemini-flash-lite-latest"
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "gemini-flash-lite-latest"
	}

	var listResp listModelsResponse
	if err := json.NewDecoder(resp.Body).Decode(&listResp); err != nil {
		return "gemini-flash-lite-latest"
	}

	var candidates []string
	for _, m := range listResp.Models {
		for _, method := range m.SupportedGenerationMethods {
			if method == "generateContent" {
				name := strings.TrimPrefix(m.Name, "models/")
				candidates = append(candidates, name)
				break
			}
		}
	}

	// Priority 1: flash-lite (cheapest tier)
	for _, c := range candidates {
		if c == "gemini-flash-lite-latest" {
			cachedModel = c
			return cachedModel
		}
	}
	for _, c := range candidates {
		if strings.Contains(c, "flash-lite") && !strings.Contains(c, "tts") && !strings.Contains(c, "image") {
			cachedModel = c
			return cachedModel
		}
	}

	// Priority 2: standard flash (second cheapest)
	for _, c := range candidates {
		if c == "gemini-flash-latest" {
			cachedModel = c
			return cachedModel
		}
	}
	for _, c := range candidates {
		if strings.Contains(c, "flash") && !strings.Contains(c, "tts") && !strings.Contains(c, "image") {
			cachedModel = c
			return cachedModel
		}
	}

	// Priority 3: any available model
	if len(candidates) > 0 {
		cachedModel = candidates[0]
		return cachedModel
	}

	cachedModel = "gemini-flash-lite-latest"
	return cachedModel
}

func callGemini(ctx context.Context, apiKey, model, prompt string) (string, string, error) {
	if model == "" || model == "auto" {
		model = resolveCheapestModel(ctx, apiKey)
	}

	reqBody := geminiRequest{
		Contents: []geminiContent{
			{Parts: []geminiPart{{Text: prompt}}},
		},
	}
	data, err := json.Marshal(reqBody)
	if err != nil {
		return "", model, err
	}

	endpoint := "https://generativelanguage.googleapis.com/v1beta/models/" + url.PathEscape(model) + ":generateContent"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(data))
	if err != nil {
		return "", model, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-goog-api-key", apiKey)

	client := &http.Client{Timeout: 15 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return "", model, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return "", model, fmt.Errorf("gemini api status %d (%s): %s", resp.StatusCode, model, bytes.TrimSpace(body))
	}

	var geminiResp geminiResponse
	if err := json.NewDecoder(resp.Body).Decode(&geminiResp); err != nil {
		return "", model, err
	}

	if len(geminiResp.Candidates) > 0 && len(geminiResp.Candidates[0].Content.Parts) > 0 {
		return strings.TrimSpace(geminiResp.Candidates[0].Content.Parts[0].Text), model, nil
	}
	return "", model, fmt.Errorf("no response candidates from Gemini")
}

func sanitizeName(name string) string {
	result := make([]byte, len(name))
	for i := 0; i < len(name); i++ {
		c := name[i]
		if c == '-' {
			result[i] = '_'
		} else {
			result[i] = c
		}
	}
	return string(result)
}
