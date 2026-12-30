// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package versioninput_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/schema"
	"thingfabric.dev/go-fabric/script/versioninput"
)

// TestReadHasTheVersions: the generators read one snapshot of each version the
// module serves, in its order.
func TestReadHasTheVersions(t *testing.T) {
	t.Parallel()
	in, err := versioninput.Read(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	served := schema.VersionProfiles()
	if len(in) != len(served) {
		t.Fatalf("%d inputs for %d versions", len(in), len(served))
	}
	for i, p := range served {
		if in[i].Line != p.Line() || in[i].Level != string(p.Level()) || len(in[i].Snapshot) == 0 {
			t.Errorf("input %d is Matter %s (%s), want %s (%s)", i, in[i].Line, in[i].Level, p.Line(), p.Level())
		}
		if in[i].Overlay != p.Preview() {
			t.Errorf("Matter %s: from an overlay %t, a preview %t", p.Line(), in[i].Overlay, p.Preview())
		}
	}
	if _, err := versioninput.Read(t.TempDir()); err == nil {
		t.Error("read a module without a snapshot")
	}
}

func TestOfNeedsARevision(t *testing.T) {
	t.Parallel()
	in, err := versioninput.Of("x.json", []byte(`{"matter":{"revision":"1.7.2"}}`))
	if err != nil || in.Line != "1.7" || in.Level != "1.7.2" || in.Name != "x.json" {
		t.Errorf("%+v, %v", in, err)
	}
	for _, raw := range []string{`{`, `{}`, `{"matter":{"revision":"1"}}`, `{"matter":{"revision":"1.x.0"}}`, `{"matter":{"revision":"1.-7"}}`} {
		if in, err := versioninput.Of("x.json", []byte(raw)); err == nil {
			t.Errorf("%s: read as %q", raw, in.Line)
		}
	}
}

func TestCheckHoldsTheOrder(t *testing.T) {
	t.Parallel()
	list := func(lines ...string) []versioninput.Input {
		out := make([]versioninput.Input, 0, len(lines))
		for _, l := range lines {
			out = append(out, versioninput.Input{Name: l, Line: l})
		}
		return out
	}
	if err := versioninput.Check(list("1.6", "1.7", "1.10", "2.0")); err != nil {
		t.Errorf("ascending: %v", err)
	}
	for _, lines := range [][]string{{}, {"1.7", "1.6"}, {"1.6", "1.6"}, {"2.0", "1.7"}, {"1.6", "x"}} {
		if versioninput.Check(list(lines...)) == nil {
			t.Errorf("%v is accepted", lines)
		}
	}
}

func TestNote(t *testing.T) {
	t.Parallel()
	three := []string{"1.6", "1.7", "1.8"}
	for _, tc := range []struct {
		has  []string
		want string
	}{
		{three, ""},
		{nil, ""},
		{[]string{"1.7", "1.8"}, "Matter 1.7"},
		{[]string{"1.8"}, "Matter 1.8"},
		{[]string{"1.6"}, "Matter 1.6 only"},
		{[]string{"1.6", "1.7"}, "Matter 1.6, 1.7 only"},
		{[]string{"1.6", "1.8"}, "Matter 1.6, 1.8 only"},
	} {
		if got := versioninput.Note(three, tc.has); got != tc.want {
			t.Errorf("%v: %q, want %q", tc.has, got, tc.want)
		}
	}
	if got := versioninput.Suffix("1.10"); got != "V1_10" {
		t.Errorf("Suffix = %q", got)
	}
}

// TestReadNamesTheMissingFile: a tree without a version's overlay is refused
// with the file, not read as one without the version.
func TestReadNamesTheMissingFile(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if _, err := versioninput.Read(root); err == nil || !strings.Contains(err.Error(), "parity/schema.json") {
		t.Errorf("an empty tree: %v", err)
	}
	base, err := os.ReadFile(filepath.Join("..", "..", "parity", "schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "parity"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "parity", "schema.json"), base, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := versioninput.Read(root); !errors.Is(err, os.ErrNotExist) || !strings.Contains(err.Error(), "parity/preview/1.7.json") {
		t.Errorf("a tree without the overlay: %v", err)
	}
}
