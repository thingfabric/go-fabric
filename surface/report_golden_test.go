// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package surface_test

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"reflect"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/surface"
)

var updateGolden = flag.Bool("update", false, "rewrite surface/testdata/report.golden.json")

const goldenPath = "testdata/report.golden.json"

// goldenReport has every reason code, a level set by profiles and a
// change of every state: the JSON form of each, held in
// testdata/report.golden.json (review finding #127). A host's page reads
// this form (go-fabric-ui's /node/surface passes it through), so a change
// of it is a change of what the host parses.
func goldenReport() surface.Report {
	feature := surface.Element{Endpoint: "light", Cluster: 6, Kind: surface.KindFeature, ID: 0x1, Provenance: surface.ProvenanceHostDeclared}
	attr := surface.Element{Endpoint: "light", Cluster: 6, Kind: surface.KindAttribute, ID: 0x4000, Provenance: surface.ProvenanceHostDeclared}
	dt := surface.Element{Endpoint: "light", Kind: surface.KindDeviceType, ID: 0x0100, Provenance: surface.ProvenanceDeviceType, Mandatory: true}
	ahead := surface.Element{Endpoint: "light", Cluster: 0x0201, Kind: surface.KindFeature, ID: 0x80, Provenance: surface.ProvenanceHostDeclared, Reference: surface.Reference{Ahead: "BD-X"}}
	var digest [32]byte
	for i := range digest {
		digest[i] = byte(i)
	}
	return surface.Report{
		Policies:    digest,
		Level:       "1.4.2",
		LevelOrigin: surface.LevelOrigin{Kind: surface.LevelOriginProfiles, Profiles: []string{"a", "b"}},
		Profiles:    []string{"a", "b"},
		Effective:   surface.Surface{},
		Decisions: []surface.Decision{
			{Element: dt},
			{Element: ahead, Policy: "reference", Verdict: surface.Refuse, Reason: surface.Reason{Code: surface.ReasonExtensionNotEnabled, Detail: "BD-X"}},
			{Element: feature, Policy: "level", Verdict: surface.Remove, Reason: surface.Reason{Code: surface.ReasonAbsentAtLevel, Detail: "1.4.2"}},
			{Element: dt, Policy: "level", Verdict: surface.Keep, Reason: surface.Reason{Code: surface.ReasonWithheld, Detail: "1.4.2"}},
			{Element: feature, Policy: "level", Verdict: surface.Keep, Reason: surface.Reason{Code: surface.ReasonFeatureSetInvalid}},
			{Element: attr, Policy: "level", Verdict: surface.Keep, Reason: surface.Reason{Code: surface.ReasonSurfaceChangeSignal}},
			{Element: attr, Policy: "level", Verdict: surface.Keep, Reason: surface.Reason{Code: surface.ReasonServerInternal}},
			{Element: attr, Policy: "profile:a", Verdict: surface.Remove, Reason: surface.Reason{Code: surface.ReasonProfileRemove, Detail: "a: r1 (s1)"}},
			{Element: attr, Policy: "profile:b", Verdict: surface.Warn, Reason: surface.Reason{Code: surface.ReasonProfileWarn, Detail: "warning (Reported) profile b: r2 (s2)"}},
			{Element: dt, Policy: "level", Verdict: surface.Keep, Reason: surface.Reason{Code: surface.ReasonMandatoryAtPin, Detail: "absent at level 1.4.2"}},
			{Element: attr, Policy: "host", Verdict: surface.Warn, Reason: surface.Reason{Code: surface.ReasonCustom, Detail: "flagged"}},
		},
		Changed: []surface.SurfaceChange{{
			Endpoint: "light", Before: digest, After: digest, At: time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC),
			Changes: []surface.Change{
				{Endpoint: "light", Kind: surface.KindDeviceType, ID: 0x0100, Before: surface.State{Present: true, Revisions: []uint16{3}}, After: surface.State{Present: true, Revisions: []uint16{3, 2}}},
				{Endpoint: "light", Kind: surface.KindDeviceType, ID: 0x0013, Before: surface.State{Present: true, Positions: []int{1}}, After: surface.State{Present: true, Positions: []int{0}}},
				{Endpoint: "light", Cluster: 6, Kind: surface.KindCluster, ID: 6, Before: surface.State{Present: true, Revisions: []uint16{6}}},
				{Endpoint: "light", Cluster: 6, Kind: surface.KindFeature, ID: 0x2, After: surface.State{Present: true}},
				{Endpoint: "light", Cluster: 6, Kind: surface.KindAttribute, ID: 0x4001, After: surface.State{Present: true}},
				{Endpoint: "light", Cluster: 6, Kind: surface.KindCommand, ID: 2, Before: surface.State{Present: true, List: surface.ListAccepted}},
				{Endpoint: "light", Cluster: 6, Kind: surface.KindCommand, ID: 5, After: surface.State{Present: true, List: surface.ListGenerated}},
				{Endpoint: "light", Cluster: 6, Kind: surface.KindEvent, ID: 1, Before: surface.State{Present: true}},
			},
		}},
	}
}

