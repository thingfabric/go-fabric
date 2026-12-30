// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package zap

import (
	"encoding/json"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/parity"
	"thingfabric.dev/go-fabric/parity/preview"
)

const (
	notice = "<!-- Licensed under the Apache License, Version 2.0 -->\n"
	stamp  = "<!--\nGit: build-1\n-->\n"
)

func parse(t *testing.T, name, text string) *File {
	t.Helper()
	f, err := Parse(name, []byte(notice+stamp+"<configurator>"+text+"</configurator>"))
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func input(lists *preview.Lists, files ...*File) Input {
	return Input{
		Version: "9.9", Tree: &Tree{Commit: "c0", Files: files}, Base: parity.SchemaJSON(),
		Stamps: &preview.Stamps{Expected: "build-1"}, Lists: lists,
	}
}

// TestParse: the text of a description never reaches the tree, a node knows
// its line, and the head states stamp and licence.
func TestParse(t *testing.T) {
	f := parse(t, "a.xml", "\n<cluster>\n<name>Demo</name><description>prose</description>\n"+
		`<feature code="AA" summary="prose" bit="08"/><item description="prose" value="0x1F"/></cluster>`)
	if f.Stamp != "build-1" || !f.Licensed {
		t.Errorf("stamp %q, licensed %v", f.Stamp, f.Licensed)
	}
	data, err := json.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "prose") {
		t.Errorf("prose in the tree: %s", data)
	}
	c := f.Root.Kid("cluster")
	if c.Source() != "zap:a.xml:6" || c.Kid("name").Text != "Demo" {
		t.Errorf("%s %q", c.Source(), c.Kid("name").Text)
	}
	if v, ok := c.Kid("feature").Number("bit"); !ok || v != 8 {
		t.Errorf("08 reads as %d, %v", v, ok)
	}
	if v, ok := c.Kid("item").Number("value"); !ok || v != 31 {
		t.Errorf("0x1F reads as %d, %v", v, ok)
	}
	for text, want := range map[string][2]bool{ // an id, a small number
		"0x7FFFFFFF": {true, true}, "0xFFFFFFFF": {true, false}, "4294967296": {false, false},
		"-1": {false, true}, "": {false, false}, "x": {false, false},
	} {
		n := &Node{Attr: map[string]string{"code": text}}
		_, id := n.ID("code")
		_, small := n.Small("code")
		if id != want[0] || small != want[1] {
			t.Errorf("%q: an id %t, a small number %t", text, id, small)
		}
	}
	for _, bad := range []string{"", "<a><b></a>"} {
		if _, err := Parse("b.xml", []byte(bad)); err == nil {
			t.Errorf("%q parses", bad)
		}
	}
}

// TestSupply is the stamp guard: a file supplies values with the expected
// stamp, or released by name; what the list does not say is an error.
func TestSupply(t *testing.T) {
	good := &File{Name: "good.xml", Stamp: "build-1", Licensed: true}
	old := &File{Name: "old.xml", Stamp: "build-0", Licensed: true}
	bare := &File{Name: "bare.xml", Licensed: true}
	listed := []preview.Stamp{{File: "old.xml", Stamp: "build-0", Reason: "r"}, {File: "bare.xml", Reason: "r", Released: true}}
	for _, tc := range []struct {
		name  string
		files []*File
		list  []preview.Stamp
		want  string // part of the error
		n     int
	}{
		{name: "listed", files: []*File{good, old, bare}, list: listed, n: 2},
		{name: "unlisted", files: []*File{good, old}, want: "old.xml carries the stamp"},
		{name: "another stamp than listed", files: []*File{old}, list: []preview.Stamp{{File: "old.xml", Stamp: "build-2", Reason: "r"}}, want: "the list says"},
		{name: "listed for nothing", files: []*File{good}, list: []preview.Stamp{{File: "good.xml", Stamp: "build-1", Reason: "r"}}, want: "expected stamp and is listed"},
		{name: "gone", files: []*File{good}, list: listed[:1], want: "not there"},
		{name: "without a reason", files: []*File{old}, list: []preview.Stamp{{File: "old.xml", Stamp: "build-0"}}, want: "without a reason"},
		{name: "without a notice", files: []*File{{Name: "x.xml", Stamp: "build-1"}}, want: "no Apache-2.0 notice"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := (&Tree{Files: tc.files}).Supply(&preview.Stamps{Expected: "build-1", Files: tc.list})
			switch {
			case tc.want == "" && (err != nil || len(out) != tc.n):
				t.Errorf("%d files, %v", len(out), err)
			case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
				t.Errorf("error %v, want %q", err, tc.want)
			}
		})
	}
}

