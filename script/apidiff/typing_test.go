// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import (
	"os"
	"path/filepath"
	"testing"
)

// TestIdentifierTypes: the underlying types come from the declarations —
// a defined integer type is read, an alias, a struct and a type over a
// named type are not, and a _test.go file is not read.
func TestIdentifierTypes(t *testing.T) {
	dir := t.TempDir()
	src := "package datatype\n\ntype ClusterID uint32\ntype FabricIndex uint8\ntype Alias = uint16\ntype S struct{}\ntype Named ClusterID\n"
	if err := os.WriteFile(filepath.Join(dir, "d.go"), []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "d_test.go"), []byte("package datatype\n\ntype X uint64\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := identifierTypes(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got["ClusterID"] != "uint32" || got["FabricIndex"] != "uint8" {
		t.Errorf("identifierTypes = %v", got)
	}
	if _, err := identifierTypes(t.TempDir()); err == nil {
		t.Error("an empty package: want an error")
	}
	if err := os.WriteFile(filepath.Join(dir, "bad.go"), []byte("package"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := identifierTypes(dir); err == nil {
		t.Error("a file that does not parse: want an error")
	}
}

// TestIdentifierTypesOfTheModule: the module's own identifier package is
// read, and its widths are the ones the typing class compares with.
func TestIdentifierTypesOfTheModule(t *testing.T) {
	got, err := identifierTypes(filepath.Join("..", "..", "datatype"))
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"ClusterID": "uint32", "FabricIndex": "uint8", "EndpointNumber": "uint16", "NodeID": "uint64"} {
		if got[name] != want {
			t.Errorf("%s: %q, want %q", name, got[name], want)
		}
	}
}

// TestSplitTyping: a change that only names a same-width identifier type
// is a typing; a width that moves, a dropped parameter name, a type the
// package does not declare, an unchanged print and a removal stay changes
// of their own.
func TestSplitTyping(t *testing.T) {
	const pkg = "thingfabric.dev/go-fabric/datatype"
	under := map[string]string{"ClusterID": "uint32", "FabricIndex": "uint8", "DeviceTypeID": "uint32"}
	in := []change{
		{Line: "./im.AttributePath.Cluster: changed from uint32 to thingfabric.dev/go-fabric/datatype.ClusterID"},
		{Line: "./store.Store.RemoveFabric: changed from func(context.Context, uint8) error to func(context.Context, thingfabric.dev/go-fabric/datatype.FabricIndex) error"},
		{Line: "./x.M: changed from map[uint32][]uint8 to map[thingfabric.dev/go-fabric/datatype.ClusterID][]thingfabric.dev/go-fabric/datatype.FabricIndex"},
		{Line: "./x.T: changed from func(a to b) to func(a to b)"},
		{Line: "./endpoint.Spec.DeviceType: changed from uint16 to thingfabric.dev/go-fabric/datatype.DeviceTypeID"},
		{Line: "./core.FailSafeArmedFor: changed from func(func() (fabricIndex uint8, armed bool)) to func(func() (thingfabric.dev/go-fabric/datatype.FabricIndex, bool))"},
		{Line: "./x.U: changed from uint16 to thingfabric.dev/go-fabric/datatype.VendorID"},
		{Line: "./x.V: changed from S to S"},
		{Line: "./schema.DeviceTypeID: removed"},
	}
	rest, typed := splitTyping(in, pkg, under)
	if len(typed) != 3 || len(rest) != 6 {
		t.Fatalf("typed %d, rest %d; want 3 and 6: %+v", len(typed), len(rest), rest)
	}
	for _, c := range typed {
		if c.Line == in[4].Line || c.Line == in[5].Line {
			t.Errorf("classified as a typing: %s", c.Line)
		}
	}
}
