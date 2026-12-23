// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package chiptool

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// This file carries no build tag: the golden file's shape and how a family
// run is recorded in it are held in every `go test ./...`; the
// chiptool-tagged runner (chipcases_test.go writeGolden) supplies the run.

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

// goCertCounts is a passing Go-TH case's counts in the golden file, with
// the matter.js file it mirrors.
type goCertCounts struct {
	Steps        int    `json:"steps"`
	StepsSkipped int    `json:"stepsSkipped"`
	Source       string `json:"source"`
	// Findings are the steps that fail with a recorded daemon defect,
	// "<step>: <finding id>".
	Findings []string `json:"findings,omitempty"`
	// Prompts is how many prompts of chip's script the DUT answered, for a
	// case run through one: a pin whose script asks for less moves it.
	Prompts int `json:"prompts,omitempty"`
	// Role is "dut" for a case the Go controller runs as the DUT
	// (roleDUT); empty is the TH.
	Role string `json:"role,omitempty"`
}

// goldenFile is testdata/chip-cases.golden.json.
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
	// Failed holds the cases the family run ran and that failed, with the
	// counts they reached (zero for a YAML case, whose runner prints none).
	// A Go-TH port of the same id does not cover such a case:
	// TestCertifiabilityDocument names it until it passes or is classified.
	Failed map[string]caseCounts `json:"failed,omitempty"`
	// StartUncommissioned holds the cases of the families the image's
	// descriptor marks so (chipCase.StartUncommissioned), each true: the mark
	// is recorded nowhere else, and the family table is held to it
	// (TestUncommissionedTable).
	StartUncommissioned map[string]bool `json:"startUncommissioned,omitempty"`
}

// familyRun is what one -update-chip-cases run of the families measured.
type familyRun struct {
	image string
	// families lists the cases of each family that ran.
	families map[string][]string
	// passed and failed hold the counts of the cases that passed and of
	// those that failed; a per-endpoint case passes under <id>@epN and fails
	// under its id.
	passed, failed map[string]caseCounts
	// notApplicable and hostSkipped are goldenFile's rows of the run.
	notApplicable, hostSkipped map[string]string
	// startUncommissioned are the cases of the families that ran which the
	// descriptor marks so.
	startUncommissioned []string
}

// recordFamilyRun merges a run into the file. A family that ran is
// rewritten whole: a case that no longer passes (now excluded, or failing)
// must not keep its old counts, and one that failed is recorded as failed.
func (g *goldenFile) recordFamilyRun(run familyRun) {
	g.Image = run.image
	if g.Families == nil {
		g.Families = map[string][]string{}
	}
	if g.Cases == nil {
		g.Cases = map[string]caseCounts{}
	}
	if g.NotApplicable == nil {
		g.NotApplicable = map[string]string{}
	}
	if g.HostSkipped == nil {
		g.HostSkipped = map[string]string{}
	}
	if g.Failed == nil {
		g.Failed = map[string]caseCounts{}
	}
	// A case this host cannot run keeps what a capable host (CI) recorded —
	// its counts or its failure: host-skipping it here says nothing about
	// what it does.
	kept, keptFailed := map[string]caseCounts{}, map[string]caseCounts{}
	for id := range run.hostSkipped {
		if c, ok := g.Failed[id]; ok {
			keptFailed[id] = c
		} else if c, ok := g.Cases[id]; ok {
			kept[id] = c
		}
	}
	for fam, names := range run.families {
		g.Families[fam] = names
		ofFamily := func(id string) bool { return strings.HasPrefix(id, fam+"/") }
		maps.DeleteFunc(g.Cases, func(id string, _ caseCounts) bool { return ofFamily(id) })
		maps.DeleteFunc(g.Failed, func(id string, _ caseCounts) bool { return ofFamily(id) })
		maps.DeleteFunc(g.NotApplicable, func(id, _ string) bool { return ofFamily(id) })
		maps.DeleteFunc(g.HostSkipped, func(id, _ string) bool { return ofFamily(id) })
		maps.DeleteFunc(g.StartUncommissioned, func(id string, _ bool) bool { return ofFamily(id) })
	}
	for _, id := range run.startUncommissioned {
		if g.StartUncommissioned == nil {
			g.StartUncommissioned = map[string]bool{}
		}
		g.StartUncommissioned[id] = true
	}
	maps.Copy(g.NotApplicable, run.notApplicable)
	for id, why := range run.hostSkipped {
		if _, ok := kept[id]; ok {
			continue
		}
		if _, ok := keptFailed[id]; ok {
			continue
		}
		g.HostSkipped[id] = why
	}
	maps.Copy(g.Cases, kept)
	maps.Copy(g.Cases, run.passed)
	maps.Copy(g.Failed, keptFailed)
	maps.Copy(g.Failed, run.failed)
	// A failed case has no pass beside it: not that of a check after its
	// counts were taken, nor those of the endpoints it did pass on.
	for id := range g.Failed {
		maps.DeleteFunc(g.Cases, func(k string, _ caseCounts) bool { return k == id || strings.HasPrefix(k, id+"@") })
	}
}