func TestElementName(t *testing.T) {
	for in, want := range map[string]string{
		"GetDeviceAuthURI": "GetDeviceAuthUri", "MessageIDs": "MessageIds", "NOCs": "Nocs", "OnOff": "OnOff",
		"UniqueLocationIDsLastEdit": "UniqueLocationIdsLastEdit", "Wi-Fi Network": "WiFiNetwork",
		"LiftPercent100thsValue": "LiftPercent100thsValue", "ICACValue": "IcacValue", "xCoordinate": "XCoordinate",
	} {
		if got := elementName(in); got != want {
			t.Errorf("%s: %s, want %s", in, got, want)
		}
	}
}

func TestConformance(t *testing.T) {
	for _, tc := range []struct{ xml, text, err string }{
		{xml: `<mandatoryConform/>`, text: "M"},
		{xml: `<optionalConform/>`, text: "O"},
		{xml: `<provisionalConform/>`, text: "P"},
		{xml: `<obsoleteConform/>`, text: "D"},
		{xml: `<disallowConform/>`, text: "X"},
		{xml: `<describedConform/>`, text: "desc"},
		{xml: `<optionalConform><feature name="AA"/></optionalConform>`, text: "[AA]"},
		{xml: `<mandatoryConform><andTerm><notTerm><feature name="AA"/></notTerm><orTerm><feature name="BB"/><attribute name="MinURI"/></orTerm></andTerm></mandatoryConform>`, text: "!AA & (BB | MinUri)"},
		{xml: `<mandatoryConform><greaterTerm><attribute name="Count"/><literal value="2"/></greaterTerm></mandatoryConform>`, text: "Count > 2"},
		{xml: `<mandatoryConform><greaterOrEqualTerm><revision value="current"/><revision value="4"/></greaterOrEqualTerm></mandatoryConform>`, text: "Rev >= v4"},
		{xml: `<otherwiseConform><provisionalConform/><mandatoryConform/></otherwiseConform>`, text: "P, M"},
		{xml: `<optionalConform choice="a"/>`, text: "O.a"},
		{xml: `<optionalConform choice="a" more="true" min="1"/>`, text: "O.a+"},
		{xml: `<optionalConform choice="b" more="true" min="2"/>`, text: "O.b2+"},
		{xml: `<optionalConform choice="a" max="1"/>`, text: "O.a-"},
		{xml: `<optionalConform choice="a" min="1" max="2"/>`, err: "is not handled"},
		{xml: `<optionalConform choice="a" more="true" max="2"/>`, err: "at most"},
		{xml: `<optionalConform choice="a" max="4294967297"/>`, err: "is no number"},
		{xml: `<mandatoryConform><xorTerm/></mandatoryConform>`, err: "<xorTerm> is not handled"},
		{xml: `<mandatoryConform><feature name="A"/><feature name="B"/></mandatoryConform>`, err: "2 expressions"},
		{xml: `<mandatoryConform><orTerm><feature name="A"/></orTerm></mandatoryConform>`, err: "1 expressions"},
		{xml: `<mandatoryConform><greaterTerm><attribute name="A"/><literal value="x"/></greaterTerm></mandatoryConform>`, err: "no number"},
	} {
		n := conformNode(parse(t, "c.xml", tc.xml).Root)
		c, err := conformance(n)
		if tc.err != "" {
			if err == nil || !strings.Contains(err.Error(), tc.err) {
				t.Errorf("%s: %v, want %q", tc.xml, err, tc.err)
			}
			continue
		}
		if err != nil || c.Text != tc.text {
			t.Errorf("%s: %+v, %v, want %q", tc.xml, c, err, tc.text)
		}
	}
}

