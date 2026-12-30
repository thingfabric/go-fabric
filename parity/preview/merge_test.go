// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package preview

import (
	"slices"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/parity"
)

func overlay(body string) []byte {
	return []byte(`{"version":"9.9","source":{"repository":"","commit":"","path":"","stamp":"","base":""},` +
		`"matter":{"revision":"9.9","specificationVersion":1,"interactionModelRevision":2,"dataModelRevision":3,"sources":{}},` + body + `}`)
}

const nothing = `"clusters":[],"deviceTypes":[],"removed":[]`

// TestMergeFills: each aspect a fill can set, in both layers of the element.
func TestMergeFills(t *testing.T) {
	fill := func(element, aspect, value string) string {
		return `{"key":"k","cluster":"OnOff","element":"` + element + `","aspect":"` + aspect + `","value":` + value + `,"source":"a:1","note":"n"}`
	}
	data, err := Merge(parity.SchemaJSON(), overlay(nothing), []byte("["+strings.Join([]string{
		fill("attribute.OnTime", "quality.quieter", "true"),
		fill("attribute.OnOff", "quality.scene", "false"),
		fill("attribute.OnTime", "default", "7"),
		fill("command.Off", "response", `"OffResponse"`),
		fill("attribute.OnTime", "conformance", `{"text":"O","ast":{"type":"O"}}`),
		fill("command.OffWithEffect.EffectVariant", "access.fabric", `"S"`),
		fill("", "classification", `"utility"`),
	}, ",")+"]"))
	if err != nil {
		t.Fatal(err)
	}
	b, err := DecodeBase(data)
	if err != nil {
		t.Fatal(err)
	}
	c := b.Cluster("OnOff")
	find := func(list []*Element, name string) *Element {
		return list[slices.IndexFunc(list, func(e *Element) bool { return e.Name == name })]
	}
	on, was := find(c.Attributes, "OnTime"), find(c.Attributes, "OnOff")
	if on.Quality != "Q" || !on.Effective.Quality["quieter"] || string(on.Default) != "7" || on.Conformance != "O" || on.Effective.Conformance.Text != "O" {
		t.Errorf("OnTime %+v %+v", on, on.Effective)
	}
	if strings.Contains(was.Quality, "S") || was.Effective.Quality["scene"] {
		t.Errorf("OnOff quality %q", was.Quality)
	}
	if off := find(c.Commands, "Off"); off.Response != "OffResponse" || off.Effective.Response != "OffResponse" {
		t.Errorf("Off is answered by %q", off.Response)
	}
	if c.Classification != "utility" {
		t.Errorf("classification %q", c.Classification)
	}
	if !strings.Contains(string(b.Rest["matter"]), `"revision": "9.9"`) {
		t.Errorf("matter %s", b.Rest["matter"])
	}
}

