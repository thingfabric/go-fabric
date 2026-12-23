// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// sampleView is a small source file read for constructs.
func sampleView() *view {
	return newView("Lamp"+ts, strings.Split(`const LIMIT = 3;

/**
 * Switches the lamp by its dimmer.
 */
export class Lamp {
    #level = 0;

    async switchOn(deviceId: string) {
        this.#level = LIMIT;
        await this.send("lamp is on", deviceId);
    }

    get nodeId() {
        return this.#node.nodeId;
    }
}

// end
function dim() {
    return null;
}`, "\n"))
}

// TestStandOf: how a construct stands to the cited lines, by its kind and
// its spelling.
func TestStandOf(t *testing.T) {
	t.Parallel()
	v := sampleView()
	for _, tc := range []struct {
		n           named
		first, last int
		want        string
	}{
		{named{kind: namedIdent, text: "switchOn"}, 9, 12, "met exact 9-12"},
		{named{kind: namedIdent, text: "SwitchOn", in: "Lamp"}, 9, 9, "met 9-12"},
		{named{kind: namedIdent, text: "switchOn"}, 8, 10, "met cuts 9-12"},
		{named{kind: namedIdent, text: "switchOn"}, 20, 22, "apart 9-12"},
		{named{kind: namedIdent, text: "send"}, 1, 1, "apart 11"},
		{named{kind: namedIdent, text: "absent"}, 1, 1, "none"},
		{named{kind: namedCode, text: "this.#level = LIMIT"}, 10, 10, "met exact 10"},
		{named{kind: namedCode, text: "return this.#node.nodeId;"}, 1, 1, "apart 15"},
		{named{kind: namedCode, text: "gone(away)"}, 19, 21, "none"},
		{named{kind: namedTitle, text: "lamp is on"}, 11, 11, "met exact 11"},
		{named{kind: namedTitle, text: "Switches the lamp … no"}, 1, 1, "apart 4"},
		{named{kind: namedTitle, text: "a b"}, 1, 1, "none"},
	} {
		st := v.standOf(&tc.n, tc.first, tc.last)
		var words []string
		for _, w := range []struct {
			is   bool
			word string
		}{{st.met, "met"}, {st.exact, "exact"}, {st.cuts, "cuts"}, {st.present && !st.met, "apart"}, {!st.present, "none"}} {
			if w.is {
				words = append(words, w.word)
			}
		}
		if got := strings.TrimSpace(strings.Join(words, " ") + " " + st.right); got != tc.want {
			t.Errorf("%s %s at %d-%d: %s, want %s", tc.n.kind, tc.n.String(), tc.first, tc.last, got, tc.want)
		}
	}
	many := named{kind: namedIdent, text: "this"}
	if st := newView("x"+ts, strings.Split("this\n\nthis\n\nthis\n\nthis", "\n")).standOf(&many, 1, 1); st.right != "1,3,5,…" {
		t.Errorf("four places: %q", st.right)
	}
}

// TestViewLines: what a run of lines holds.
func TestViewLines(t *testing.T) {
	t.Parallel()
	v := sampleView()
	for _, tc := range []struct {
		first, last int
		want        string
	}{
		{2, 2, "blank empty block"},
		{16, 18, "blank empty"},
		{3, 5, "empty block whole"},
		{19, 19, "empty whole"},
		{9, 12, "whole aligned"},
		{3, 17, "whole aligned"},
		{10, 13, ""},
		{12, 15, ""},
	} {
		var words []string
		for _, w := range []struct {
			is   bool
			word string
		}{
			{v.blankOnly(tc.first, tc.last), "blank"},
			{v.empty(tc.first, tc.last), "empty"},
			{v.inBlockComment(tc.first, tc.last), "block"},
			{v.whole(tc.first, tc.last), "whole"},
			{v.aligned(tc.first, tc.last) != nil, "aligned"},
		} {
			if w.is {
				words = append(words, w.word)
			}
		}
		if got := strings.Join(words, " "); got != tc.want {
			t.Errorf("%d-%d: %q, want %q", tc.first, tc.last, got, tc.want)
		}
	}
	if !v.sharesWord(3, 5, "the dimmers of it") || v.sharesWord(3, 5, "nothing alike") {
		t.Error("sharesWord does not go by the first five letters of a word")
	}
	hash := newView("case.yaml", []string{"# a remark", "- label: x"})
	if !hash.empty(1, 1) || hash.empty(2, 2) {
		t.Error("a hash comment is read as code, or code as a comment")
	}
	c := newView("a"+cpp, []string{"/* a", " b */", `f("// no comment");`})
	if !c.empty(1, 2) || c.empty(3, 3) {
		t.Error("a C++ comment is read as code, or a literal as a comment")
	}
}

// TestMasks: what looks like a comment, a bracket or a quote inside a
// literal ends nothing.
func TestMasks(t *testing.T) {
	t.Parallel()
	const src = "const a = /[/\"]\\/{/.test(x), b = `a ${f(`{`, \"}\", '}')} \\` {`, c = 4 / 2;\nconst d = 'it\\'s {';\nconst e = \"open { x\nconst g = 1; /* { */\n"
	masked := maskTS(src)
	if len(masked) != len(src) || strings.Contains(masked, "{") {
		t.Errorf("the mask leaves a bracket of a literal or changes the length:\n%s", masked)
	}
	for _, name := range []string{"const a =", "c = 4 / 2;", "const d", "const g = 1;"} {
		if !strings.Contains(masked, name) {
			t.Errorf("the mask took %q:\n%s", name, masked)
		}
	}
	const cxx = "auto a = R\"x({ )\" )x\"; char b = '{'; int c = 1'000;\n// {\n"
	if m := maskCpp(cxx); strings.Contains(m, "{") || !strings.Contains(m, "1'000;") {
		t.Errorf("the C++ mask: %s", m)
	}
}

