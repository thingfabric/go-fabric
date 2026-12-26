// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package endpoint

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/parity"
)

// wireType is a type of the schema snapshot as an attribute, an entry or a field
// has it.
type wireType struct {
	ID       uint32    `json:"id"`
	Name     string    `json:"name"`
	Type     string    `json:"type"`
	Metatype string    `json:"metatype"`
	Entry    *wireType `json:"entry"`
}

type wireStruct struct {
	Name     string     `json:"name"`
	Metatype string     `json:"metatype"`
	Fields   []wireType `json:"fields"`
}

// fabricIndexPaths are the places of a field 254 in t, each as the structures on
// the way to it.
func fabricIndexPaths(t *testing.T, structs map[string]wireStruct, typ wireType, way []string) [][]string {
	t.Helper()
	for typ.Entry != nil {
		typ = *typ.Entry
	}
	if typ.Metatype != "object" || slices.Contains(way, typ.Type) {
		return nil
	}
	s, ok := structs[typ.Type]
	if !ok || len(s.Fields) == 0 {
		t.Errorf("%s, %s: the snapshot has no fields for it, so what it nests is not known", strings.Join(way, "."), typ.Type)
		return nil
	}
	way = append(slices.Clone(way), s.Name)
	var out [][]string
	for _, f := range s.Fields {
		if f.ID == 254 {
			out = append(out, way)
			continue
		}
		out = append(out, fabricIndexPaths(t, structs, f, way)...)
	}
	return out
}

// TestNoWritableAttributeNestsAFabricIndex guards what stampAccessingFabric
// leaves out: it sets the FabricIndex of the written structure or of each entry
// of a fabric-scoped list, and none further in, which stays 0, no fabric. matter.js
// sets field 254 at any depth
// (packages/protocol/src/action/server/AttributeWriteResponse.ts:477-484 at
// 2fc8945be, #decodeWithSchema). In the snapshot no writable attribute has one
// anywhere but in the entry of a fabric-scoped list; with the first that has, this
// test fails and the stamp has to go by field id, at any depth.
func TestNoWritableAttributeNestsAFabricIndex(t *testing.T) {
	t.Parallel()
	var snap struct {
		GlobalDatatypes []wireStruct `json:"globalDatatypes"`
		Definitions     []struct {
			Datatypes []wireStruct `json:"datatypes"`
		} `json:"definitions"`
		Clusters []struct {
			Name       string       `json:"name"`
			Datatypes  []wireStruct `json:"datatypes"`
			Attributes []struct {
				Name      string `json:"name"`
				Effective struct {
					wireType
					Access struct {
						RW     string `json:"rw"`
						Fabric string `json:"fabric"`
					} `json:"access"`
				} `json:"effective"`
			} `json:"attributes"`
		} `json:"clusters"`
	}
	if err := json.Unmarshal(parity.SchemaJSON(), &snap); err != nil {
		t.Fatal(err)
	}
	stamped := 0
	for _, c := range snap.Clusters {
		structs := map[string]wireStruct{}
		add := func(list []wireStruct) {
			for _, s := range list {
				if s.Metatype == "object" {
					structs[s.Name] = s
				}
			}
		}
		add(snap.GlobalDatatypes)
		for _, d := range snap.Definitions {
			add(d.Datatypes)
		}
		add(c.Datatypes)
		for _, a := range c.Attributes {
			if !strings.Contains(a.Effective.Access.RW, "W") {
				continue
			}
			for _, way := range fabricIndexPaths(t, structs, a.Effective.wireType, nil) {
				switch {
				case len(way) > 1:
					t.Errorf("%s.%s: field 254 in %s, which the accessing fabric is not set in", c.Name, a.Name, strings.Join(way, "."))
				case a.Effective.Access.Fabric == "":
					t.Errorf("%s.%s has a field 254 and is not fabric-scoped: no fabric is set in it", c.Name, a.Name)
				default:
					stamped++
				}
			}
		}
	}
	if stamped != 6 {
		t.Errorf("%d writable fabric-scoped attributes with a FabricIndex in their entry, want 6: see that the new one's entry is stamped, or that the snapshot's shape has not moved", stamped)
	}
}
