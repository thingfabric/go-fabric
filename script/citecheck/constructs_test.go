// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// cpp is ts for the C++ files.
const cpp = ".c" + "pp"

// TestConstructs: what a sentence names, and in which form.
func TestConstructs(t *testing.T) {
	t.Parallel()
	ours := func(n string) bool { return n == "OwnName" }
	for _, tc := range []struct{ text, want string }{
		{"mirrors CaseServer.#resume and Spake2p::ComputeW0", "name #resume in CaseServer marked; name ComputeW0 in Spake2p marked"},
		{"calls close() at once, as `limit` says", "name close marked; name limit"},
		{"ports \"replaces the CATs\" and “a second title”", "title replaces the CATs; title a second title"},
		{"the test `kind === \"tcp\"` decides", "code kind === \"tcp\""},
		{"OwnName, [LinkedName] and core.IdentifyServer are this module's", "name OwnName ours; name LinkedName ours; name IdentifyServer in core ours"},
		{"MAX_TLV_BYTES over TCP in foo.go, since `effbe2151`", "name MAX_TLV_BYTES"},
		{"a plain sentence of words", ""},
	} {
		var got []string
		for _, n := range constructs(tc.text, nil, ours) {
			s := n.kind + " " + n.text
			if n.in != "" {
				s += " in " + n.in
			}
			if n.marked {
				s += " marked"
			}
			if n.ours {
				s += " ours"
			}
			got = append(got, s)
		}
		if g := strings.Join(got, "; "); g != tc.want {
			t.Errorf("%s:\n got  %s\n want %s", tc.text, g, tc.want)
		}
	}
}

// TestAssign: each construct goes to the citation it is written with.
func TestAssign(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ text, want string }{
		{"oneName (A.TS:1-2), twoName (A.TS:5-6)", "1-2: oneName tied | 5-6: twoName tied"},
		{"A.TS:1-2 oneName; :5-6 twoName", "1-2: oneName tied behind | 5-6: twoName tied behind"},
		{"A.TS:3 where the call of farName waits", "3-3: farName"},
		{"mirrors A.TS::#resume lines 7-9", "7-9: #resume tied behind"},
		{"A.TS \"a long title\" and more of it (:7-9)", "0-0: | 7-9: a long title tied"},
	} {
		seg := segment{}
		seg.add(strings.ReplaceAll(tc.text, ".TS", ts), 1, 0, "")
		cites := citesOf(seg)
		refs := make([]*cite, len(cites))
		for i := range cites {
			refs[i] = &cites[i]
		}
		assign(seg.text, 0, len(seg.text), refs, func(string) bool { return false })
		handOver(refs)
		got := make([]string, 0, len(refs))
		for _, c := range refs {
			words := []string{fmt.Sprintf("%d-%d:", c.first, c.last)}
			for _, n := range c.names {
				words = append(words, n.text)
				if n.tied {
					words = append(words, "tied")
				}
				if n.behind {
					words = append(words, "behind")
				}
			}
			got = append(got, strings.Join(words, " "))
		}
		if g := strings.Join(got, " | "); g != tc.want {
			t.Errorf("%s:\n got  %s\n want %s", tc.text, g, tc.want)
		}
	}
}