// TestRunConstructsMore judges the shapes TestRunConstructs has not: the
// other ways to miss a commit, comments, documents and the second tree.
func TestRunConstructsMore(t *testing.T) {
	const lamp, bulb = "packages/a/src/Lamp" + ts, "packages/a/src/Bulb" + ts
	was := "export class Lamp {\n    glow() {\n        this.a();\n        this.b();\n    }\n}\n"
	is := "// one\n// two\n// three\n\n" + "export class Lamp {\n    /**\n     * Unrelated remark.\n     */\n    glow() {\n        this.a();\n        this.b();\n    }\n}\n"
	dir, old := gitInit(t, map[string]string{lamp: was, bulb: "export const watt = 1;\n"})
	pin := commit(t, dir, map[string]string{lamp: is})
	chip, harness := gitInit(t, map[string]string{"src/Lamp" + cpp: "int Lamp::Glow()\n{\n    return 1;\n}\n", "README.md": "x\n"})
	server, serverSha := gitInit(t, map[string]string{"packages/b/src/Shade" + ts: "function close() {\n    return 1;\n}\nfunction open() {\n    return 2;\n}\n"})
	root := t.TempDir()
	for name, text := range map[string]string{
		"parity/schema.json": `{"matter": {"sourceCommit": "` + pin + `"}}`,
		"Makefile":           "CHIP_TEST_IMAGE_COMMIT ?= " + harness + "\n",
		"README.md":          "ours\n",
		"doc.md":             "- The lamp (`Lamp.TS:9-12` `glow`) shines.\n- `Lamp.TS:9`, `:12` at v0.0.1.\n",
		"notes/x.md":         "A record of `Lamp.TS:1`.\n",
		"decl.go":            "package x\n\ntype Own struct{ Field int }\n\nconst Fixed = 1\n\nfunc made() { local := 1; _ = local }\n",
		"code.go": `package x

// The light is Lamp.TS:2-5.

// The whole of it (Lamp.TS:20-22) at ` + old[:9] + `.

// A plain wish for darkness, Lamp.TS:7.

// The remark is a comment: Lamp.TS:7.

// The rest is Lamp.TS:13 at ` + pin[:9] + `.

// matter.js Lamp.dimSlowly is this module's idea, matter.js Lamp.glow is not.

// The old glimmer() (Bulb.TS:1) is gone; Bulb.TS has no flicker, never a spark().

// matterjs-server closes with close() (packages/b/src/Shade.TS:4-6 at ` + serverSha[:9] + `).

// connectedhomeip README.md and chip src/Lamp.CPP:1-4 (Lamp::Glow).
`,
		"port_test.go": `package x

// A port of packages/a/src/Lamp.TS at ` + old[:9] + `.

// The first is Lamp.TS:9-12, the last Lamp.TS:4-6.

// Lamp.TS:10-11 are the calls.
`,
	} {
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(strings.NewReplacer(".TS", ts, ".CPP", cpp).Replace(text)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	out := t.TempDir()
	var log strings.Builder
	src := sources{matter: dir, server: server, chip: chip, serverPin: serverSha, before: earlierCommits{matter: []string{old}}}
	if err := runConstructs(root, src, out, 5, 7, &log); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, class := range []string{classElsewhere, classNowhere, classEmpty, classMixed} {
		data, err := os.ReadFile(filepath.Join(out, "cites-"+class+".tsv"))
		if err != nil {
			t.Fatal(err)
		}
		for _, l := range strings.Split(strings.TrimSpace(string(data)), "\n")[1:] {
			c := strings.Split(l, "\t")
			got = append(got, fmt.Sprintf("%s %s:%s %s %s", class, c[0], c[1], c[3], c[4]))
		}
		sample, err := os.ReadFile(filepath.Join(out, "sample-"+class+".txt"))
		if err != nil {
			t.Fatal(err)
		}
		if n := strings.Count(string(sample), "### "); n != min(5, strings.Count(string(data), "\n")-1) {
			t.Errorf("%s: the sample has %d rows of\n%s", class, n, data)
		}
	}
	want := []string{
		classElsewhere + " code.go:17 close 1-3",
		classNowhere + " code.go:13 Lamp.dimSlowly in no file of the trees beside Lamp",
		classNowhere + " code.go:15 glimmer in no file of the tree",
		classEmpty + " code.go:7  ",
		classEmpty + " code.go:11  ",
		classEmpty + " doc.md:2  ",
		classMixed + " code.go:3 glow 9-12",
		classMixed + " port_test.go:5  ",
		classMixed + " port_test.go:7  ",
	}
	if !slices.Equal(got, want) {
		t.Errorf("\n got  %s\n want %s\n%s", strings.Join(got, "\n      "), strings.Join(want, "\n      "), log.String())
	}
	src.chip = filepath.Join(root, "missing")
	if err := runConstructs(root, src, out, 0, 0, &log); err == nil {
		t.Error("a missing clone is no error")
	}
}
