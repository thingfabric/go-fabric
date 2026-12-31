// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package chiptool

import (
	"encoding/base64"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// The path-scoped part of long-on-base: a release pull request may take
// `long` from an older first-parent ancestor's passed run when the base
// commit changes no path the group exercises from it. The list is
// long-exercised-paths.txt; the workflow reads it at the base commit.

const longPathsFile = "long-exercised-paths.txt"

// longPathEntries returns the entries of long-exercised-paths.txt, as the
// workflow reads them: `#` starts a comment, blanks are dropped.
func longPathEntries(t *testing.T) (entries []string, text string) {
	t.Helper()
	data, err := os.ReadFile(longPathsFile)
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range strings.Split(string(data), "\n") {
		l, _, _ = strings.Cut(l, "#")
		l = strings.Join(strings.Fields(l), "")
		if l != "" {
			entries = append(entries, l)
		}
	}
	return entries, string(data)
}

// longPathCovers reports whether entry covers the repository path f, with
// the workflow's exercised_by semantics: `dir/` below dir, `dir/*`
// directly in dir, anything else that one file.
func longPathCovers(entry, f string) bool {
	if dir, ok := strings.CutSuffix(entry, "*"); ok && strings.HasSuffix(dir, "/") {
		rest, in := strings.CutPrefix(f, dir)
		return in && !strings.Contains(rest, "/")
	}
	if strings.HasSuffix(entry, "/") {
		return strings.HasPrefix(f, entry)
	}
	return f == entry
}

// longOutside names, with the reason, the go-fabric packages the reference
// daemon links that are on none of the DUT's start, logging or request
// paths under the harness's flags: no init() and no package state built
// from module code, and never called. A package the daemon links must be
// covered by the list or match a prefix here, so a new package on the
// daemon's path is classified before a release can skip the wait over a
// change to it.
var longOutside = map[string]string{
	"internal/destguard/":       "the guarded HTTP client of a download whose URL somebody else named: no init(), built lazily (Default, a sync.OnceValue) on a ledger lookup, which only --dcl enables and the harness never passes, and for an OTA requestor that announces HTTPS, which the daemon's does not",
	"controller/":               "the controller of --fabric-sync-sim (examples/reference-bridge/fabric_sync.go), opened with that flag alone, which the harness passes to its variant only (composition_test.go variantFabricSync), never to DGGEN's daemon; its init()s assign the module's test seams and nothing else. The Go-TH leg calls it in the test process, which chiptool-families does not",
	"internal/attestcert/":      "linked through controller/ only, as above",
	"internal/commissionbound/": "linked through controller/ only, as above",
	"internal/controllerseam/":  "linked through controller/ only, as above",
	"internal/dclcert/":         "linked through controller/ only, as above",
	"internal/der/":             "linked through controller/ only, as above",
	"internal/forward/":         "linked through controller/ only, as above",
	"internal/revocation/":      "linked through controller/ only, as above",
	"thread/brdiscovery/":       "linked through controller/ only, as above",
	"thread/netdiag/":           "linked through controller/ only, as above",
	"thread/otbr/":              "the OTBR REST client: no init(), constant regexps only, constructed only with --otbr, which the harness passes to the Thread variant alone (families_table_test.go variantThread), never to DGGEN's daemon",
}

// longHarnessOnly names, with the reason, the go-fabric packages the
// harness's test binary (`go test -tags=chiptool ./internal/chiptool`,
// what `make chiptool-families` runs) links beyond the daemon and the
// list. They run in the test process, never in the DUT.
var longHarnessOnly = map[string]string{
	"internal/chiptool.test": "the test binary's main package itself",
	"internal/versiontest":   "the version the test kits compose with (endpoint/endpointtest, bridge/bridgetest); the daemon names its own",
}

// TestLongExercisedPaths holds long-exercised-paths.txt to the tree and to
// the workflow: every entry exists (a rename cannot silently empty it), its
// `# group:` line is the workflow's `long` group (a family added to the
// group is read before the list is trusted again), and every go-fabric
// package the reference daemon links is covered or named in longOutside.
func TestLongExercisedPaths(t *testing.T) {
	entries, text := longPathEntries(t)
	if len(entries) == 0 {
		t.Fatal(longPathsFile + " has no entries")
	}
	root := filepath.Join("..", "..")
	for _, e := range entries {
		switch {
		case strings.HasSuffix(e, "/*"):
			dir := filepath.Join(root, strings.TrimSuffix(e, "/*"))
			files, err := os.ReadDir(dir)
			if err != nil {
				t.Errorf("entry %q: %v", e, err)
				continue
			}
			regular := false
			for _, f := range files {
				regular = regular || f.Type().IsRegular()
			}
			if !regular {
				t.Errorf("entry %q: no file directly in the directory", e)
			}
		case strings.HasSuffix(e, "/"):
			if fi, err := os.Stat(filepath.Join(root, e)); err != nil || !fi.IsDir() {
				t.Errorf("entry %q: no such directory (%v)", e, err)
			}
		default:
			if fi, err := os.Stat(filepath.Join(root, e)); err != nil || !fi.Mode().IsRegular() {
				t.Errorf("entry %q: no such file (%v)", e, err)
			}
		}
		if strings.Contains(strings.TrimSuffix(e, "*"), "*") {
			t.Errorf("entry %q: `*` only as `dir/*`", e)
		}
	}
	for _, must := range []string{".github/workflows/chiptool.yml", "Makefile", "internal/chiptool/" + longPathsFile, "go.mod", "go.sum", "examples/reference-bridge/main.go", "cluster/core/general_diagnostics.go"} {
		if !slicesAnyCovers(entries, must) {
			t.Errorf("%s does not cover %s, which must disable the shortcut", longPathsFile, must)
		}
	}

	group := regexp.MustCompile(`(?m)^# group: (long=[A-Za-z0-9,]+)$`).FindStringSubmatch(text)
	if group == nil {
		t.Fatalf("%s names no `# group: long=…` line", longPathsFile)
	}
	if !strings.Contains(chiptoolWorkflow(t), `"`+group[1]+`"`) {
		t.Errorf("chiptool.yml's `long` group is not %q, the group %s was read for: read the new families' cases, extend the list, then its group line", group[1], longPathsFile)
	}

	// The guard measures what the harness builds and runs: the daemon as
	// `make chiptool-build` builds it, the test binary as
	// `make chiptool-families` runs it. A change to either recipe fails
	// here until the go list calls below follow it.
	mk, err := os.ReadFile(filepath.Join(root, "Makefile"))
	if err != nil {
		t.Fatal(err)
	}
	for _, recipe := range []string{
		"chiptool-build: ## build the reference daemon the chip-tool guard commissions\n\t$(GO) build -o $(CHIPTOOL_BIN_DIR)/reference-bridge ./examples/reference-bridge\n",
		"\t$(GO) test -tags=chiptool -count=1 -timeout=$(CHIP_FAMILIES_TIMEOUT) -v \\\n\t\t-run '^TestChipCertificationFamilies$$' ./internal/chiptool/...\n",
	} {
		if !strings.Contains(string(mk), recipe) {
			t.Errorf("the Makefile no longer has the recipe %q this guard lists packages for: follow it in the go list calls below", recipe)
		}
	}
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Fatalf("go, which lists the harness's packages, is not on PATH: %v", err)
	}
	const module = "thingfabric.dev/go-fabric"
	list := func(args ...string) []string {
		args = append([]string{"list", "-deps", "-f", `{{if .Module}}{{if eq .Module.Path "` + module + `"}}{{.ImportPath}}{{end}}{{end}}`}, args...)
		cmd := exec.Command(goBin, args...) //nolint:gosec // the go tool on fixed arguments
		cmd.Dir = root
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("go %s: %v", strings.Join(args, " "), err)
		}
		var pkgs []string
		for _, f := range strings.Fields(string(out)) {
			if !strings.HasPrefix(f, "[") { // a test variant's "[pkg.test]" suffix
				pkgs = append(pkgs, f)
			}
		}
		return pkgs
	}
	classify := func(pkg, what string, maps ...map[string]string) {
		dir := strings.TrimPrefix(strings.TrimPrefix(pkg, module), "/")
		probe := dir + "/x.go"
		if slicesAnyCovers(entries, probe) {
			return
		}
		for _, m := range maps {
			for prefix := range m {
				if strings.HasPrefix(probe, prefix) || dir == prefix {
					return
				}
			}
		}
		t.Errorf("%s links %s, which %s neither covers nor a classification names: classify it", what, pkg, longPathsFile)
	}
	for _, pkg := range list("./examples/reference-bridge") {
		classify(pkg, "the reference daemon", longOutside)
	}
	for _, pkg := range list("-tags", "chiptool", "-test", "./internal/chiptool") {
		classify(pkg, "the harness's test binary", longOutside, longHarnessOnly)
	}
}

