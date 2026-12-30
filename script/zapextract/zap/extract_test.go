// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package zap

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/parity/preview"
)

// userLabel is the User Label cluster of the base in the XML's form, with a
// place for more.
const userLabel = `<cluster><name>User Label</name><code>0x0041</code>
<globalAttribute code="0xFFFD" side="either" value="REV"/>
<attribute side="server" code="0x0000" name="LabelList" type="array" entryType="LabelStruct" writable="true"BOUND>
<access op="write" privilege="PRIV"/></attribute>
MORE</cluster>
<struct name="LabelStruct"><cluster code="0x0041"/>
<item fieldId="0" name="Label" type="char_string" length="16"/>
<item fieldId="1" name="Value" type="char_string" length="16"/>FIELD</struct>`

func demo(pairs ...string) string {
	return strings.NewReplacer(append(pairs, "REV", "1", "PRIV", "manage", "BOUND", "", "MORE", "", "FIELD", "")...).Replace(userLabel)
}

// TestExtractNothing: a cluster stated as the base has it adds nothing.
func TestExtractNothing(t *testing.T) {
	res, err := Extract(input(&preview.Lists{}, parse(t, "l.xml", demo())))
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Changes) != 0 || len(res.Overlay.Clusters) != 0 {
		t.Errorf("changes %v", res.Changes)
	}
}

