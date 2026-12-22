// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import "testing"

// TestSections: the full report splits into its incompatible and its
// compatible lines.
func TestSections(t *testing.T) {
	inc, comp := sections("Ignoring internal package x\nIncompatible changes:\n- ./a.B: removed\nCompatible changes:\n- ./a.C: added\n- ./a.D: added\n")
	if len(inc) != 1 || inc[0] != "./a.B: removed" || len(comp) != 2 || comp[1] != "./a.D: added" {
		t.Errorf("sections: %q, %q", inc, comp)
	}
}

// TestSplitPackageMoves: a change that only follows ADR 0033's move — a
// moved type written in To under its new name, a renamed embedded field
// whose new name apidiff reports added — is a move; a change with any
// other difference, and the removal of From's own identifier, are not.
func TestSplitPackageMoves(t *testing.T) {
	const sp, ss = module + "/cluster/spec.", module + "/cluster/specserver."
	in := []change{
		{Line: "./cluster/alarm.(*Server).Handle: changed from func(uint32, " + sp + "CommandHandler) error to func(uint32, " + ss + "CommandHandler) error"},
		{Line: "./device.WithElements: changed from func(uint32, " + sp + "Options) Option to func(uint32, " + ss + "Selection) Option"},
		{Line: "./cluster/spec.(*Instance).CheckRequest: changed from func(uint32, any, " + sp + "Peers) error to func(uint32, any, " + ss + "Siblings) error"},
		{Line: "./cluster/alarmbase.Server.Instance: removed"},
		{Line: "./cluster/other.Server.Instance: removed"},
		{Line: "./cluster/spec.Instance: removed"},
		{Line: "./x.F: changed from func(" + sp + "Cluster) to func(" + ss + "Cluster)"},
		{Line: "./x.G: changed from func(" + sp + "Server) int to func(" + ss + "Server) int64"},
	}
	comp := []string{"./cluster/alarmbase.Server.Elements: added", "package " + module + "/cluster/specserver: added"}
	rest, moves, to, err := splitPackageMoves(in, comp, module, "../..")
	if err != nil {
		t.Fatal(err)
	}
	if len(moves) != 4 || len(rest) != 4 {
		t.Fatalf("moves %d, rest %d; want 4 and 4: %+v", len(moves), len(rest), rest)
	}
	if len(to) != 1 || to[0] != "cluster/specserver" {
		t.Errorf("to %q, want cluster/specserver", to)
	}
	if rest[0].Line != "./cluster/other.Server.Instance: removed" {
		t.Errorf("an Instance field without an Elements added counts as a move: %+v", rest[0])
	}
}

// TestMovedNamesReadTheSource: an unrenamed identifier maps to itself
// because To declares it, a renamed one to its new name, and a name To
// does not declare is no moved name.
func TestMovedNamesReadTheSource(t *testing.T) {
	names, err := movedNames(packageMoves[0], "../..")
	if err != nil {
		t.Fatal(err)
	}
	for old, want := range map[string]string{"Server": "Server", "Instance": "Elements", "NewServer": "New", "New": "NewElements"} {
		if got := names[old]; got != want {
			t.Errorf("%s → %q, want %q", old, got, want)
		}
	}
	if _, ok := names["Cluster"]; ok {
		t.Error("cluster/spec.Cluster counts as moved")
	}
	if _, err := movedNames(packageMove{To: "no/such/[dir"}, "../.."); err == nil {
		t.Error("a malformed pattern is no error")
	}
}