// TestFailedFamilyCaseIsRecorded: a case the family run ran and that failed
// loses its older pass, is recorded as failed, and passes neither the
// ADR 0011 check nor the page on a Go-TH port of the same id — fixture run
// 50838531641 left TC-SU-2.2 and 2.5 rendered as passed that way. The
// control is the same run with the case passed, and the next run, which
// clears the record.
func TestFailedFamilyCaseIsRecorded(t *testing.T) {
	t.Parallel()
	before := func() *goldenFile {
		return &goldenFile{
			Cases:    map[string]caseCounts{"SU/2.2": {Tests: 1, Steps: 11}, "SU/2.4": {Tests: 1, Steps: 2}, "ACL/2.1": {Tests: 1, Steps: 3}},
			Families: map[string][]string{"SU": {"2.2", "2.4"}},
			GoCert:   map[string]goCertCounts{"SU/2.2": {Steps: 4, StepsSkipped: 4, Source: "TC-SU-2.2.test.ts"}},
		}
	}
	asDoc := func(g *goldenFile) docGolden {
		data, err := json.Marshal(g)
		if err != nil {
			t.Fatal(err)
		}
		var d docGolden
		if err := json.Unmarshal(data, &d); err != nil {
			t.Fatal(err)
		}
		return d
	}
	ranSU := map[string][]string{"SU": {"2.2", "2.4"}}
	pass := map[string]caseCounts{"SU/2.4": {Tests: 1, Steps: 2}}

	g := before()
	g.recordFamilyRun(familyRun{families: ranSU, passed: pass, failed: map[string]caseCounts{"SU/2.2": {Tests: 1, Steps: 7}}})
	d := asDoc(g)
	if passedIn(d, "SU/2.2") {
		t.Error("a case that ran and failed counts as passed on its Go-TH port")
	}
	if got := failedUnclassified(d); len(got) != 1 || got[0] != "SU/2.2" {
		t.Errorf("failed and unclassified = %v, want SU/2.2", got)
	}
	block := renderCertifiability(d, matterJSCertCases{})
	if !strings.Contains(block, "| SU | 2 | 1 |") || !strings.Contains(block, "| SU/2.2 | not classified | failed in step 7 |") {
		t.Error("the page does not show SU/2.2 as failed")
	}
	if _, ok := g.Cases["ACL/2.1"]; !ok {
		t.Error("a family that did not run lost its counts")
	}

	// A host that cannot run the case leaves the recorded failure.
	g.recordFamilyRun(familyRun{families: ranSU, passed: pass, hostSkipped: map[string]string{"SU/2.2": "no IPv6"}})
	if _, ok := g.Failed["SU/2.2"]; !ok || len(g.HostSkipped) != 0 {
		t.Errorf("a host skip replaced the recorded failure: failed %v, hostSkipped %v", g.Failed, g.HostSkipped)
	}

	// The control: the case passes, so nothing is named and nothing stays.
	g.recordFamilyRun(familyRun{families: ranSU, passed: map[string]caseCounts{"SU/2.2": {Tests: 1, Steps: 11}, "SU/2.4": {Tests: 1, Steps: 2}}})
	d = asDoc(g)
	if !passedIn(d, "SU/2.2") || len(failedUnclassified(d)) != 0 || len(g.Failed) != 0 {
		t.Errorf("a passing run leaves the failure: failed %v", g.Failed)
	}
	if block := renderCertifiability(d, matterJSCertCases{}); !strings.Contains(block, "| SU | 2 | 2 |") || strings.Contains(block, "### Cases that ran and failed") {
		t.Error("the page still shows a failure after a passing run")
	}

	// One endpoint failing fails a per-endpoint case.
	g = &goldenFile{}
	g.recordFamilyRun(familyRun{
		families: map[string][]string{"IDM": {"10.4"}},
		passed:   map[string]caseCounts{"IDM/10.4@ep0": {Tests: 1}}, failed: map[string]caseCounts{"IDM/10.4": {}},
	})
	if passedIn(asDoc(g), "IDM/10.4") {
		t.Error("a per-endpoint case that failed on one endpoint counts as passed")
	}
}