// TestExtractChanges: what differs is in the overlay, whole and with its source,
// and merges.
func TestExtractChanges(t *testing.T) {
	in := input(&preview.Lists{}, parse(t, "l.xml", demo(
		"REV", "2", "PRIV", "administer",
		"MORE", `<features><feature bit="3" code="EXT" name="Extended"><optionalConform/></feature></features>
<attribute side="server" code="0x0001" name="ActiveURIs" type="array" entryType="NoteStruct" length="4" minLength="1" optional="true"><quality persistence="fixed"/><mandatoryConform><feature name="EXT"/></mandatoryConform></attribute>
<attribute side="client" code="0x0002" name="Ignored" type="int8u"/>
<command source="client" code="0x00" name="Clear" response="ClearResponse" isFabricScoped="true" mustUseTimedInvoke="true"><access op="invoke" privilege="manage"/><arg fieldId="0" name="Count" type="int8u" default="5" max="9"/></command>
<command source="server" code="0x01" name="ClearResponse"><arg fieldId="0" name="Mode" type="NoteEnum"/></command>
<event side="server" code="0x00" name="Cleared" priority="info" isFabricSensitive="true"><field id="0" name="At" type="epoch_us" isNullable="true"/></event>`,
		"FIELD", `<item fieldId="2" name="Kind" type="NoteEnum" optional="true"/>`)+
		`<enum name="NoteEnum" type="enum8"><cluster code="0x0041"/><item value="0x00" name="First"/></enum>
<bitmap name="NoteBitmap" type="bitmap8"><cluster code="0x0041"/><field mask="0x01" name="One"/><field mask="0x0C" name="Two"/></bitmap>
<struct name="NoteStruct" isFabricScoped="true"><cluster code="0x0041"/><item fieldId="0" name="On" type="boolean" default="1"/></struct>`))
	res, err := Extract(in)
	if err != nil {
		t.Fatal(err)
	}
	data, err := preview.Encode(res.Overlay)
	if err != nil {
		t.Fatal(err)
	}
	_, err = preview.Merge(in.Base, data, []byte(`[{"key":"k","cluster":"UserLabel","element":"attribute.ActiveUris2","aspect":"quality.nonvolatile","value":true,"source":"a:1","note":"n"}]`))
	if err == nil {
		t.Fatal("a fill of an element that is not there merges")
	}
	out, err := preview.Merge(in.Base, data, []byte("[]"))
	if err != nil {
		t.Fatal(err)
	}
	b, err := preview.DecodeBase(out)
	if err != nil {
		t.Fatal(err)
	}
	c := b.Cluster("UserLabel")
	if c.Revision != 2 || string(c.Attributes[len(c.Attributes)-1].Effective.Default) != "2" {
		t.Errorf("revision %d", c.Revision)
	}
	list, active := c.Attributes[0], c.Attributes[1]
	if list.Access != "RW VA" || list.Effective.Access.WritePriv != "A" {
		t.Errorf("access %q %+v", list.Access, list.Effective.Access)
	}
	if active.Name != "ActiveUris" || active.Conformance != "EXT" || active.Constraint != "1 to 4" || active.Quality != "F" ||
		active.Access != "R F V" || active.Effective.Entry.Type != "NoteStruct" {
		t.Errorf("new attribute %+v", active)
	}
	if i := slices.Index(c.AttributeOrder, 1); i < 1 || c.AttributeOrder[i-1] != 0 {
		t.Errorf("order %v, want 1 behind 0", c.AttributeOrder)
	}
	clr, resp := c.Commands[0].Effective, c.Commands[1].Effective
	if clr.Response != "ClearResponse" || !clr.Access.Timed || clr.Access.Fabric != "F" || clr.Access.WritePriv != "M" ||
		clr.Fields[0].Access.Fabric != "F" || string(clr.Fields[0].Default) != "5" || resp.Direction != "response" {
		t.Errorf("command %+v", clr)
	}
	if ev := c.Events[0].Effective; ev.Access.Fabric != "S" || !ev.Fields[0].Quality["nullable"] || ev.Priority != "info" ||
		len(ev.Fields) != 2 || ev.Fields[1].Name != "FabricIndex" || *ev.Fields[1].ID != 254 {
		t.Errorf("event %+v", ev)
	}
	names := map[string]*preview.Datatype{}
	for _, d := range c.Datatypes {
		names[d.Name] = d
	}
	if f := names["LabelStruct"].Fields; len(f) != 3 || f[2].Name != "Kind" || f[2].Conformance.Text != "O" {
		t.Errorf("struct fields %+v", f)
	}
	if f := names["NoteStruct"].Fields; len(f) != 2 || f[1].Name != "FabricIndex" || string(f[0].Default) != "true" {
		t.Errorf("fabric-scoped struct %+v", f)
	}
	if f := names["NoteBitmap"].Fields; constraintText(f[0].Constraint) != "0" || constraintText(f[1].Constraint) != "2 to 3" {
		t.Errorf("bits %+v", f)
	}
	for _, ch := range res.Overlay.Clusters {
		for _, a := range ch.Attributes {
			if a.Name == "LabelList" && (a.Sources["*"] != "base" || !strings.HasPrefix(a.Sources["access.writePriv"], "zap:l.xml:")) {
				t.Errorf("sources %v", a.Sources)
			}
		}
	}
}

// TestExtractLists: a rejected value keeps the base's, a withheld element is
// absent, and an entry of either that meets nothing fails.
func TestExtractLists(t *testing.T) {
	xml := demo("REV", "2", "MORE", `<attribute side="server" code="0x0001" name="Extra" type="int8u"/>`)
	id := uint32(0x41)
	for _, tc := range []struct {
		name    string
		lists   preview.Lists
		survey  bool
		err     string
		changes int
	}{
		{name: "none", changes: 2},
		{name: "rejected", lists: preview.Lists{Rejected: []preview.Rejected{{Path: "UserLabel", Aspect: "revision", Zap: "2"}}}, changes: 1},
		{name: "another value", lists: preview.Lists{Rejected: []preview.Rejected{{Path: "UserLabel", Aspect: "revision", Zap: "3"}}}, err: "no value of the XML"},
		{name: "another value surveyed", lists: preview.Lists{Rejected: []preview.Rejected{{Path: "UserLabel", Aspect: "revision", Zap: "3"}}}, survey: true, changes: 2},
		{name: "withheld", lists: preview.Lists{Withheld: []preview.Withheld{{Kind: "attribute", Path: "UserLabel.Extra"}, {Kind: "revision", Path: "UserLabel"}}}},
		{name: "withheld for nothing", lists: preview.Lists{Withheld: []preview.Withheld{{Kind: "attribute", Path: "UserLabel.Other"}}}, err: "no element the overlay would have"},
		{name: "without the requirement", lists: preview.Lists{Withheld: []preview.Withheld{{Kind: "cluster", Path: "UserLabel", ID: &id, OptionalFor: []string{"Pump"}}}}, err: "no optional requirement"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := input(&tc.lists, parse(t, "l.xml", xml))
			in.Survey = tc.survey
			res, err := Extract(in)
			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) {
					t.Errorf("error %v, want %q", err, tc.err)
				}
				return
			}
			if err != nil || len(res.Changes) != tc.changes {
				t.Errorf("%v, %v, want %d changes", res, err, tc.changes)
			}
		})
	}
}