func slicesAnyCovers(entries []string, f string) bool {
	for _, e := range entries {
		if longPathCovers(e, f) {
			return true
		}
	}
	return false
}

// TestWorkflowLongOnBasePathScoped runs long-on-base with the committed
// path list at the base commit abc: past an ancestor the base commit
// changes code from, the walk goes on while that code is outside the
// list, and takes the first passed run, naming it; an exercised path, the
// list, the workflow, the Makefile, an ancestor too old, the bound, the
// release shape or a missing list keep the wait for the base commit.
func TestWorkflowLongOnBasePathScoped(t *testing.T) {
	if _, err := exec.LookPath("jq"); err != nil {
		t.Fatalf("jq, which gh's --jq and the step run, is not on PATH: %v", err)
	}
	wf := chiptoolWorkflow(t)
	script := runBlockAfter(t, wf, "  long-on-base:")
	const families = `{"include":[{"group":"long","families":"DGGEN"}]}`
	longJob := familiesJobName(t, wf, "long", false)
	data, err := os.ReadFile(longPathsFile)
	if err != nil {
		t.Fatal(err)
	}
	// The contents API wraps its base64 at 60 columns.
	enc := base64.StdEncoding.EncodeToString(data)
	var wrapped strings.Builder
	for len(enc) > 60 {
		wrapped.WriteString(enc[:60] + "\n")
		enc = enc[60:]
	}
	wrapped.WriteString(enc + "\n")
	contents := `{"content":` + strconv.Quote(wrapped.String()) + `}`

	jobs := func(conclusion string) string {
		return `{"jobs":[{"name":` + strconv.Quote(longJob) + `,"conclusion":"` + conclusion + `"}]}`
	}
	run := func(id, status string) string {
		return `{"workflow_runs":[{"id":` + id + `,"event":"schedule","status":"` + status + `","html_url":"https://example.invalid/runs/` + id + `"}]}`
	}
	commit := func(parent, date string) string {
		return `{"parents":[{"sha":"` + parent + `"}],"commit":{"committer":{"date":"` + date + `"}}}`
	}
	files := func(names ...string) string {
		fs := make([]string, 0, len(names))
		for _, n := range names {
			fs = append(fs, `{"filename":`+strconv.Quote(n)+`}`)
		}
		return `{"files":[` + strings.Join(fs, ",") + `]}`
	}
	many := make([]string, 300)
	for i := range many {
		many[i] = "controller/c" + strconv.Itoa(i) + ".go"
	}
	const day0, day1, day9 = "2026-12-15T12:00:00Z", "2026-12-14T12:00:00Z", "2026-12-06T12:00:00Z"
	outside := []string{"CHANGELOG.md", "controller/pair.go", "controller/commissioner/flow.go", "examples/reference-controller/main.go", ".github/workflows/ci.yml"}
	// renamed is a compare entry for a file moved from one path to another.
	renamed := func(from, to string) string {
		return `{"files":[{"filename":` + strconv.Quote(to) + `,"previous_filename":` + strconv.Quote(from) + `}]}`
	}
	// base: abc, its own run in progress; p1 one commit back.
	with := func(m map[string]string) map[string]string {
		f := map[string]string{
			"contents.json":   contents,
			"commit-abc.json": commit("p1", day0),
			"runs-abc.json":   run("30", "in_progress"), "30.json": `{"jobs":[]}`,
		}
		for k, v := range m {
			f[k] = v
		}
		return f
	}
	for _, tc := range []struct {
		name     string
		shape    string
		fixtures map[string]string
		want     int
		verdict  string
		says     string // printed, or in an output value
	}{
		{"outside paths only, ancestor passed", "false", with(map[string]string{
			"commit-p1.json": commit("p2", day1), "compare-p1.json": files(outside...),
			"runs-p1.json": run("31", "completed"), "31.json": jobs("success"),
		}), 0, "passed", "accepted: no exercised path changed since p1"},
		{"outside paths only, two commits back", "false", with(map[string]string{
			"commit-p1.json": commit("p2", day1), "compare-p1.json": files("controller/pair.go"),
			"commit-p2.json": commit("p3", day1), "compare-p2.json": files("controller/pair.go", "examples/reference-controller/main.go"),
			"runs-p2.json": run("32", "completed"), "32.json": jobs("success"),
		}), 0, "passed", "accepted: no exercised path changed since p2"},
		// TC_DGGEN_2_5 reads every cluster on every endpoint: any server
		// and the bridged device types are exercised.
		{"another cluster's server", "false", with(map[string]string{
			"commit-p1.json": commit("p2", day1), "compare-p1.json": files("cluster/energy/evse.go"),
			"runs-p1.json": run("31", "completed"), "31.json": jobs("success"),
		}), 0, "pending", "cluster/energy/evse.go"},
		// A rename counts under both names.
		{"an exercised file moved into notes/", "false", with(map[string]string{
			"commit-p1.json": commit("p2", day1), "compare-p1.json": renamed("store/store.go", "notes/store.go"),
			"runs-p1.json": run("31", "completed"), "31.json": jobs("success"),
		}), 0, "pending", "store/store.go"},
		{"an exercised file moved out of the list", "false", with(map[string]string{
			"commit-p1.json": commit("p2", day1), "compare-p1.json": renamed("node/root.go", "controller/root.go"),
			"runs-p1.json": run("31", "completed"), "31.json": jobs("success"),
		}), 0, "pending", "node/root.go"},
		{"no list: a code file moved into notes/ is code", "false", map[string]string{
			"commit-abc.json": commit("p1", day0), "runs-abc.json": run("30", "in_progress"), "30.json": `{"jobs":[]}`,
			"commit-p1.json": commit("p2", day1), "compare-p1.json": renamed("controller/pair.go", "notes/pair.md"),
			"runs-p1.json": run("31", "completed"), "31.json": jobs("success"),
		}, 0, "pending", "controller/pair.go"},
		{"a bridged device type", "false", with(map[string]string{
			"commit-p1.json": commit("p2", day1), "compare-p1.json": files("device/light.go"),
			"runs-p1.json": run("31", "completed"), "31.json": jobs("success"),
		}), 0, "pending", "device/light.go"},
		// The `dir/*` form, with a list of its own: directly in dir only.
		{"dir/* leaves the subdirectories outside", "false", with(map[string]string{
			"contents.json":  `{"content":"` + base64.StdEncoding.EncodeToString([]byte("cluster/*\n")) + `"}`,
			"commit-p1.json": commit("p2", day1), "compare-p1.json": files("cluster/energy/evse.go", "cluster/spec_notes.md"),
			"runs-p1.json": run("31", "completed"), "31.json": jobs("success"),
		}), 0, "passed", "since p1"},
		{"exercised path changed: wait for the base commit", "false", with(map[string]string{
			"commit-p1.json": commit("p2", day1), "compare-p1.json": files("controller/pair.go", "cluster/core/general_diagnostics.go"),
			"runs-p1.json": run("31", "completed"), "31.json": jobs("success"),
		}), 0, "pending", "cluster/core/general_diagnostics.go"},
		{"dir/* covers a file directly in dir", "false", with(map[string]string{
			"contents.json":  `{"content":"` + base64.StdEncoding.EncodeToString([]byte("cluster/*\n")) + `"}`,
			"commit-p1.json": commit("p2", day1), "compare-p1.json": files("cluster/globals.go"),
			"runs-p1.json": run("31", "completed"), "31.json": jobs("success"),
		}), 0, "pending", "cluster/globals.go"},
		{"exercised path changed, no base run", "false", map[string]string{
			"contents.json": contents, "commit-abc.json": commit("p1", day0),
			"commit-p1.json": commit("p2", day1), "compare-p1.json": files("store/store.go"),
			"runs-p1.json": run("31", "completed"), "31.json": jobs("success"),
		}, 1, "", "store/store.go"},
		{"the path list changed", "false", with(map[string]string{
			"commit-p1.json": commit("p2", day1), "compare-p1.json": files("internal/chiptool/" + longPathsFile),
			"runs-p1.json": run("31", "completed"), "31.json": jobs("success"),
		}), 0, "pending", longPathsFile},
		{"the workflow changed", "false", with(map[string]string{
			"commit-p1.json": commit("p2", day1), "compare-p1.json": files(".github/workflows/chiptool.yml"),
			"runs-p1.json": run("31", "completed"), "31.json": jobs("success"),
		}), 0, "pending", "chiptool.yml"},
		{"the Makefile (image pin) changed", "false", with(map[string]string{
			"commit-p1.json": commit("p2", day1), "compare-p1.json": files("Makefile"),
			"runs-p1.json": run("31", "completed"), "31.json": jobs("success"),
		}), 0, "pending", "Makefile"},
		{"go.sum changed", "false", with(map[string]string{
			"commit-p1.json": commit("p2", day1), "compare-p1.json": files("go.sum"),
			"runs-p1.json": run("31", "completed"), "31.json": jobs("success"),
		}), 0, "pending", "go.sum"},
		{"300 files count as exercised", "false", with(map[string]string{
			"commit-p1.json": commit("p2", day1), "compare-p1.json": files(many...),
			"runs-p1.json": run("31", "completed"), "31.json": jobs("success"),
		}), 0, "pending", "300 files or more"},
		// Strict: an older pass never masks a newer failure.
		{"ancestor failed, an older one passed: wait for the base commit", "false", with(map[string]string{
			"commit-p1.json": commit("p2", day1), "compare-p1.json": files("controller/pair.go"),
			"runs-p1.json": run("31", "completed"), "31.json": jobs("failure"),
			"commit-p2.json": commit("p3", day1), "compare-p2.json": files("controller/pair.go"),
			"runs-p2.json": run("32", "completed"), "32.json": jobs("success"),
		}), 0, "pending", "an older pass does not mask a newer failure"},
		{"the base commit's run failed, an older one passed", "false", map[string]string{
			"contents.json": contents, "commit-abc.json": commit("p1", day0),
			"runs-abc.json": run("30", "completed"), "30.json": jobs("failure"),
			"commit-p1.json": commit("p2", day1), "compare-p1.json": files("controller/pair.go"),
			"runs-p1.json": run("31", "completed"), "31.json": jobs("success"),
		}, 1, "", "an older pass does not mask a newer failure"},
		{"the base commit's long failed while its run goes on", "false", with(map[string]string{
			"30.json":        jobs("failure"),
			"commit-p1.json": commit("p2", day1), "compare-p1.json": files("controller/pair.go"),
			"runs-p1.json": run("31", "completed"), "31.json": jobs("success"),
		}), 1, "", "an older pass does not mask a newer failure"},
		{"ancestor failed, nothing older", "false", map[string]string{
			"contents.json": contents, "commit-abc.json": commit("p1", day0),
			"commit-p1.json": commit("", day1), "compare-p1.json": files("controller/pair.go"),
			"runs-p1.json": run("31", "completed"), "31.json": jobs("failure"),
		}, 1, "", "run 31 on p1"},
		{"past the bound", "false", with(map[string]string{
			"commit-p1.json": commit("p2", day1), "compare-p1.json": files("controller/pair.go"),
			"commit-p2.json": commit("p3", day1), "compare-p2.json": files("controller/pair.go"),
			"commit-p3.json": commit("p4", day1), "compare-p3.json": files("controller/pair.go"),
			"commit-p4.json": commit("p5", day1), "compare-p4.json": files("controller/pair.go"),
			"runs-p4.json": run("34", "completed"), "34.json": jobs("success"),
		}), 0, "pending", "bound of 4 commits"},
		{"older than the age bound", "false", with(map[string]string{
			"commit-p1.json": commit("p2", day9), "compare-p1.json": files("controller/pair.go"),
			"runs-p1.json": run("31", "completed"), "31.json": jobs("success"),
		}), 0, "pending", "days older than the base commit"},
		{"no path list at the base commit", "false", map[string]string{
			"commit-abc.json": commit("p1", day0), "runs-abc.json": run("30", "in_progress"), "30.json": `{"jobs":[]}`,
			"commit-p1.json": commit("p2", day1), "compare-p1.json": files("controller/pair.go"),
			"runs-p1.json": run("31", "completed"), "31.json": jobs("success"),
		}, 0, "pending", "controller/pair.go"},
		{"a list that ends in a comment", "false", with(map[string]string{
			"contents.json":  `{"content":"` + base64.StdEncoding.EncodeToString([]byte("store/\n\n# the end\n")) + `"}`,
			"commit-p1.json": commit("p2", day1), "compare-p1.json": files("controller/pair.go"),
			"runs-p1.json": run("31", "completed"), "31.json": jobs("success"),
		}), 0, "passed", "since p1"},
		{"documentation only still says so", "false", with(map[string]string{
			"commit-p1.json": commit("p2", day1), "compare-p1.json": files("CHANGELOG.md"),
			"runs-p1.json": run("31", "completed"), "31.json": jobs("success"),
		}), 0, "passed", "documentation only"},
		{"the base commit's own run", "false", map[string]string{
			"contents.json": contents, "commit-abc.json": commit("p1", day0),
			"runs-abc.json": run("30", "completed"), "30.json": jobs("success"),
		}, 0, "passed", "passed on the base commit abc"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, out, printed := runLongOnBase(t, wf, script, tc.shape, families, tc.fixtures)
			if got != tc.want {
				t.Errorf("exit %d, want %d", got, tc.want)
			}
			if v := outputValue(out, "verdict"); v != tc.verdict {
				t.Errorf("verdict %q, want %q (output %q)", v, tc.verdict, out)
			}
			if !strings.Contains(printed+out, tc.says) {
				t.Errorf("neither the step's log nor its outputs say %q", tc.says)
			}
			switch tc.verdict {
			case "passed":
				if outputValue(out, "basis") == "" || !strings.HasPrefix(outputValue(out, "run_url"), "https://example.invalid/runs/") {
					t.Errorf("a passed verdict does not name its basis and run: %q", out)
				}
			case "pending":
				if outputValue(out, "run_id") != "30" {
					t.Errorf("a pending verdict does not wait for the base commit's run 30: %q", out)
				}
			}
		})
	}
}

