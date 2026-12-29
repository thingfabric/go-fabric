// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from matterjs-server, Copyright 2025-2026 Open Home Foundation, Apache-2.0.

package unittesting_test

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/cluster/custom/unittesting"
	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/parity"
)

// typedByImport is whether importing the package alone gave the cluster's
// values their types. The registry is the process's, so it is read before any
// test registers the definition.
var typedByImport bool

func TestMain(m *testing.M) {
	typedByImport = client.AttributeField(versiontest.Profile(), unittesting.ClusterID, unittesting.AttrStructAttr).Typed()
	spec.Register(unittesting.Definition)
	os.Exit(m.Run())
}

// TestRegisteredByTheHost: the import registers nothing; the host's one call
// does, and a second one changes nothing.
func TestRegisteredByTheHost(t *testing.T) {
	t.Parallel()
	if typedByImport {
		t.Error("the import registered the definition")
	}
	spec.Register(unittesting.Definition)
	for i := range unittesting.Definition.Attributes {
		if a := &unittesting.Definition.Attributes[i]; !client.AttributeField(versiontest.Profile(), unittesting.ClusterID, a.ID).Typed() {
			t.Errorf("%s has no type after the registration", a.Name)
		}
	}
}

// TestReadAtThePin: the definition was read at the matter.js commit of the
// model's snapshot, so a pin lift reads its source again, and the model has no
// cluster of its id. When it does, the standard definition takes this one's
// place.
func TestReadAtThePin(t *testing.T) {
	t.Parallel()
	const read = "2fc8945be5066dea9957abb4d86a361b947fb400"
	var model struct {
		Matter   struct{ SourceCommit string }
		Clusters []struct {
			ID   datatype.ClusterID
			Name string
		}
	}
	if err := json.Unmarshal(parity.SchemaJSON(), &model); err != nil {
		t.Fatal(err)
	}
	if model.Matter.SourceCommit != read {
		t.Errorf("the definition was read at %s, the model's snapshot is of %s: read support/chip-testing/src/cert/unit-testing-cluster.ts again at the pin", read, model.Matter.SourceCommit)
	}
	if len(model.Clusters) == 0 {
		t.Error("the model has no clusters")
	}
	for _, c := range model.Clusters {
		if c.ID == unittesting.ClusterID {
			t.Errorf("the model has the cluster 0x%08X, %s", c.ID, c.Name)
		}
	}
}

// TestUnitTestingClusterParityMatterjsServer: the cluster is registered under
// its id with the four writable attributes a controller's certification cases
// use.
//
// Mirrors "registers the writable attributes the controller certification suite
// uses" (matterjs-server packages/custom-clusters/test/UnitTestingClusterTest.ts:12-25
// at 9df552b).
func TestUnitTestingClusterParityMatterjsServer(t *testing.T) {
	t.Parallel()
	def := spec.DefinitionsOf(versiontest.Profile()).Cluster(0xFFF1FC05)
	if def == nil {
		t.Fatal("cluster 0xFFF1FC05 is not registered")
	}
	want := []struct {
		id   datatype.AttributeID
		name string
		kind spec.Kind
	}{
		{0x17, "floatSingle", spec.KindFloat32},
		{0x19, "octetString", spec.KindBytes},
		{0x25, "structAttr", spec.KindStruct},
		{0x2A, "listLongOctetString", spec.KindList},
	}
	if len(def.Attributes) != len(want) {
		t.Fatalf("%d attributes, want %d", len(def.Attributes), len(want))
	}
	for i, w := range want {
		if a := &def.Attributes[i]; a.ID != w.id || a.Name != w.name || a.Type.Kind != w.kind || !a.Writable() {
			t.Errorf("attribute %d is 0x%02X %s of kind %d, writable %v; want 0x%02X %s of kind %d", i, a.ID, a.Name, a.Type.Kind, a.Writable(), w.id, w.name, w.kind)
		}
	}
}

