// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package fileheader

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const head = "// " + SPDX + "\n// " + Copyright + "\n\n"

func sources(list ...Source) Sources {
	var s Sources
	for _, src := range list {
		s[src] = true
	}
	return s
}

// testNotices are the committed notices of the test trees.
func testNotices(t *testing.T) Notices {
	t.Helper()
	n, err := ParseNotices("matter.js\t*\t2022-2026 Matter.js Authors\n" +
		"matter.js\tpackages/protocol/src/session/GroupSession.ts\t2022-2023 Project CHIP Authors\n" +
		"matter.js\tpackages/protocol/src/dcl/DclConfig.ts\t2026 Matter.js Authors\n" +
		"matter.js\tpackages/protocol/test/groups/FabricGroupsManagerTest.ts\t2022-2023 Project CHIP Authors\n" +
		"connectedhomeip\tsrc/a-cpp\t2023-2025 Project CHIP Authors\n" +
		"connectedhomeip\tsrc/b-cpp\t2021 Project CHIP Authors\n" +
		"connectedhomeip\tsrc/c-cpp\tnone\n" +
		"matterjs-server\t*\t2025-2026 Open Home Foundation\n" +
		"zigbee-herdsman-converters\t*\t2018 Koen Kanters\ncie-rgb-converter\t*\t2017 www.usolved.net\naioesphomeapi\t*\t2018 Otto Winter\ngrandcat/zeroconf\t*\t2016 Stefan Smarzly; 2014 Oleksandr Lobunets\n")
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func derivedFrom(claims string) string {
	return "Copyright (C) 2026 The go-fabric Authors. Portions derived from " + claims + "."
}

const usualClaim = "matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0"

// TestWant: a line states the notices of the source files the file names,
// not of the project.
func TestWant(t *testing.T) {
	t.Parallel()
	const chipped = "Copyright 2022-2023 Project CHIP Authors, Apache-2.0"
	carried, err := ParseList("a/l.go\tmatter.js\tpackages/protocol/src/session/GroupSession.ts\n")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, file, text, want string }{
		{"none", "a/x.go", "Own.", Copyright},
		{"a file with the usual notice", "a/x.go", "A port of matter.js X.ts.", derivedFrom(usualClaim)},
		{"no file named", "a/x.go", "A port of matter.js's stack.", derivedFrom(usualClaim)},
		{"a file with its own", "a/x.go", "A port of matter.js packages/protocol/src/session/GroupSession.ts.", derivedFrom("matter.js, " + chipped)},
		{"by its base name", "a/x.go", "A port of matter.js GroupSession.ts:12.", derivedFrom("matter.js, " + chipped)},
		{"both", "a/x.go", "Ports parts of matter.js packages/protocol/src/groups (Groups) with packages/protocol/src/session/GroupSession.ts.", derivedFrom("matter.js, Copyright 2022-2026 Matter.js Authors, " + chipped)},
		{"only mentioned", "a/x.go", "A port of matter.js X.ts. Mirrors GroupSession.ts.", derivedFrom(usualClaim)},
		{"a directory", "a/x.go", "A port of matter.js packages/protocol/src/session/ at the pin.", derivedFrom("matter.js, Copyright 2022-2026 Matter.js Authors, " + chipped)},
		{"one holder, one span", "a/x.go", "A port of matter.js packages/protocol/src/dcl/.", derivedFrom(usualClaim)},
		{"another file of the name's end", "a/x.go", "A port of matter.js MyGroupSession.ts.", derivedFrom(usualClaim)},
		{"a test file", "a/x_test.go", "The cases of FabricGroupsManagerTest.ts.", derivedFrom("matter.js, " + chipped)},
		{"a test file beside another file", "a/x_test.go", "After FabricGroupsManagerTest.ts and XServer.ts.", derivedFrom("matter.js, Copyright 2022-2026 Matter.js Authors, " + chipped)},
		{"a listed file", "a/l.go", "Own.", derivedFrom("matter.js, " + chipped)},
		{"connectedhomeip", "a/a.go", "A port of connectedhomeip src/a-cpp.", derivedFrom("connectedhomeip, Copyright 2023-2025 Project CHIP Authors, Apache-2.0")},
		{"two of its files", "a/ab.go", "A port of connectedhomeip src/a-cpp.", derivedFrom("connectedhomeip, Copyright 2021-2025 Project CHIP Authors, Apache-2.0")},
		{"one without a notice", "a/c.go", "A port of connectedhomeip src/c-cpp.", derivedFrom("connectedhomeip, Copyright Project CHIP Authors, Apache-2.0")},
		{"one without a row", "a/none.go", "A port of connectedhomeip src/a-cpp.", ""},
		{"one without a notices row", "a/gone.go", "A port of connectedhomeip src/gone-cpp.", ""},
		{"an MIT project", "a/x.go", "A port of aioesphomeapi's api.proto.", derivedFrom("aioesphomeapi, Copyright 2018 Otto Winter, MIT")},
		{
			"a table by its origin", "a/x.go", "A port of matter.js X.ts, which takes it from zigbee-herdsman-converters src/x.ts.",
			derivedFrom(usualClaim + "; from zigbee-herdsman-converters, Copyright 2018 Koen Kanters, MIT"),
		},
		{
			"formulas by their origin", "a/x.go", "The formulas come from cie-rgb-converter x.js.",
			derivedFrom("cie-rgb-converter, Copyright 2017 www.usolved.net, MIT"),
		},
		{
			"a library's code", "a/x.go", "The join is taken from grandcat/zeroconf connection.go.",
			derivedFrom("grandcat/zeroconf, Copyright 2016 Stefan Smarzly, Copyright 2014 Oleksandr Lobunets, MIT"),
		},
		{
			"two sources", "a/x.go", "A port of matterjs-server's service. A port of matter.js X.ts.",
			derivedFrom(usualClaim + "; from matterjs-server, Copyright 2025-2026 Open Home Foundation, Apache-2.0"),
		},
	} {
		tree := newTree("", nil, carried)
		tree.notices = testNotices(t)
		tree.chip = CHIPSources{"a/a.go": {"src/a-cpp"}, "a/ab.go": {"src/a-cpp", "src/b-cpp"}, "a/c.go": {"src/c-cpp"}, "a/gone.go": {"src/gone-cpp"}}
		tree.add(tc.file, []byte(head+"// "+tc.text+"\n\npackage a\n"))
		got, err := tree.Want(tc.file)
		if got != tc.want || (err != nil) != (tc.want == "") {
			t.Errorf("%s: %q, %v, want %q", tc.name, got, err, tc.want)
		}
		if _, leader, line, ok := Head([]string{"// " + got}); err == nil && (!ok || leader != "// " || line != got) {
			t.Errorf("%s: Head does not read %q back", tc.name, got)
		}
	}
}

// TestGeneratorsLine: the line the generators write is the one the
// committed notices give.
func TestGeneratorsLine(t *testing.T) {
	t.Parallel()
	n, err := ReadNotices("../../..")
	if err != nil {
		t.Fatal(err)
	}
	want := "// " + SPDX + "\n// " + Line([SourceCount][]Notice{MatterJS: n.of(MatterJS, nil)}) + "\n"
	if FromMatterJS != want {
		t.Errorf("FromMatterJS is %q, the notices give %q", FromMatterJS, want)
	}
}

// TestAFileOfAnOverlayNamesCHIP: a generated file whose marker names an overlay
// on the snapshot has connectedhomeip's portions, by the notice of the files the
// overlays are made from, and needs no row of its own; its generator writes
// that line. Another file with the marker's words, and one without the
// overlay, do not.
func TestAFileOfAnOverlayNamesCHIP(t *testing.T) {
	t.Parallel()
	n, err := ReadNotices("../../..")
	if err != nil {
		t.Fatal(err)
	}
	none, err := ParseList("")
	if err != nil {
		t.Fatal(err)
	}
	const overlay = "Code generated by script/clustergen from parity/schema.json, parity/preview/1.7.json. DO NOT EDIT."
	both := derivedFrom(usualClaim + "; from connectedhomeip, Copyright " + OverlayNotice + ", Apache-2.0")
	if got := FromMatterJSAndCHIP(OverlayNotice); got != "// "+SPDX+"\n// "+both+"\n" {
		t.Errorf("the generators write %q, want %q", got, both)
	}
	for text, want := range map[string]string{
		overlay: both,
		"Code generated by script/clustergen from parity/schema.json. DO NOT EDIT.": derivedFrom(usualClaim),
		"The overlay is parity/preview/1.7.json.":                                   Copyright,
	} {
		tree := newTree("", nil, none)
		tree.notices = n
		tree.add("a/x_gen.go", []byte(head+"// "+text+"\n\npackage a\n"))
		if got, err := tree.Want("a/x_gen.go"); err != nil || got != want {
			t.Errorf("%s: %q, %v, want %q", text, got, err, want)
		}
	}
}