// TestExtractWithheldParts: a withheld feature is absent and states its bit as
// the XML has it, and a withheld field leaves the data type it is new with,
// also when its type is withheld with it.
func TestExtractWithheldParts(t *testing.T) {
	xml := demo("REV", "2", "MORE", `<features><feature bit="3" code="XTRA" name="Extra"><optionalConform/></feature></features>`+
		`<attribute side="server" code="0x0001" name="Extra" type="ExtraStruct"/>`) +
		`<struct name="ExtraStruct"><cluster code="0x0041"/><item fieldId="0" name="Kept" type="int8u"/><item fieldId="1" name="Left" type="int8u"/><item fieldId="2" name="Queue" type="GoneEnum"/></struct>` +
		`<enum name="GoneEnum" type="enum8"><cluster code="0x0041"/><item name="A" value="0"/></enum>`
	feature := func(id *uint32) preview.Lists {
		return preview.Lists{Withheld: []preview.Withheld{
			{Kind: "feature", Path: "UserLabel.XTRA", ID: id},
			{Kind: "field", Path: "UserLabel.ExtraStruct.Left"},
			{Kind: "field", Path: "UserLabel.ExtraStruct.Queue"},
			{Kind: "datatype", Path: "UserLabel.GoneEnum"},
		}}
	}
	lists := feature(new(uint32(3)))
	res, err := Extract(input(&lists, parse(t, "w.xml", xml)))
	if err != nil {
		t.Fatal(err)
	}
	out, err := json.Marshal(res.Overlay)
	if err != nil {
		t.Fatal(err)
	}
	if text := string(out); strings.Contains(text, "XTRA") || strings.Contains(text, `"Left"`) || strings.Contains(text, "Queue") || strings.Contains(text, "GoneEnum") || !strings.Contains(text, `"Kept"`) {
		t.Errorf("the overlay %s", text)
	}
	for name, id := range map[string]*uint32{"no bit": nil, "another bit": new(uint32(4))} {
		lists := feature(id)
		if _, err := Extract(input(&lists, parse(t, "w.xml", xml))); err == nil || !strings.Contains(err.Error(), "UserLabel.XTRA is bit 3") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// TestExtractRefuses: what no rule covers is an error, never a default.
func TestExtractRefuses(t *testing.T) {
	attribute := func(attrs string) string {
		return demo("MORE", `<attribute side="server" code="0x0001" name="Extra" `+attrs+`/>`)
	}
	for _, tc := range []struct{ name, xml, want string }{
		{"an unmapped type", attribute(`type="furlong"`), `type "furlong" of UserLabel is not mapped`},
		{"a default of a string", attribute(`type="char_string" default="abc"`), `default "abc"`},
		{"no revision", strings.Replace(demo(), "0xFFFD", "0xFFFC", 1), "no ClusterRevision"},
		{"a mask with a gap", demo() + `<bitmap name="B" type="bitmap8"><cluster code="0x0041"/><field mask="0x05" name="A"/></bitmap>`, "has a gap"},
		{"a new 64-bit bitmap", demo() + `<bitmap name="B" type="bitmap64"><cluster code="0x0041"/></bitmap>`, "is not handled"},
		{"a field without an id", demo("MORE", `<command source="client" code="0" name="C"><arg name="A" type="int8u"/></command>`), "without an id"},
		{"a command without a side", demo("MORE", `<command code="0" name="C"/>`), "without a direction"},
		{"a new cluster", demo() + `<cluster><name>Demo</name><code>0x7000</code><globalAttribute code="0xFFFD" value="1"/></cluster>`, "the cluster Demo is neither"},
		{"a cluster twice", demo() + demo(), "defined twice"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Extract(input(&preview.Lists{}, parse(t, "l.xml", tc.xml)))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error %v, want %q", err, tc.want)
			}
		})
	}
}

