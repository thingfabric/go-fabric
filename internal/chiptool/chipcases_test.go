// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

//go:build chiptool

package chiptool

import (
	"bufio"
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// The CSA certification cases, run by family the way matter.js runs them.
//
// Certification is not pursued by this project and nothing here is a
// certification result; certifiability is a goal
// (docs/adr/0011-certifiability-is-a-goal.md), and this leg is how it is
// held. The PICS each case runs with is CHIP's ci-pics-values, then the
// daemon's hand declarations (testdata/reference-bridge.pics), then the
// endpoint's slice generated from the device itself (testdata/pics,
// testdata/gen_pics.py) — matter.js composes ci-pics-values with its own
// overrides the same way (packages/testing/src/chip/config.ts defaultPics),
// and TC-IDM-10.4 holds the result against the device on every endpoint.
//
// The method is matter.js's (support/chip-testing/test/**/*.test.ts and
// packages/testing/src/chip/chip.ts): a family — every YAML and Python case
// of one cluster or core area, as the image's test descriptor lists them —
// runs in full unless a case is excluded with a written reason. A new case
// in a new image is run, not silently left out. Every exclusion is reported
// as a skip naming its reason.
//
// What makes a run meaningful is pinned per case in
// testdata/chip-cases.golden.json: how many test methods and steps ran and
// how many were skipped. A case whose steps are PICS-gated can pass by
// executing nothing — an over-broad PICS edit turns it green and silent — so
// a changed count fails the case until the golden file is regenerated with
// -update-chip-cases and the diff is read.
//
// The DUT is the reference daemon itself, bridged topology and all. A case
// about one cluster is pointed at the bridged endpoint that serves it
// (--endpoint), which is how the CHIP harness addresses a DUT whose cluster
// is not on endpoint 1.

var updateChipCases = flag.Bool("update-chip-cases", false,
	"rewrite internal/chiptool/testdata/chip-cases.golden.json with the counts of this run")

// chipFamilyEnv narrows the run to a comma-separated list of families.
const chipFamilyEnv = "GOFABRIC_CHIP_FAMILIES"

// chipCase is one runnable case of the image's test descriptor.
type chipCase struct {
	ID      string // "IDM/10.1"
	Family  string
	Name    string
	Kind    string // "yaml" or "py"
	Path    string
	Subpath string
	Args    []string // the descriptor's script-args
	// AppArgs are the descriptor's app-args: the arguments CHIP's CI
	// starts its app with (daemonAppArgs).
	AppArgs []string
	Steps   []string
	// PICS is the descriptor's applicability expression ("" for none).
	PICS string
	// Python is the interpreter a Python case runs with: "" for the image's
	// python3, webrtcPython for a case only the WebRTC descriptor files.
	Python string
	// UnchosenRuns names the runs of a multi-run case none of whose names
	// is run<N> (unnumberedRuns): the case's header does not say which run
	// is the first, so the case has no run's arguments. Its PICS decide
	// applicability; an applicable one fails (runUnchosen) instead of
	// running a run the harness guessed.
	UnchosenRuns []string
	// StartUncommissioned is the descriptor's mark of a case that
	// commissions the DUT itself in setup_class (commission_device or
	// CommissionOnNetwork naming dut_node_id): it runs against a
	// factory-fresh daemon and is handed the setup code only (matter.js
	// support/chip/support/generate-test-descriptor:222-250, :421-422 and
	// packages/testing/src/chip/python-test.ts:290-295 at effbe2151).
	StartUncommissioned bool
}

// The harness image's Python controller with chip's WebRTC bindings, and
// the test descriptor the image's generate-test-descriptor writes when it
// runs with it (internal/chiptool/image/Dockerfile, stage pywebrtc and the
// last RUN; review II, decisions 644 and 647). The base image's descriptor
// skips every case file that imports matter.webrtc, because its
// controller has none.
const (
	webrtcPython     = "/opt/matter-webrtc/bin/python3"
	webrtcDescriptor = "/lib/test-descriptor-webrtc.json"
)

// descriptorNode mirrors /lib/test-descriptor.json (format 2), which the
// image generates from the CHIP tree (support/chip/support/
// generate-test-descriptor in matter.js).
type descriptorNode struct {
	PICS    string           `json:"pics"`
	Kind    string           `json:"kind"`
	Name    string           `json:"name"`
	Path    string           `json:"path"`
	Subpath string           `json:"subpath"`
	Config  map[string]any   `json:"config"`
	Members []descriptorNode `json:"members"`
	// StartUncommissioned: see chipCase.StartUncommissioned.
	StartUncommissioned bool `json:"startUncommissioned"`
}

// loadChipCases reads the descriptor out of the image and flattens it to
// family → cases. A Python suite with several runs keeps one: the runs
// differ in which CHIP app or endpoint they drive, and there is one DUT
// here (see firstRun).
func loadChipCases(ctx context.Context, h *harness) (map[string][]chipCase, error) {
	raw, err := h.exec(ctx, "cat", "/lib/test-descriptor.json")
	if err != nil {
		return nil, fmt.Errorf("read the test descriptor: %w\n%s", err, raw)
	}
	cases, err := parseChipCases([]byte(raw))
	if err != nil {
		return nil, err
	}
	// An image without the WebRTC controller (every image before decision
	// 644's) has no WebRTC descriptor: its cases stay as they are.
	webrtc, err := h.exec(ctx, "sh", "-c", "if [ -e "+webrtcDescriptor+" ]; then cat "+webrtcDescriptor+"; fi")
	if err != nil {
		return nil, fmt.Errorf("read %s: %w\n%s", webrtcDescriptor, err, webrtc)
	}
	if strings.TrimSpace(webrtc) == "" {
		return cases, nil
	}
	extra, err := parseChipCases([]byte(webrtc))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", webrtcDescriptor, err)
	}
	return mergeWebRTCCases(cases, extra), nil
}

