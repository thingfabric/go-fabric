// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package chiptool

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestWorkflowNightlyDue runs the `code touched` job's `nightly` step
// against a stand-in gh (owner 2026-12-16): a scheduled run is not due when
// a scheduled or dispatched run on the same commit, started within 7 days,
// passed the suite, the family group `long` and the gate. A narrowed
// dispatch (group `custom`), a nightly run that skipped its legs, an older
// run, a failed one and the run itself never count; every other event is
// due.
func TestWorkflowNightlyDue(t *testing.T) {
	script := runBlockAfter(t, chiptoolWorkflow(t), "      - id: nightly")
	const runsPath = "repos/o/r/actions/workflows/chiptool.yml/runs?head_sha=s1&status=completed&per_page=100"
	jobsPath := func(id string) string { return "repos/o/r/actions/runs/" + id + "/jobs?per_page=100" }
	ago := func(d time.Duration) string { return time.Now().Add(-d).UTC().Format(time.RFC3339) }
	run := func(id, event, created string) string {
		return `{"id":` + id + `,"event":"` + event + `","created_at":"` + created + `","html_url":"https://x/` + id + `"}`
	}
	runs := func(r ...string) string { return `{"workflow_runs":[` + strings.Join(r, ",") + `]}` }
	job := func(name, conclusion string) string {
		return `{"name":"` + name + `","conclusion":"` + conclusion + `"}`
	}
	jobs := func(j ...string) string { return `{"jobs":[` + strings.Join(j, ",") + `]}` }
	const (
		suite = "chip-tool commissions the reference daemon"
		long  = "certification families (long)"
		gate  = "chip certification cases against the reference daemon"
	)
	full := jobs(job("code touched", "success"), job(suite, "success"), job("certification families (core-idm)", "success"), job(long, "success"), job(gate, "success"))
	skipped := jobs(job("code touched", "success"), job(suite, "skipped"), job(long, "skipped"), job(gate, "success"))
	custom := jobs(job("code touched", "success"), job(suite, "success"), job("certification families (custom)", "success"), job(gate, "success"))
	longFailed := jobs(job(suite, "success"), job(long, "failure"), job(gate, "failure"))

	for _, tc := range []struct {
		name     string
		event    string
		fixtures map[string]string
		want     string
	}{
		{"not a scheduled run", "workflow_dispatch", nil, "true"},
		{"a pull request", "pull_request", nil, "true"},
		{"no earlier run on the commit", "schedule", map[string]string{runsPath: runs()}, "true"},
		{"the merge's dispatched run passed the full set", "schedule", map[string]string{
			runsPath: runs(run("11", "workflow_dispatch", ago(20*time.Hour))), jobsPath("11"): full,
		}, "false"},
		{"an earlier nightly run passed the full set", "schedule", map[string]string{
			runsPath: runs(run("12", "schedule", ago(24*time.Hour))), jobsPath("12"): full,
		}, "false"},
		{"the full run is older than 7 days", "schedule", map[string]string{
			runsPath: runs(run("13", "workflow_dispatch", ago(8*24*time.Hour))), jobsPath("13"): full,
		}, "true"},
		{"only a nightly run that skipped its legs", "schedule", map[string]string{
			runsPath: runs(run("14", "schedule", ago(24*time.Hour))), jobsPath("14"): skipped,
		}, "true"},
		{"only a dispatch that named families", "schedule", map[string]string{
			runsPath: runs(run("15", "workflow_dispatch", ago(2*time.Hour))), jobsPath("15"): custom,
		}, "true"},
		{"the long group failed", "schedule", map[string]string{
			runsPath: runs(run("16", "workflow_dispatch", ago(2*time.Hour))), jobsPath("16"): longFailed,
		}, "true"},
		{"a pull request's run on the commit does not count", "schedule", map[string]string{
			runsPath: runs(run("17", "pull_request", ago(2*time.Hour))),
		}, "true"},
		{"the run itself is skipped", "schedule", map[string]string{
			runsPath: runs(run("99", "schedule", ago(time.Minute))),
		}, "true"},
		{"a skipped nightly, then the full run behind it", "schedule", map[string]string{
			runsPath:       runs(run("14", "schedule", ago(2*time.Hour)), run("11", "workflow_dispatch", ago(26*time.Hour))),
			jobsPath("14"): skipped, jobsPath("11"): full,
		}, "false"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bin, _ := apiStub(t, tc.fixtures)
			out := filepath.Join(t.TempDir(), "output")
			env := []string{
				"PATH=" + bin + ":" + os.Getenv("PATH"), "GH_TOKEN=x", "REPO=o/r", "SHA=s1", "RUN_ID=99",
				"EVENT=" + tc.event, "GITHUB_OUTPUT=" + out,
			}
			if got := runStepScript(t, script, env); got != 0 {
				t.Fatalf("exit %d, want 0", got)
			}
			data, err := os.ReadFile(out)
			if err != nil {
				t.Fatal(err)
			}
			if got := outputValue(string(data), "due"); got != tc.want {
				t.Errorf("due=%q, want %q", got, tc.want)
			}
		})
	}
}