// TestReportJSONGolden holds the report's JSON form, and that it reads
// back to the same report: the structured fields carry it, the text
// fields beside them are for display. `go test ./surface -run
// TestReportJSONGolden -update` rewrites the file.
func TestReportJSONGolden(t *testing.T) {
	r := goldenReport()
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	b = append(b, '\n')
	if *updateGolden {
		if err := os.WriteFile(goldenPath, b, 0o644); err != nil { //nolint:gosec // G306: a committed test fixture
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(goldenPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(b, want) {
		t.Errorf("the report's JSON differs from %s; run go test ./surface -run TestReportJSONGolden -update and read the diff:\n%s", goldenPath, b)
	}
	var back surface.Report
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(back.Decisions, r.Decisions) || !reflect.DeepEqual(back.Changed, r.Changed) ||
		!reflect.DeepEqual(back.LevelOrigin, r.LevelOrigin) {
		t.Fatalf("round trip:\n got %+v\n%+v\n%+v", back.Decisions, back.Changed, back.LevelOrigin)
	}
}

// TestReasonAndLevelOriginText: the display text of each reason code and
// level origin, as the report's "reason" and "level_origin" carry it.
func TestReasonAndLevelOriginText(t *testing.T) {
	for _, tc := range []struct {
		r    surface.Reason
		want string
	}{
		{surface.Reason{}, ""},
		{surface.Reason{Code: surface.ReasonCustom, Detail: "x"}, "x"},
		{surface.Reason{Code: surface.ReasonExtensionNotEnabled, Detail: "BD-X"}, "ahead-of-matter.js row BD-X is not enabled (surface.Policies.Extensions)"},
		{surface.Reason{Code: surface.ReasonAbsentAtLevel, Detail: "1.4"}, "absent at level 1.4"},
		{surface.Reason{Code: surface.ReasonWithheld, Detail: "1.4"}, "withheld: absent at level 1.4"},
		{surface.Reason{Code: surface.ReasonFeatureSetInvalid}, "kept: feature selection invalid at pin without it"},
		{surface.Reason{Code: surface.ReasonSurfaceChangeSignal}, "kept: surface-change signal (concept v11 D.9)"},
		{surface.Reason{Code: surface.ReasonServerInternal}, "kept: server-internal, not level-controlled"},
		{surface.Reason{Code: surface.ReasonProfileRemove, Detail: "a: r (s)"}, "removed by profile a: r (s)"},
		{surface.Reason{Code: surface.ReasonProfileWarn, Detail: "warning (Reported) profile a: r (s)"}, "warning (Reported) profile a: r (s)"},
		{surface.Reason{Code: surface.ReasonMandatoryAtPin, Detail: "absent at level 1.4"}, "kept: mandatory at pin (absent at level 1.4)"},
	} {
		if got := tc.r.String(); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.r.Code, got, tc.want)
		}
	}
	for _, tc := range []struct {
		o    surface.LevelOrigin
		want string
	}{
		{surface.LevelOrigin{}, "pin"},
		{surface.LevelOrigin{Kind: surface.LevelOriginExplicit}, "explicit"},
		{surface.LevelOrigin{Kind: surface.LevelOriginProfiles, Profiles: []string{"a", "a2"}}, "profile a, a2"},
	} {
		if got := tc.o.String(); got != tc.want {
			t.Errorf("%v: %q, want %q", tc.o, got, tc.want)
		}
	}
}
