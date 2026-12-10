// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package datatype

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestPrivilegeAndAuthModeValues pins the wire numbering (PASE 1, CASE 2,
// Group 3; View 1 … Administer 5) the store persists and the
// AccessControlEntryStruct carries, and the two values outside it.
func TestPrivilegeAndAuthModeValues(t *testing.T) {
	t.Parallel()
	for p, want := range map[Privilege]uint8{PrivilegeView: 1, PrivilegeProxyView: 2, PrivilegeOperate: 3, PrivilegeManage: 4, PrivilegeAdminister: 5} {
		if uint8(p) != want || !p.IsValid() {
			t.Errorf("privilege %d: want %d, IsValid true", uint8(p), want)
		}
	}
	for _, p := range []Privilege{0, 6, 0xFF} {
		if p.IsValid() {
			t.Errorf("Privilege(%d).IsValid() = true", uint8(p))
		}
	}
	for m, want := range map[AuthMode]uint8{AuthModeNone: 0, AuthModePASE: 1, AuthModeCASE: 2, AuthModeGroup: 3, AuthModeInternal: 0xFF} {
		if uint8(m) != want {
			t.Errorf("auth mode %s = %d, want %d", m, uint8(m), want)
		}
		if got, entry := m.IsEntry(), want >= 1 && want <= 3; got != entry {
			t.Errorf("%s.IsEntry() = %v, want %v", m, got, entry)
		}
	}
	for m, want := range map[AuthMode]string{
		AuthModeNone: "none", AuthModeInternal: "internal", AuthModePASE: "PASE",
		AuthModeCASE: "CASE", AuthModeGroup: "group", AuthMode(4): "unknown",
	} {
		if s := m.String(); s != want {
			t.Errorf("AuthMode(%d).String() = %q, want %q", uint8(m), s, want)
		}
	}
}

// pendingPrivilegeTypes are the declarations of a second Privilege type
// that a later pull request removes: cluster/spec's model type falls in
// review wave C, PR C-G1 (the generator reads it). The list only shrinks.
var pendingPrivilegeTypes = []string{"cluster/spec/model.go"}

// TestOnePrivilegeAndAuthModeType (#33): the module declares one Privilege
// and one AuthMode type, this package's. A second declaration — a contract,
// store or schema copy with its own numbering — is the finding again.
func TestOnePrivilegeAndAuthModeType(t *testing.T) {
	t.Parallel()
	root, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	found := map[string][]string{}
	fset := token.NewFileSet()
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			name := d.Name()
			if path != root && (strings.HasPrefix(name, ".") || name == "testdata" || name == "node_modules") {
				return filepath.SkipDir
			}
			if path != root {
				if _, err := os.Stat(filepath.Join(path, "go.mod")); err == nil {
					return filepath.SkipDir // a nested module
				}
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		for _, decl := range f.Decls {
			g, ok := decl.(*ast.GenDecl)
			if !ok || g.Tok != token.TYPE {
				continue
			}
			for _, s := range g.Specs {
				if ts := s.(*ast.TypeSpec); ts.Name.Name == "Privilege" || ts.Name.Name == "AuthMode" {
					found[ts.Name.Name] = append(found[ts.Name.Name], rel)
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := found["AuthMode"], []string{"datatype/access.go"}; !slices.Equal(got, want) {
		t.Errorf("type AuthMode declared in %v, want %v", got, want)
	}
	want := append([]string{"datatype/access.go"}, pendingPrivilegeTypes...)
	got := found["Privilege"]
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("type Privilege declared in %v, want %v (datatype's, and the pending removals)", got, want)
	}
}
