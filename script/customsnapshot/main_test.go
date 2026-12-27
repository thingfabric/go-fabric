// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from matterjs-server, Copyright 2025-2026 Open Home Foundation, Apache-2.0.

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/parity"
	"thingfabric.dev/go-fabric/schema"
)

// TestSnapshotIsCurrent: parity/custom.json and its digest are what the
// hand-written definitions of cluster/custom and the extracted entries render
// to.
func TestSnapshotIsCurrent(t *testing.T) {
	t.Parallel()
	held, err := heldEntries(parity.CustomJSON())
	if err != nil {
		t.Fatal(err)
	}
	want, err := render(sources, customs, held)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(parity.CustomJSON(), want) {
		t.Error("parity/custom.json is not what the definitions render to; run go generate ./parity")
	}
	have, err := os.ReadFile(filepath.Join("..", "..", "schema", "custom_provenance_gen.go"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(have, provenance(want)) || !bytes.Contains(have, []byte(schema.CustomSnapshotSHA256)) {
		t.Error("schema/custom_provenance_gen.go states another digest; run go generate ./parity")
	}
}

// TestSnapshotAgainstTheModel: no definition has the id of a cluster of the
// Matter model and no extension that of an attribute there, every one names a
// stated source, and what was read of matter.js was read at the commit the
// model's snapshot is of, what was read of matterjs-server at the commit of its
// pin. A draft definition that fails here has become a cluster of the model:
// it goes, with its package.
func TestSnapshotAgainstTheModel(t *testing.T) {
	t.Parallel()
	var model struct {
		Matter   struct{ SourceCommit string }
		Clusters []struct {
			ID         uint32
			Name       string
			Attributes []struct{ ID uint32 }
		}
	}
	if err := json.Unmarshal(parity.SchemaJSON(), &model); err != nil {
		t.Fatal(err)
	}
	var own snapshot
	if err := json.Unmarshal(parity.CustomJSON(), &own); err != nil {
		t.Fatal(err)
	}
	if len(model.Clusters) == 0 || len(own.Clusters) == 0 {
		t.Fatalf("%d clusters of the model, %d of our own", len(model.Clusters), len(own.Clusters))
	}
	var pin struct{ Commit string }
	raw, err := os.ReadFile(filepath.Join("..", "testparity", "matterjsserver_tests.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &pin); err != nil {
		t.Fatal(err)
	}
	named := map[string]bool{}
	for _, s := range own.Sources {
		named[s.Name] = true
		if s.Name == "matter.js" && s.Commit != model.Matter.SourceCommit {
			t.Errorf("custom.json was read from matter.js at %s, the model's snapshot is of %s: read the definitions' files again at the pin", s.Commit, model.Matter.SourceCommit)
		}
		if s.Name == extracted && s.Commit != pin.Commit {
			t.Errorf("custom.json was extracted from matterjs-server at %s, the pin is %s: run make generate-custom-clusters", s.Commit, pin.Commit)
		}
	}
	for _, c := range own.Clusters {
		if !named[c.Source.Name] {
			t.Errorf("%s names the source %q, which is not stated", c.Name, c.Source.Name)
		}
		for _, m := range model.Clusters {
			if m.ID == c.ID {
				t.Errorf("%s has the id 0x%08X of the model's %s", c.Name, c.ID, m.Name)
			}
		}
	}
	for _, x := range own.Extensions {
		if !named[x.Source.Name] {
			t.Errorf("the extension of %s names the source %q, which is not stated", x.Name, x.Source.Name)
		}
		var added []struct{ ID uint32 }
		if err := json.Unmarshal(x.Attributes, &added); err != nil || len(added) == 0 {
			t.Fatalf("the extension of %s: %d attributes, %v", x.Name, len(added), err)
		}
		found := false
		for _, m := range model.Clusters {
			if m.ID != x.ID {
				continue
			}
			found = m.Name == x.Name
			for _, a := range m.Attributes {
				for _, b := range added {
					if a.ID == b.ID {
						t.Errorf("the extension of %s has the id 0x%08X of an attribute of the model", x.Name, a.ID)
					}
				}
			}
		}
		if !found {
			t.Errorf("the extension 0x%04X %s is of no cluster of the model", x.ID, x.Name)
		}
	}
}

// TestStatedConstraints: an extracted attribute's resolved constraint is the
// one its source states, a bound that names a sibling included.
func TestStatedConstraints(t *testing.T) {
	t.Parallel()
	var own struct {
		Clusters []struct {
			Name       string
			Attributes []struct {
				Name, Constraint string
				Effective        struct{ Constraint struct{ Text string } }
			}
		}
	}
	if err := json.Unmarshal(parity.CustomJSON(), &own); err != nil {
		t.Fatal(err)
	}
	named := 0
	for _, c := range own.Clusters {
		for _, a := range c.Attributes {
			if a.Constraint != "" && a.Effective.Constraint.Text != a.Constraint {
				t.Errorf("%s.%s: %q, the source states %q", c.Name, a.Name, a.Effective.Constraint.Text, a.Constraint)
			}
			if strings.Contains(a.Constraint, "max") && strings.Contains(a.Constraint, "Brightness") {
				named++
			}
		}
	}
	if named == 0 {
		t.Error("no constraint names a sibling")
	}
}

// TestPageListsEveryCluster: docs/reference/custom-clusters.md has a row for
// every cluster and every extension of the snapshot.
func TestPageListsEveryCluster(t *testing.T) {
	t.Parallel()
	page, err := os.ReadFile(filepath.Join("..", "..", "docs", "reference", "custom-clusters.md"))
	if err != nil {
		t.Fatal(err)
	}
	var own snapshot
	if err := json.Unmarshal(parity.CustomJSON(), &own); err != nil {
		t.Fatal(err)
	}
	rows := strings.Count(string(page), "\n| 0x")
	if rows != len(own.Clusters) {
		t.Errorf("the page has %d clusters, the snapshot %d", rows, len(own.Clusters))
	}
	for _, c := range own.Clusters {
		if !strings.Contains(string(page), fmt.Sprintf("| 0x%08X |", c.ID)) || !strings.Contains(string(page), c.Source.Path+"#L"+strings.Replace(c.Source.Lines, "-", "-L", 1)) {
			t.Errorf("the page has no row for %s (0x%08X) with its lines %s", c.Name, c.ID, c.Source.Lines)
		}
	}
	for _, x := range own.Extensions {
		if !strings.Contains(string(page), fmt.Sprintf("| %s (0x%04X) |", x.Name, x.ID)) {
			t.Errorf("the page has no row for the extension of %s", x.Name)
		}
	}
}

// TestClassOf: the class follows from the vendor id a cluster id begins with.
func TestClassOf(t *testing.T) {
	t.Parallel()
	for id, want := range map[uint32]string{
		0x0B04: classDraft, 0x0001_FC00: classVendor, 0xFFF0_FC00: classVendor,
		0xFFF1_FC05: classTest, 0xFFF4_FC00: classTest, 0xFFF5_FC00: "",
	} {
		if got, err := classOf(id); got != want || (err != nil) != (want == "") {
			t.Errorf("0x%08X: %q, %v; want %q", id, got, err, want)
		}
	}
}

// TestReadExtract: an extract replaces the entries whole, and one that was not
// made at the matter.js pin, names no commit or is empty is refused.
func TestReadExtract(t *testing.T) {
	t.Parallel()
	const commit = "0123456789012345678901234567890123456789"
	extract := func(matter, clusters string) []byte {
		return []byte(`{"matterCommit":"` + matter + `","clusters":[` + clusters + `],"extensions":[{"id":513,"name":"Thermostat"}]}`)
	}
	const one = `{"id":305397761,"name":"SomeCluster","attributes":[],"commands":[],"events":[],"features":[],"datatypes":[],"source":{"path":"a.ts","lines":"1-2"}}`
	pin := sources[0].Commit
	for name, c := range map[string]struct {
		raw    []byte
		commit string
	}{
		"another matter.js": {extract("f"+pin[1:], one), commit},
		"a short commit":    {extract(pin, one), commit[:7]},
		"no cluster":        {extract(pin, ""), commit},
		"no JSON":           {[]byte("{"), commit},
	} {
		if _, err := readExtract(c.raw, c.commit); err == nil {
			t.Errorf("%s was read", name)
		}
	}
	held, err := readExtract(extract(pin, one), commit)
	if err != nil {
		t.Fatal(err)
	}
	if c := held.Clusters[0]; c.Origin != originExtract || c.Source.Name != extracted || c.Revision != nil || held.Extensions[0].Source.Name != extracted {
		t.Errorf("read %+v", held)
	}
	held.Extensions = nil
	out, err := render(sources, customs, held)
	if err != nil {
		t.Fatal(err)
	}
	again, err := heldEntries(out)
	if err != nil || len(again.Clusters) != 1 || len(again.Sources) != 1 || again.Sources[0].Commit != commit {
		t.Errorf("held %+v, %v", again, err)
	}
	held.Clusters = append(held.Clusters, held.Clusters[0])
	if _, err := render(sources, customs, held); err == nil {
		t.Error("two clusters of one id were rendered")
	}
	held.Clusters = held.Clusters[:1]
	held.Clusters[0].ID = 0xFFFF_0001
	if _, err := render(sources, customs, held); err == nil {
		t.Error("a cluster of no vendor was rendered")
	}
}

// TestRun: a run writes the snapshot and its digest below the root it is
// given, and leaves both alone when it fails.
func TestRun(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if err := run(root, "", ""); err == nil {
		t.Error("a root without a snapshot was written")
	}
	for _, dir := range []string{"parity", "schema"} {
		if err := os.Mkdir(filepath.Join(root, dir), 0o750); err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(root, "parity", "custom.json")
	if err := os.WriteFile(path, parity.CustomJSON(), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := run(root, "", ""); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, parity.CustomJSON()) {
		t.Errorf("the snapshot changed without an extract, %v", err)
	}
	if err := run(root, filepath.Join(root, "none"), ""); err == nil {
		t.Error("a missing extract was read")
	}
	if err := run(root, path, ""); err == nil {
		t.Error("a snapshot was read as an extract")
	}
}

// TestRenderRefusesWhatItHasNoFormFor: a definition with an element the
// snapshot could only leave out is refused.
func TestRenderRefusesWhatItHasNoFormFor(t *testing.T) {
	t.Parallel()
	mandatory := schema.Conformance{Text: "M", Op: schema.ConfMandatory}
	attr := func(typ spec.Type) *spec.Cluster {
		return &spec.Cluster{Name: "C", Attributes: []spec.Attribute{{Name: "a", Type: typ, Conformance: mandatory}}}
	}
	u8 := spec.Type{Name: "uint8", Kind: spec.KindUint, Bits: 8}
	quality := attr(u8)
	quality.Attributes[0].Quality.NonVolatile = true
	for name, def := range map[string]*spec.Cluster{
		"a command":           {Name: "C", Commands: []spec.Command{{Name: "c"}}},
		"a quality":           quality,
		"a bitmap":            attr(spec.Type{Name: "map8", Kind: spec.KindBitmap, Bits: 8}),
		"a range of an enum":  attr(spec.Type{Name: "E", Kind: spec.KindEnum, Enum: &spec.Enum{Name: "E", Ranges: []spec.EnumRange{{}}}}),
		"a field's default":   attr(spec.Type{Name: "S", Kind: spec.KindStruct, Struct: &spec.Struct{Name: "S", Fields: []spec.Field{{Name: "f", Type: u8, Default: spec.BoolDefault(true)}}}}),
		"an entry's bitmap":   attr(spec.Type{Name: "list", Kind: spec.KindList, Entry: &spec.Field{Type: spec.Type{Name: "map8", Kind: spec.KindBitmap}}}),
		"an attribute's type": attr(spec.Type{}),
	} {
		if _, err := render(nil, []custom{{def: def}}, snapshot{}); !errors.Is(err, errNoForm) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
