// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/script/headercheck/fileheader"
)

// headercheckSpecRatchet is the number of runs of the specification's words in
// the tracked text, by the record. It is exact and only falls.
const headercheckSpecRatchet = 25

// TestHeadercheckSpecText holds the record to the words of the tracked files:
// it fails for a text that was not compared since it changed.
func TestHeadercheckSpecText(t *testing.T) {
	t.Parallel()
	s, err := readStanding(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	runs := 0
	for name, row := range s.spec {
		runs += row.runs
		if !s.tree.Has(name) {
			if _, err := s.source(name); err != nil {
				t.Errorf("%s: %s is gone: run `make spectext-report`", specFile, name)
			}
		}
	}
	if runs != headercheckSpecRatchet {
		t.Errorf("%s holds %d runs, the ratchet is %d", specFile, runs, headercheckSpecRatchet)
	}
	stale := 0
	for _, name := range s.names {
		c, err := s.specification(name)
		if err != nil {
			t.Fatal(err)
		}
		if c.state == open && s.spec[name].runs == 0 {
			stale++
			if stale <= 10 {
				t.Errorf("%s: %s", name, c.why)
			}
		}
	}
	if stale > 10 {
		t.Errorf("%d files in all", stale)
	}
}

// The stand-in for the specification: a text of this test's own.
const (
	standInRule = "a lamp which has lost its shade shall answer every question about its colour with the word grey"
	standInText = "\n 4.2. Lamps . . . . . . . . . . 17\n 4.2. Lamps\n\n A lamp, which has lost its shade, shall answer every\n question about its colour with the word \"grey\".\n\n 4.2.1. Shades\n\n The shade is optional.\n"
)

// standIn is a directory with stand-ins for the documents.
func standIn(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for i, title := range specDocuments {
		text := "Document: 0-" + title + ".pdf\n"
		if i == 0 {
			text += standInText
		}
		if err := os.WriteFile(filepath.Join(dir, title+".txt"), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// TestSpecText: a run is found in every kind of text, named by its section and
// never printed, and the check does not run without the documents.
func TestSpecText(t *testing.T) {
	t.Parallel()
	root, _, put, _ := fixture(t)
	dir := standIn(t)
	run := func(step, dir string, write bool, want ...string) {
		t.Helper()
		var out bytes.Buffer
		err := runSpecText(&out, root, dir, write)
		text := out.String()
		if err != nil {
			text += err.Error()
		}
		if (err != nil) != (len(want) > 0) {
			t.Errorf("%s: err = %v, want %q\n%s", step, err, want, text)
		}
		for _, w := range want {
			if !strings.Contains(text, w) {
				t.Errorf("%s: no %q in\n%s", step, w, text)
			}
		}
		if strings.Contains(text, "shade") {
			t.Errorf("%s: the output has words of the specification:\n%s", step, text)
		}
	}
	const own = "// A lamp without a shade is grey (§4.2).\n"
	put("a/a.go", goHead+"package a\n\n"+own)
	run("not compared yet", dir, false, "holds the words of other texts")
	run("the introduction", dir, true)
	run("clean", dir, false)
	put("a/a.go", goHead+"package a\n\n"+own+"var x = 1\n")
	run("the same words with other code", dir, false)
	for name, text := range map[string]string{
		"a/a.go": goHead + "package a\n\n// " + standInRule[:31] + "\n//" + standInRule[31:] + "\n", "a/lit.go": goHead + "package a\n\nvar x = \"" + standInRule + "\"\n",
		"a/p.md": "| " + standInRule + " |\n", "a/x.json": "{\n \"t\": \"" + standInRule + "\"}\n", "a/x.txt": standInRule + "\n", "a/x.sql": "-- " + standInRule + "\n",
	} {
		put(name, text)
		run("a run in "+name, dir, false, name+":", " words of the Matter-1.6.1-Core-Specification, §4.2 (", name+" has 1 runs, the record 0")
		run("an update takes none", dir, true, name+" has 1 runs, the record 0")
		put(name, map[string]string{"a/a.go": goHead + "package a\n\n" + own, "a/lit.go": goHead + "package a\n"}[name])
	}
	put("a/a.go", goHead+"package a\n\n// "+standInRule+"\n")
	hash := fileheader.HashWords(fileheader.Words(standInRule))
	put(exemptFile, "a/a.go\t"+specSource+"\t§4.2\t"+hash+"\ta list of names\n")
	run("exempt", dir, true)
	put("a/a.go", goHead+"package a\n\n"+own)
	run("an exemption without its run", dir, false, "a/a.go has no run "+hash)
	put(exemptFile, "")
	run("clean again", dir, true)

	for step, dir := range map[string]string{"no directory": "", "a directory without the documents": t.TempDir()} {
		if err := runSpecText(&bytes.Buffer{}, root, dir, false); !errors.Is(err, errEnv) {
			t.Errorf("%s: %v, want errEnv", step, err)
		}
	}
	if err := os.Remove(filepath.Join(dir, specDocuments[2]+".txt")); err != nil {
		t.Fatal(err)
	}
	if err := runSpecText(&bytes.Buffer{}, root, dir, false); !errors.Is(err, errEnv) {
		t.Errorf("one document missing: %v, want errEnv", err)
	}
}
