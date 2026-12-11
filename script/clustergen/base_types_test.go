// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package main

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

// derivedSnapshot builds a snapshot of a base cluster OperationalState and
// a derivation D of it whose datatypes are given.
func derivedSnapshot(t *testing.T, derivedTypes string) *snapshot {
	t.Helper()
	const base = `{"name":"E","type":"enum8","metatype":"enum","primitive":"uint8","fields":[{"id":0,"name":"A"},{"id":1,"name":"B"}]},` +
		`{"name":"S","type":"struct","metatype":"object","fields":[{"id":0,"name":"Id","type":"E","metatype":"enum","primitive":"uint8","scope":"cluster"}]}`
	s, err := parseSnapshot([]byte(fmt.Sprintf(`{"matter":{"revision":"1.6.1","sourceCommit":"0123456789"},"clusters":[`+
		`{"id":96,"name":"OperationalState","attributes":[],"commands":[],"events":[],"datatypes":[%s]},`+
		`{"id":97,"name":"D","base":"OperationalState","attributes":[],"commands":[],"events":[],"datatypes":[%s]}]}`, base, derivedTypes)))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// TestDerivedDatatypeAliasesTheBaseWhenUnchanged (#103): a derivation's
// datatype whose snapshot object equals its base's — and whose fields'
// datatypes do too — is the base package's type; one the derivation
// changed, or one that names a changed type, is its own.
func TestDerivedDatatypeAliasesTheBaseWhenUnchanged(t *testing.T) {
	t.Parallel()
	const sameE = `{"name":"E","type":"enum8","metatype":"enum","primitive":"uint8","fields":[{"id":0,"name":"A"},{"id":1,"name":"B"}]}`
	const moreE = `{"name":"E","type":"enum8","metatype":"enum","primitive":"uint8","fields":[{"id":0,"name":"A"},{"id":1,"name":"B"},{"id":64,"name":"C"}]}`
	const sameS = `{"name":"S","type":"struct","metatype":"object","fields":[{"id":0,"name":"Id","type":"E","metatype":"enum","primitive":"uint8","scope":"cluster"}]}`
	cases := []struct {
		name, types string
		alias       []string // the datatypes that alias the base
	}{
		{"unchanged", sameE + "," + sameS, []string{"E", "S"}},
		{"enum redeclared", moreE + "," + sameS, nil},
		{"struct changed", sameE + `,{"name":"S","type":"struct","metatype":"object","fields":[{"id":0,"name":"Id","type":"E","metatype":"enum","primitive":"uint8","scope":"cluster"},{"id":1,"name":"X","type":"bool","metatype":"boolean"}]}`, []string{"E"}},
		{"key added", `{"name":"E","type":"enum8","metatype":"enum","primitive":"uint8","scope":"cluster","fields":[{"id":0,"name":"A"},{"id":1,"name":"B"}]},` + sameS, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := &generator{snap: derivedSnapshot(t, tc.types), used: map[string]string{}, data: map[string]*dataInfo{}}
			g.c = g.snap.cluster("D")
			g.base = g.snap.cluster("OperationalState")
			var got []string
			for _, d := range g.c.Datatypes {
				if g.sameAsBase(d.Name, map[string]bool{}) {
					got = append(got, d.Name)
				}
			}
			if !slices.Equal(got, tc.alias) {
				t.Errorf("aliased %v, want %v", got, tc.alias)
			}
		})
	}
}

// TestDerivedPackageNamesTheBaseType: the derived package declares
// nothing of a datatype its base declares unchanged — no type, no
// constants, no descriptor — and names the base package's wherever it
// uses one, the one name of the type (#103; archcheck allows no alias
// outside the facade).
func TestDerivedPackageNamesTheBaseType(t *testing.T) {
	t.Parallel()
	s, err := parseSnapshot([]byte(`{"matter":{"revision":"1.6.1","sourceCommit":"0123456789"},"clusters":[` +
		`{"id":96,"name":"OperationalState","attributes":[],"commands":[],"events":[],"datatypes":[` +
		`{"name":"E","type":"enum8","metatype":"enum","primitive":"uint8","fields":[{"id":0,"name":"A"}]}]},` +
		`{"id":97,"name":"D","base":"OperationalState","attributes":[{"id":0,"name":"X","effective":{"type":"E","metatype":"enum","primitive":"uint8","conformance":{"text":"M","ast":{"type":"M"}}}}],"commands":[],"events":[],"datatypes":[` +
		`{"name":"E","type":"enum8","metatype":"enum","primitive":"uint8","fields":[{"id":0,"name":"A"}]}]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	out, err := generate(s, "D")
	if err != nil {
		t.Fatal(err)
	}
	src := string(out.Source)
	for _, want := range []string{
		"Enum: operationalstate.EDef",
		`"thingfabric.dev/go-fabric/cluster/spec/operationalstate"`,
	} {
		if !strings.Contains(src, want) {
			t.Errorf("generated source lacks %q:\n%s", want, src)
		}
	}
	for _, not := range []string{"type E ", "EA ", "var EDef"} {
		if strings.Contains(src, not) {
			t.Errorf("generated source declares %q:\n%s", not, src)
		}
	}
	if !strings.Contains(string(out.Server), "operationalstate.E") {
		t.Errorf("the typed state does not name operationalstate.E:\n%s", out.Server)
	}
}

// TestCommandMethodLines (#47): a per-command port has one method per
// request command the snapshot does not mark X, or per named command; a
// named command the cluster lacks, or marks X, fails the generation.
func TestCommandMethodLines(t *testing.T) {
	t.Parallel()
	c := synthetic(t, `{"id":1,"name":"A","attributes":[],"events":[],"commands":[`+
		`{"id":0,"name":"Go","effective":{"direction":"request","conformance":{"text":"O"},"fields":[]}},`+
		`{"id":1,"name":"Never","effective":{"direction":"request","conformance":{"text":"X"},"fields":[]}},`+
		`{"id":2,"name":"Reply","effective":{"direction":"response","fields":[]}},`+
		`{"id":3,"name":"Stop","effective":{"direction":"request","fields":[]}}]}`).cluster("A")
	got := commandMethodLines(c, &commandMethods{sig: "(ctx context.Context) error"})
	want := []string{
		"// Go performs the Go command.", "Go(ctx context.Context) error",
		"// Stop performs the Stop command.", "Stop(ctx context.Context) error",
	}
	if !slices.Equal(got, want) {
		t.Errorf("lines %q, want %q", got, want)
	}
	if got := commandMethodLines(c, &commandMethods{sig: "()", names: []string{"Stop"}}); !slices.Equal(got, []string{"// Stop performs the Stop command.", "Stop()"}) {
		t.Errorf("named lines %q", got)
	}
	for _, names := range [][]string{{"Never"}, {"Reply"}, {"Missing"}} {
		func() {
			defer func() {
				if r := recover(); r == nil {
					t.Errorf("%v: no failure", names)
				} else if _, ok := r.(renderError); !ok {
					panic(r)
				}
			}()
			commandMethodLines(c, &commandMethods{sig: "()", names: names})
		}()
	}
}