// TestNotices: the notices of a header, and the collected table, read back.
func TestNotices(t *testing.T) {
	t.Parallel()
	for text, want := range map[string]string{
		"/**\n * Copyright 2022-2026 Matter.js Authors\n":                                       "[2022-2026 Matter.js Authors]",
		"/*\n *    Copyright (c) 2025 Project CHIP Authors\n *    All rights reserved.\n":       "[2025 Project CHIP Authors]",
		" * Copyright (c) 2021, 2023 Project CHIP Authors\n * Copyright (c) 2018 Google LLC.\n": "[2021-2023 Project CHIP Authors 2018 Google LLC]",
		" * Portions copyright 2022-2023 Project CHIP Authors\n":                                "[2022-2023 Project CHIP Authors]",
		"import x\n// the copyright notice\n":                                                   "[]",
	} {
		if got := HeadNotices(text); len(got) == 0 && want != "[]" || len(got) > 0 && fmt.Sprint(got) != want {
			t.Errorf("HeadNotices(%q) = %v, want %s", text, got, want)
		}
	}
	const usual, chip = "// Copyright 2022-2026 Matter.js Authors\n", "// Copyright (c) 2025 Project CHIP Authors\n"
	heads := [SourceCount]map[string]string{
		MatterJS:         {"a.ts": usual, "b.ts": usual, "c.ts": chip, "d.ts": "x"},
		CHIP:             {"a-cpp": chip, "b-cpp": "x", "c-cpp": chip},
		MatterJSServer:   {"a.ts": "// Copyright 2025 Open Home Foundation\n"},
		ZigbeeConverters: {ZigbeeConverters.LicenceFile(): "MIT License\n\nCopyright (c) 2018 Koen Kanters\n"},
		CIERGBConverter:  {CIERGBConverter.LicenceFile(): "MIT License\n\nCopyright (c) 2017 www.usolved.net\n"},
	}
	n, err := CollectNotices(heads, []string{"a-cpp", "b-cpp", "gone-cpp"})
	if err == nil || !strings.Contains(err.Error(), "gone-cpp") {
		t.Errorf("a source file that is not there gives %v", err)
	}
	const want = "matter.js\t*\t2022-2026 Matter.js Authors\nmatter.js\tc.ts\t2025 Project CHIP Authors\n" +
		"connectedhomeip\t*\t2025 Project CHIP Authors\nconnectedhomeip\ta-cpp\t2025 Project CHIP Authors\nconnectedhomeip\tb-cpp\tnone\nmatterjs-server\t*\t2025 Open Home Foundation\n" +
		"zigbee-herdsman-converters\t*\t2018 Koen Kanters\ncie-rgb-converter\t*\t2017 www.usolved.net\naioesphomeapi\t*\tnone\ngrandcat/zeroconf\t*\tnone\n"
	if _, rows, _ := strings.Cut(n.Text(), "\n"); rows != want {
		t.Errorf("collected\n%s\nwant\n%s", rows, want)
	}
	if back, err := ParseNotices(n.Text()); err != nil || back.Text() != n.Text() {
		t.Errorf("read back as %q, %v", back.Text(), err)
	}
	for _, text := range []string{"matter.js\ta.ts\n", "x\ta.ts\t2025 X\n", "matter.js\ta.ts\t2025 X\nmatter.js\ta.ts\t2025 X\n"} {
		if _, err := ParseNotices(text); err == nil {
			t.Errorf("%q was accepted", text)
		}
	}
	for _, text := range []string{"a.go\n", "a.go\tx\na.go\tx\n"} {
		if _, err := ParseCHIPSources(text); err == nil {
			t.Errorf("%q was accepted", text)
		}
	}
}

// TestVerdict: a generator's marker, a test named, a port stated and a row of
// the list each select, by what the file says and not by its name, and a
// denied statement does not.
func TestVerdict(t *testing.T) {
	t.Parallel()
	carried, err := ParseList("a/listed.go\tmatter.js\tpackages/x/src/X.ts\n")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, file, src string
		want            Sources
		generated       bool
	}{
		{"nothing said", "a/x_parity_matterjs_test.go", "package a\n", Sources{}, false},
		{"mirrored behaviour", "a/x.go", "package a\n\n// Mirrors matter.js packages/node/src/x/XServer.ts.\n", Sources{}, false},

		{"generated by clustergen", "a/x_gen.go", "// Code generated by script/clustergen from parity/schema.json. DO NOT EDIT.\n\npackage a\n", sources(MatterJS), true},
		{"generated by profilegen", "a/x_gen.go", "// Code generated by script/profilegen from notes/x.md — DO NOT EDIT.\n\npackage a\n", Sources{}, true},
		{"the marker in a string", "a/x.go", "package a\n\nconst c = `\n// Code generated by script/clustergen from parity/schema.json. DO NOT EDIT.\n`\n", Sources{}, false},

		{"names a test", "a/x_test.go", "package a\n\n// The cases of BindingManagerTest.ts.\n", sources(MatterJS), false},
		{"names a test under packages", "a/x_test.go", "package a\n\n// After packages/node/test/behaviors/\n// switch/helpers.ts.\n", sources(MatterJS), false},
		{"names a certification test", "a/x_test.go", "package a\n\n// ONE_DEGREE (TC-BR-4.test.ts).\n", sources(MatterJS), false},
		{"names a test in a string", "a/x_test.go", "package a\n\nconst c = \"// BindingManagerTest.ts\"\n", Sources{}, false},
		{"names a test outside a test", "a/x.go", "package a\n\n// BindingManagerTest.ts pins it.\n", Sources{}, false},
		{"names a server test", "a/x_test.go", "package a\n\n// The cases of CameraTest.ts.\n", sources(MatterJSServer), false},
		{"names a server test by path", "a/x_test.go", "package a\n\n// The cases of packages/ws-client/test/OtherTest.ts.\n", sources(MatterJSServer), false},
		{"names a chip test", "a/x_test.go", "package a\n\n// The cases of src/app/tests/TestFoo." + "cpp.\n", sources(CHIP), false},
		{"names a chip header", "a/x_test.go", "package a\n\n// src/app/TestEventTriggerDelegate.h.\n", Sources{}, false},
		{"names tests of two", "a/x_test.go", "package a\n\n// CameraTest.ts\n\n// FooTest.ts\n", sources(MatterJS, MatterJSServer), false},
		{"test not a port", "script/citecheck/x_test.go", "package a\n\n// This is not a port: matter.js's case (GroupTest.ts) checks less.\n", Sources{}, false},
		{"case not ported", "script/citecheck/x_test.go", "package a\n\n// Not ported: \"writes\" (GroupTest.ts).\n", Sources{}, false},
		{"another case ported", "a/x_test.go", "package a\n\n// Not ported: \"writes\". The rest of GroupTest.ts is here.\n", sources(MatterJS), false},

		{"a port of", "a/x.go", "package a\n\n// X is a port of matter.js SwitchServer.ts.\n", sources(MatterJS), false},
		{"wrapped", "a/x.go", "package a\n\n// X is a port\n// of matter.js SwitchServer.ts.\n", sources(MatterJS), false},
		{"ports parts of", "a/x.go", "package a\n\n// This file ports parts of matter.js\n// packages/x/src/X.ts.\n", sources(MatterJS), false},
		{"ported from a path", "a/x.go", "package a\n\n// Ported from support/codegen/src/x.ts.\n", sources(MatterJS), false},
		{"a port of chip", "a/x.go", "package a\n\n// A port of connectedhomeip src/controller/jcm.\n", sources(CHIP), false},
		{"ported by meaning", "a/x_test.go", "package a\n\n// Ported by meaning from connectedhomeip's cases.\n", sources(CHIP), false},
		{"a port of the server", "a/x.go", "package a\n\n// A port of matterjs-server's service.\n", sources(MatterJSServer), false},
		{"a port of a server path", "a/x.go", "package a\n\n// A port of packages/ws-controller/src/camera/x.ts.\n", sources(MatterJSServer), false},
		{"a port of its other package", "a/x.go", "package a\n\n// A port of packages/custom-clusters/src/register.ts.\n", sources(MatterJSServer), false},
		{"not a port of", "a/x.go", "package a\n\n// X is not a port of matter.js SwitchServer.ts.\n", Sources{}, false},
		{"rather than a port of", "a/x.go", "package a\n\n// X is Go-shaped rather than a port of matter.js's.\n", Sources{}, false},
		{"not ported from", "a/x.go", "package a\n\n// X is not ported from matter.js.\n", Sources{}, false},
		{"no port of", "a/x.go", "package a\n\n// There is no port of connectedhomeip's here.\n", Sources{}, false},
		{"another port", "a/x.go", "package a\n\n// X listens on the port matter.js uses, the host's port (Foo.ts).\n", Sources{}, false},
		{"in backticks", "a/x.go", "package a\n\n// A port of `matter.js` X.ts.\n", sources(MatterJS), false},
		{"a path in backticks", "a/x.go", "package a\n\n// A port of `packages/x/src/X.ts`.\n", sources(MatterJS), false},
		{"ported 1:1", "a/x.go", "package a\n\n// Ported 1:1 from matter.js.\n", sources(MatterJS), false},
		{"ported verbatim", "a/x.go", "package a\n\n// Ported verbatim from connectedhomeip.\n", sources(CHIP), false},
		{"a port, by meaning, of", "a/x.go", "package a\n\n// A port, by meaning, of matter.js X.ts.\n", sources(MatterJS), false},
		{"translated", "a/x.go", "package a\n\n// Translated from matter.js.\n", sources(MatterJS), false},
		{"adapted", "a/x.go", "package a\n\n// Adapted from matter.js.\n", sources(MatterJS), false},
		{"copied", "a/x.go", "package a\n\n// Copied from matter.js.\n", sources(MatterJS), false},
		{"derived", "a/x.go", "package a\n\n// Source-Origin: derived from matter.js packages/model/src/x.ts.\n", sources(MatterJS), false},
		{"transcribed", "a/x.go", "package a\n\n// Transcribed from matter.js.\n", sources(MatterJS), false},
		{"modelled on", "a/x.go", "package a\n\n// Modelled on matter.js's example.\n", sources(MatterJS), false},
		{"porting", "a/x.go", "package a\n\n// Porting matter.js X.ts.\n", sources(MatterJS), false},
		{"a port of a file name", "a/x.go", "package a\n\n// A port of X.ts (matter.js).\n", sources(MatterJS), false},
		{"a port of a package name", "a/x.go", "package a\n\n// A port of @matter/node.\n", sources(MatterJS), false},
		{"a port of a chip path", "a/x.go", "package a\n\n// A port of src/app/Foo." + "cpp.\n", sources(CHIP), false},
		{"the CHIP SDK's", "a/x.go", "package a\n\n// A port of the CHIP SDK's Foo.\n", sources(CHIP), false},
		{"ports a part named", "a/x_test.go", "package a\n\n// TestX ports the emission points of matter.js SessionsBehavior.\n", sources(MatterJS), false},
		{"not only a port", "a/x.go", "package a\n\n// This is not only a port of matter.js.\n", sources(MatterJS), false},
		{"not a line-by-line port", "a/x.go", "package a\n\n// It is not a line-by-line port of matter.js.\n", Sources{}, false},
		{"isn't a port", "a/x.go", "package a\n\n// It isn't a port of matter.js.\n", Sources{}, false},
		{"not one line", "a/x.go", "package a\n\n// Not one line here is ported from matter.js.\n", Sources{}, false},
		{"a statement in a generated file", "a/x_gen.go", "// Code generated by script/profilegen from x. DO NOT EDIT.\n\n// A port of matter.js X.ts.\npackage a\n", sources(MatterJS), true},
		{"its own header", "a/x.go", "package a\n", Sources{}, false},

		{"listed", "a/listed.go", "package a\n", sources(MatterJS), false},
		{"a golden", "a/x.go.golden", "// Code generated by script/devicegen from parity/schema.json. DO NOT EDIT.\n\npackage a\n", sources(MatterJS), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tree := newTree("", map[string]bool{"CameraTest.ts": true}, carried)
			// The second header names a source; the verdict must not read it.
			for _, h := range []string{head, FromMatterJS + "\n"} {
				tree.add(tc.file, []byte(h+tc.src))
				v := tree.Verdict(tc.file)
				if got := v.Sources(); got != tc.want || v.Generated != tc.generated {
					t.Errorf("sources %v generated %t, want %v and %t", got.List(), v.Generated, tc.want.List(), tc.generated)
				}
			}
		})
	}
}