// TestRunConstructs runs the judgement over three small clones: each class
// has a citation that belongs in it and a good one that does not.
func TestRunConstructs(t *testing.T) {
	const (
		server = "packages/a/src/Server" + ts
		tests  = "packages/a/test/ServerTest" + ts
	)
	was := `export class Server {
    async #resume() {
        this.go();
        return true;
    }
}
`
	is := `// A line more
const a = 1;

/** What it does. */
export class Server {
    async #resume() {
        this.go();
        return true;
    }

    stop() {
        this.halt();
    }
}
`
	titles := `describe("the server", () => {
    it("starts at once", () => {
        run();
    });
    it("stops at last", () => {
        halt();
    });
});
`
	dir, old := gitInit(t, map[string]string{server: was, tests: titles})
	pin := commit(t, dir, map[string]string{server: is})
	chip, harness := gitInit(t, map[string]string{
		"src/Pake" + cpp:  "namespace chip {\nint Pake::ComputeW0()\n{\n    return 1;\n}\n}\n",
		"src/Setup" + cpp: "bool IsValidPin()\n{\n    return true;\n}\n",
	})
	other, serverSha := gitInit(t, map[string]string{"packages/b/src/X" + ts: "const x = 1;\n"})

	root := t.TempDir()
	put := func(name, text string) {
		t.Helper()
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	put("parity/schema.json", `{"matter": {"sourceCommit": "`+pin+`"}}`)
	put("Makefile", "CHIP_TEST_IMAGE_COMMIT ?= "+harness+"\n")
	put("code.go", strings.NewReplacer(".TS", ts, ".CPP", cpp).Replace(`package x

// good is Server.TS:6-9 #resume.

// The halt of stop() (Server.TS:6-7).

// Mirrors Server.TS::#resume lines 3-7.

// The class is said in Server.TS:10.

// It answers at once (Server.TS:11-13).

// Mirrors chip src/Pake.CPP IsValidPin.

// The value of chip's Pake::ComputeW0 is not Pake::ComputeW1.

// The run at the harness commit 0123456 stands.
`))
	put("port_test.go", strings.ReplaceAll(`package x

// A port of packages/a/src/Server.TS at `+old[:9]+`: all of it.

// #resume is Server.TS:6-9.

func f() {
	// ServerTest.TS:2-4.
	t.Run("starts at once", nil)

	// ServerTest.TS:2-4.
	t.Run("stops at last", nil)
}
`, ".TS", ts))
	out := t.TempDir()
	var log strings.Builder
	src := sources{matter: dir, server: other, chip: chip, serverPin: serverSha, before: earlierCommits{matter: []string{old}}}
	if err := runConstructs(root, src, out, 2, 1, &log); err != nil {
		t.Fatal(err)
	}
	for class, want := range map[string][]string{
		classElsewhere: {
			"code.go:5 Server" + ts + ":6-7 stop 11-13",
			"code.go:7 Server" + ts + ":3-7 #resume 6-9",
			"port_test.go:11 ServerTest" + ts + ":2-4 stops at last 5-7",
		},
		classNowhere: {
			"code.go:13 src/Pake" + cpp + " IsValidPin in 1 files: src/Setup" + cpp,
			"code.go:15 - Pake::ComputeW1 in no file of the trees beside Pake",
		},
		classEmpty: {"code.go:9 Server" + ts + ":10  "},
		classMixed: {
			"code.go:17 0123456  " + harness[:8],
			"port_test.go:5 Server" + ts + ":6-9  ",
		},
	} {
		data, err := os.ReadFile(filepath.Join(out, "cites-"+class+".tsv"))
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, l := range strings.Split(strings.TrimSpace(string(data)), "\n")[1:] {
			c := strings.Split(l, "\t")
			got = append(got, fmt.Sprintf("%s:%s %s %s %s", c[0], c[1], c[2], c[3], c[4]))
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s:\n got  %s\n want %s", class, strings.Join(got, "\n      "), strings.Join(want, "\n      "))
		}
	}

	// The gate at the pins alone: what is at another commit is not judged,
	// and a chip sha the clone lacks is taken for one.
	put("other.go", strings.NewReplacer(".TS", ts, ".CPP", cpp).Replace(`package x

// Mirrors chip src/Setup.CPP:3 (ComputeW0) at abcdef0.

// The halt of stop() (Server.TS:6-7 at `+old[:9]+`).
`))
	src.pinsOnly = true
	if err := writeConstructs(root, src, out); err != nil {
		t.Fatal(err)
	}
	findings := readConstructs(t, filepath.Join(out, constructsFile)).Findings
	got := make([]string, 0, len(findings))
	for _, f := range findings {
		got = append(got, fmt.Sprintf("%s %s:%d", f.Class, f.File, f.Line))
	}
	want := []string{
		classEmpty + " code.go:9", classMixed + " code.go:17", classElsewhere + " code.go:5", classElsewhere + " code.go:7",
		classElsewhere + " port_test.go:11", classNowhere + " code.go:13",
	}
	if !slices.Equal(got, want) {
		t.Errorf("at the pins:\n got  %s\n want %s", strings.Join(got, "\n      "), strings.Join(want, "\n      "))
	}
	if !strings.Contains(log.String(), classNothing) {
		t.Errorf("the summary does not count the citations that name nothing:\n%s", log.String())
	}
}

// The ratchets of the construct check. The findings are held at none: a new
// one is opened at the commit it is cited at, and the lines or the name
// corrected, or the sentence. The citations that name no construct are held
// at their count, exactly in both directions: a new citation names what its
// lines show, and one that gains a name lowers the count in the same commit.
// A citation a generated definition carries as a value (Relaxed) counts once for
// each Matter version whose definition is written out.
const (
	citecheckConstructRatchet    = 0
	citecheckNamesNothingInCode  = 5673
	citecheckNamesNothingInTests = 3224
	citecheckNamesNothingInDocs  = 765
)

func readConstructs(t *testing.T, name string) constructArtefact {
	t.Helper()
	data, err := os.ReadFile(name)
	if err != nil {
		t.Fatalf("read the committed %s: %v (regenerate with make cite-report)", name, err)
	}
	var a constructArtefact
	if err := json.Unmarshal(data, &a); err != nil {
		t.Fatalf("%s does not parse: %v", name, err)
	}
	return a
}

func TestCitecheckConstructsOnRatchet(t *testing.T) {
	for _, name := range []string{constructsFile, constructsEarlierFile} {
		if a := readConstructs(t, name); len(a.Findings) != citecheckConstructRatchet {
			for _, f := range a.Findings {
				t.Errorf("%s:%d: %s: %s, %s; it stands at %s", f.File, f.Line, f.Class, f.Citation, f.Construct, f.Right)
			}
			t.Errorf("%s lists %d citations whose lines do not show what the sentence names, the ratchet is %d", name, len(a.Findings), citecheckConstructRatchet)
		}
	}
	nothing := readConstructs(t, constructsFile).NamesNothing
	for area, want := range map[string]int{"code": citecheckNamesNothingInCode, "test": citecheckNamesNothingInTests, "docs": citecheckNamesNothingInDocs} {
		if nothing[area] != want {
			t.Errorf("%s: %d citations name no construct, the ratchet is %d: a new citation names the function, type, test or line it cites beside its lines; a drop lowers the ratchet in the same commit", area, nothing[area], want)
		}
	}
}