// TestExtractDeviceType: revision, conformance, a new requirement, a feature
// with a condition nothing declares yet, and the requirement of a withheld
// cluster.
func TestExtractDeviceType(t *testing.T) {
	cluster := func(code, name, rev, more string) string {
		return `<cluster><name>` + name + `</name><code>` + code + `</code><globalAttribute code="0xFFFD" value="` + rev + `"/>` + more + `</cluster>`
	}
	xml := cluster("0x7001", "Demo", "1", "") + cluster("0x0041", "User Label", "1", "") + cluster("0x0095", "Commodity Price", "4", "") + cluster("0x005D", "Dishwasher Alarm", "1", "") +
		`<deviceType><typeName>Pump</typeName><deviceId>0x0303</deviceId><revision>9</revision><clusters>
<include cluster="Demo" server="false" client="false" serverLocked="false" clientLocked="true"/>
<include cluster="User Label" server="false" client="false" serverLocked="false" clientLocked="true"/>
<include cluster="Dishwasher Alarm" server="true" client="false" serverLocked="true" clientLocked="true">
<features><feature code="RESET" name="Reset"><mandatoryConform><condition name="HasPump"/></mandatoryConform></feature></features></include>
</clusters></deviceType>`
	id := uint32(0x7001)
	lists := &preview.Lists{Withheld: []preview.Withheld{{Kind: "cluster", Path: "Demo", ID: &id, OptionalFor: []string{"Pump"}}}}
	in := input(lists, parse(t, "d.xml", xml))
	in.Survey = true // the stub clusters above lack what the base has
	res, err := Extract(in)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Overlay.DeviceTypes) != 1 {
		t.Fatalf("%d device types", len(res.Overlay.DeviceTypes))
	}
	d := res.Overlay.DeviceTypes[0]
	if d.Revision != 9 || !slices.Equal(d.Effective.Conditions[len(d.Effective.Conditions)-1:], []string{"HasPump"}) {
		t.Errorf("revision %d, conditions %v", d.Revision, d.Effective.Conditions)
	}
	i := slices.IndexFunc(d.Effective.Requirements, func(r *preview.Requirement) bool { return r.Name == "DishwasherAlarm" })
	if i < 0 {
		t.Fatal("no new requirement")
	}
	r := d.Effective.Requirements[i]
	if r.Conformance.Text != "M" || len(r.Requirements) != 1 || r.Requirements[0].Conformance.Text != "HasPump" || *r.Requirements[0].Referent.Bit != 0 {
		t.Errorf("requirement %+v", r)
	}
	if !slices.IsSortedFunc(d.Requirements, func(a, b *preview.RawRequirement) int { return int(a.ID) - int(b.ID) }) {
		t.Error("the raw requirements are not sorted")
	}
	for _, r := range d.Effective.Requirements {
		if r.Name == "Descriptor" && !strings.Contains(string(r.Requirements[0].Default), `"revision":9`) {
			t.Errorf("DeviceTypeList %s", r.Requirements[0].Default)
		}
	}
	in.Survey = false
	in.Lists = &preview.Lists{Withheld: []preview.Withheld{{Kind: "cluster", Path: "Demo", ID: &id}}}
	if _, err := Extract(in); err == nil || !strings.Contains(err.Error(), "requires the withheld cluster Demo (O)") {
		t.Errorf("error %v", err)
	}
}