// TestKeptNotice: a file of a package whose comment no longer states a port
// keeps its notice while kept.tsv has it, the others lose it; a row beside
// another rule, or of a file that is gone, keeps nothing, unless its source
// file has a notice of its own.
func TestKeptNotice(t *testing.T) {
	t.Parallel()
	kept, err := ParseList("p/gone.go	matter.js	packages/x/src\np/held.go	matter.js	packages/x/src/Y.ts\np/kept.go	matter.js	packages/x/src\np/stated.go	matter.js	packages/x/src\n")
	if err != nil {
		t.Fatal(err)
	}
	tree := newTree("", nil, &List{})
	tree.kept = kept
	tree.notices[MatterJS] = map[string][]Notice{"packages/x/src/Y.ts": {{Holder: "Somebody Else", First: 2020, Last: 2020}}}
	tree.add("p/held.go", []byte(head+"package p\n\n// f is a port of matter.js X.ts:"+"1-9.\nfunc f() {}\n"))
	tree.add("p/doc.go", []byte(head+"// Package p behaves as matter.js's packages/x does.\npackage p\n"))
	tree.add("p/kept.go", []byte(head+"package p\n"))
	tree.add("p/own.go", []byte(head+"package p\n"))
	tree.add("p/stated.go", []byte(head+"package p\n\n// f is a port of matter.js X.ts:"+"1-9.\nfunc f() {}\n"))
	for name, want := range map[string]Sources{"p/doc.go": {}, "p/kept.go": sources(MatterJS), "p/own.go": {}, "p/stated.go": sources(MatterJS)} {
		if got := tree.Verdict(name).Sources(); got != want {
			t.Errorf("%s: sources %v, want %v", name, got.List(), want.List())
		}
	}
	rows := tree.Unkept()
	unkept := make([]string, 0, len(rows))
	for _, r := range rows {
		unkept = append(unkept, r.Path)
	}
	if !slices.Equal(unkept, []string{"p/gone.go", "p/stated.go"}) {
		t.Fatalf("rows that keep nothing: %v", unkept)
	}
}

// TestPackageStatement: a port statement in the package comment holds for
// the package's files, its tests and generated files excepted.
func TestPackageStatement(t *testing.T) {
	t.Parallel()
	carried, err := ParseList("p/a.go\tmatter.js\tpackages/x/src/X.ts\nq/b.go\tmatter.js\tpackages/x/src/X.ts\n")
	if err != nil {
		t.Fatal(err)
	}
	tree := newTree("", nil, carried)
	tree.add("p/doc.go", []byte(head+"// Package p is a port of matter.js packages/x.\npackage p\n"))
	tree.add("p/a.go", []byte(head+"package p\n"))
	tree.add("p/a_test.go", []byte(head+"package p\n"))
	tree.add("p/a_gen.go", []byte(head+"// Code generated by script/profilegen from x. DO NOT EDIT.\n\npackage p\n"))
	tree.add("p/sub/a.go", []byte(head+"package sub\n"))
	tree.add("q/b.go", []byte(head+"// A comment about a port of nothing.\n\npackage q\n"))
	// Not the package comment: a blank line stands between.
	tree.add("r/x.go", []byte(head+"// A port of matter.js X.ts.\n\npackage r\n"))
	tree.add("r/y.go", []byte(head+"package r\n"))
	for name, want := range map[string]Sources{
		"p/doc.go": sources(MatterJS), "p/a.go": sources(MatterJS), "p/a_test.go": {}, "p/a_gen.go": {}, "p/sub/a.go": {},
		"q/b.go": sources(MatterJS), "r/x.go": sources(MatterJS), "r/y.go": {},
	} {
		if got := tree.Verdict(name).Sources(); got != want {
			t.Errorf("%s: %v, want %v", name, got.List(), want.List())
		}
	}
	redundant := tree.Redundant()
	if len(redundant) != 1 || redundant[0].Path != "p/a.go" {
		t.Errorf("redundant rows %v, want the one of p/a.go", redundant)
	}
	if got, want := carried.Without(redundant), listHead+"\nq/b.go\tmatter.js\tpackages/x/src/X.ts\n"; got != want {
		t.Errorf("the list without it is %q, want %q", got, want)
	}
}

