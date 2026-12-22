// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package schemaconst reads the named constants of package schema from its
// source, so the generators that state a snapshot value as one of them
// (script/generate_matter_schema.go, script/devicegen, script/clustergen)
// keep no table of their own: the constants in schema are the one list,
// and a snapshot value none of them carries fails the generation (#125,
// review notes N1-N3 of wave C).
package schemaconst

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Of returns the string constants of type typeName declared in the Go
// file path, keyed by their value: "simple" → "DeviceClassSimple". A
// constant of the type whose value is no string literal is an error.
func Of(path, typeName string) (map[string]string, error) {
	f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, decl := range f.Decls {
		g, ok := decl.(*ast.GenDecl)
		if !ok || g.Tok != token.CONST {
			continue
		}
		for _, spec := range g.Specs {
			vs, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			id, ok := vs.Type.(*ast.Ident)
			if !ok || id.Name != typeName {
				continue
			}
			for i, name := range vs.Names {
				if i >= len(vs.Values) {
					return nil, fmt.Errorf("%s: %s %s has no value", path, typeName, name.Name)
				}
				lit, ok := vs.Values[i].(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					return nil, fmt.Errorf("%s: %s %s is no string literal", path, typeName, name.Name)
				}
				v, err := strconv.Unquote(lit.Value)
				if err != nil {
					return nil, err
				}
				if prev, dup := out[v]; dup {
					return nil, fmt.Errorf("%s: %s %s and %s share the value %q", path, typeName, prev, name.Name, v)
				}
				out[v] = name.Name
			}
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%s: no %s constant", path, typeName)
	}
	return out, nil
}

// Declared returns the top-level identifiers the package in dir declares
// in its non-test files, skipping the files skip reports: a generator
// passes the files it writes itself, so a name it is about to state is
// checked against the rest of the package.
func Declared(dir string, skip func(file string) bool) (map[string]bool, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	fset := token.NewFileSet()
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") || (skip != nil && skip(name)) {
			continue
		}
		f, err := parser.ParseFile(fset, filepath.Join(dir, name), nil, parser.SkipObjectResolution)
		if err != nil {
			return nil, err
		}
		for _, decl := range f.Decls {
			switch d := decl.(type) {
			case *ast.FuncDecl:
				if d.Recv == nil {
					out[d.Name.Name] = true
				}
			case *ast.GenDecl:
				for _, spec := range d.Specs {
					switch s := spec.(type) {
					case *ast.TypeSpec:
						out[s.Name.Name] = true
					case *ast.ValueSpec:
						for _, n := range s.Names {
							out[n.Name] = true
						}
					}
				}
			}
		}
	}
	return out, nil
}
