// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/parity"
	"thingfabric.dev/go-fabric/schema"
)

// TestSnapshotIsCurrent: parity/custom.json and its digest are what the
// definitions of cluster/custom render to.
func TestSnapshotIsCurrent(t *testing.T) {
	t.Parallel()
	want, err := render(sources, customs)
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
// Matter model, every one names a stated source, and what was read of matter.js
// was read at the commit the model's snapshot is of.
func TestSnapshotAgainstTheModel(t *testing.T) {
	t.Parallel()
	var model struct {
		Matter   struct{ SourceCommit string }
		Clusters []struct {
			ID   uint32
			Name string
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
	named := map[string]bool{}
	for _, s := range own.Sources {
		named[s.Name] = true
		if s.Name == "matter.js" && s.Commit != model.Matter.SourceCommit {
			t.Errorf("custom.json was read from matter.js at %s, the model's snapshot is of %s: read the definitions' files again at the pin", s.Commit, model.Matter.SourceCommit)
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
		if _, err := render(nil, []custom{{def: def}}); !errors.Is(err, errNoForm) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