// mergeWebRTCCases adds to the base descriptor's cases those only the
// WebRTC descriptor files, each to run with webrtcPython. A case both file
// keeps the base entry and the base image's python3, so nothing the base
// descriptor runs changes controller. A family that gains a case takes the
// WebRTC descriptor's order, which is the generator's semantic order.
func mergeWebRTCCases(base, webrtc map[string][]chipCase) map[string][]chipCase {
	for fam, wcases := range webrtc {
		have := map[string]int{}
		for i := range base[fam] {
			have[base[fam][i].Name] = i
		}
		if !slices.ContainsFunc(wcases, func(c chipCase) bool { _, ok := have[c.Name]; return !ok }) {
			continue
		}
		merged := make([]chipCase, 0, len(wcases)+len(base[fam]))
		seen := map[string]bool{}
		for i := range wcases {
			c := wcases[i]
			if j, ok := have[c.Name]; ok {
				c = base[fam][j]
			} else {
				c.Python = webrtcPython
			}
			merged = append(merged, c)
			seen[c.Name] = true
		}
		for i := range base[fam] {
			if !seen[base[fam][i].Name] {
				merged = append(merged, base[fam][i])
			}
		}
		base[fam] = merged
	}
	return base
}

// parseChipCases flattens a test descriptor to family → cases.
func parseChipCases(raw []byte) (map[string][]chipCase, error) {
	var root descriptorNode
	if err := json.Unmarshal(raw, &root); err != nil {
		return nil, fmt.Errorf("decode the test descriptor: %w", err)
	}
	out := map[string][]chipCase{}
	var walk func(n descriptorNode, trail []string)
	walk = func(n descriptorNode, trail []string) {
		for _, m := range n.Members {
			switch m.Kind {
			case "suite":
				if m.Path != "" && len(trail) == 1 {
					// A multi-run Python case: take one run.
					if run, ok := firstRun(m.Members); ok {
						run.Name = m.Name
						if run.PICS == "" {
							run.PICS = m.PICS
						}
						addCase(out, trail[0], run)
					} else if c, runs, ok := unnumberedRuns(m); ok {
						addCase(out, trail[0], c)
						for i := range out[trail[0]] {
							if out[trail[0]][i].Name == c.Name {
								out[trail[0]][i].UnchosenRuns = runs
							}
						}
					}
					continue
				}
				walk(m, append(slices.Clone(trail), m.Name))
			case "yaml", "py", "manual":
				if len(trail) == 1 {
					addCase(out, trail[0], m)
				}
			}
		}
	}
	walk(root, nil)
	return out, nil
}

// firstRun picks the run a multi-run Python case keeps: the one with the
// lowest number of the descriptor's run<N> names, which is run1 where the
// case has one. A case CHIP's CI runs only in later runs keeps the first of
// those (decision 648 of review II: TC_SWTCH.py at chip 6170af84 names
// test_TC_SWTCH_2_3 and _2_4 in run2 and run3 only, :40-63, and keeping
// run1 alone dropped both). The numbers are read from the names, not from
// the members' order in the descriptor.
func firstRun(members []descriptorNode) (descriptorNode, bool) {
	best, bestN := descriptorNode{}, -1
	for _, run := range members {
		num, ok := strings.CutPrefix(run.Name, "run")
		if !ok {
			continue
		}
		n, err := strconv.Atoi(num)
		if err != nil || n < 1 {
			continue
		}
		if bestN < 0 || n < bestN {
			best, bestN = run, n
		}
	}
	return best, bestN > 0
}

// unnumberedRuns is the case of a multi-run suite none of whose runs is
// named run<N>, which firstRun cannot pick from: the runs carry the names
// of the case header's test-runner-runs keys (TC_DA_1_10.py:19-20, :42 at
// chip 043d5633: ml-dsa-44, ml-dsa-65), and the header names no run the
// first. The case keeps the suite's name and path and no run's arguments
// (UnchosenRuns). The generator writes every run of a case from one test
// method's properties and changes only name, app and config per run
// (matter.js support/chip/support/generate-test-descriptor:393-462 at
// effbe2151: the properties of the method at :393-438, a member per run
// at :448-462), so the runs share the case's subpath, PICS and steps; the
// case takes them only where they agree, and a case whose runs disagree
// keeps no PICS and so is applicable, which fails it rather than skipping
// it on one run's expression.
func unnumberedRuns(suite descriptorNode) (c descriptorNode, runs []string, ok bool) {
	if len(suite.Members) == 0 {
		return descriptorNode{}, nil, false
	}
	first := suite.Members[0]
	// Every run is a plain case of one kind; a nested suite or runs of
	// mixed kinds are no shape the generator writes for one method.
	for i := range suite.Members {
		if k := suite.Members[i].Kind; (k != "py" && k != "yaml") || k != first.Kind {
			return descriptorNode{}, nil, false
		}
	}
	c = descriptorNode{Kind: first.Kind, Name: suite.Name, Path: suite.Path, Subpath: first.Subpath, PICS: first.PICS, Members: first.Members}
	if c.PICS == "" {
		c.PICS = suite.PICS
	}
	for i := range suite.Members {
		run := &suite.Members[i]
		runs = append(runs, run.Name)
		if run.Subpath != first.Subpath {
			c.Subpath = ""
		}
		if run.PICS != first.PICS {
			c.PICS = ""
		}
		if !slices.EqualFunc(run.Members, first.Members, func(a, b descriptorNode) bool { return a.Kind == b.Kind && a.Name == b.Name }) {
			c.Members = nil
		}
	}
	return c, runs, true
}

