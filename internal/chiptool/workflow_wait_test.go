// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package chiptool

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// Issue 782: a release pull request whose base commit's chip-tool run is
// still in progress shows the wait instead of a failure (the gate's step
// `show the wait`), and chiptool-release-wait.yml re-runs its verdict and
// gate jobs once that run has ended. These tests run both scripts against
// a stand-in gh.

// apiStub writes a stand-in gh into a new directory and returns that
// directory (to go first on PATH) and the file the stand-in logs its
// writing calls to. `gh api <path> --jq <filter>` applies filter (with jq)
// to fixtures[path]; a path with no fixture fails the call. `gh api -X
// <method> <path> …` appends its arguments, one call per line, to the log,
// and fails when fixtures["fail "+method+" "+path] is set.
func apiStub(t *testing.T, fixtures map[string]string) (bin, log string) {
	t.Helper()
	if _, err := exec.LookPath("jq"); err != nil {
		t.Fatalf("jq, which gh's --jq runs, is not on PATH: %v", err)
	}
	dir := t.TempDir()
	bin = filepath.Join(dir, "bin")
	data := filepath.Join(dir, "data")
	for _, d := range []string{bin, data} {
		if err := os.Mkdir(d, 0o750); err != nil {
			t.Fatal(err)
		}
	}
	key := regexp.MustCompile(`[^A-Za-z0-9._-]`)
	for path, body := range fixtures {
		if err := os.WriteFile(filepath.Join(data, key.ReplaceAllString(path, "_")), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	log = filepath.Join(dir, "calls")
	stub := "#!/usr/bin/env bash\nset -euo pipefail\n" +
		"[ \"$1\" = api ] || { echo \"unexpected gh call: $*\" >&2; exit 2; }\n" +
		"shift\n" +
		"if [ \"$1\" = -X ]; then\n" +
		"  printf '%s\\n' \"$*\" >>\"$CALLS\"\n" +
		"  f=$(printf '%s' \"fail $2 $3\" | tr -c 'A-Za-z0-9._-' '_')\n" +
		"  if [ -e \"$DATA/$f\" ]; then echo 'gh: HTTP 403' >&2; exit 1; fi\n" +
		"  exit 0\n" +
		"fi\n" +
		"[ \"$2\" = --jq ] || { echo \"unexpected gh call: $*\" >&2; exit 2; }\n" +
		"f=$(printf '%s' \"$1\" | tr -c 'A-Za-z0-9._-' '_')\n" +
		"[ -e \"$DATA/$f\" ] || { echo \"unexpected gh path: $1\" >&2; exit 2; }\n" +
		"jq -r \"$3\" \"$DATA/$f\"\n"
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(stub), 0o700); err != nil { //nolint:gosec // a test stand-in
		t.Fatal(err)
	}
	t.Setenv("DATA", data)
	t.Setenv("CALLS", log)
	return bin, log
}

// calls returns the writing calls the stand-in logged, one per line.
func calls(t *testing.T, log string) []string {
	t.Helper()
	data, err := os.ReadFile(log)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimRight(string(data), "\n"), "\n")
}

