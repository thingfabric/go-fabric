// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package chiptool

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/surface"
)

// No build tag: the legs at Matter 1.7 (.github/workflows/chiptool-1.7.yml)
// against those at 1.6 they repeat.

// previewWorkflow is chiptool-1.7.yml, the workflow chiptool.yml calls.
const previewWorkflow = "chiptool-1.7.yml"

func previewWorkflowText(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", previewWorkflow))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// workflowJob is the text of job id in wf, up to the next line at the job's
// indentation: the next job or the comment above it.
func workflowJob(t *testing.T, wf, id string) string {
	t.Helper()
	_, rest, ok := strings.Cut(wf, "\n  "+id+":\n")
	if !ok {
		t.Fatalf("no job %s", id)
	}
	if end := regexp.MustCompile(`(?m)^ {0,2}\S`).FindStringIndex(rest); end != nil {
		rest = rest[:end[0]]
	}
	return rest
}

// jobCondition is a job's `if: |` block.
func jobCondition(t *testing.T, job string) string {
	t.Helper()
	m := regexp.MustCompile(`(?m)^ {4}if: \|\n((?: {6}.*\n)+)`).FindStringSubmatch(job)
	if m == nil {
		t.Fatal("the job has no `if: |` block")
	}
	return m[1]
}

// TestWorkflowPreviewIsNotRequired: the legs at a preview run when those at
// 1.6 run, and their result reaches no required check: the gate does not need
// the job that calls them, no required check has a name of theirs, and
// nothing in the workflow but that job names it.
func TestWorkflowPreviewIsNotRequired(t *testing.T) {
	t.Parallel()
	for _, v := range surface.Versions() {
		if v.Version == surface.Matter17 && v.State != surface.VersionPreview {
			t.Fatalf("Matter %s is no preview any more: its legs become required, and this test goes", v.Version)
		}
	}
	const caller = "matter-1-7"
	wf := chiptoolWorkflow(t)
	job := workflowJob(t, wf, caller)
	if !strings.Contains(job, "    uses: ./.github/workflows/"+previewWorkflow+"\n") {
		t.Fatalf("job %s does not call %s", caller, previewWorkflow)
	}
	if got, want := jobCondition(t, job), jobCondition(t, workflowJob(t, wf, "chip-families")); got != want {
		t.Errorf("job %s runs if\n%schip-families if\n%s", caller, got, want)
	}
	code := regexp.MustCompile(`(?m)^\s*#.*\n`).ReplaceAllString(wf, "")
	if n := strings.Count(code, caller); n != 1 {
		t.Errorf("chiptool.yml names %s %d times outside its comments, want the job alone", caller, n)
	}
	name := regexp.MustCompile(`(?m)^ {4}name: (.+)$`).FindStringSubmatch(job)
	if name == nil {
		t.Fatalf("job %s has no name", caller)
	}
	required, err := os.ReadFile(filepath.Join("..", "..", "script", "requiredchecks", "required.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(required), name[1]) {
		t.Errorf("required.txt requires a check of %q", name[1])
	}
}

// previewDiffers are the lines in which a step at 1.7 is not the step at 1.6:
// where the fixtures are and what the artefacts are called.
var previewDiffers = strings.NewReplacer(
	"          mkdir -p internal/chiptool/testdata/1.7\n", "",
	"internal/chiptool/testdata/1.7/", "internal/chiptool/testdata/",
	"            internal/chiptool/testdata/1.7\n", "            internal/chiptool/testdata/pics\n"+
		"            internal/chiptool/testdata/pics-*\n"+
		"            internal/chiptool/testdata/chip-cases.golden.json\n"+
		"            internal/chiptool/testdata/fixture-run.json\n",
	"name: chip-1.7-fixtures-", "name: chip-fixtures-",
	"name: chiptool-1.7-logs", "name: chiptool-logs",
	"name: gocert-1.7-logs-", "name: gocert-logs-",
	"name: chip-families-1.7-", "name: chip-families-",
	"${{ inputs.update_fixtures }}", "${{ github.event.inputs.update_fixtures }}",
	"inputs.update_fixtures", "github.event.inputs.update_fixtures == 'true'",
)

// TestWorkflowPreviewRepeatsTheLegs: the jobs at 1.7 have the steps, the
// matrix, the runner and the time limit of the jobs at 1.6, but for the
// version's fixtures and the artefacts' names, so a change of a leg reaches
// both. The version is the workflow's alone.
func TestWorkflowPreviewRepeatsTheLegs(t *testing.T) {
	t.Parallel()
	comment := regexp.MustCompile(`(?m)^\s*#.*\n`)
	body := func(job, from string) string {
		_, rest, ok := strings.Cut(comment.ReplaceAllString(job, ""), "\n    "+from)
		if !ok {
			t.Fatalf("no %q in\n%s", from, job)
		}
		return rest
	}
	wf, preview := chiptoolWorkflow(t), previewWorkflowText(t)
	for job, from := range map[string]string{"chiptool": "steps:", "gocert": "strategy:", "chip-families": "steps:"} {
		want := body("\n"+workflowJob(t, wf, job), from)
		if got := previewDiffers.Replace(body("\n"+workflowJob(t, preview, job), from)); got != want {
			t.Errorf("job %s of %s is not chiptool.yml's:\n%s\nwant\n%s", job, previewWorkflow, got, want)
		}
		for _, key := range []string{"runs-on", "timeout-minutes"} {
			line := regexp.MustCompile(`(?m)^    ` + key + `: .+$`)
			if got, want := line.FindString(workflowJob(t, preview, job)), line.FindString(workflowJob(t, wf, job)); got != want || got == "" {
				t.Errorf("job %s: %q, at 1.6 %q", job, got, want)
			}
		}
	}
	if !strings.Contains(preview, "\nenv:\n  CGO_ENABLED: \"0\"\n  GOFABRIC_MATTER_VERSION: \""+string(surface.Matter17)+"\"\n") {
		t.Errorf("%s does not run at Matter %s", previewWorkflow, surface.Matter17)
	}
	if strings.Contains(wf, "GOFABRIC_MATTER_VERSION") {
		t.Error("chiptool.yml names a Matter version; its jobs run the daemon as it comes")
	}
}

// TestWorkflowPreviewGate runs the preview's own gate: red unless the suite and
// the families passed, whatever the Go-TH groups did.
func TestWorkflowPreviewGate(t *testing.T) {
	t.Parallel()
	script := runBlockAfter(t, previewWorkflowText(t), "- name: verdict")
	for _, tc := range []struct {
		suite, families, gocert string
		want                    int
	}{
		{"success", "success", "success", 0},
		{"success", "success", "failure", 0},
		{"failure", "success", "success", 1},
		{"success", "failure", "success", 1},
		{"success", "cancelled", "success", 1},
		{"skipped", "skipped", "skipped", 1},
	} {
		if got := runStepScript(t, script, []string{"SUITE=" + tc.suite, "FAMILIES=" + tc.families, "GOCERT=" + tc.gocert}); got != tc.want {
			t.Errorf("suite %s, families %s, Go-TH %s: exit %d, want %d", tc.suite, tc.families, tc.gocert, got, tc.want)
		}
	}
}