// runUnchosen fails an applicable case whose run the header leaves open
// (chipCase.UnchosenRuns): which run the harness runs is not decided, and
// running one would measure a guess.
func runUnchosen(t *testing.T, c chipCase, id string) {
	t.Helper()
	if len(c.UnchosenRuns) > 0 {
		t.Fatalf("%s is applicable, but its runs %q carry no run<N> name and its header names none the first: "+
			"which run the harness runs is not decided (chipCase.UnchosenRuns)", id, c.UnchosenRuns)
	}
}

func addCase(out map[string][]chipCase, fam string, n descriptorNode) {
	// The descriptor lists a Python file that holds several cases once per
	// case, and some entries twice; one case id is one case.
	for i := range out[fam] {
		if out[fam][i].Name == n.Name {
			return
		}
	}
	c := chipCase{
		ID: fam + "/" + n.Name, Family: fam, Name: n.Name, Kind: n.Kind,
		Path: n.Path, Subpath: n.Subpath, PICS: n.PICS,
		StartUncommissioned: n.StartUncommissioned,
	}
	c.Args = descriptorArgs(n.Config["script-args"])
	c.AppArgs = descriptorArgs(n.Config["app-args"])
	for _, s := range n.Members {
		if s.Kind == "step" {
			c.Steps = append(c.Steps, s.Name)
		}
	}
	out[fam] = append(out[fam], c)
}

// descriptorArgs is a descriptor argument list, given as one string or a
// list.
func descriptorArgs(v any) []string {
	var out []string
	switch a := v.(type) {
	case string:
		out = strings.Fields(a)
	case []any:
		for _, s := range a {
			if str, ok := s.(string); ok {
				out = append(out, str)
			}
		}
	}
	return out
}

// harnessAppPaths are the TH apps a case starts itself, named as CHIP's CI
// names them (.github/workflows/tests.yaml:1192-1199 at 6170af84, the
// test_env.yaml entries; the Joint Fabric and Push AV entries are at
// :1314-1315 and :1321 at 043d5633), and where the harness image carries
// them. The Joint Fabric apps and the Push AV server are in go-fabric's own
// image (internal/chiptool/image), not in matter.js's.
var harnessAppPaths = map[string]string{
	"${PUSH_AV_SERVER}":                "/src/tools/push_av_server/src/server.py",
	"${JF_ADMIN_APP}":                  "/bin/jfa-app",
	"${JF_CONTROL_APP}":                "/bin/jfc-app",
	"${ALL_CLUSTERS_APP}":              "/bin/chip-all-clusters-app",
	"${ALL_CLUSTERS_NO_GROUPCAST_APP}": "/bin/chip-all-clusters-app-nogroupcast",
}

// harnessAppsNotCarried are TH apps CHIP's CI names that no image of the
// harness carries, with why: a case that starts one fails naming it instead
// of passing the CI variable on as a path, and is classified (c) harness by
// an exclude row once a run shows it.
var harnessAppsNotCarried = map[string]string{
	// Since chip 043d5633 CHIP's CI starts all-devices-app as the TH
	// server of TC_CCTRL_2_2/2_3, TC_ECOINFO_2_1/2_2 and
	// TC_MCORE_FS_1_1/1_2/1_5 (th_server_app_path:${ALL_DEVICES_APP},
	// ${ALL_CLUSTERS_APP} at 6170af84); none runs here today (ECOINFO is
	// excluded, CCTRL and MCORE have no family row). matter.js's base image
	// builds no all-devices-app at effbe2151, and go-fabric's image adds
	// none: a fifth CHIP build against chip-image.yml's limit was left out
	// on purpose (decision D4 of the 043d5633 image lift).
	"${ALL_DEVICES_APP}": "chip's all-devices-app, which neither matter.js's base image nor go-fabric's own image builds (decision D4 of the chip 043d5633 image lift)",
}

// expandAppPaths replaces the TH app names of a case's arguments by the
// image's paths, and fails the case naming the image that carries an app
// this one lacks, or the app no image carries (harnessAppsNotCarried).
func expandAppPaths(ctx context.Context, t *testing.T, h *harness, id string, args []string) []string {
	t.Helper()
	out := slices.Clone(args)
	for i, a := range out {
		for name, why := range harnessAppsNotCarried {
			if strings.Contains(a, name) {
				t.Fatalf("%s starts %s as a TH app (%q): %s — classify the case (c) harness with an exclude row", id, name, a, why)
			}
		}
		for name, path := range harnessAppPaths {
			if !strings.Contains(a, name) {
				continue
			}
			if res, err := h.exec(ctx, "test", "-e", path); err != nil {
				t.Fatalf("%s starts %s (%s), which the harness image does not carry: run it in go-fabric's own image "+
					"(internal/chiptool/image, %s=<its tag or digest>): %v %s", id, name, path, chipImageEnv, err, res)
			}
			out[i] = strings.ReplaceAll(out[i], name, path)
		}
	}
	return out
}