// TestMergeRefuses: an entry that does not fit the base is an error.
func TestMergeRefuses(t *testing.T) {
	fill := func(cluster, element, aspect, value string) string {
		return `[{"key":"k","cluster":"` + cluster + `","element":"` + element + `","aspect":"` + aspect + `","value":` + value + `,"source":"","note":""}]`
	}
	for _, tc := range []struct{ name, body, fills, want string }{
		{name: "unknown key", body: nothing + `,"more":1`, want: "unknown field"},
		{name: "changed cluster", body: `"clusters":[{"id":28672,"name":"Demo"}],"deviceTypes":[],"removed":[]`, want: "is not in the base"},
		{name: "new cluster", body: `"clusters":[{"id":6,"name":"OnOff","new":true}],"deviceTypes":[],"removed":[]`, want: "and in the base"},
		{name: "device type", body: `"clusters":[],"deviceTypes":[{"id":28672,"name":"Demo","effective":{}}],"removed":[]`, want: "is not in the base"},
		{name: "removed cluster", body: `"clusters":[],"deviceTypes":[],"removed":[{"kind":"cluster","path":"Demo"}]`, want: "is not in the base"},
		{name: "removed device type", body: `"clusters":[],"deviceTypes":[],"removed":[{"kind":"deviceType","path":"Demo"}]`, want: "is not in the base"},
		{name: "removed attribute", body: `"clusters":[],"deviceTypes":[],"removed":[{"kind":"attribute","path":"OnOff.Demo"}]`, want: "is not in the base"},
		{name: "removed of a cluster that is not there", body: `"clusters":[],"deviceTypes":[],"removed":[{"kind":"event","path":"Demo.Demo"}]`, want: "is not in the base"},
		{name: "removed kind", body: `"clusters":[],"deviceTypes":[],"removed":[{"kind":"field","path":"OnOff.Demo"}]`, want: "unknown kind"},
		{name: "dangling type", body: `"clusters":[],"deviceTypes":[],"removed":[{"kind":"datatype","path":"OnOff.StartUpOnOffEnum"}]`, want: "OnOff.StartUpOnOff has the type StartUpOnOffEnum, which nothing defines"},
		{name: "fill cluster", fills: fill("Demo", "", "base", `"X"`), want: "no cluster Demo"},
		{name: "fill cluster aspect", fills: fill("OnOff", "", "revision", `1`), want: "unknown aspect"},
		{name: "fill form", fills: fill("OnOff", "OnTime", "default", `1`), want: "is not <kind>"},
		{name: "fill kind", fills: fill("OnOff", "thing.OnTime", "default", `1`), want: "unknown kind"},
		{name: "fill element", fills: fill("OnOff", "attribute.Demo", "default", `1`), want: "no element"},
		{name: "fill member", fills: fill("OnOff", "datatype.StartUpOnOffEnum.Demo", "default", `1`), want: "no element"},
		{name: "fill aspect", fills: fill("OnOff", "attribute.OnTime", "name", `1`), want: "unknown aspect"},
		{name: "fill quality", fills: fill("OnOff", "attribute.OnTime", "quality.shiny", `true`), want: "no letter"},
		{name: "fill response", fills: fill("OnOff", "attribute.OnTime", "response", `"status"`), want: "only a request command"},
		{name: "fill access", fills: fill("OnOff", "attribute.OnTime", "access.fabric", `"S"`), want: "only a member"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body, fills := tc.body, tc.fills
			if body == "" {
				body = nothing
			}
			if fills == "" {
				fills = "[]"
			}
			if _, err := Merge(parity.SchemaJSON(), overlay(body), []byte(fills)); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error %v, want %q", err, tc.want)
			}
		})
	}
	if _, err := Snapshot("0.1"); err == nil {
		t.Error("a version that is not in preview has a snapshot")
	}
}

// TestOpenTypes: a place that may lack its type does lack it.
func TestOpenTypes(t *testing.T) {
	for _, version := range Versions() {
		b := merged(t, version)
		for at, name := range openTypes {
			if err := b.checkTypes(); err != nil {
				t.Fatal(err)
			}
			delete(openTypes, at)
			err := b.checkTypes()
			openTypes[at] = name
			if err == nil {
				t.Errorf("%s: the type %s is there, %s needs no entry", version, name, at)
			}
		}
	}
}

// TestInsertAttribute: a new attribute stands behind the last of a lower id.
func TestInsertAttribute(t *testing.T) {
	for _, tc := range []struct {
		order []uint32
		id    uint32
		want  []uint32
	}{
		{order: []uint32{0xFFFD, 0xFFFC, 0, 5, 0xFFFB}, id: 3, want: []uint32{0xFFFD, 0xFFFC, 0, 3, 5, 0xFFFB}},
		{order: []uint32{0xFFFD, 0, 5, 0xFFFC, 0xFFFB}, id: 9, want: []uint32{0xFFFD, 0, 5, 9, 0xFFFC, 0xFFFB}},
		{order: []uint32{0xFFFD, 0xFFFC, 4, 0xFFFB}, id: 1, want: []uint32{0xFFFD, 0xFFFC, 1, 4, 0xFFFB}},
	} {
		if got := insertAttribute(tc.order, tc.id); !slices.Equal(got, tc.want) {
			t.Errorf("%d into %v: %v, want %v", tc.id, tc.order, got, tc.want)
		}
	}
}
