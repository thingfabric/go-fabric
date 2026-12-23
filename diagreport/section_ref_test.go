// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package diagreport_test

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/diagreport"
)

// TestSectionRefJSON: a section's reference survives a JSON round trip
// under "ref", and a section without one carries no "ref" key.
func TestSectionRefJSON(t *testing.T) {
	t.Parallel()
	in := diagreport.Section{Source: "loom", Title: "CCU write", Ref: &diagreport.SectionRef{ID: "ccu-0123456789abcdef", Path: "diagnostics/reports/ccu-0123456789abcdef"}}
	b, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"ref":{"id":"ccu-0123456789abcdef","path":"diagnostics/reports/ccu-0123456789abcdef"}`) {
		t.Fatalf("json %s", b)
	}
	var out diagreport.Section
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(in, out) {
		t.Fatalf("round trip %+v, want %+v", out, in)
	}
	b, _ = json.Marshal(diagreport.Section{Source: "loom", Title: "t"})
	if strings.Contains(string(b), "ref") {
		t.Fatalf("a section without a reference: %s", b)
	}
}

// TestRelativePath holds the shape a reference's path must have.
func TestRelativePath(t *testing.T) {
	t.Parallel()
	for p, want := range map[string]bool{
		"diagnostics/reports/ccu-0123": true,
		"reports/r.json":               true,
		"a_b~c":                        true,
		"":                             false,
		"/api/v1/reports/x":            false,
		"https://evil.example/x":       false,
		"//evil.example/x":             false,
		"reports/../secrets":           false,
		"./reports":                    false,
		"reports//x":                   false,
		"reports/x?token=1":            false,
		"reports/x#f":                  false,
		`reports\x`:                    false,
		"reports/x y":                  false,
		strings.Repeat("a", 257):       false,
	} {
		if got := diagreport.RelativePath(p); got != want {
			t.Errorf("RelativePath(%q) = %v, want %v", p, got, want)
		}
	}
}

// TestSectionSanitized: a path that is not relative is dropped, the id
// stays; a reference left empty is removed; the original is not changed.
func TestSectionSanitized(t *testing.T) {
	t.Parallel()
	in := diagreport.Section{Ref: &diagreport.SectionRef{ID: "r1", Path: "https://evil.example/x"}}
	got := in.Sanitized()
	if got.Ref == nil || got.Ref.ID != "r1" || got.Ref.Path != "" || in.Ref.Path != "https://evil.example/x" {
		t.Fatalf("sanitized %+v, original %+v", got.Ref, in.Ref)
	}
	if got := (diagreport.Section{Ref: &diagreport.SectionRef{Path: "/abs"}}).Sanitized(); got.Ref != nil {
		t.Fatalf("an empty reference stays: %+v", got.Ref)
	}
}

// TestPublicSectionRefAndModel: in the public variant a random-looking
// id and the path's words stay, a path segment with a digit is hashed,
// a non-random id is hashed (in the path too, and with the hash the same
// value has elsewhere in the report); model, paramset and
// parameter keep their value while another attribute is hashed as
// before.
func TestPublicSectionRefAndModel(t *testing.T) {
	t.Parallel()
	r := sample()
	r.Sections = []diagreport.Section{
		{Source: "loom", Title: "CCU write", Attrs: []diagreport.Attr{
			{Key: "model", Value: "HmIP-BROLL"},
			{Key: "paramset", Value: "VALUES"},
			{Key: "parameter", Value: "LEVEL"},
			{Key: "device", Value: "0001D3C99C6AB3"},
		}, Ref: &diagreport.SectionRef{ID: "ccu-0123456789abcdef", Path: "diagnostics/reports/ccu-0123456789abcdef"}},
		{Source: "loom", Title: "by serial", Ref: &diagreport.SectionRef{ID: "0001D3C99C6AB3", Path: "devices/0001D3C99C6AB3/reports"}},
		{Source: "loom", Title: "absolute", Ref: &diagreport.SectionRef{ID: "ccu-0123456789abcdef", Path: "https://evil.example/x"}},
	}
	p := r.Public()
	got := p.Sections
	if ref := got[0].Ref; ref == nil || ref.ID != "ccu-0123456789abcdef" || ref.Path != "diagnostics/reports/ccu-0123456789abcdef" {
		t.Fatalf("a random id and its path: %+v", ref)
	}
	want := map[string]string{"model": "HmIP-BROLL", "paramset": "VALUES", "parameter": "LEVEL"}
	for _, a := range got[0].Attrs {
		if w, ok := want[a.Key]; ok && a.Value != w {
			t.Errorf("%s = %q, want %q", a.Key, a.Value, w)
		}
		if a.Key == "device" && a.Value == "0001D3C99C6AB3" {
			t.Errorf("device kept: %q", a.Value)
		}
	}
	ref := got[1].Ref
	if ref == nil || ref.ID == "0001D3C99C6AB3" || ref.ID == "" {
		t.Fatalf("a serial as id: %+v", ref)
	}
	if ref.Path != "devices/"+ref.ID+"/reports" {
		t.Fatalf("the id in the path: %q (id %q)", ref.Path, ref.ID)
	}
	if ref := got[2].Ref; ref == nil || ref.Path != "" {
		t.Fatalf("an absolute path: %+v", ref)
	}
	b, _ := p.JSON(diagreport.Public)
	for _, out := range []string{string(b), r.Markdown(diagreport.Public)} {
		if strings.Contains(out, "0001D3C99C6AB3") || strings.Contains(out, "evil.example") {
			t.Errorf("the public variant holds an identifier: %s", out)
		}
	}
	if r.Sections[1].Ref.ID != "0001D3C99C6AB3" {
		t.Fatalf("Public changed the full report: %+v", r.Sections[1].Ref)
	}
}

// TestPublicSectionRefKeepsAPIVersion: a path segment that names an API
// version ("v" and one to three digits) stays in the public variant; one
// that only starts like one is hashed as any segment with a digit
// (issue 810).
func TestPublicSectionRefKeepsAPIVersion(t *testing.T) {
	t.Parallel()
	r := sample()
	const id = "ccu-0123456789abcdef"
	r.Sections = []diagreport.Section{
		{Source: "loom", Title: "v1", Ref: &diagreport.SectionRef{ID: id, Path: "api/v1/diagnostic-reports/" + id}},
		{Source: "loom", Title: "v123", Ref: &diagreport.SectionRef{ID: id, Path: "api/v123/x"}},
		{Source: "loom", Title: "v1234", Ref: &diagreport.SectionRef{ID: id, Path: "api/v1234/x"}},
		{Source: "loom", Title: "v1a", Ref: &diagreport.SectionRef{ID: id, Path: "api/v1a/x"}},
		{Source: "loom", Title: "V1", Ref: &diagreport.SectionRef{ID: id, Path: "api/V1/x"}},
	}
	got := r.Public().Sections
	for i, want := range []string{"api/v1/diagnostic-reports/" + id, "api/v123/x"} {
		if ref := got[i].Ref; ref == nil || ref.Path != want {
			t.Errorf("section %d: path %+v, want %q", i, ref, want)
		}
	}
	for i, seg := range map[int]string{2: "v1234", 3: "v1a", 4: "V1"} {
		ref := got[i].Ref
		if ref == nil || strings.Contains(ref.Path, seg) || !strings.HasPrefix(ref.Path, "api/") || !strings.HasSuffix(ref.Path, "/x") {
			t.Errorf("section %d: %q kept or the path lost: %+v", i, seg, ref)
		}
	}
}