func TestParseListRefuses(t *testing.T) {
	t.Parallel()
	for name, text := range map[string]string{
		"two columns":    "a.go\tmatter.js\n",
		"unknown source": "a.go\tmatterjs\tx.ts\n",
		"out of order":   "b.go\tmatter.js\tx.ts\na.go\tmatter.js\tx.ts\n",
		"twice":          "a.go\tmatter.js\tx.ts\na.go\tmatter.js\tx.ts\n",
	} {
		if _, err := ParseList(text); err == nil {
			t.Errorf("%s: %q was accepted", name, text)
		}
	}
}

// TestHead reads the header of every kind of file, and none of text that
// only mentions it.
func TestHead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		text string
		at   int
		ok   bool
	}{
		{"// SPDX\n// Copyright (C) 2026 SukramJ.", 1, true},
		{"//go:build race\n\n// SPDX\n// Copyright (C) 2026 The go-fabric Authors.", 3, true},
		{"#!/bin/sh\n# SPDX\n# " + derivedFrom("connectedhomeip, Copyright 2025 Project CHIP Authors, Apache-2.0"), 2, true},
		{"-- SPDX\n-- Copyright (C) 2026 SukramJ.", 1, true},
		{"// see Copyright (C) 2026 SukramJ.", 0, false},
		{strings.Repeat("\n", headLines) + "// Copyright (C) 2026 SukramJ.", 0, false},
	} {
		at, _, _, ok := Head(strings.Split(tc.text, "\n"))
		if at != tc.at || ok != tc.ok {
			t.Errorf("Head(%q) = line %d, %t, want %d, %t", tc.text, at, ok, tc.at, tc.ok)
		}
	}
}

// TestLineComments: the comments of a file that is not Go.
func TestLineComments(t *testing.T) {
	t.Parallel()
	tree := newTree("", nil, &List{})
	tree.notices = testNotices(t)
	tree.add("a/x.sh", []byte("#!/bin/sh\n# "+SPDX+"\n# "+Copyright+"\n#\n# A port of matter.js\n# packages/x.\nexit\n"))
	tree.add("a/y.sql", []byte("-- "+SPDX+"\n-- "+Copyright+"\nSELECT 'a port of matter.js';\n"))
	if got, err := tree.Want("a/x.sh"); err != nil || got != derivedFrom(usualClaim) {
		t.Errorf("a/x.sh: %q", got)
	}
	if got, err := tree.Want("a/y.sql"); err != nil || got != Copyright {
		t.Errorf("a/y.sql: %q", got)
	}
}

// TestProblem: the guard's judgement, wrong in each direction.
func TestProblem(t *testing.T) {
	t.Parallel()
	derived := "// " + SPDX + "\n// " + derivedFrom(usualClaim) + "\n\n"
	const port = "// A port of matter.js X.ts.\n\npackage a\n"
	for _, tc := range []struct {
		name, file, src string
		wrong           bool
	}{
		{"own", "a.go", head + "package a\n", false},
		{"derived", "a.go", derived + port, false},
		{"attribution missing", "a.go", head + port, true},
		{"attribution without a rule", "a.go", derived + "package a\n", true},
		{"another source's attribution", "a.go", "// " + SPDX + "\n// " + derivedFrom("connectedhomeip, Copyright 2025 Project CHIP Authors, Apache-2.0") + "\n\n" + port, true},
		{"the former line", "a.go", "// " + SPDX + "\n// Copyright (C) 2026 SukramJ.\n\npackage a\n", true},
		{"no header", "a.go", "package a\n", true},
		{"the header below the package clause", "a.go", "package a\n\n" + head, true},
		{"the header in a string", "a.go", "package a\n\nconst c = `\n" + head + "`\n", true},
		{"the header in a block comment", "a.go", "/*\n" + head + "*/\npackage a\n", true},
		{"a further notice", "a.go", head + "// Copyright (c) 2022 Project CHIP Authors\n\npackage a\n", true},
		{"a further notice after the package clause", "a.go", head + "package a\n\n// Taken as is. (c) nobody; Copyright (C) 2020 Somebody Else.\n", true},
		{"a second line of the module", "a.go", head + "package a\n\n// " + Copyright + "\n", true},
		{"a notice of the source as a line", "a.go", derived + "// Copyright 2022-2026 Matter.js Authors\n\n" + port, true},
		{"a notice of the source in a sentence", "a.go", derived + "// A port of matter.js X.ts (Copyright 2022-2026 Matter.js Authors).\n\npackage a\n", false},
		{"the word copyright", "a.go", head + "package a\n\n// The copyright line of a file.\n", false},
		{"an unknown generator", "a_gen.go", head + "// Code generated by script/nosuchgen from x. DO NOT EDIT.\n\npackage a\n", true},
		{"a port behind a generator's marker", "a_gen.go", head + "// Code generated by script/profilegen from x. DO NOT EDIT.\n\n" + port, true},
		{"undecided", "a.go", head + "package a\n\n// The rules are matter.js's (X.ts), ported onto a server.\n", true},
		{"undecided, by a file alone", "a.go", head + "package a\n\n// The table is copied, see Foo." + "cpp.\n", true},
		{"undecided beside another source", "a.go", derived + port + "\n// The order, matter.js's, is ported.\n", false},
		{"decided", "decided.go", head + "package a\n\n// A name matter.js has is copied at run time.\n", false},
		{"other words under the decision", "decided.go", head + "package a\n\n// A name matter.js has is copied by hand.\n", true},
		{"undecided, two projects joined", "a.go", derived + "// A port of matter.js X.ts and of connectedhomeip src/app/Foo." + "cpp.\n\npackage a\n", true},
		{"undecided, a second project after a comma", "a.go", derived + "// A port of matter.js X.ts, connectedhomeip src/app/Foo." + "cpp and others.\n\npackage a\n", true},
		{"undecided, a second project behind with", "a.go", derived + "// A port of matter.js X.ts, with the checks of connectedhomeip src/app/Foo." + "cpp.\n\npackage a\n", true},
		{"undecided, a second project after a semicolon", "a.go", derived + "// A port of matter.js X.ts; the timer part is connectedhomeip's Foo." + "cpp.\n\npackage a\n", true},
		{"a second project in a sentence of its own", "a.go", derived + "// A port of matter.js X.ts. chip answers in another order.\n\npackage a\n", false},
		{"a source spelled apart", "a.go", head + "package a\n\n// Ported from Matter JS.\n", true},
		{"undecided, verbatim", "a.go", head + "package a\n\n// The table is matter.js X.ts, verbatim.\n", true},
		{"undecided, the same code", "a.go", head + "package a\n\n// Same code as matter.js X.ts.\n", true},
		{"undecided, where the code comes from", "a.go", head + "package a\n\n// The code comes from matter.js X.ts.\n", true},
		{"undecided, statement for statement", "a.go", head + "package a\n\n// Reproduces matter.js X.ts statement for statement.\n", true},
		{"undecided, two projects without a statement", "a.go", derived + port + "\n// Copied where matter.js and connectedhomeip agree.\n", true},
		{"undecided, taken over", "a.go", head + "package a\n\n// Taken over function by function from X.ts.\n", true},
		{"undecided, line by line", "a.go", head + "package a\n\n// It follows X.ts line by line.\n", true},
		{"a port with its source in the next sentence", "a.go", head + "package a\n\n// The state machine is a port. Source: matter.js X.ts.\n", true},
		{"SPDX-FileCopyrightText", "a.go", head + "// SPDX-FileCopyrightText: 2022 Project CHIP Authors\n\npackage a\n", true},
		{"(c) and a year", "a.go", head + "package a\n\n// (c) 2022 Project CHIP Authors\n", true},
		{"a notice without a year", "a.go", head + "package a\n\n// Copyright Project CHIP Authors\n", true},
		{"a notice with a colon", "a.go", head + "package a\n\n// Copyright: 2022 Project CHIP Authors\n", true},
		{"a notice with commas", "a.go", head + "package a\n\n// Copyright, 2022, Project CHIP Authors\n", true},
		{"a notice by a holder", "a.go", head + "// Copyright by Matter.js Authors. All rights reserved.\n\npackage a\n", true},
		{"a notice in a sentence of the head", "a.go", head + "// Some text. Copyright Somebody.\n\npackage a\n", true},
		{"a notice in the plural", "a.go", head + "package a\n\n// Copyrights 2022 Somebody\n", true},
		{"a notice abbreviated", "a.go", head + "package a\n\n// Copr. 2022 Somebody\n", true},
		{"a licence sentence", "a.go", head + "package a\n\n// Licensed under the Mozilla Public License 2.0.\n", true},
		{"an author line", "a.go", head + "package a\n\n// @author Somebody\n", true},
		{"a second licence line", "a.go", head + "// SPDX-License-Identifier: MIT\n\npackage a\n", true},
		{"a refused project's port", "a.go", head + "package a\n\n// The parser is ported from libfoo's.\n", true},
		{"a refused project's port, linked", "a.go", head + "package a\n\n// It is modeled on the [libfoo](https://x.example).\n", true},
		{"a refused project followed step by step", "a.go", head + "package a\n\n// It follows libfoo step by step.\n", true},
		{"a refused project's port, spelled apart", "a.go", head + "package a\n\n// A port of lib-foo's parser.\n", true},
		{"a refused project denied, spelled apart", "a.go", head + "package a\n\n// Not a port of Lib_Foo.\n", false},
		{"a project not in the list", "a.go", head + "package a\n\n// The curve is ported from tinycurve.\n", true},
		{"a project not in the list, a port of it", "a.go", head + "package a\n\n// This is a port of OpenSSL's table.\n", true},
		{"a project not in the list, with an article", "a.go", head + "package a\n\n// Translated from the kernel.\n", true},
		{"a port of a file of the module", "a.go", head + "package a\n\n// Ported from the helpers of decided.go/x.\n", true},
		{"a port that is a number", "a.go", head + "package a\n\n// The port of the peer is a port of 0 or a port of its own.\n", false},
		{"a port that is an interface", "a.go", head + "package a\n\n// The host ports of the OnOff server.\n", false},
		{"a refused project cited for a fact", "a.go", head + "package a\n\n// The peer (libfoo) follows RFC 1 and refuses a second pair.\n", false},
		{"a refused project denied", "a.go", head + "package a\n\n// This is not ported from libfoo.\n", false},
		{"an accepted project's port", "a.go", head + "package a\n\n// The parser is ported from libbar's.\n", true},
		{"a port of a file of another language", "a.go", head + "package a\n\n// Ported from parser.rs.\n", true},
		{"a repository of the list", "a.go", head + "package a\n\n// See https://github.com/foo/libfoo.\n", false},
		{"a repository elsewhere", "a.go", head + "package a\n\n// See https://codeberg.org/foo/other.\n", true},
		{"a repository not in the list", "a.go", head + "package a\n\n// See https://github.com/foo/other.\n", true},
		{"a repository without a scheme", "a.go", head + "package a\n\n// github.com/foo/other has it.\n", true},
		{"a repository in brackets, with www", "a.go", head + "package a\n\n// See (www.github.com/foo/other).\n", true},
		{"a second repository", "a.go", head + "package a\n\n// See github.com/foo/libfoo,github.com/foo/other.\n", true},
		{"a page of another host", "a.go", head + "package a\n\n// See https://docs.github.com/en/rest.\n", false},
		{"a host that ends like one", "a.go", head + "package a\n\n// See https://not-github.com/foo/other.\n", false},
		{"annotated line by line", "a.go", head + "package a\n" + strings.Repeat("\nvar _ = 1 // Foo."+"cpp:12", 5) + "\n", true},
		{"annotated, four lines", "a.go", head + "package a\n" + strings.Repeat("\nvar _ = 1 // Foo."+"cpp:12", 4) + "\n", false},
		{"annotated above the lines", "a.go", head + "package a\n" + strings.Repeat("\n// Foo."+"cpp:12\nvar _ = 1\n", 5), true},
		{"annotated with anchors", "a.go", head + "package a\n" + strings.Repeat("\nvar _ = 1 // Foo."+"cpp#L12", 5) + "\n", true},
		{"annotated, a C file", "a.go", head + "package a\n" + strings.Repeat("\nvar _ = 1 // foo."+"c:12", 5) + "\n", true},
		{"lines and declarations annotated", "a.go", head + "package a\n" + strings.Repeat("\nvar _ = 1 // Foo."+"cpp:12", 3) + "\n" + strings.Repeat("\n// play is HandlePlay (Foo."+"cpp:12-14).\nfunc play() {}\n", 2), true},
		{"annotated, with a port", "a.go", derived + port + strings.Repeat("\nvar _ = 1 // "+":12", 5) + "\n", false},
		{"annotated with another source", "a.go", derived + port + strings.Repeat("\nvar _ = 1 // Foo."+"cpp:12", 5) + "\n", true},
		{"declarations annotated", "a.go", head + "package a\n" + strings.Repeat("\n// play is HandlePlay (Foo."+"cpp:12-14).\nfunc play() {}\n", 3), true},
		{"a test annotated", "a_test.go", head + "package a\n" + strings.Repeat("\nvar _ = 1 // Foo."+"cpp:12", 5) + "\n", false},
		{"no SPDX line", "a.go", "// " + Copyright + "\n\npackage a\n", true},
		{"below a build constraint", "a.go", "//go:build race\n\n" + head + "package a\n", false},
		{"a script without a header", "a.sh", "exit\n", true},
		{"a comment without its end", "a.mjs", "// " + SPDX + "\n// " + Copyright + "\n/* no end\n", true},
		{"a script's attribution missing", "a.sh", "# " + SPDX + "\n# " + Copyright + "\n# A port of matter.js x.ts.\n", true},
	} {
		decided, err := ParseDecisions("decided.go\t" + HashWords(Words("A name matter.js has is copied at run time.")) + "\ta name matterjs has is copied at run\tX." + "ts:1-9: a value\n")
		if err != nil {
			t.Fatal(err)
		}
		tree := newTree("", nil, &List{})
		tree.notices, tree.decided, tree.projects = testNotices(t), decided, testProjects(t)
		tree.add(tc.file, []byte(tc.src))
		if got := tree.Problem(tc.file); (got != "") != tc.wrong {
			t.Errorf("%s: %q, want a problem: %t", tc.name, got, tc.wrong)
		}
	}
}