// mirroredAppSwitches are CHIP app switches the reference daemon mirrors
// under the same name: a case whose CI starts CHIP's app with one starts
// the daemon with it (daemonAppArgs). Each is a behaviour of a simulated
// port (examples/reference-bridge/camera.go).
var mirroredAppSwitches = []string{"--camera-deferred-offer", "--camera-test-videosrc", "--camera-test-audiosrc"}

// daemonAppArgs are the switches of a case's app-args the daemon mirrors
// and has (flags, its --help).
func daemonAppArgs(appArgs []string, flags map[string]bool) []string {
	var out []string
	for _, a := range appArgs {
		if slices.Contains(mirroredAppSwitches, a) && flags[strings.TrimPrefix(a, "--")] {
			out = append(out, a)
		}
	}
	return out
}

// caseCounts is what a run of one case did, pinned in the golden file.
type caseCounts struct {
	// Tests and TestsSkipped count Python test methods (mobly's summary);
	// zero for YAML.
	Tests        int `json:"tests,omitempty"`
	TestsSkipped int `json:"testsSkipped,omitempty"`
	// Steps and StepsSkipped count steps: "***** Test Step" / "**** Skipping"
	// lines for Python, the runner's own summary for YAML.
	Steps        int `json:"steps"`
	StepsSkipped int `json:"stepsSkipped"`
}

var (
	reYamlSummary = regexp.MustCompile(`Run finished in \d+ms with (\d+) steps runned and (\d+) steps skipped\.`)
	rePySummary   = regexp.MustCompile(`Test results: Error (\d+), Executed (\d+), Failed (\d+), Passed (\d+), Requested (\d+), Skipped (\d+)`)
)

// parsePython extracts counts and the verdict from a Python case's output.
// Pass is the framework's own last word: mobly's "Final result: PASS" or a
// "[Test] <name> PASS" line, as matter.js's python-test.ts reads it, and no
// failed or errored test in the summary.
func parsePython(out string) (caseCounts, bool) {
	var c caseCounts
	for _, line := range strings.Split(out, "\n") {
		switch {
		case strings.Contains(line, " INFO ***** Test Step "):
			c.Steps++
		case strings.Contains(line, "**** Skipping: "):
			c.StepsSkipped++
		}
	}
	m := rePySummary.FindStringSubmatch(out)
	if m == nil {
		return c, false
	}
	errs, _ := strconv.Atoi(m[1])
	executed, _ := strconv.Atoi(m[2])
	failed, _ := strconv.Atoi(m[3])
	skipped, _ := strconv.Atoi(m[6])
	c.Tests, c.TestsSkipped = executed, skipped
	passed := strings.Contains(out, "Final result: PASS") || rePyTestPass.MatchString(out)
	return c, errs == 0 && failed == 0 && passed
}

// rePyTestPass is the new-format verdict matter.js's python-test.ts accepts.
var rePyTestPass = regexp.MustCompile(`(?m)\[Test\]\s+\S+\s+PASS\s*$`)

// --- the golden counts ------------------------------------------------------

type goldenFile struct {
	// Image is the harness the counts were taken with; a different image is
	// a different case set and its counts are not comparable.
	Image string                `json:"image"`
	Cases map[string]caseCounts `json:"cases"`
	// Families lists every case of each declared family in the image's
	// descriptor — run, excluded or not — so docs/certifiability.md can be
	// checked against the suite without the harness.
	Families map[string][]string `json:"families"`
	// NotApplicable maps a case to the descriptor PICS expression that is
	// false for the DUT: the case does not apply and is not run, as the CHIP
	// test harness and matter.js select cases (class (b)).
	NotApplicable map[string]string `json:"notApplicable,omitempty"`
	// HostSkipped maps a case to why it was not run — a manual case, or
	// one the host that took the counts cannot carry (no IPv6 multicast):
	// class (c).
	HostSkipped map[string]string `json:"hostSkipped,omitempty"`
	// GoCert holds the cases the Go-TH leg runs (gocert_test.go): the
	// matter.js case files read mirrored, the reference daemon as DUT and
	// the module's own controller as TH. A manual case of the families
	// that the leg runs is here and not in HostSkipped.
	GoCert map[string]goCertCounts `json:"goCert,omitempty"`
}

var (
	goldenMu      sync.Mutex
	goldenLoaded  *goldenFile
	goldenUpdates = map[string]caseCounts{}
	familyUpdates = map[string][]string{}
	naUpdates     = map[string]string{}
	envUpdates    = map[string]string{}
)

func loadGolden(t *testing.T) *goldenFile {
	t.Helper()
	goldenMu.Lock()
	defer goldenMu.Unlock()
	if goldenLoaded != nil {
		return goldenLoaded
	}
	g := &goldenFile{Cases: map[string]caseCounts{}}
	data, err := os.ReadFile(filepath.Join("testdata", chipCasesGoldenFile))
	if err == nil {
		if err := json.Unmarshal(data, g); err != nil {
			t.Fatalf("decode testdata/%s: %v", chipCasesGoldenFile, err)
		}
	}
	goldenLoaded = g
	return g
}

