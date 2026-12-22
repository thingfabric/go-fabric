// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package fileheader

import (
	"fmt"
	"maps"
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
		"zigbee-herdsman-converters\t*\t2018 Koen Kanters\naioesphomeapi\t*\t2018 Otto Winter\n")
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
	}
	n, err := CollectNotices(heads, []string{"a-cpp", "b-cpp", "gone-cpp"})
	if err == nil || !strings.Contains(err.Error(), "gone-cpp") {
		t.Errorf("a source file that is not there gives %v", err)
	}
	const want = "matter.js\t*\t2022-2026 Matter.js Authors\nmatter.js\tc.ts\t2025 Project CHIP Authors\n" +
		"connectedhomeip\ta-cpp\t2025 Project CHIP Authors\nconnectedhomeip\tb-cpp\tnone\nmatterjs-server\t*\t2025 Open Home Foundation\n" +
		"zigbee-herdsman-converters\t*\t2018 Koen Kanters\naioesphomeapi\t*\tnone\n"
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

// TestVerdict: each rule selects, by what the file says and not by its
// name, and a denied statement does not.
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
		{"names a chip test", "a/x_test.go", "package a\n\n// The cases of src/app/tests/TestFoo.cpp.\n", sources(CHIP), false},
		{"names a chip header", "a/x_test.go", "package a\n\n// src/app/TestEventTriggerDelegate.h.\n", Sources{}, false},
		{"names tests of two", "a/x_test.go", "package a\n\n// CameraTest.ts\n\n// FooTest.ts\n", sources(MatterJS, MatterJSServer), false},
		{"test not a port", "a/x_test.go", "package a\n\n// This is not a port: matter.js's case (GroupTest.ts) checks less.\n", Sources{}, false},
		{"case not ported", "a/x_test.go", "package a\n\n// Not ported: \"writes\" (GroupTest.ts).\n", Sources{}, false},
		{"another case ported", "a/x_test.go", "package a\n\n// Not ported: \"writes\". The rest of GroupTest.ts is here.\n", sources(MatterJS), false},

		{"a port of", "a/x.go", "package a\n\n// X is a port of matter.js SwitchServer.ts.\n", sources(MatterJS), false},
		{"wrapped", "a/x.go", "package a\n\n// X is a port\n// of matter.js SwitchServer.ts.\n", sources(MatterJS), false},
		{"ports parts of", "a/x.go", "package a\n\n// This file ports parts of matter.js\n// packages/x/src/X.ts.\n", sources(MatterJS), false},
		{"ported from a path", "a/x.go", "package a\n\n// Ported from support/codegen/src/x.ts.\n", sources(MatterJS), false},
		{"a port of chip", "a/x.go", "package a\n\n// A port of connectedhomeip src/controller/jcm.\n", sources(CHIP), false},
		{"ported by meaning", "a/x_test.go", "package a\n\n// Ported by meaning from connectedhomeip's cases.\n", sources(CHIP), false},
		{"a port of the server", "a/x.go", "package a\n\n// A port of matterjs-server's service.\n", sources(MatterJSServer), false},
		{"a port of a server path", "a/x.go", "package a\n\n// A port of packages/ws-controller/src/camera/x.ts.\n", sources(MatterJSServer), false},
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
		{"a port of a chip path", "a/x.go", "package a\n\n// A port of src/app/Foo.cpp.\n", sources(CHIP), false},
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
			// The header names a source; the verdict must not read it.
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
		{"undecided, by a file alone", "a.go", head + "package a\n\n// The table is copied, see Foo.cpp.\n", true},
		{"undecided beside another source", "a.go", derived + port + "\n// The order, matter.js's, is ported.\n", false},
		{"decided", "decided.go", head + "package a\n\n// A name matter.js has is copied at run time.\n", false},
		{"other words under the decision", "decided.go", head + "package a\n\n// A name matter.js has is copied by hand.\n", true},
		{"no SPDX line", "a.go", "// " + Copyright + "\n\npackage a\n", true},
		{"below a build constraint", "a.go", "//go:build race\n\n" + head + "package a\n", false},
		{"a script without a header", "a.sh", "exit\n", true},
		{"a comment without its end", "a.mjs", "// " + SPDX + "\n// " + Copyright + "\n/* no end\n", true},
		{"a script's attribution missing", "a.sh", "# " + SPDX + "\n# " + Copyright + "\n# A port of matter.js x.ts.\n", true},
	} {
		decided, err := ParseDecisions("decided.go\t" + HashWords(Words("A name matter.js has is copied at run time.")) + "\ta value\n")
		if err != nil {
			t.Fatal(err)
		}
		tree := newTree("", nil, &List{})
		tree.notices, tree.decided = testNotices(t), decided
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
	u, err := ParseUnchecked("*.json\theader,overlap\tdata\nd/\theader\tdata\nx/only.sh\theader\tone file\n*.pem\toverlap\tdata\n*.gone\theader\tnothing\nn/*.q\theader\tdata\nNOTICE\theader\tthe notice\n", HeaderCheck)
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
		"no reason": "*.json\theader\t \n", "unknown check": "*.json\theaders\tx\n", "bad pattern": "[\theader\tx\n",
		"every Go file": "*.go\theader\tx\n", "Go files of a directory": "mdns/*.go\toverlap\tx\n", "a Go file": "mdns/a.go\toverlap\tx\n", "everything": "*\theader\tx\n",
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
	}{{"src/tests/TestFoo.cpp", false}, {"src/a-cpp", true}} {
		tree := newTree("", nil, &List{})
		tree.notices = testNotices(t)
		tree.notices[CHIP]["src/tests/TestFoo.cpp"] = tree.notices[CHIP]["src/a-cpp"]
		tree.chip = CHIPSources{"a/x_test.go": {tc.row}}
		tree.add("a/x_test.go", []byte("// "+SPDX+"\n// "+derivedFrom("connectedhomeip, Copyright 2023-2025 Project CHIP Authors, Apache-2.0")+
			"\n\npackage a\n\n// The cases of TestFoo.cpp.\n"))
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