func TestSetExamples(t *testing.T) {
	t.Parallel()
	lines := []string{"  // Copyright (C) 2026 SukramJ.", "`// Copyright (C) 2026 SukramJ.`", "Copyright (C) 2026 SukramJ."}
	if !SetExamples(lines) || lines[0] != "  // "+Copyright || lines[1] != "`// "+Copyright+"`" || lines[2] != "Copyright (C) 2026 SukramJ." {
		t.Errorf("examples are %q", lines)
	}
	if SetExamples(lines) {
		t.Error("a second pass changed them")
	}
}

// TestComments: the comment blocks of each language, and the refusal of a
// file that is not read to its end.
func TestComments(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, src string
		want      []string
		fails     bool
	}{
		{"x.ts", "/** One\n * two */\nf(); // three\n// four\n// five\ng();\n/* six */\n", []string{"One two", "three", "four five", "six"}, false},
		{"x.py", "# one\n# two\nf()  # three\n\"\"\"four\nfive\"\"\"\n", []string{"one two", "three", "four five"}, false},
		{"x.py", "# a \"\"\"\nx = f(\"\"\"one\ntwo\"\"\")\n# three\n", []string{"a \"\"\"", "one two", "three"}, false},
		{"x.sql", "-- one\nSELECT 1; -- two\n", []string{"one", "two"}, false},
		{"Dockerfile", "# one\nRUN x\n", []string{"one"}, false},
		{"x.go", "package a\n\n// one\n\nvar a = 1 // two\n/* three\n four */\n", []string{"one", "two", "three four"}, false},
		{"x.ts", "/* one\n", []string{"one"}, true},
		{"x.go", "package a\n/* one\n", []string{"one"}, true},
		{"x.md", "# one\n\ntwo\nthree\n", []string{"# one", "two three"}, false},
		{"x.mjs", "f(); /* one */ g(); // two\n/* three */ h();//four\n", []string{"one", "two", "three", "four"}, false},
		{"x.mjs", "/* one */ // two\nx = \"/* no */ // no\"; y = 'a // no'; z = `/* no\n// no\n`; // three\n", []string{"one", "two", "three"}, false},
		{"x.ts", "const a = `no end\n", nil, true},
		{"x.sql", "SELECT 1; /* one\ntwo */ SELECT '-- no'; -- three\n", []string{"one two", "three"}, false},
		{"x.go", "// Copyright (C) 2026 is a year\npackage a\n", []string{"Copyright (C) 2026 is a year"}, false},
		{"x.sh", "echo it's # one\n", []string{"one"}, false},
		{"x.xyz", "// one\n", nil, true},
	} {
		blocks, err := Comments(tc.name, []byte(tc.src))
		if (err != nil) != tc.fails {
			t.Errorf("%s: err = %v, want one: %t", tc.name, err, tc.fails)
		}
		got := make([]string, len(blocks))
		for i, b := range blocks {
			got[i] = b.Text
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}

// TestCheckHeader: every tracked file has one outcome, and one no rule
// knows is wrong.
func TestCheckHeader(t *testing.T) {
	t.Parallel()
	u, err := ParseUnchecked("*.json\theader,overlap\tdata\tdata\nd/\theader\tdata\tdata\nx/only.sh\theader\town\tone file\n*.pem\toverlap\tdata\tdata\n*.gone\theader\tdata\tnothing\nn/*.q\theader\tdata\tdata\nNOTICE\theader\town\tthe notice\n", HeaderCheck)
	if err != nil {
		t.Fatal(err)
	}
	tree := newTree(t.TempDir(), nil, &List{})
	tree.add("a.go", []byte("package a\n"))
	tree.add("d/x.go", []byte("package a\n"))
	tree.add("b.go", []byte(head+"package a\n"))
	tree.add("x/only.sh", []byte("exit\n"))
	tree.add("x/other.sh", []byte("exit\n"))
	outcomes := map[string]string{
		"a.go": "wrong", "b.go": "without portions, right", "x/only.sh": "left out by a row", "x/other.sh": "wrong",
		"a.json": "left out by a row", "d/any.thing": "left out by a row", "a.pem": "wrong", "a.xyz": "wrong", "docs/gone.md": "wrong",
		"n/m/x.q": "left out by a row", "m/x.q": "wrong", "NOTICE": "left out by a row", "zz/NOTICE": "wrong", "d/x.go": "wrong",
	}
	names := slices.Sorted(maps.Keys(outcomes))
	cov := NewCoverage(names)
	if cov.Problem() == "" {
		t.Error("files without an outcome are no problem")
	}
	for _, name := range names {
		outcome, problem := tree.checkHeader(name, u)
		if want := outcomes[name]; outcome != want || (problem != "") != (want == "wrong") {
			t.Errorf("%s: %q, %q, want %q", name, outcome, problem, want)
		}
		cov.Set(name, outcome)
	}
	if p := cov.Problem(); p != "" {
		t.Error(p)
	}
	if got := u.Unused(); !slices.Equal(got, []string{"*.gone"}) {
		t.Errorf("unused rows %q, want *.gone", got)
	}
	cov.Set("a.go", "wrong")
	if cov.Problem() == "" {
		t.Error("a file with two outcomes is no problem")
	}
	short := NewCoverage([]string{"a", "b"})
	short.Set("a", "x")
	if p := short.Problem(); !strings.Contains(p, `"b"`) {
		t.Errorf("a skipped file gives %q", p)
	}
	for name, text := range map[string]string{
		"no reason": "*.json\theader\tdata\t \n", "unknown check": "*.json\theaders\tdata\tx\n", "no class": "*.json\theader\tx\n",
		"a class only a head gives": "*.json\theader\tported test\tx\n", "bad pattern": "[\theader\tdata\tx\n",
		"every Go file": "*.go\theader\tdata\tx\n", "Go files of a directory": "mdns/*.go\toverlap\tdata\tx\n", "a Go file": "mdns/a.go\toverlap\tdata\tx\n", "everything": "*\theader\tdata\tx\n",
	} {
		if _, err := ParseUnchecked(text, HeaderCheck); err == nil {
			t.Errorf("%s: %q was accepted", name, text)
		}
	}
}

// TestCHIPRowNamesTheFile: the row of a file holds the connectedhomeip test
// its comments name.
func TestCHIPRowNamesTheFile(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		row   string
		wrong bool
	}{{"src/tests/TestFoo." + "cpp", false}, {"src/a-cpp", true}} {
		tree := newTree("", nil, &List{})
		tree.notices = testNotices(t)
		tree.notices[CHIP]["src/tests/TestFoo."+"cpp"] = tree.notices[CHIP]["src/a-cpp"]
		tree.chip = CHIPSources{"a/x_test.go": {tc.row}}
		tree.add("a/x_test.go", []byte("// "+SPDX+"\n// "+derivedFrom("connectedhomeip, Copyright 2023-2025 Project CHIP Authors, Apache-2.0")+
			"\n\npackage a\n\n// The cases of TestFoo."+"cpp.\n"))
		if p := tree.Problem("a/x_test.go"); (p != "") != tc.wrong {
			t.Errorf("row %s: %q, want a problem: %t", tc.row, p, tc.wrong)
		}
	}
}