// goldenLacksStartUncommissioned states that the committed golden file was
// taken before runs recorded the mark. The update run that adds it deletes
// this constant with its use; the test fails until then.
const goldenLacksStartUncommissioned = true

// descriptorMarksICDB21 is a case the harness image's descriptor marks
// startUncommissioned (chipcases_load_test.go): a golden file that has the
// section and not this case lost the mark on the way.
const descriptorMarksICDB21 = "ICDB/2.1"

// TestUncommissionedTable: no case the family table marks uncommissioned —
// the runner commissions it on-network with the setup code — is one the
// descriptor marks startUncommissioned, which commissions itself and is
// handed the setup code alone. The two are different runs, and the table
// would win over the image's own mark.
func TestUncommissionedTable(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(filepath.Join("testdata", chipCasesGoldenFile))
	if err != nil {
		t.Fatal(err)
	}
	var g goldenFile
	if err := json.Unmarshal(data, &g); err != nil {
		t.Fatal(err)
	}
	if goldenLacksStartUncommissioned {
		if len(g.StartUncommissioned) > 0 {
			t.Fatal("the golden file records startUncommissioned now: delete goldenLacksStartUncommissioned")
		}
		return
	}
	for _, p := range uncommissionedProblems(g.StartUncommissioned, chipFamilies) {
		t.Error(p)
	}
}

func uncommissionedProblems(marked map[string]bool, fams []family) []string {
	if !marked[descriptorMarksICDB21] {
		return []string{"the golden file's startUncommissioned lacks " + descriptorMarksICDB21 + ", which the descriptor marks"}
	}
	var out []string
	for i := range fams {
		for _, n := range slices.Sorted(maps.Keys(fams[i].uncommissioned)) {
			if id := fams[i].name + "/" + n; marked[id] {
				out = append(out, id+": the descriptor marks it startUncommissioned; drop the family table's uncommissioned entry")
			}
		}
	}
	return out
}

// TestStartUncommissionedIsRecorded: a run records the mark for its families
// and clears it there, and the table check reads it.
func TestStartUncommissionedIsRecorded(t *testing.T) {
	t.Parallel()
	g := &goldenFile{}
	run := func(marks ...string) {
		g.recordFamilyRun(familyRun{families: map[string][]string{"ICDB": {"2.1", "2.2"}}, startUncommissioned: marks})
	}
	run("ICDB/2.1", "ICDB/2.2")
	run("ICDB/2.1")
	if len(g.StartUncommissioned) != 1 || !g.StartUncommissioned["ICDB/2.1"] {
		t.Fatalf("startUncommissioned = %v, want ICDB/2.1 alone", g.StartUncommissioned)
	}
	fams := []family{{name: "ICDB", uncommissioned: map[string]bool{"2.2": true}}}
	if p := uncommissionedProblems(g.StartUncommissioned, fams); len(p) != 0 {
		t.Errorf("a table entry the descriptor does not mark: %q", p)
	}
	fams[0].uncommissioned["2.1"] = true
	if p := uncommissionedProblems(g.StartUncommissioned, fams); len(p) != 1 {
		t.Errorf("a table entry the descriptor marks: %q, want one problem", p)
	}
	if p := uncommissionedProblems(map[string]bool{"ACE/1.1": true}, nil); len(p) != 1 {
		t.Errorf("a section without the known mark: %q, want one problem", p)
	}
}
