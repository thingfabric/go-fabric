// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2024-2026 Project CHIP Authors, Apache-2.0.

//go:build chiptool

package chiptool

import (
	"slices"
	"strings"
	"testing"
)

// swtchDescriptor is the shape /lib/test-descriptor.json gives TC_SWTCH.py
// at chip 6170af84 (the harness image's descriptor, read 2026-11-24): 2.2
// a plain case of run1, 2.3 a multi-run suite of run2 and run3 only (the
// file's CI arguments name test_TC_SWTCH_2_3 in run2 and run3, :40-63),
// 2.6 a plain case of run2. Configs cut to the endpoint.
const swtchDescriptor = `{"name": "chip", "format": 2, "kind": "suite", "members": [
 {"name": "SWTCH", "kind": "suite", "members": [
  {"kind": "py", "name": "2.2", "path": "/src/python_testing/TC_SWTCH.py", "subpath": "test_TC_SWTCH_2_2",
   "config": {"script-args": ["--endpoint", "1"]}},
  {"kind": "suite", "path": "/src/python_testing/TC_SWTCH.py", "name": "2.3", "members": [
   {"kind": "py", "name": "run2", "path": "/src/python_testing/TC_SWTCH.py", "subpath": "test_TC_SWTCH_2_3",
    "config": {"script-args": ["--endpoint", "3"]}},
   {"kind": "py", "name": "run3", "path": "/src/python_testing/TC_SWTCH.py", "subpath": "test_TC_SWTCH_2_3",
    "config": {"script-args": ["--endpoint", "4"]}}]},
  {"kind": "py", "name": "2.6", "path": "/src/python_testing/TC_SWTCH.py", "subpath": "test_TC_SWTCH_2_6",
   "config": {"script-args": ["--endpoint", "3"]}}]},
 {"name": "X", "kind": "suite", "members": [
  {"kind": "suite", "path": "/src/python_testing/TC_X.py", "name": "1.1", "members": [
   {"kind": "py", "name": "run2", "path": "/src/python_testing/TC_X.py", "config": {"script-args": ["--endpoint", "2"]}},
   {"kind": "py", "name": "run1", "path": "/src/python_testing/TC_X.py", "config": {"script-args": ["--endpoint", "1"]}}]}]}]}`

// TestParseChipCasesMultiRun: a multi-run Python case keeps one run —
// run1 when the descriptor lists it, else the lowest-numbered run — so a
// case CHIP's CI runs only in run2 and run3 (TC-SWTCH-2.3, 2.4) enters
// its family instead of being dropped.
func TestParseChipCasesMultiRun(t *testing.T) {
	cases, err := parseChipCases([]byte(swtchDescriptor))
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(cases["SWTCH"]))
	for i := range cases["SWTCH"] {
		names = append(names, cases["SWTCH"][i].Name)
	}
	if want := []string{"2.2", "2.3", "2.6"}; !slices.Equal(names, want) {
		t.Fatalf("SWTCH cases %v, want %v", names, want)
	}
	if got := cases["SWTCH"][1]; got.ID != "SWTCH/2.3" || got.Subpath != "test_TC_SWTCH_2_3" || !slices.Equal(got.Args, []string{"--endpoint", "3"}) {
		t.Fatalf("SWTCH/2.3 = %+v, want run2's (subpath test_TC_SWTCH_2_3, --endpoint 3)", got)
	}
	if got := cases["X"]; len(got) != 1 || !slices.Equal(got[0].Args, []string{"--endpoint", "1"}) {
		t.Fatalf("X = %+v, want run1's case although run2 is listed first", got)
	}
}