// checkCounts holds a passing case's counts against the golden file, or
// records them under -update-chip-cases.
func checkCounts(t *testing.T, h *harness, id string, got caseCounts) {
	t.Helper()
	g := loadGolden(t)
	if *updateChipCases {
		goldenMu.Lock()
		goldenUpdates[id] = got
		goldenMu.Unlock()
		return
	}
	want, ok := g.Cases[id]
	if !ok {
		t.Fatalf("%s passed with %+v but has no entry in testdata/%s; run with -update-chip-cases, read the diff, commit it",
			id, got, chipCasesGoldenFile)
	}
	if g.Image != h.image {
		t.Logf("golden counts were taken with %s; this run uses %s", g.Image, h.image)
	}
	if got != want {
		t.Fatalf("%s ran %+v, golden file says %+v. The case or the PICS moved: read the step and skip lines in "+
			"the output, and regenerate with -update-chip-cases only once you know which steps changed and why", id, got, want)
	}
}

// writeGolden writes the updated golden file at the end of an
// -update-chip-cases run, merging into the existing entries.
func writeGolden(t *testing.T, h *harness) {
	t.Helper()
	if !*updateChipCases {
		return
	}
	g := loadGolden(t)
	goldenMu.Lock()
	defer goldenMu.Unlock()
	g.Image = h.image
	if g.Families == nil {
		g.Families = map[string][]string{}
	}
	// A family that ran is rewritten whole: a case that no longer passes
	// (now excluded, or failing) must not keep its old counts.
	if g.NotApplicable == nil {
		g.NotApplicable = map[string]string{}
	}
	if g.HostSkipped == nil {
		g.HostSkipped = map[string]string{}
	}
	// A case this host cannot run keeps the counts a capable host (CI)
	// recorded: host-skipping it here says nothing about what it executes.
	kept := map[string]caseCounts{}
	for id := range envUpdates {
		if c, ok := g.Cases[id]; ok {
			kept[id] = c
		}
	}
	for fam, names := range familyUpdates {
		for id := range g.HostSkipped {
			if strings.HasPrefix(id, fam+"/") {
				delete(g.HostSkipped, id)
			}
		}
		g.Families[fam] = names
		for id := range g.Cases {
			if strings.HasPrefix(id, fam+"/") {
				delete(g.Cases, id)
			}
		}
		for id := range g.NotApplicable {
			if strings.HasPrefix(id, fam+"/") {
				delete(g.NotApplicable, id)
			}
		}
	}
	for id, expr := range naUpdates {
		g.NotApplicable[id] = expr
	}
	for id, why := range envUpdates {
		if c, ok := kept[id]; ok {
			g.Cases[id] = c
			continue
		}
		g.HostSkipped[id] = why
	}
	for id, c := range goldenUpdates {
		g.Cases[id] = c
	}
	saveGolden(t, g)
}

// saveGolden writes g to testdata/chip-cases.golden.json.
func saveGolden(t *testing.T, g *goldenFile) {
	t.Helper()
	// The committed file keeps '&', '<' and '>' literal (no HTML escaping),
	// so an update run rewrites only the entries that moved.
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(g); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join("testdata", chipCasesGoldenFile), buf.Bytes(), 0o644); err != nil { //nolint:gosec // a committed fixture
		t.Fatal(err)
	}
}

// --- PICS --------------------------------------------------------------------

func readPICS(file string) (map[string]string, error) {
	f, err := os.Open(file) //nolint:gosec // a fixed testdata path
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	out := map[string]string{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			return nil, fmt.Errorf("%s: malformed line %q", file, line)
		}
		out[strings.TrimSpace(k)] = strings.TrimSpace(v)
	}
	return out, sc.Err()
}

// --- the DUT -----------------------------------------------------------------

// dutPasscode / dutDiscriminator are the reference daemon's defaults
// (examples/reference-bridge/main.go), which every borrowed case commissions
// with.
const (
	dutPasscode      = 20202021
	dutDiscriminator = 3840
	// chipTestNodeID is the node id the CHIP harness assigns by default
	// (0x12344321, the YAML config's nodeId and matter_testing's dut_node_id).
	chipTestNodeID = 0x12344321
)

// errNotCommissioned marks a DUT commissioning failure — the case cannot say
// anything when the device does not pair.
var errNotCommissioned = errors.New("the Python harness could not commission the reference daemon")

// --- the family leg ------------------------------------------------------------

// newCaseWork creates the shared work directory of one case.
func newCaseWork(t *testing.T, h *harness) string {
	t.Helper()
	dir := filepath.Join(h.shared, "case-"+sanitizeTestName(t.Name())+"-"+strconv.FormatInt(time.Now().UnixNano(), 36))
	if err := os.MkdirAll(dir, 0o777); err != nil { //nolint:gosec // the container's root writes here
		t.Fatal(err)
	}
	_ = os.Chmod(dir, 0o777) //nolint:gosec // as above
	return dir
}

// reProblemBlock is one problem record of the CHIP checkers
// (matter/testing/problem_notices.py ProblemNotice.__str__): a severity,
// a location block, the problem text. A pattern is matched against the
// record flattened to one line, "<location> | <problem>", so it can name
// the cluster the problem is about.
var reProblemBlock = regexp.MustCompile(`(?s)Problem: (\w+)\n(.*?)\n\s*problem: ([^\n]+)`)