// TestRunsJoinsTrailingComments: a text that stands line by line after code
// is read as one.
func TestRunsJoinsTrailingComments(t *testing.T) {
	t.Parallel()
	blocks, err := Comments("x.go", []byte("package a\n\nvar (\n\ta = 1 // one\n\tb = 2 // two\n\n\tc = 3 // three\n)\n"))
	if err != nil {
		t.Fatal(err)
	}
	joined := Runs(blocks)
	got := make([]string, len(joined))
	for i, b := range joined {
		got[i] = b.Text
	}
	if want := []string{"one two", "three"}; !slices.Equal(got, want) {
		t.Errorf("runs %q, want %q", got, want)
	}
}

// testProjects has a project whose licence is refused and one that is
// accepted beside the sources.
func testProjects(t *testing.T) *Projects {
	t.Helper()
	p, err := ParseProjects(sourceRows + "libfoo\tfoo/libfoo\tMPL-2.0\nlibbar\t-\tMIT\n")
	if err != nil {
		t.Fatal(err)
	}
	return p
}

const sourceRows = "matter.js\t-\tApache-2.0\nconnectedhomeip\t-\tApache-2.0\nmatterjs-server\t-\tApache-2.0\nzigbee-herdsman-converters\t-\tMIT\ncie-rgb-converter\t-\tMIT\naioesphomeapi\t-\tMIT\ngrandcat/zeroconf\t-\tMIT\n"

func TestParseProjectsRefuses(t *testing.T) {
	t.Parallel()
	for name, text := range map[string]string{
		"a column missing":               sourceRows + "x\tMIT\n",
		"no licence":                     sourceRows + "x\t-\t\n",
		"a project twice":                sourceRows + "x\t-\tMIT\nX\t-\tMIT\n",
		"a source missing":               strings.Replace(sourceRows, "aioesphomeapi", "other", 1),
		"a source under another licence": strings.Replace(sourceRows, "matter.js\t-\tApache-2.0", "matter.js\t-\tMIT", 1),
	} {
		if _, err := ParseProjects(text); err == nil {
			t.Errorf("%s: read", name)
		}
	}
}

// projectLicences are the licences of every project of [ProjectsFile], stated
// a second time: a row added, removed or given another licence fails until
// this table says the same.
var projectLicences = map[string]string{
	"Apache-2.0": "connectedhomeip, ESP-IDF, OpenSSL, Home Assistant, home-assistant-matter-bridge, matter.js, matterjs-server, pigweed, python-matter-server",
	"MIT": "actionlint, zizmor, aioesphomeapi, aiohomematic, bleak-esphome, bleno, cenkalti/backoff, cie-rgb-converter, dustin/go-humanize, grandcat/zeroconf, mattn/go-isatty, " +
		"ncruces/go-strftime, noble, zigbee-herdsman-converters",
	"BSD-2-Clause": "godbus/dbus",
	"BSD-3-Clause": "filippo.io/nistec, flynn/noise, golang.org/x, google/uuid, miekg/dns, modernc.org/sqlite, OpenThread, ot-br-posix, " +
		"remyoudompheng/bigfft, wpa_supplicant",
	"MPL-2.0":         "libdatachannel, libjuice",
	"LGPL-2.1":        "avahi, systemd",
	"GPL-2.0":         "BlueZ, crudini, Linux kernel, NetworkManager",
	"GPL-3.0":         "ESPHome, golangci/golangci-lint, zigbee2mqtt",
	"CC-BY-NC-SA-4.0": "Open Home Foundation AI policy",
	"unread":          "bluezoo, GStreamer, mbedTLS, mDNSResponder",
}

// TestProjectLicences holds the list to the table, in both directions.
func TestProjectLicences(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", filepath.FromSlash(ProjectsFile)))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{}
	for licence, names := range projectLicences {
		for _, name := range strings.Split(names, ", ") {
			want[name] = licence
		}
	}
	have := map[string]string{}
	for _, line := range strings.Split(string(raw), "\n") {
		if cols := strings.Split(line, "\t"); len(cols) == 3 && !strings.HasPrefix(line, "#") {
			have[cols[0]] = cols[2]
		}
	}
	if !maps.Equal(have, want) {
		t.Errorf("%s and projectLicences differ: a licence is read from the project before either changes\nlist  %v\ntable %v", ProjectsFile, have, want)
	}
}

// openWorks are the works nothing was decided about yet. It is exact and only
// falls.
const openWorks = 40