// TestWorkflowGateShowsTheWait runs the gate's `show the wait` step: on a
// pending verdict it puts a check run in progress under the gate's name
// and long-on-base's on the head commit, linked to the base run and
// carrying its id for chiptool-release-wait.yml; on any other verdict it
// completes every such check run with the gate's conclusion, and leaves
// check runs it did not make alone.
func TestWorkflowGateShowsTheWait(t *testing.T) {
	wf := chiptoolWorkflow(t)
	script := runBlockAfter(t, wf, "- name: show the wait")
	const checks = "repos/o/r/commits/h1/check-runs?status=in_progress&per_page=100"
	waiting := `{"check_runs":[
		{"id":501,"external_id":"chiptool-base-run:41","app":{"slug":"github-actions"}},
		{"id":502,"external_id":"chiptool-base-run:41","app":{"slug":"github-actions"}},
		{"id":503,"external_id":"5f2c-job-uuid","app":{"slug":"github-actions"}},
		{"id":504,"external_id":"chiptool-base-run:41","app":{"slug":"another-app"}},
		{"id":505,"external_id":null,"app":{"slug":"github-actions"}}
	]}`
	for _, tc := range []struct {
		name     string
		state    string
		outcome  string
		runID    string
		fixtures map[string]string
		want     int
		calls    []string // a substring of each logged call, in order
	}{
		{"pending", "pending", "failure", "41", nil, 0, []string{
			"-X POST repos/o/r/check-runs --silent -f name=chip-tool verdicts on the base commit -f head_sha=h1 -f status=in_progress -f external_id=chiptool-base-run:41 -f details_url=https://example.invalid/runs/41",
			"-X POST repos/o/r/check-runs --silent -f name=chip certification cases against the reference daemon -f head_sha=h1 -f status=in_progress -f external_id=chiptool-base-run:41 -f details_url=https://example.invalid/runs/41",
		}},
		{"pending without a run id", "pending", "failure", "", nil, 1, nil},
		{"pending, the check run refused", "pending", "failure", "41", map[string]string{"fail POST repos/o/r/check-runs": ""}, 1, []string{"-X POST repos/o/r/check-runs"}},
		{"passed after the wait", "", "success", "", map[string]string{checks: waiting}, 0, []string{
			"-X PATCH repos/o/r/check-runs/501 --silent -f status=completed -f conclusion=success",
			"-X PATCH repos/o/r/check-runs/502 --silent -f status=completed -f conclusion=success",
		}},
		{"failed after the wait", "", "failure", "", map[string]string{checks: waiting}, 0, []string{
			"-X PATCH repos/o/r/check-runs/501 --silent -f status=completed -f conclusion=failure",
			"-X PATCH repos/o/r/check-runs/502 --silent -f status=completed -f conclusion=failure",
		}},
		{"nothing waited for", "", "success", "", map[string]string{checks: `{"check_runs":[]}`}, 0, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bin, log := apiStub(t, tc.fixtures)
			env := []string{
				"PATH=" + bin + ":" + os.Getenv("PATH"), "GH_TOKEN=x", "REPO=o/r", "HEAD=h1",
				"STATE=" + tc.state, "OUTCOME=" + tc.outcome, "RUN_ID=" + tc.runID,
				"RUN_URL=https://example.invalid/runs/41", "LEFT=certification families (long); ",
			}
			if got := runStepScript(t, script, env); got != tc.want {
				t.Errorf("exit %d, want %d", got, tc.want)
			}
			got := calls(t, log)
			if len(got) != len(tc.calls) {
				t.Fatalf("%d writing calls, want %d:\n%s", len(got), len(tc.calls), strings.Join(got, "\n"))
			}
			for i, want := range tc.calls {
				if !strings.Contains(got[i], want) {
					t.Errorf("call %d:\n  %s\nwant it to contain\n  %s", i, got[i], want)
				}
			}
			if tc.state == "pending" && len(got) == 2 {
				for _, c := range got {
					for _, want := range []string{"run 41", "certification families (long)", "moves the base commit and restarts the wait"} {
						if !strings.Contains(c, want) {
							t.Errorf("the wait shown does not say %q: %s", want, c)
						}
					}
				}
			}
		})
	}
}