func onlyKnownProblems(t *testing.T, out string, known knownProblems) bool {
	t.Helper()
	blocks := reProblemBlock.FindAllStringSubmatch(out, -1)
	if len(blocks) == 0 {
		return false
	}
	hit := make([]bool, len(known.patterns))
	ok := true
	for _, b := range blocks {
		if b[1] != "ERROR" {
			continue // warnings do not fail a case
		}
		record := strings.Join(strings.Fields(b[2]), " ") + " | " + b[3]
		matched := false
		for i, re := range known.patterns {
			if re.MatchString(record) {
				hit[i], matched = true, true
			}
		}
		if !matched {
			t.Errorf("problem outside the recorded divergences: %s", record)
			ok = false
		}
	}
	for i, h := range hit {
		if !h {
			t.Errorf("recorded divergence %q no longer occurs: remove it", known.patterns[i])
			ok = false
		}
	}
	return ok
}

// --- commissioned snapshots ----------------------------------------------------
//
// matter.js commissions each subject once and restores a snapshot of the
// commissioned state before every case (packages/testing/src/chip/state.ts
// activateSubject: "Capture state snapshot" / "Restore state snapshot").
// This does the same: the daemon's database and the controller's storage
// right after commissioning are copied once, and every case starts from a
// copy — a commissioned device fresh from the factory, without paying for
// a commissioning per case.

// chipPAATrustStore is the image's development PAA trust store, which the
// Python harness verifies device attestation against. CHIP finds it by
// walking up at most ten directories from the working directory
// (matter/testing/runner.py get_default_paa_trust_store, max_levels = 10)
// and otherwise falls back to the working directory itself, which holds no
// PAA, and fails every commissioning with "Failed Device Attestation". The
// harness's working directories are host paths under the module root
// (launchHarness), so a checkout two levels deeper than the usual one — an
// agent worktree under .claude/worktrees/ — puts / out of reach. Naming
// the store the walk finds from a shallower checkout keeps the run
// independent of where the module lives.
const chipPAATrustStore = "/credentials/development/paa-root-certs"

type dutSnapshot struct {
	dir   string
	files []string
}

var (
	snapshotMu sync.Mutex
	snapshots  = map[string]*dutSnapshot{}
)

// commissionedSnapshot returns the snapshot for a controller kind: "py"
// (the Python harness's controller, admin_storage.json) or "yaml"
// (chip-tool's key-value store, kvs/).
func commissionedSnapshot(ctx context.Context, t *testing.T, h *harness, bin string, flags map[string]bool, kind string) *dutSnapshot {
	t.Helper()
	snapshotMu.Lock()
	defer snapshotMu.Unlock()
	key := kind
	if daemonVariant != "" {
		key += "-" + daemonVariant
	}
	if s, ok := snapshots[key]; ok {
		return s
	}
	dir := filepath.Join(h.shared, "snapshot-"+key)
	if err := os.MkdirAll(dir, 0o777); err != nil { //nolint:gosec // the container's root writes here
		t.Fatal(err)
	}
	_ = os.Chmod(dir, 0o777) //nolint:gosec // as above
	br := startBridgeWith(t, bin, flags, bridgeOptions{dbPath: filepath.Join(dir, "dut.db")})
	switch kind {
	case "py":
		cctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
		args := []string{
			"python3", "/src/python_testing/hello_test.py", "--commission-only",
			"--paa-trust-store-path", chipPAATrustStore,
			"--commissioning-method", "on-network",
			"--discriminator", strconv.Itoa(dutDiscriminator), "--passcode", strconv.Itoa(dutPasscode),
		}
		out, err := h.execIn(cctx, dir, append(args, tcCommissioningArgs("py")...)...)
		cancel()
		if err != nil || !strings.Contains(out, "Commissioning complete for node ID 0x0000000012344321: success") {
			br.dump(t)
			t.Fatalf("%v: %v\n%s", errNotCommissioned, err, tail(out, 60))
		}
	case "yaml":
		ctl := &controller{bin: h.chipTool, storageDir: filepath.Join(dir, "kvs"), nodeID: chipTestNodeID}
		if err := os.MkdirAll(ctl.storageDir, 0o777); err != nil { //nolint:gosec // the container's root writes here
			t.Fatal(err)
		}
		_ = os.Chmod(ctl.storageDir, 0o777) //nolint:gosec // as above
		out, err := ctl.pair(ctx, t, pairTargetHost, br.info.port, br.info.passcode, tcCommissioningArgs("yaml")...)
		if err != nil || !commissioningComplete(out) {
			br.dump(t)
			t.Fatalf("chip-tool commissioning for the YAML snapshot stopped at %s: %v", handshakeStage(out), err)
		}
	}
	if daemonVariant == variantWiFiSim {
		provisionWiFiNetwork(ctx, t, h, br, dir, kind)
	}
	// Stop the daemon so its database is quiescent before it is copied.
	br.stop()
	br.wg.Wait()
	// The controller's storage is written by the container's root, and
	// chip-tool keeps its KVS mode 0600: make it readable for the copy.
	if out, err := h.exec(ctx, "chmod", "-R", "a+rwX", dir); err != nil {
		t.Fatalf("open the %s snapshot for copying: %v\n%s", kind, err, out)
	}
	s := &dutSnapshot{dir: dir}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		s.files = append(s.files, e.Name())
	}
	snapshots[key] = s
	t.Logf("commissioned %s snapshot: %v", key, s.files)
	return s
}