// TestMergeWebRTCCases: a case only the WebRTC descriptor files joins
// its family, in the generator's order, and runs with the WebRTC
// controller; a case the base descriptor files keeps its entry and the
// base image's python3.
func TestMergeWebRTCCases(t *testing.T) {
	py := func(fam, name string) chipCase {
		return chipCase{ID: fam + "/" + name, Family: fam, Name: name, Kind: "py"}
	}
	base := map[string][]chipCase{
		"WEBRTCP": {py("WEBRTCP", "2.8"), py("WEBRTCP", "2.13")},
		"ACE":     {py("ACE", "1.1")},
	}
	base["WEBRTCP"][0].Args = []string{"--base"}
	webrtc := map[string][]chipCase{
		"WEBRTCP": {py("WEBRTCP", "2.8"), py("WEBRTCP", "2.11"), py("WEBRTCP", "2.12"), py("WEBRTCP", "2.13")},
		"ACE":     {py("ACE", "1.1")},
		"WEBRTC":  {py("WEBRTC", "1.1")},
	}
	got := mergeWebRTCCases(base, webrtc)
	names := make([]string, 0, len(got["WEBRTCP"]))
	pythons := make([]string, 0, len(got["WEBRTCP"]))
	for i := range got["WEBRTCP"] {
		names = append(names, got["WEBRTCP"][i].Name)
		pythons = append(pythons, got["WEBRTCP"][i].Python)
	}
	if want := []string{"2.8", "2.11", "2.12", "2.13"}; !slices.Equal(names, want) {
		t.Fatalf("WEBRTCP %v, want %v", names, want)
	}
	if want := []string{"", webrtcPython, webrtcPython, ""}; !slices.Equal(pythons, want) {
		t.Fatalf("WEBRTCP interpreters %q, want %q", pythons, want)
	}
	if !slices.Equal(got["WEBRTCP"][0].Args, []string{"--base"}) {
		t.Fatalf("WEBRTCP/2.8 lost its base entry: %+v", got["WEBRTCP"][0])
	}
	if len(got["ACE"]) != 1 || got["ACE"][0].Python != "" {
		t.Fatalf("ACE = %+v, want the base entry unchanged", got["ACE"])
	}
	if len(got["WEBRTC"]) != 1 || got["WEBRTC"][0].Python != webrtcPython {
		t.Fatalf("WEBRTC = %+v, want its one case on the WebRTC controller", got["WEBRTC"])
	}
}

// pqcDescriptor is the shape generate-test-descriptor gives a case with a run
// per ML-DSA parameter set, 44 and 65 (TC_DA_1_10.py:19-20, :42 at chip
// 043d5633): a suite of two runs with the method's PICS and steps each.
// Configs cut to the storage path.
const pqcDescriptor = `{"name": "chip", "format": 2, "kind": "suite", "members": [
 {"name": "DA", "kind": "suite", "members": [
  {"kind": "suite", "path": "/src/python_testing/TC_DA_1_10.py", "name": "1.10", "members": [
   {"kind": "py", "name": "ml-dsa-44", "path": "/src/python_testing/TC_DA_1_10.py", "subpath": "test_TC_DA_1_10", "pics": "OPCREDS.S.F00",
    "members": [{"kind": "step", "name": "1"}], "config": {"script-args": ["--storage-path", "a-44.json"]}},
   {"kind": "py", "name": "ml-dsa-65", "path": "/src/python_testing/TC_DA_1_10.py", "subpath": "test_TC_DA_1_10", "pics": "OPCREDS.S.F00",
    "members": [{"kind": "step", "name": "1"}], "config": {"script-args": ["--storage-path", "a-65.json"]}}]},
  {"kind": "suite", "path": "/src/python_testing/TC_Y.py", "name": "1.1", "members": [
   {"kind": "py", "name": "a", "path": "/src/python_testing/TC_Y.py", "subpath": "test_TC_Y_1_1", "pics": "Y.S"},
   {"kind": "py", "name": "b", "path": "/src/python_testing/TC_Y.py", "subpath": "test_TC_Y_1_1", "pics": "Y.S.F00"}]}]}]}`

// TestParseChipCasesUnnumberedRuns: a multi-run case none of whose runs is
// run<N> enters its family with the PICS its runs share and no run's
// arguments, its runs named as unchosen, so the PICS decide applicability
// and an applicable one fails (runUnchosen) instead of running a guessed
// run; runs that disagree on the PICS leave the case none.
func TestParseChipCasesUnnumberedRuns(t *testing.T) {
	cases, err := parseChipCases([]byte(pqcDescriptor))
	if err != nil {
		t.Fatal(err)
	}
	da := cases["DA"]
	if len(da) != 2 {
		t.Fatalf("DA cases %+v, want 1.10 and 1.1", da)
	}
	got := da[0]
	if got.ID != "DA/1.10" || got.Subpath != "test_TC_DA_1_10" || got.PICS != "OPCREDS.S.F00" || got.Args != nil ||
		!slices.Equal(got.Steps, []string{"1"}) || !slices.Equal(got.UnchosenRuns, []string{"ml-dsa-44", "ml-dsa-65"}) {
		t.Fatalf("DA/1.10 = %+v, want the shared subpath, PICS and steps, no arguments, both runs unchosen", got)
	}
	if got := da[1]; got.PICS != "" || len(got.UnchosenRuns) != 2 {
		t.Fatalf("DA/1.1 = %+v, want no PICS for runs that disagree", got)
	}
}

