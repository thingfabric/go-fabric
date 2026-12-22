// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import (
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
)

// TestStatusDefIsTheSnapshotStatus holds spec.StatusDef, the hand-written
// descriptor every generated field of the global datatype "status" names
// ([moduleDatatypes]), to parity/schema.json: its name, its width, and
// each value — id and name, in the snapshot's order. The values are
// contract.Status constants, so a contract constant that drifts from the
// snapshot fails here too.
func TestStatusDefIsTheSnapshotStatus(t *testing.T) {
	t.Parallel()
	snap := testSnapshot(t)
	var d *datatype
	for _, g := range snap.GlobalDatatypes {
		if g.Name == "status" {
			d = g
		}
	}
	if d == nil {
		t.Fatal(`the snapshot has no global datatype "status"`)
	}
	def := spec.StatusDef
	if def.Name != d.Name || def.Bits != primitiveBits(d.Primitive) || d.Metatype != "enum" || len(def.Ranges) != 0 {
		t.Errorf("StatusDef %q %d bits, %d ranges; snapshot %q %s %s", def.Name, def.Bits, len(def.Ranges), d.Name, d.Metatype, d.Primitive)
	}
	if len(def.Values) != len(d.Fields) {
		t.Fatalf("StatusDef has %d values, the snapshot %d", len(def.Values), len(d.Fields))
	}
	for i, f := range d.Fields {
		got := def.Values[i]
		if f.ID == nil || got.Value != uint64(*f.ID) || got.Name != f.Name || f.Conformance != nil || got.Conformance.Text != "" {
			t.Errorf("value %d: StatusDef %d %q, snapshot %v %q", i, got.Value, got.Name, f.ID, f.Name)
		}
	}
}

// TestModuleDatatypesAreNotDeclared: a cluster whose fields name the
// global "status" types them contract.Status and declares no Status type
// of its own (WC-C6-GEN-1).
func TestModuleDatatypesAreNotDeclared(t *testing.T) {
	t.Parallel()
	snap := testSnapshot(t)
	for _, name := range []string{"Groups", "ScenesManagement", "DoorLock", "Thermostat", "CommissionerControl", "JointFabricDatastore"} {
		o, err := generate(snap, name)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		src := string(o.Source)
		if strings.Contains(src, "type Status ") || !strings.Contains(src, "contract.Status") || !strings.Contains(src, "Enum: spec.StatusDef") {
			t.Errorf("%s: the global status is not typed contract.Status with spec.StatusDef", name)
		}
	}
}
