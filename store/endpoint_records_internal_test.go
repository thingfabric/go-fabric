// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package store

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// TestEndpointKeyedStateIsTheSchemas holds the two lists
// DeleteEndpointRecords deletes by to what the package keeps by an
// endpoint's key: every table a freshly applied schema creates with an
// endpoint key column, and every settings root — a string constant that ends
// in "." or ":" — but the roots named here, which hold no endpoint's state.
// A table or root added without joining its list would outlive the endpoint
// a host forgets and come back under the next one of the key.
func TestEndpointKeyedStateIsTheSchemas(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db, err := OpenSQLite(filepath.Join(t.TempDir(), "matter.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if err := Apply(ctx, db, nil); err != nil {
		t.Fatal(err)
	}
	rows, err := db.QueryContext(ctx, `SELECT m.name, c.name FROM sqlite_master m, pragma_table_info(m.name) c
WHERE m.type = 'table' AND c.name LIKE '%endpoint%key%'`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var tables []string
	for rows.Next() {
		var table, column string
		if err := rows.Scan(&table, &column); err != nil {
			t.Fatal(err)
		}
		if column != "endpoint_key" {
			t.Errorf("%s.%s: DeleteEndpointRecords deletes by a column endpoint_key", table, column)
		}
		tables = append(tables, table)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if want := slices.Sorted(slices.Values(endpointKeyedTables)); !slices.Equal(slices.Sorted(slices.Values(tables)), want) {
		t.Errorf("tables with an endpoint key in the schema %v, endpointKeyedTables %v", tables, want)
	}

	roots := settingRoots(t)
	other := []string{settingSecretSealedPrefix} // the marks of AdoptSecretSetting, by the secret's name
	roots = slices.DeleteFunc(roots, func(r string) bool { return slices.Contains(other, r) })
	if want := slices.Sorted(slices.Values(endpointKeyedSettings)); !slices.Equal(roots, want) {
		t.Errorf("settings roots of the package %q, endpointKeyedSettings %q", roots, want)
	}
}

// settingRoots are the values of the package's string constants that end in
// "." or ":", sorted.
func settingRoots(t *testing.T) []string {
	t.Helper()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	var roots []string
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range f.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok || gen.Tok != token.CONST {
				continue
			}
			for _, spec := range gen.Specs {
				for _, v := range spec.(*ast.ValueSpec).Values {
					lit, ok := v.(*ast.BasicLit)
					if !ok || lit.Kind != token.STRING {
						continue
					}
					if s, err := strconv.Unquote(lit.Value); err == nil && (strings.HasSuffix(s, ".") || strings.HasSuffix(s, ":")) {
						roots = append(roots, s)
					}
				}
			}
		}
	}
	slices.Sort(roots)
	return roots
}