// TestWorks holds the list of works to the tree.
func TestWorks(t *testing.T) {
	t.Parallel()
	open, wrong, err := CheckWorks(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range wrong {
		t.Error(w)
	}
	if open != openWorks {
		t.Errorf("%s has %d open works, the ratchet is %d", WorksFile, open, openWorks)
	}
}

// TestUnlistedWorks: a document or a module no row has is a finding.
func TestUnlistedWorks(t *testing.T) {
	t.Parallel()
	works, err := ParseWorks("IETF RFC\tdocument\t\\bRFC ?\\d+\t-\topen\tcited\n")
	if err != nil {
		t.Fatal(err)
	}
	tree := newTree("", nil, &List{})
	tree.projects = testProjects(t)
	for text, wrong := range map[string]bool{
		"See RFC 6762 §5.4.": false, "See PKCS #7.": true, "See ETSI EN 303.": true, "See ISO 8601.": true, "A plain text.": false,
	} {
		tree.add("a.go", []byte(head+"package a\n\n// "+text+"\n"))
		if got := tree.unlistedDocument("a.go", works); (got != "") != wrong {
			t.Errorf("%q: %q", text, got)
		}
	}
	for text, wrong := range map[string]bool{
		"module x\n\nrequire (\n\tgithub.com/foo/libfoo/v2 v2.0.0\n)\n": false, "module x\n\nrequire (\n\tgithub.com/foo/other v1.0.0 // indirect\n)\n": true,
		"module x\n\nrequire thingfabric.dev/go-fabric v0.1.0\n": false,
	} {
		if got := tree.unlistedModule(text); (got != "") != wrong {
			t.Errorf("%q: %q", text, got)
		}
	}
	for name, text := range map[string]string{
		"a column missing": "x\tproject\t-\t-\topen\n", "no way to compare": "x\tproject\t-\t-\tlater\ty\n", "no kind": "x\tbook\t-\t-\topen\ty\n",
		"twice": "x\tproject\t-\t-\topen\ty\nx\tproject\t-\t-\topen\ty\n", "no pattern": "x\tdocument\t(\t-\topen\ty\n",
	} {
		if _, err := ParseWorks(text); err == nil {
			t.Errorf("%s: read", name)
		}
	}
}

// TestDecisions: a row holds for its sentence with its first words, or for
// its number of annotations; its reason names what was read.
func TestDecisions(t *testing.T) {
	t.Parallel()
	const sentence = "The verb is copied from a matter.js list of names."
	hash, five := HashWords(Words(sentence)), head+"package a\n"+strings.Repeat("\nvar _ = 1 // Foo."+"cpp:12", 5)+"\n"
	for _, tc := range []struct {
		name, row, src string
		refused, wrong bool
	}{
		{"decided", "a.go\t" + hash + "\tthe verb is copied from a matterjs list\tX." + "ts:1-9: names", head + "package a\n\n// " + sentence + "\n", false, false},
		{"other first words", "a.go\t" + hash + "\tthe noun\tX." + "ts:1-9: names", head + "package a\n\n// " + sentence + "\n", false, true},
		{"a reason without a reading", "a.go\t" + hash + "\tthe verb\tabout a value at run time", "", true, false},
		{"three columns", "a.go\t" + hash + "\tX." + "ts:1-9", "", true, false},
		{"annotations", "a.go\tannotated:5\tconnectedhomeip\tFoo." + "cpp:1-99: own code", five, false, false},
		{"more annotations than decided", "a.go\tannotated:4\tconnectedhomeip\tFoo." + "cpp:1-99: own code", five, false, true},
		{"annotations of another source", "a.go\tannotated:5\tmatter.js\tFoo." + "ts:1-99: own code", five, false, true},
	} {
		d, err := ParseDecisions(tc.row + "\n")
		if (err != nil) != tc.refused {
			t.Errorf("%s: err = %v", tc.name, err)
		}
		if err != nil {
			continue
		}
		tree := newTree("", nil, &List{})
		tree.notices, tree.decided = testNotices(t), d
		tree.add("a.go", []byte(tc.src))
		if got := tree.Problem("a.go"); (got != "") != tc.wrong {
			t.Errorf("%s: %q, want a problem: %t", tc.name, got, tc.wrong)
		}
		if unused := len(d.unused()); (unused != 0) != tc.wrong {
			t.Errorf("%s: %d unused rows", tc.name, unused)
		}
	}
}

// TestClass: the class is what the file says, and a declaration of structure
// has a source, a file and one of the reasons.
func TestClass(t *testing.T) {
	t.Parallel()
	const declared = "// Structure: parallel to packages/x/src/X.ts (matter.js) — "
	tree := newTree("", nil, &List{})
	tree.notices, tree.projects = testNotices(t), testProjects(t)
	for name, tc := range map[string]struct {
		src   string
		want  Class
		wrong bool
	}{
		"own.go":       {"package a\n", ClassOwn, false},
		"mirrors.go":   {"package a\n\n// Mirrors matter.js packages/x/src/X.ts:run.\n", ClassMirrors, false},
		"port.go":      {"package a\n\n// A port of matter.js X.ts.\n", ClassMirrors, false},
		"parallel.go":  {declared + "pin lifts are followed function by function.\n\npackage a\n", ClassParallel, false},
		"held.go":      {declared + "the order of its steps is the behaviour, held by TestOrder.\n\npackage a\n", ClassParallel, false},
		"reason.go":    {declared + "it was quicker.\n\npackage a\n", "", true},
		"noreason.go":  {"// Structure: parallel to X.ts (matter.js).\n\npackage a\n", "", true},
		"nosource.go":  {"// Structure: parallel to x.c (libfoo) — the protocol fixes its steps.\n\npackage a\n", "", true},
		"x_gen.go":     {"// Code generated by some program. DO NOT EDIT.\n\npackage a\n", ClassWritten, false},
		"a_test.go":    {"// The cases of matter.js packages/x/test/XTest.ts.\npackage a\n", ClassPortedTest, false},
		"none_test.go": {"package a\n", ClassOwn, false},
	} {
		tree.add(name, []byte("// "+SPDX+"\n// "+Copyright+"\n\n"+tc.src))
		if tree.files[name].header = "x"; tc.wrong != strings.Contains(tree.Problem(name), "line ") {
			t.Errorf("%s: %q, want a problem: %t", name, tree.Problem(name), tc.wrong)
		}
		if got := tree.Class(name); !tc.wrong && got != tc.want {
			t.Errorf("%s is %q, want %q", name, got, tc.want)
		}
	}
	if d := tree.Declarations("held.go"); len(d) != 1 || d[0].HeldBy() != "TestOrder" || d[0].Source != MatterJS || d[0].File != "packages/x/src/X.ts" {
		t.Errorf("held.go declares %+v", d)
	}
	if s := tree.Verdict("parallel.go").Sources(); s != sources(MatterJS) {
		t.Errorf("a declaration gives %v", s.List())
	}
}

// TestJudging: a word that judges is found beside a project, before or behind
// it, and not further off, beside nothing or in a sentence that is decided.
func TestJudging(t *testing.T) {
	t.Parallel()
	const decided = "The better name is matter.js's."
	words, err := ParseWords("clumsy\tstate the behaviour\nbetter\tstate the difference\nis wrong\tstate the behaviour\n")
	if err != nil {
		t.Fatal(err)
	}
	d, err := ParseDecisions("a.go\t" + wordingKey + HashWords(Words(decided)) + "\t" + opening(decided) + "\ta.go:1: about a name\n")
	if err != nil {
		t.Fatal(err)
	}
	tree := newTree("", nil, &List{})
	tree.decided, tree.projects = d, testProjects(t)
	tree.judging, tree.named = slices.Sorted(maps.Keys(words)), tree.projects.projectWords()
	for text, want := range map[string]int{
		"The clumsy loop of matter.js runs twice.":               1,
		"This is better than connectedhomeip's.":                 1,
		"matter.js is wrong here.":                               1,
		"libfoo's parser is clumsy, and matter.js's is clumsy.":  1,
		"matter.js sends one packet for each.":                   0,
		"A clumsy name.":                                         0,
		"matter.js answers a wrong length with ConstraintError.": 0,
		"matter.js waits for the first of the answers a peer gives, and a clumsy name of ours says so.": 0,
		decided: 0,
	} {
		tree.add("a.go", []byte(head+"package a\n\n// "+text+"\n"))
		if got := tree.Judging("a.go"); len(got) != want {
			t.Errorf("%q: %q, want %d", text, got, want)
		}
	}
	for _, text := range []string{"clumsy\n", "Clumsy\tx\n", "a b c\tx\n", "a\tx\na\tx\n"} {
		if _, err := ParseWords(text); err == nil {
			t.Errorf("%q was accepted", text)
		}
	}
}

// TestCodeHash: a read holds over another comment, not over other code.
func TestCodeHash(t *testing.T) {
	t.Parallel()
	const a = "package a\n\n// A comment.\nvar x = 1 // more\n"
	same, other := strings.Replace(a, "A comment", "Another one, longer", 1), strings.Replace(a, "= 1", "= 2", 1)
	if CodeHash("a.go", []byte(a)) != CodeHash("a.go", []byte(same)) {
		t.Error("another comment changes the hash")
	}
	if CodeHash("a.go", []byte(a)) == CodeHash("a.go", []byte(other)) || CodeHash("a.sh", []byte(a)) == CodeHash("a.sh", []byte(same)) {
		t.Error("other code, or another line of a script, does not")
	}
}

// TestParseLists: the rows of the reads and of the functions followed say all
// they have to.
func TestParseLists(t *testing.T) {
	t.Parallel()
	for row, ok := range map[string]bool{
		"a.go\th\town\t-\t-\twhole\t-": true, "a.go\th\town\t-\t-\twhole": false, "a.go\th\tcopied\t-\t-\twhole\t-": false, "a.go\th\town\t-\t-\thalf\t-": false,
		"a.go\th\tprotocol layout\tmatter.js\tX.ts\twhole\tthe fields of the message, §4.13.2.1": true, "a.go\th\tprotocol layout\tmatter.js\tX.ts\twhole\tthe fields of the message": false,
	} {
		if _, err := ParseReads(row + "\n"); (err == nil) != ok {
			t.Errorf("reads: %q: %v", row, err)
		}
	}
	for row, ok := range map[string]bool{
		"a.go\tmatter.js\tX.ts\t1-9, 12\tportion\tthe loop": true, "a.go\tmatter.js\tX.ts\t\tportion\tthe loop": false, "a.go\tlibfoo\tX.ts\t1\tportion\tthe loop": false,
		"a.go\tmatter.js\tX.ts\t1\tother\tthe loop": false, "a.go\tmatter.js\tX.ts\t1\tportion\t": false, "a.go\tmatter.js\tX.ts\t1\tprotocol layout\tthe fields": false,
		"a.go\tmatter.js\tX.ts\t1\tprotocol layout\tthe fields, §4.13.2": true, "a.go\tmatter.js\tX.ts\t1\tportion\ta\na.go\tmatter.js\tX.ts\t2\tportion\tb": false,
	} {
		if _, err := ParseCompared(row + "\n"); (err == nil) != ok {
			t.Errorf("followed: %q: %v", row, err)
		}
	}
}

// TestRegisters: a test the registers record gives its file the source, by
// package and name, and a recorded test that is nowhere is a finding.
func TestRegisters(t *testing.T) {
	t.Parallel()
	r := &Registers{files: map[string]origins{}, found: map[string]bool{}}
	if err := r.add(MatterJS, []byte(`{"entries":[{"path":"packages/a/test/ATest.ts","go":["a:TestA","a:TestGone"]}]}`)); err != nil {
		t.Fatal(err)
	}
	tree := newTree("", nil, &List{})
	tree.notices, tree.registered = testNotices(t), r
	const body = "package a\n\nfunc TestA(t *testing.T) {}\n"
	for _, tc := range []struct {
		file, src string
		want      Sources
	}{
		{"a/a_test.go", body, sources(MatterJS)},
		{"b/a_test.go", body, sources()},
		{"a/b_test.go", "package a\n\nfunc TestAB(t *testing.T) {}\n", sources()},
		{"a/a.go", body, sources()},
	} {
		tree.add(tc.file, []byte(head+tc.src))
		if got := tree.Verdict(tc.file); got.Sources() != tc.want || got.By[Registered] != tc.want {
			t.Errorf("%s has %v, want %v", tc.file, got.Sources().List(), tc.want.List())
		}
		if got := tree.Problem(tc.file); (got != "") != tc.want.Any() {
			t.Errorf("%s: %q", tc.file, got)
		}
	}
	if got := r.unfound(); len(got) != 1 || !strings.Contains(got[0], "a:TestGone") {
		t.Errorf("unfound = %q, want a:TestGone", got)
	}
}

// TestHeadNoticesLicence: a notice under a licence text of its own carries
// that licence into the line, and the committed form reads back.
func TestHeadNoticesLicence(t *testing.T) {
	t.Parallel()
	const text = "/*\n * Copyright (c) 2020-2022 Project CHIP Authors\n * Licensed under the Apache License\n */\n/*\n * Copyright (c) 2016-2019, The OpenThread Authors.\n" +
		" * Redistribution and use in source and binary forms, with or without\n * 3. Neither the name of the copyright holder\n */\n"
	const want = "2020-2022 Project CHIP Authors; 2016-2019 The OpenThread Authors (BSD-3-Clause)"
	got := HeadNotices(text)
	n, err := ParseNotices("connectedhomeip\tx\t" + want + "\n")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, n[CHIP]["x"]) {
		t.Errorf("read %v, want %s", got, want)
	}
	if line := Line([SourceCount][]Notice{CHIP: got}); !strings.HasSuffix(line, "Copyright 2016-2019 The OpenThread Authors (BSD-3-Clause), Apache-2.0.") {
		t.Errorf("line %q", line)
	}
}