// provisionWiFiNetwork gives the commissioned --wifi-sim daemon the Wi-Fi
// network the CNET cases expect: a TH commissioning over BLE-Wi-Fi
// configures and connects it during commissioning (the cases' usage,
// TC_CNET_4_1.py:37-40), the snapshot's controller commissioned over IP,
// where chip configures no network (src/controller/AutoCommissioner.cpp:
// 780-797 at 6170af84: network setup only over BLE, NFC, Wi-Fi PAF or a
// proxy). So the same steps follow on CASE: ArmFailSafe,
// AddOrUpdateWiFiNetwork, ConnectNetwork, CommissioningComplete.
func provisionWiFiNetwork(ctx context.Context, t *testing.T, h *harness, br *bridgeProcess, dir, kind string) {
	t.Helper()
	switch kind {
	case "py":
		script, err := os.ReadFile(filepath.Join("testdata", "provision_wifi.py"))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "provision_wifi.py"), script, 0o644); err != nil { //nolint:gosec // read by the container
			t.Fatal(err)
		}
		cctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
		out, err := h.execIn(cctx, dir, "python3", "provision_wifi.py", "--paa-trust-store-path", chipPAATrustStore,
			"--in-test-commissioning-method", "ble-wifi",
			"--discriminator", strconv.Itoa(dutDiscriminator), "--passcode", strconv.Itoa(dutPasscode),
			"--wifi-ssid", wifiSimSSID, "--wifi-passphrase", wifiSimPassphrase)
		cancel()
		_ = os.Remove(filepath.Join(dir, "provision_wifi.py"))
		if _, pass := parsePython(out); err != nil || !pass {
			br.dump(t)
			t.Fatalf("provision the Wi-Fi network on the py snapshot: %v; full output: %s\n%s", err, saveCaseLog("CNETWIFI/provision-py", out), verdictLines(out))
		}
	case "yaml":
		ctl := &controller{bin: h.chipTool, storageDir: filepath.Join(dir, "kvs"), nodeID: chipTestNodeID}
		node := fmt.Sprintf("0x%X", ctl.nodeID)
		ssid := "hex:" + hex.EncodeToString([]byte(wifiSimSSID))
		steps := []struct {
			args []string
			ok   *regexp.Regexp
		}{
			{[]string{"generalcommissioning", "arm-fail-safe", "60", "1", node, "0"}, reCommissioningOK},
			{[]string{"networkcommissioning", "add-or-update-wi-fi-network", ssid, "hex:" + hex.EncodeToString([]byte(wifiSimPassphrase)), node, "0", "--Breadcrumb", "2"}, reNetworkingOK},
			{[]string{"networkcommissioning", "connect-network", ssid, node, "0", "--Breadcrumb", "3"}, reNetworkingOK},
			{[]string{"generalcommissioning", "commissioning-complete", node, "0"}, reCommissioningOK},
		}
		for _, s := range steps {
			out, err := ctl.run(ctx, t, s.args...)
			if err != nil || !s.ok.MatchString(out) {
				br.dump(t)
				t.Fatalf("provision the Wi-Fi network on the yaml snapshot: chip-tool %s: %v\n%s", strings.Join(s.args, " "), err, tail(out, 40))
			}
		}
	}
	t.Logf("provisioned Wi-Fi network %q on the %s snapshot", wifiSimSSID, kind)
}

// reCommissioningOK and reNetworkingOK are chip-tool's decoded success
// responses: GeneralCommissioning's errorCode 0 (OK) and
// NetworkCommissioning's networkingStatus 0 (Success).
var (
	reCommissioningOK = regexp.MustCompile(`(?i)errorCode: 0\b`)
	reNetworkingOK    = regexp.MustCompile(`(?i)networkingStatus: 0\b`)
)

// restoreSnapshot copies a snapshot into a case's work directory. Files the
// container wrote as root are readable to us; the copies are ours.
func restoreSnapshot(t *testing.T, s *dutSnapshot, work string) {
	t.Helper()
	if err := copyTree(s.dir, work); err != nil {
		t.Fatalf("restore the commissioned snapshot: %v", err)
	}
}

func copyTree(src, dst string) error {
	return filepath.WalkDir(src, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, path)
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			if err := os.MkdirAll(target, 0o777); err != nil { //nolint:gosec // shared with the container's root
				return err
			}
			return os.Chmod(target, 0o777) //nolint:gosec // as above
		}
		if d.Type()&os.ModeNamedPipe != 0 {
			return nil
		}
		data, err := os.ReadFile(path) //nolint:gosec // our own snapshot
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, 0o666) //nolint:gosec // shared with the container's root
	})
}

// scriptArgs adapts a case's descriptor arguments to the reference daemon,
// the way matter.js's python-test.ts createCommand does: the arguments are
// kept, except that the onboarding payloads the descriptor names for CHIP's
// app (--qr-code, --manual-code, --discriminator, --passcode) are replaced by
// the daemon's, and what the runner sets itself is dropped (storage, trace
// files, the app pipe, the PICS, the endpoint). --commissioning-method is
// dropped too: the case starts from a commissioned snapshot unless it is
// declared uncommissioned.
func scriptArgs(in []string, dut pairingInfo) []string {
	var out []string
	for i := 0; i < len(in); i++ {
		switch in[i] {
		case "--trace-to", "--storage-path", "--commissioning-method", "--endpoint", "--app-pipe", "--PICS":
			i++
			continue
		case "--qr-code":
			i++
			if dut.qrCode != "" {
				out = append(out, "--qr-code", dut.qrCode)
			}
			continue
		case "--manual-code":
			i++
			if dut.manualCode != "" {
				out = append(out, "--manual-code", dut.manualCode)
			}
			continue
		case "--discriminator":
			i++
			out = append(out, "--discriminator", strconv.Itoa(int(dut.discriminator)))
			continue
		case "--passcode":
			i++
			out = append(out, "--passcode", strconv.Itoa(int(dut.passcode)))
			continue
		case "--debug":
			continue
		case "--enable-spec-errata-ci-only-disallowed-for-certification":
			// Points the checkers at data_model/errata_future.yaml relative
			// to the working directory (matter/testing/runner.py), a file
			// the harness image does not carry; with it set every
			// conformance case records an ERROR about the missing overlay
			// rather than about the device.
			continue
		}
		out = append(out, in[i])
	}
	return out
}

