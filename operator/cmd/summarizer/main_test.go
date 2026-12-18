package main

import (
	"strings"
	"testing"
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

func TestOfflineSummaryWithoutLogs(t *testing.T) {
	if got := offlineSummary("  \n"); !strings.Contains(got, "without log output") {
		t.Fatalf("unexpected summary for empty logs: %q", got)
	}
}
