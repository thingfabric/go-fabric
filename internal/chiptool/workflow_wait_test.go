// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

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
	waitingEarlier := `{"check_runs":[
		{"id":499,"external_id":"chiptool-base-run:39","app":{"slug":"github-actions"}},
		{"id":501,"external_id":"chiptool-base-run:41","app":{"slug":"github-actions"}}
	]}`
	const (
		post1 = "-X POST repos/o/r/check-runs --silent -f name=chip-tool verdicts on the base commit -f head_sha=h1 -f status=in_progress -f external_id=chiptool-base-run:41 -f details_url=https://example.invalid/runs/41"
		post2 = "-X POST repos/o/r/check-runs --silent -f name=chip certification cases against the reference daemon -f head_sha=h1 -f status=in_progress -f external_id=chiptool-base-run:41 -f details_url=https://example.invalid/runs/41"
	)
	for _, tc := range []struct {
		name     string
		state    string
		outcome  string
		runID    string
		fixtures map[string]string
		want     int
		calls    []string // a substring of each logged call, in order
	}{
		{"pending", "pending", "failure", "41", map[string]string{checks: `{"check_runs":[]}`}, 0, []string{post1, post2}},
		// A wait for another run is over (L2): completed neutral, the
		// waits for run 41 left open.
		{"pending, a wait for an earlier run", "pending", "failure", "41", map[string]string{checks: waitingEarlier}, 0, []string{
			post1, post2, "-X PATCH repos/o/r/check-runs/499 --silent -f status=completed -f conclusion=neutral",
		}},
		// Reading or completing other waits is best effort (M2).
		{"pending, the check runs unreadable", "pending", "failure", "41", nil, 0, []string{post1, post2}},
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
		// A transient API error never turns a passed gate red (M2).
		{"passed, the check runs unreadable", "", "success", "", nil, 0, nil},
		{"passed, a completion refused", "", "success", "", map[string]string{checks: waiting, "fail PATCH repos/o/r/check-runs/501": ""}, 0, []string{
			"-X PATCH repos/o/r/check-runs/501 --silent -f status=completed -f conclusion=success",
			"-X PATCH repos/o/r/check-runs/502 --silent -f status=completed -f conclusion=success",
		}},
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
			if tc.state == "pending" && len(got) >= 2 {
				for _, c := range got[:2] {
					for _, want := range []string{"run 41", "certification families (long)", "cancels this one", "updated onto main", "the wait starts again on the new base commit"} {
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
	// A run chiptool-on-merge.yml dispatches with the GITHUB_TOKEN raises
	// no workflow_run event when it ends; the schedule finds that case.
	if !strings.Contains(wf, "  schedule:\n    - cron: \"7 * * * *\"\n") {
		t.Error("chiptool-release-wait.yml has no hourly schedule; a base run dispatched with the GITHUB_TOKEN would never re-evaluate a waiting pull request")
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
	if !regexp.MustCompile(`(?m)^permissions: \{\}$`).MatchString(wf) {
		t.Error("chiptool-release-wait.yml does not set permissions: {} at the top")
	}
	perms := regexp.MustCompile(`(?m)^ {4}permissions:\n((?: {6}.*\n)+)`).FindAllStringSubmatch(wf, -1)
	var got []string
	if len(perms) == 1 {
		for _, l := range strings.Split(strings.TrimRight(perms[0][1], "\n"), "\n") {
			got = append(got, strings.TrimSpace(strings.SplitN(l, "#", 2)[0]))
		}
	}
	if want := []string{"actions: write", "checks: read", "pull-requests: read"}; len(perms) != 1 || strings.Join(got, ";") != strings.Join(want, ";") {
		t.Errorf("chiptool-release-wait.yml's job permissions are %q (%d blocks), want exactly %q", got, len(perms), want)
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
		ended41 = "repos/o/r/actions/runs/41/jobs?filter=latest&per_page=100"
		rerun   = "-X POST repos/o/r/actions/jobs/7101/rerun --silent"
	)
	pr := func(num, sha, ref, repo string) string {
		return `{"number":` + num + `,"head":{"sha":"` + sha + `","ref":"` + ref + `","repo":{"full_name":"` + repo + `"}}}`
	}
	one := func(ref, repo string) string { return "[" + pr("789", "h1", ref, repo) + "]" }
	wait := func(id string) string {
		return `{"check_runs":[{"id":501,"external_id":"chiptool-base-run:` + id + `","app":{"slug":"github-actions"}},{"id":503,"external_id":"5f2c","app":{"slug":"github-actions"}}]}`
	}
	prRun := func(id, status, started string) string {
		return `{"workflow_runs":[{"id":` + id + `,"status":"` + status + `","run_started_at":"` + started + `"}]}`
	}
	baseRun := func(status string) string { return `{"status":"` + status + `","updated_at":"2026-12-16T00:00:00Z"}` }
	// The base run ended when its last job did, not at updated_at (L3).
	baseJobs := `{"jobs":[{"completed_at":"2026-12-15T08:10:00Z"},{"completed_at":"2026-12-15T09:05:00Z"},{"completed_at":null}]}`
	jobs := func(run string) string {
		return `{"jobs":[{"id":` + run + `00,"name":"code touched"},{"id":` + run + `01,"name":"chip-tool verdicts on the base commit"},{"id":` + run + `02,"name":"chip certification cases against the reference daemon"}]}`
	}
	due := map[string]string{
		pulls: one("release/v0.40.0", "o/r"), checks1: wait("41"), runs1: prRun("71", "completed", "2026-12-15T05:40:00Z"),
		base41: baseRun("completed"), ended41: baseJobs, jobs1: jobs("71"),
	}
	with := func(set map[string]string, drop ...string) map[string]string {
		m := map[string]string{}
		for k, v := range due {
			m[k] = v
		}
		for _, k := range drop {
			delete(m, k)
		}
		for k, v := range set {
			m[k] = v
		}
		return m
	}
	// Two release pull requests: #789 first, whose lookups the case
	// breaks, then #790, waiting for run 42, due for a re-run (M1).
	second := map[string]string{
		pulls: "[" + pr("789", "h1", "release/v0.40.0", "o/r") + "," + pr("790", "h2", "release/nested-v0.40.0", "o/r") + "]",
		"repos/o/r/commits/h2/check-runs?status=in_progress&per_page=100":                         wait("42"),
		"repos/o/r/actions/workflows/chiptool.yml/runs?head_sha=h2&event=pull_request&per_page=1": prRun("72", "completed", "2026-12-15T05:41:00Z"),
		"repos/o/r/actions/runs/42":                                 baseRun("completed"),
		"repos/o/r/actions/runs/42/jobs?filter=latest&per_page=100": baseJobs,
		"repos/o/r/actions/runs/72/jobs?filter=latest&per_page=100": jobs("72"),
	}
	const rerun2 = "-X POST repos/o/r/actions/jobs/7201/rerun --silent"
	for _, tc := range []struct {
		name     string
		fixtures map[string]string
		want     int
		calls    []string
	}{
		{"the base run ended after the pull request's run", due, 0, []string{rerun}},
		{"the base run still in progress", with(map[string]string{base41: baseRun("in_progress")}), 0, nil},
		{"the pull request's run still in progress", with(map[string]string{runs1: prRun("71", "in_progress", "2026-12-15T05:40:00Z")}), 0, nil},
		{"the attempt started after the base run's last job ended", with(map[string]string{runs1: prRun("71", "completed", "2026-12-15T09:06:00Z")}), 0, nil},
		{"the attempt started before the last job ended, after the first", with(map[string]string{runs1: prRun("71", "completed", "2026-12-15T08:30:00Z")}), 0, []string{rerun}},
		{"the base run has no ended job", with(map[string]string{ended41: `{"jobs":[]}`}), 0, []string{rerun}},
		{"no wait shown", with(map[string]string{checks1: `{"check_runs":[{"id":503,"external_id":"5f2c","app":{"slug":"github-actions"}}]}`}), 0, nil},
		{"a wait shown by another app", with(map[string]string{checks1: `{"check_runs":[{"id":501,"external_id":"chiptool-base-run:41","app":{"slug":"another-app"}}]}`}), 0, nil},
		{"two waits, one ended", with(map[string]string{
			checks1: `{"check_runs":[` +
				`{"id":501,"external_id":"chiptool-base-run:43","app":{"slug":"github-actions"}},` +
				`{"id":502,"external_id":"chiptool-base-run:41","app":{"slug":"github-actions"}}]}`,
			"repos/o/r/actions/runs/43": baseRun("in_progress"),
		}), 0, []string{rerun}},
		{"not a release pull request", with(map[string]string{pulls: one("feature/x", "o/r")}), 0, nil},
		{"a release branch of a fork", with(map[string]string{pulls: one("release/v0.40.0", "fork/r")}), 0, nil},
		{"no open pull request", with(map[string]string{pulls: `[]`}), 0, nil},
		{"the run has no verdict job", with(map[string]string{jobs1: `{"jobs":[{"id":7100,"name":"code touched"}]}`}), 1, nil},
		{"the re-run refused", with(map[string]string{"fail POST repos/o/r/actions/jobs/7101/rerun": ""}), 1, []string{rerun}},
		// One pull request's failed lookup never stops the scan (M1).
		{"base run lookup fails, next PR still re-run", with(second, base41), 1, []string{rerun2}},
		{"base run's jobs unreadable, next PR still re-run", with(second, ended41), 1, []string{rerun2}},
		{"check runs unreadable, next PR still re-run", with(second, checks1), 1, []string{rerun2}},
		{"pull request's runs unreadable, next PR still re-run", with(second, runs1), 1, []string{rerun2}},
		{"pull request's jobs unreadable, next PR still re-run", with(second, jobs1), 1, []string{rerun2}},
		{"both due", with(second), 0, []string{rerun, rerun2}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bin, log := apiStub(t, tc.fixtures)
			env := []string{"PATH=" + bin + ":" + os.Getenv("PATH"), "GH_TOKEN=x", "REPO=o/r"}
			if got := runStepScript(t, script, env); got != tc.want {
				t.Errorf("exit %d, want %d", got, tc.want)
			}
			if got := calls(t, log); strings.Join(got, "\n") != strings.Join(tc.calls, "\n") {
				t.Errorf("writing calls:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(tc.calls, "\n"))
			}
		})
	}
}