// saveCaseLog keeps a case's full output under bin/chip-harness/logs —
// outside the per-run directory the harness removes — and returns its path.
func saveCaseLog(id, out string) string {
	dir := filepath.Join(moduleRoot(), "bin", "chip-harness", "logs")
	_ = os.MkdirAll(dir, 0o755) //nolint:gosec // a diagnostic directory
	file := filepath.Join(dir, strings.ReplaceAll(id, "/", "_")+".log")
	_ = os.WriteFile(file, []byte(out), 0o644) //nolint:gosec // a diagnostic artefact
	return file
}

// reVerdict picks the lines of a Python case's output that say why it
// failed: test verdicts, the checkers' problem records, assertion text and
// tracebacks, and the summary.
var reVerdict = regexp.MustCompile(`\[Test\]|[Pp]roblem|Assertion|assert|Traceback|Error:|failed|FAIL|Test results|Final result|location:|Endpoint:|Cluster:|Attribute:|Command:`)

func verdictLines(out string) string {
	var b strings.Builder
	n := 0
	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(line, "Msg RX") || strings.Contains(line, "Msg TX") || strings.Contains(line, "Retransmission") {
			continue
		}
		if reVerdict.MatchString(line) {
			b.WriteString(line)
			b.WriteByte('\n')
			n++
			if n > 150 {
				b.WriteString("…\n")
				break
			}
		}
	}
	return b.String()
}

// tail returns the last n lines of s.
func tail(s string, n int) string {
	lines := strings.Split(s, "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

// tcRevision and tcAcknowledgements are the terms the --tc-required daemon
// requires, the values connectedhomeip's CI starts its
// terms-and-conditions app with for the CGEN cases
// (--tc-min-required-version 1 --tc-required-acknowledgements 1,
// TC_CGEN_2_5.py's CI arguments at 6170af84). A commissioning of that
// daemon acknowledges them (tcCommissioningArgs), or CommissioningComplete
// answers TCAcknowledgementsNotReceived.
const (
	tcRevision         = "1"
	tcAcknowledgements = "1"
)

// tcCommissioningArgs are the arguments a commissioning by the runner adds
// against the --tc-required daemon (variantTC): the terms acknowledged
// during commissioning, as a TC-aware commissioner sends
// SetTCAcknowledgements before CommissioningComplete. kind "py" is the
// Python TH's (--tc-version-to-simulate / --tc-user-response-to-simulate,
// matter/testing/runner.py:1075-1077 at 6170af84, which TC_CGEN_2_10.py's
// CI arguments use too), "yaml" chip-tool's pairing
// (--tc-acknowledgements / --tc-acknowledgements-version,
// examples/chip-tool/commands/pairing/PairingCommand.h:274-278 at
// 6170af84). Empty for every other variant.
func tcCommissioningArgs(kind string) []string {
	if daemonVariant != variantTC {
		return nil
	}
	if kind == "yaml" {
		return []string{"--tc-acknowledgements", tcAcknowledgements, "--tc-acknowledgements-version", tcRevision}
	}
	return []string{"--tc-version-to-simulate", tcRevision, "--tc-user-response-to-simulate", tcAcknowledgements}
}

// monitorRestartFlag implements the CHIP Python harness's restart protocol
// the way matter.js's restart-flag-monitor.ts does: a case that needs the DUT
// rebooted (or factory-reset) writes "restart" / "factory reset" into the
// file named by --restart-flag-file and waits for the file to disappear. The
// monitor restarts the daemon on the same database and port (a reboot) or on
// a fresh database (a factory reset), then deletes the flag. It returns the
// daemon currently running and a stop function.
func monitorRestartFlag(t *testing.T, br *bridgeProcess, flagFile string) (current func() *bridgeProcess, stop func()) {
	t.Helper()
	var mu sync.Mutex
	cur := br
	done := make(chan struct{})
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		for {
			select {
			case <-done:
				return
			case <-time.After(100 * time.Millisecond):
			}
			data, err := os.ReadFile(flagFile) //nolint:gosec // the case's own work file
			if err != nil {
				continue
			}
			content := strings.TrimSpace(string(data))
			if content == "" {
				continue
			}
			mu.Lock()
			switch content {
			case "restart":
				t.Logf("restart flag: rebooting the daemon on its database")
				cur = cur.restart(t)
			case "factory reset", "factory reset app only":
				t.Logf("restart flag: factory-resetting the daemon")
				cur = cur.factoryReset(t)
			default:
				t.Errorf("restart flag file holds %q, which the CHIP harness protocol does not define", content)
			}
			mu.Unlock()
			_ = os.Remove(flagFile)
		}
	}()
	return func() *bridgeProcess {
			mu.Lock()
			defer mu.Unlock()
			return cur
		}, func() {
			close(done)
			<-stopped
		}
}