// waitWorkflow returns .github/workflows/chiptool-release-wait.yml.
func waitWorkflow(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", "chiptool-release-wait.yml"))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// TestWorkflowReleaseWaitTrigger: chiptool-release-wait.yml starts on the
// completion of chiptool.yml by the name chiptool.yml carries, checks out
// nothing, and the job names it reads are the jobs chiptool.yml has.
func TestWorkflowReleaseWaitTrigger(t *testing.T) {
	wf, chip := waitWorkflow(t), chiptoolWorkflow(t)
	name := regexp.MustCompile(`(?m)^name: (.+)$`).FindStringSubmatch(chip)
	if name == nil {
		t.Fatal("chiptool.yml has no top-level name, which chiptool-release-wait.yml's workflow_run names")
	}
	if !strings.Contains(wf, "    workflows: ["+name[1]+"]\n    types: [completed]\n") {
		t.Errorf("chiptool-release-wait.yml does not start on the completion of %q", name[1])
	}
	for _, forbidden := range []string{"actions/checkout", "download-artifact", "pull_request_target"} {
		if strings.Contains(wf, forbidden) {
			t.Errorf("chiptool-release-wait.yml uses %s; it must run nothing of a pull request", forbidden)
		}
	}
	for _, job := range []string{"chip-tool verdicts on the base commit"} {
		if !strings.Contains(chip, "    name: "+job+"\n") {
			t.Errorf("chiptool.yml has no job %q, which chiptool-release-wait.yml re-runs", job)
		}
		if !strings.Contains(wf, `select(.name == "`+job+`")`) {
			t.Errorf("chiptool-release-wait.yml does not look up %q", job)
		}
	}
	if !strings.Contains(chip, `prefix="chiptool-base-run:"`) || !strings.Contains(wf, `prefix="chiptool-base-run:"`) {
		t.Error("the gate and chiptool-release-wait.yml do not share the external_id prefix chiptool-base-run:")
	}
}

// TestWorkflowReleaseWaitReruns runs chiptool-release-wait.yml's step: it
// re-runs `chip-tool verdicts on the base commit` (and with it the gate)
// of every open release pull request of this repository whose head shows
// a wait for a base run that has ended, once the pull request's own run
// has completed — and only when that run's attempt started before the base
// run ended, so it never re-runs in a loop.
func TestWorkflowReleaseWaitReruns(t *testing.T) {
	script := runBlockAfter(t, waitWorkflow(t), "  reevaluate:")
	const (
		pulls   = "repos/o/r/pulls?state=open&base=main&per_page=100"
		checks1 = "repos/o/r/commits/h1/check-runs?status=in_progress&per_page=100"
		runs1   = "repos/o/r/actions/workflows/chiptool.yml/runs?head_sha=h1&event=pull_request&per_page=1"
		jobs1   = "repos/o/r/actions/runs/71/jobs?filter=latest&per_page=100"
		base41  = "repos/o/r/actions/runs/41"
		rerun   = "-X POST repos/o/r/actions/jobs/7101/rerun --silent"
	)
	pr := func(ref, repo string) string {
		return `[{"number":789,"head":{"sha":"h1","ref":"` + ref + `","repo":{"full_name":"` + repo + `"}}}]`
	}
	wait := `{"check_runs":[{"id":501,"external_id":"chiptool-base-run:41","app":{"slug":"github-actions"}},{"id":503,"external_id":"5f2c","app":{"slug":"github-actions"}}]}`
	prRun := func(status, started string) string {
		return `{"workflow_runs":[{"id":71,"status":"` + status + `","run_started_at":"` + started + `"}]}`
	}
	baseRun := func(status, ended string) string { return `{"status":"` + status + `","updated_at":"` + ended + `"}` }
	jobs := `{"jobs":[{"id":7100,"name":"code touched"},{"id":7101,"name":"chip-tool verdicts on the base commit"},{"id":7102,"name":"chip certification cases against the reference daemon"}]}`
	due := map[string]string{
		pulls: pr("release/v0.40.0", "o/r"), checks1: wait, runs1: prRun("completed", "2026-12-15T05:40:00Z"),
		base41: baseRun("completed", "2026-12-15T09:05:00Z"), jobs1: jobs,
	}
	with := func(k, v string) map[string]string {
		m := map[string]string{k: v}
		for dk, dv := range due {
			if dk != k {
				m[dk] = dv
			}
		}
		return m
	}
	for _, tc := range []struct {
		name     string
		fixtures map[string]string
		want     int
		rerun    bool
	}{
		{"the base run ended after the pull request's run", due, 0, true},
		{"the base run still in progress", with(base41, baseRun("in_progress", "2026-12-15T06:00:00Z")), 0, false},
		{"the pull request's run still in progress", with(runs1, prRun("in_progress", "2026-12-15T05:40:00Z")), 0, false},
		{"the attempt started after the base run ended", with(runs1, prRun("completed", "2026-12-15T09:06:00Z")), 0, false},
		{"no wait shown", with(checks1, `{"check_runs":[{"id":503,"external_id":"5f2c","app":{"slug":"github-actions"}}]}`), 0, false},
		{"a wait shown by another app", with(checks1, `{"check_runs":[{"id":501,"external_id":"chiptool-base-run:41","app":{"slug":"another-app"}}]}`), 0, false},
		{"not a release pull request", with(pulls, pr("feature/x", "o/r")), 0, false},
		{"a release branch of a fork", with(pulls, pr("release/v0.40.0", "fork/r")), 0, false},
		{"no open pull request", with(pulls, `[]`), 0, false},
		{"the run has no verdict job", with(jobs1, `{"jobs":[{"id":7100,"name":"code touched"}]}`), 1, false},
		{"the re-run refused", with("fail POST repos/o/r/actions/jobs/7101/rerun", ""), 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bin, log := apiStub(t, tc.fixtures)
			env := []string{"PATH=" + bin + ":" + os.Getenv("PATH"), "GH_TOKEN=x", "REPO=o/r"}
			if got := runStepScript(t, script, env); got != tc.want {
				t.Errorf("exit %d, want %d", got, tc.want)
			}
			got := calls(t, log)
			var want []string
			if tc.rerun {
				want = []string{rerun}
			}
			if strings.Join(got, "\n") != strings.Join(want, "\n") {
				t.Errorf("writing calls:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
			}
		})
	}
}