// TestTextWords: a citation or a number parts no text.
func TestTextWords(t *testing.T) {
	t.Parallel()
	for _, text := range []string{"one two (X." + "ts:12) three", "one two (see :12-14) three", "one 1 two 2 three", "one X." + "ts:12-14 two three"} {
		if got := strings.Join(TextWords(text), " "); got != "one two three" {
			t.Errorf("%q reads %q", text, got)
		}
	}
}

// TestLiterals: the texts of string literals without what they leave open,
// those joined that a "+" or C joins, or that stand in one pair of
// parentheses in Go, and no comment, regular expression or single word.
func TestLiterals(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, src string
		want      []string
	}{
		{
			"a.go", "package a\n// \"no text here\"\nvar x = \"one two\" +\n\t\" three %d four five\"\nvar y = `six seven`\nvar z = \"word\"\n",
			[]string{"one two three four five", "six seven"},
		},
		{"a.go", "package a\nvar x = f(\"one %s %w\", \"two\",\n\tstrings.Join([]string{\"three\", \"four\"}, \" \"))\nvar y = (\"five\") + (\" six\")\n", []string{"one two three four", "five six"}},
		{"a.go", "package a\nvar x = []string{\n\t\"one two\",\n\t\"three four\",\n}\n", []string{"one two", "three four"}},
		{
			"a.ts", "// \"no text here\"\nx(\"one two\" +\n  \" three\" + 1, `${n} four five`, /\"no regexp/, 'six seven', \"word\"); /* 'no text' */\n",
			[]string{"one two three", "four five", "six seven"},
		},
		{"a.cpp", "/* \"no text here\" */ f(\"one two three %d \"\n  \"four five\"); g(\"six seven\"); // \"no text\"\n", []string{"one two three four five", "six seven"}},
		{"a.py", "# 'no text here'\nx = f('one two', b)\n", []string{"one two"}},
		{"a.yaml", "x: 'one two'\n", nil},
	} {
		var got []string
		for _, b := range Literals(tc.name, []byte(tc.src)) {
			got = append(got, b.Text)
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: %q reads %q, want %q", tc.name, tc.src, got, tc.want)
		}
	}
}

// TestRegexpLiteral: a quote or a backtick in a regular expression opens no
// string, so the comment after it is read; a division is none.
func TestRegexpLiteral(t *testing.T) {
	t.Parallel()
	for _, src := range []string{"const q = /`/; // the text", "x.replace(/[/\"]/g, y); // the text", "return /'/.test(s); // the text", "const n = a / b; const s = '/'; // the text"} {
		blocks, err := Comments("a.mjs", []byte(src+"\n"))
		if err != nil || len(blocks) != 1 || blocks[0].Text != "the text" {
			t.Errorf("%q reads %v, %v", src, blocks, err)
		}
	}
}

// TestLayoutNamesAnAppendix: an appendix section is a section number, too.
func TestLayoutNamesAnAppendix(t *testing.T) {
	for what, want := range map[string]bool{"Core §A.7": true, "Core §4.14.2.3": true, "RFC 1035 §4.1.1": true, "the message of step 7": false} {
		if got := layoutOf.MatchString(what); got != want {
			t.Errorf("layoutOf(%q) = %v, want %v", what, got, want)
		}
	}
}