// TestJSON: with the definition registered a controller's JSON has the
// cluster's types, in both forms of a struct: base64 is an octet string, a
// number a single, a struct member goes by its name or its id, and a member
// that is left out stays out.
func TestJSON(t *testing.T) {
	t.Parallel()
	entry := strings.Repeat("QUJD", 170) // 510 octets
	for _, tc := range []struct {
		name    string
		attr    datatype.AttributeID
		in      string
		byName  string
		byField string
	}{
		{"a float", unittesting.AttrFloatSingle, `1.5`, `1.5`, `1.5`},
		{"octets", unittesting.AttrOctetString, `"AQKl"`, `"AQKl"`, `"AQKl"`},
		{
			"a struct by name", unittesting.AttrStructAttr,
			`{"a": 7, "b": true, "c": 2, "d": "3q0=", "e": "x", "f": 5, "g": 1.5, "h": -0.25}`,
			`{"a":7,"b":true,"c":2,"d":"3q0=","e":"x","f":5,"g":1.5,"h":-0.25}`,
			`{"0":7,"1":true,"2":2,"3":"3q0=","4":"x","5":5,"6":1.5,"7":-0.25}`,
		},
		{"a struct by field id", unittesting.AttrStructAttr, `{"3": "3q0=", "0": 7}`, `{"a":7,"d":"3q0="}`, `{"0":7,"3":"3q0="}`},
		{"long octet strings", unittesting.AttrListLongOctetString, `["` + entry + `",""]`, `["` + entry + `",""]`, `["` + entry + `",""]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := client.AttributeField(versiontest.Profile(), unittesting.ClusterID, tc.attr)
			e, err := client.EncodeJSON(f, json.RawMessage(tc.in))
			if err != nil {
				t.Fatal(err)
			}
			v, err := client.ValueOf(e)
			if err != nil {
				t.Fatal(err)
			}
			for form, want := range map[client.Form]string{client.NameBased: tc.byName, client.TagBased: tc.byField} {
				got, err := client.DecodeJSON(f, v, form)
				if err != nil {
					t.Fatal(err)
				}
				if !sameJSON(t, got, want) {
					t.Errorf("form %v: %s, want %s", form, got, want)
				}
			}
			// The definition's own decoder takes what the JSON encoded.
			if a := unittesting.Definition.Attribute(tc.attr); a.Decode != nil {
				if _, err := a.Decode(v); err != nil {
					t.Errorf("Decode: %v", err)
				}
			}
		})
	}
	for name, raw := range map[string]string{"text for a float": `"x"`, "a number for octets": `1`} {
		attr := unittesting.AttrFloatSingle
		if strings.HasSuffix(name, "octets") {
			attr = unittesting.AttrOctetString
		}
		if _, err := client.EncodeJSON(client.AttributeField(versiontest.Profile(), unittesting.ClusterID, attr), json.RawMessage(raw)); err == nil {
			t.Errorf("%s was encoded", name)
		}
	}
}

// sameJSON compares two JSON texts without regard to the order of members.
func sameJSON(t *testing.T, got json.RawMessage, want string) bool {
	t.Helper()
	var g, w any
	if err := json.Unmarshal(got, &g); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(want), &w); err != nil {
		t.Fatal(err)
	}
	a, _ := json.Marshal(g)
	b, _ := json.Marshal(w)
	return bytes.Equal(a, b)
}

// TestSimpleStruct: a member that is absent stays absent through a write and
// its read-back, and one that is there is read back as it was.
func TestSimpleStruct(t *testing.T) {
	t.Parallel()
	in := unittesting.SimpleStruct{A: new(uint8(7)), E: new(""), H: new(-0.25)}
	v, err := client.ValueOf(in)
	if err != nil {
		t.Fatal(err)
	}
	var out unittesting.SimpleStruct
	if err := out.DecodeTLV(v); err != nil {
		t.Fatal(err)
	}
	if out.A == nil || *out.A != 7 || out.E == nil || *out.E != "" || out.H == nil || *out.H != -0.25 {
		t.Errorf("read back %+v", out)
	}
	if out.B != nil || out.C != nil || out.D != nil || out.F != nil || out.G != nil {
		t.Errorf("absent members are there: %+v", out)
	}
}