// TestConformanceNotation holds the tree and the text to the base: the key of a
// tree built here equals the key of the same conformance there.
func TestConformanceNotation(t *testing.T) {
	b, err := preview.DecodeBase(parity.SchemaJSON())
	if err != nil {
		t.Fatal(err)
	}
	texts := map[string]*preview.Conformance{}
	for _, c := range b.Clusters {
		for _, f := range c.Features {
			texts[f.Effective.Conformance.Text] = f.Effective.Conformance
		}
		for _, a := range c.Attributes {
			texts[a.Effective.Conformance.Text] = a.Effective.Conformance
		}
	}
	for xml, text := range map[string]string{
		`<optionalConform choice="a" more="true" min="1"/>`: "O.a+",
		`<optionalConform/>`: "O",
		`<otherwiseConform><provisionalConform/><optionalConform/></otherwiseConform>`: "P, O",
	} {
		c, err := conformance(conformNode(parse(t, "c.xml", xml).Root))
		if err != nil {
			t.Fatal(err)
		}
		if texts[text] == nil {
			t.Errorf("the base has no conformance %q", text)
			continue
		}
		got, _ := conformanceKey(c)
		want, _ := conformanceKey(texts[text])
		if got != want {
			t.Errorf("%s: key %s, the base's is %s", text, got, want)
		}
	}
}

func TestBounds(t *testing.T) {
	number := &preview.Value{Metatype: "integer"}
	for _, tc := range []struct{ attrs, base, want string }{
		{attrs: `min="1" max="9"`, base: ``, want: "1 to 9"},
		{attrs: `max="9"`, base: ``, want: "max 9"},
		{attrs: `min="3"`, base: ``, want: "min 3"},
		{attrs: `min="3" max="3"`, base: ``, want: "3"},
		{attrs: `min="1" max="9"`, base: `{"text":"1 to 9","min":1,"max":9}`},
		{attrs: `min="1" max="9"`, base: `{"text":"1 to 8","min":1,"max":8}`, want: "1 to 9"},
		{attrs: `max="9"`, base: `{"text":"1 to 8","min":1,"max":8}`, want: "1 to 9"},
		{attrs: `max="9"`, base: `{"text":"max 8[max 4]","max":8,"entry":{"text":"max 4","max":4}}`, want: "max 9[max 4]"},
		{attrs: ``, base: `{"text":"max 8","max":8}`},
		{attrs: `min="1" max="9"`, base: `{"text":"desc","desc":true}`},
		{attrs: `max="9"`, base: `{"text":"max limit","max":{"type":"reference","name":"limit"}}`},
		{attrs: `max="9"`, base: `{"text":"min low","min":{"type":"reference","name":"low"}}`},
		{attrs: `max="4611686018427387904"`, base: `{"text":"max 2^62","max":{"type":"^","lhs":2,"rhs":62}}`},
	} {
		n := parse(t, "b.xml", "<item "+tc.attrs+"/>").Root.Kid("item")
		got, err := nodeBounds(n, number).changed(json.RawMessage(tc.base))
		if err != nil || constraintText(got) != tc.want {
			t.Errorf("%s against %s: %s, %v, want %q", tc.attrs, tc.base, got, err, tc.want)
		}
	}
	if b := nodeBounds(parse(t, "b.xml", `<item min="0" max="3"/>`).Root.Kid("item"), &preview.Value{Metatype: "enum"}); b != (bounds{}) {
		t.Error("the bounds of an enum are its values")
	}
}

func TestParseRevisions(t *testing.T) {
	text := "/* Licensed under the Apache License, Version 2.0 */\n" +
		"constexpr A kInteractionModelRevision = 14;\nconstexpr B kDataModelRevision = 22;\nconstexpr C kSpecificationVersion = 0x01070000;\n"
	m, err := parseRevisions([]byte(text), "1.7")
	if err != nil {
		t.Fatal(err)
	}
	if m.SpecificationVersion != 0x01070000 || m.InteractionModelRevision != 14 || m.DataModelRevision != 22 ||
		!strings.HasSuffix(m.Sources["specificationVersion"], revisionsFile+":4") {
		t.Errorf("%+v", m)
	}
	for name, bad := range map[string]string{
		"another version": strings.Replace(text, "0x0107", "0x0108", 1),
		"no notice":       strings.Replace(text, "Apache", "", 1),
		"no constant":     strings.Replace(text, "kDataModelRevision", "k", 1),
		"a wide number":   strings.Replace(text, "= 22", "= 0x80000000", 1),
	} {
		if _, err := parseRevisions([]byte(bad), "1.7"); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}
