// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package schemaconst

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeFile(t *testing.T, dir, name, src string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestOf(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := writeFile(t, dir, "a.go", `package a

type Class string

const (
	ClassSimple Class = "simple"
	ClassNode   Class = "node"
	Other             = "x"
)

const Lone Class = "lone"
`)
	got, err := Of(path, "Class")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || got["simple"] != "ClassSimple" || got["node"] != "ClassNode" || got["lone"] != "Lone" {
		t.Errorf("Of = %v", got)
	}
	for name, src := range map[string]string{
		"none":    "package a\n\ntype Class string\n",
		"dup":     "package a\n\ntype Class string\n\nconst (\n\tA Class = \"v\"\n\tB Class = \"v\"\n)\n",
		"nonlit":  "package a\n\ntype Class string\n\nconst v = \"v\"\n\nconst A Class = v\n",
		"novalue": "package a\n\ntype Class int\n\nconst (\n\tA Class = iota\n\tB Class\n)\n",
		"syntax":  "package a\n\nconst (",
	} {
		if _, err := Of(writeFile(t, dir, name+".go", src), "Class"); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func TestDeclared(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeFile(t, dir, "a.go", "package a\n\ntype T struct{}\n\nfunc (T) M() {}\n\nfunc F() {}\n\nvar V, W = 1, 2\n\nconst C = 3\n")
	writeFile(t, dir, "skip.go", "package a\n\nfunc Skipped() {}\n")
	writeFile(t, dir, "a_test.go", "package a\n\nfunc InTest() {}\n")
	got, err := Declared(dir, func(f string) bool { return f == "skip.go" })
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(got))
	for n := range got {
		names = append(names, n)
	}
	for _, want := range []string{"T", "F", "V", "W", "C"} {
		if !got[want] {
			t.Errorf("Declared lacks %s: %v", want, names)
		}
	}
	for _, not := range []string{"M", "Skipped", "InTest"} {
		if got[not] {
			t.Errorf("Declared has %s", not)
		}
	}
	if _, err := Declared(filepath.Join(dir, "missing"), nil); err == nil {
		t.Error("a missing directory: no error")
	}
	writeFile(t, dir, "bad.go", "package a\n\nfunc (")
	if _, err := Declared(dir, nil); err == nil || !strings.Contains(err.Error(), "bad.go") {
		t.Errorf("a file that does not parse: %v", err)
	}
}