// TestWorkflowLongOnBaseReleaseShapePathScoped: a release pull request in
// release shape takes every leg but `long` from one run on the base commit,
// each by its own jobs — they count while that run's `long` is still in
// progress — and `long` by the path-scoped walk.
func TestWorkflowLongOnBaseReleaseShapePathScoped(t *testing.T) {
	if _, err := exec.LookPath("jq"); err != nil {
		t.Fatalf("jq, which gh's --jq and the step run, is not on PATH: %v", err)
	}
	wf := chiptoolWorkflow(t)
	script := runBlockAfter(t, wf, "  long-on-base:")
	const families = `{"include":[{"group":"core-su","families":"SU"},{"group":"long","families":"DGGEN"}]}`
	longJob := familiesJobName(t, wf, "long", false)
	others := []string{
		"chip-tool commissions the reference daemon",
		"chip-tool control leg (CHIP app, no go-fabric)",
		"chip-tool commissions over BLE onto Wi-Fi (chip's mocks)",
		"certification cases commissioning over BLE onto Wi-Fi (chip's mocks)",
		"Go-TH certification cases (gocert-cadmin)",
		"Go-TH certification cases (gocert-dd)",
		"Go-TH certification cases (gocert-rest)",
		"Go-TH certification cases (gocert-image)",
		familiesJobName(t, wf, "core-su", false),
	}
	data, err := os.ReadFile(longPathsFile)
	if err != nil {
		t.Fatal(err)
	}
	contents := `{"content":"` + base64.StdEncoding.EncodeToString(data) + `"}`
	jobs := func(conclusions map[string]string) string {
		js := make([]string, 0, len(conclusions))
		for n, c := range conclusions {
			js = append(js, `{"name":`+strconv.Quote(n)+`,"conclusion":`+c+`}`)
		}
		return `{"jobs":[` + strings.Join(js, ",") + `]}`
	}
	baseJobs := func(otherC, longC string) string {
		m := map[string]string{longJob: longC}
		for _, n := range others {
			m[n] = `"success"`
		}
		if otherC != "" {
			m[others[1]] = otherC
		}
		return jobs(m)
	}
	run := func(id, status string) string {
		return `{"workflow_runs":[{"id":` + id + `,"event":"schedule","status":"` + status + `","html_url":"https://example.invalid/runs/` + id + `"}]}`
	}
	commit := func(parent, date string) string {
		return `{"parents":[{"sha":"` + parent + `"}],"commit":{"committer":{"date":"` + date + `"}}}`
	}
	files := func(names ...string) string {
		fs := make([]string, 0, len(names))
		for _, n := range names {
			fs = append(fs, `{"filename":`+strconv.Quote(n)+`}`)
		}
		return `{"files":[` + strings.Join(fs, ",") + `]}`
	}
	fixtures := func(baseRun, p1Diff string) map[string]string {
		return map[string]string{
			"contents.json":   contents,
			"commit-abc.json": commit("p1", "2026-12-15T12:00:00Z"),
			"runs-abc.json":   run("30", "in_progress"), "30.json": baseRun,
			"commit-p1.json": commit("p2", "2026-12-14T12:00:00Z"), "compare-p1.json": p1Diff,
			"runs-p1.json": run("31", "completed"), "31.json": jobs(map[string]string{longJob: `"success"`}),
		}
	}
	for _, tc := range []struct {
		name     string
		fixtures map[string]string
		want     int
		verdict  string
		says     string
	}{
		{
			"only outside paths changed, the base run's long in progress", fixtures(baseJobs("", "null"), files("CHANGELOG.md", "controller/pair.go")),
			0, "passed", "accepted: no exercised path changed since p1",
		},
		{
			"an exercised path changed: wait for the base run's long", fixtures(baseJobs("", "null"), files("controller/pair.go", "node/root.go")),
			0, "pending", "node/root.go",
		},
		{
			"a leg but long failed on the base commit", fixtures(baseJobs(`"failure"`, "null"), files("controller/pair.go")),
			1, "", "chip-tool control leg (CHIP app, no go-fabric) (failure)",
		},
		{
			"a leg but long still running, long accepted", fixtures(baseJobs("null", "null"), files("controller/pair.go")),
			0, "pending", "chip-tool control leg",
		},
		{
			"the base run's long failed", fixtures(baseJobs("", `"failure"`), files("controller/pair.go")),
			1, "", "an older pass does not mask a newer failure",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, out, printed := runLongOnBase(t, wf, script, "true", families, tc.fixtures)
			if got != tc.want {
				t.Errorf("exit %d, want %d", got, tc.want)
			}
			if v := outputValue(out, "verdict"); v != tc.verdict {
				t.Errorf("verdict %q, want %q (output %q)", v, tc.verdict, out)
			}
			if !strings.Contains(printed+out, tc.says) {
				t.Errorf("neither the step's log nor its outputs say %q", tc.says)
			}
			switch tc.verdict {
			case "passed":
				if outputValue(out, "run_url") != "https://example.invalid/runs/31" || !strings.Contains(outputValue(out, "basis"), "every other leg passed on the base commit abc") {
					t.Errorf("a passed verdict does not name long's ancestor run and the other legs' base run: %q", out)
				}
			case "pending":
				if outputValue(out, "run_id") != "30" {
					t.Errorf("a pending verdict does not wait for the base commit's run 30: %q", out)
				}
			}
		})
	}
}