// TestUnnumberedRunsRejectsNonPlainRuns: a suite is a case of unnumbered
// runs only when every member is a plain case of one kind (py or yaml); a
// nested suite or runs of mixed kinds is not one.
func TestUnnumberedRunsRejectsNonPlainRuns(t *testing.T) {
	for name, members := range map[string][]descriptorNode{
		"nested suite": {{Kind: "py", Name: "a"}, {Kind: "suite", Name: "b", Members: []descriptorNode{{Kind: "py", Name: "c"}}}},
		"mixed kinds":  {{Kind: "py", Name: "a"}, {Kind: "yaml", Name: "b"}},
		"manual runs":  {{Kind: "manual", Name: "a"}, {Kind: "manual", Name: "b"}},
	} {
		if c, runs, ok := unnumberedRuns(descriptorNode{Kind: "suite", Name: "1.1", Path: "/x.py", Members: members}); ok {
			t.Errorf("%s: unnumberedRuns = %+v, %q, true; want rejected", name, c, runs)
		}
	}
	if _, runs, ok := unnumberedRuns(descriptorNode{Kind: "suite", Name: "1.1", Members: []descriptorNode{{Kind: "yaml", Name: "a"}, {Kind: "yaml", Name: "b"}}}); !ok || len(runs) != 2 {
		t.Errorf("yaml runs: ok %v, runs %q; want accepted with both runs", ok, runs)
	}
}

// TestApplyPICSEdit: a picsEdits row replaces its old in the expression; a
// supply row (empty old) holds only while the descriptor gives no PICS, and
// a row that no longer matches leaves the expression unchanged.
func TestApplyPICSEdit(t *testing.T) {
	for _, tc := range []struct {
		name, pics string
		e          edit
		want       string
		wantErr    string
	}{
		{name: "replace", pics: "A.S && B.S", e: edit{old: "B.S", new: "C.S"}, want: "A.S && C.S"},
		{name: "supply", pics: "", e: edit{new: "C.S"}, want: "C.S"},
		{name: "supply, descriptor gives PICS", pics: "A.S", e: edit{new: "C.S"}, want: "A.S", wantErr: "drop the supply row"},
		{name: "old gone", pics: "A.S", e: edit{old: "B.S", new: "C.S"}, want: "A.S", wantErr: "is not in the case's expression"},
	} {
		got, err := applyPICSEdit(tc.pics, tc.e)
		if got != tc.want || (err == nil) != (tc.wantErr == "") || (err != nil && !strings.Contains(err.Error(), tc.wantErr)) {
			t.Errorf("%s: applyPICSEdit = %q, %v; want %q, error containing %q", tc.name, got, err, tc.want, tc.wantErr)
		}
	}
}

// TestParseChipCasesStartUncommissioned: the descriptor's
// startUncommissioned (TC-ICDB-2.1 in the harness image's descriptor, read
// 2026-12-21; matter.js support/chip/support/generate-test-descriptor:421-422
// at effbe2151) reaches the case, so the runner starts it factory-fresh and
// hands it the setup code alone.
func TestParseChipCasesStartUncommissioned(t *testing.T) {
	cases, err := parseChipCases([]byte(`{"name": "chip", "format": 2, "kind": "suite", "members": [
 {"name": "ICDB", "kind": "suite", "members": [
  {"kind": "py", "name": "2.1", "path": "/src/python_testing/TC_ICDB_2_1_2_2.py", "subpath": "test_TC_ICDB_2_1", "startUncommissioned": true},
  {"kind": "py", "name": "3.1", "path": "/src/python_testing/TC_ICDB_3_1.py", "subpath": "test_TC_ICDB_3_1"}]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	got := cases["ICDB"]
	if len(got) != 2 || !got[0].StartUncommissioned || got[1].StartUncommissioned {
		t.Fatalf("ICDB = %+v, want 2.1 StartUncommissioned and 3.1 not", got)
	}
}
