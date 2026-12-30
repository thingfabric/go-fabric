// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package surface_test

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/surface"
)

var updateGolden = flag.Bool("update", false, "rewrite surface/testdata/report.golden.json")

const goldenPath = "testdata/report.golden.json"

// goldenReport has every reason code, a level set by profiles and a
// change of every state: the JSON form of each, held in
// testdata/report.golden.json. A host's page reads this form
// (go-fabric-ui's /node/surface passes it through), so a change of it is
// a change of what the host parses.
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
		Policies:     digest,
		Version:      surface.Matter16,
		VersionState: surface.VersionComplete,
		Level:        "1.4.2",
		LevelOrigin:  surface.LevelOrigin{Kind: surface.LevelOriginProfiles, Profiles: []string{"a", "b"}},
		Profiles:     []string{"a", "b"},
		Effective:    surface.Surface{},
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
			{Element: dt, Policy: "level", Verdict: surface.Keep, Reason: surface.Reason{Code: surface.ReasonMandatoryAtPin, Overruled: surface.ReasonAbsentAtLevel, Detail: "1.4.2"}},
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
// back to the same report: one structured form, no display text. `go test ./surface -run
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
// level origin, rendered from the codes the report's "reason" and
// "level_origin" carry.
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
		{surface.Reason{Code: surface.ReasonSurfaceChangeSignal}, "kept: surface-change signal"},
		{surface.Reason{Code: surface.ReasonServerInternal}, "kept: server-internal, not level-controlled"},
		{surface.Reason{Code: surface.ReasonProfileRemove, Detail: "a: r (s)"}, "removed by profile a: r (s)"},
		{surface.Reason{Code: surface.ReasonProfileWarn, Detail: "warning (Reported) profile a: r (s)"}, "warning (Reported) profile a: r (s)"},
		{surface.Reason{Code: surface.ReasonAbsentAtVersion, Detail: "1.6"}, "not in Matter 1.6"},
		{surface.Reason{Code: surface.ReasonWithheldAtVersion, Detail: "no port"}, "withheld: no port"},
		{surface.Reason{Code: surface.ReasonMandatoryAtPin, Overruled: surface.ReasonAbsentAtLevel, Detail: "1.4"}, "kept: mandatory at pin (absent at level 1.4)"},
		{surface.Reason{Code: surface.ReasonMandatoryAtPin, Overruled: surface.ReasonCustom, Detail: "x"}, "kept: mandatory at pin (x)"},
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
		{surface.LevelOrigin{Kind: surface.LevelOriginProfiles}, "profile"},
	} {
		if got := tc.o.String(); got != tc.want {
			t.Errorf("%v: %q, want %q", tc.o, got, tc.want)
		}
	}
}

// TestReportJSONRejects: [surface.Report.UnmarshalJSON] reads only the
// form [surface.Report.MarshalJSON] writes. A report in the earlier text form
// fails with an error that names it, and so do a missing object, an unknown
// code, kind or list, and fields that contradict each other.
func TestReportJSONRejects(t *testing.T) {
	good, err := json.Marshal(goldenReport())
	if err != nil {
		t.Fatal(err)
	}
	// legacy is a report in the text form UnmarshalJSON refuses.
	legacy := `{"assembled":false,"changed":[{"after":"` + strings.Repeat("00", 32) + `","at":"2026-12-10T12:00:00Z","before":"` + strings.Repeat("00", 32) + `",` +
		`"changes":[{"after":"revision 3","before":"","cluster":"0x00000006","endpoint":"light","id":"0x00000006","kind":"cluster"}],"endpoint":"light"}],` +
		`"decisions":[{"cluster":"0x00000006","endpoint":"light","id":"0x00000001","kind":"feature","mandatory":false,"origin":"host-declared","policy":"level","reason":"absent at level 1.4","reference":"","verdict":"remove"}],` +
		`"effective":{"endpoints":[],"root":{"clusters":[],"deviceTypes":[],"key":""}},"extensions":[],"level":"1.4","level_origin":"explicit",` +
		`"policies":"` + strings.Repeat("00", 32) + `","profiles":[],"withheld":[]}`
	for _, tc := range []struct {
		name, json, want string
	}{
		{"legacy report", legacy, "report written before the text encoding was replaced"},
		{"legacy reason", replace(t, good, `"reason":{"code":"custom","detail":"flagged"}`, `"reason":"flagged"`), `before the text encoding was replaced: "reason" is text`},
		{"legacy level origin", replace(t, good, `"level_origin":{"kind":"profile","profiles":["a","b"]}`, `"level_origin":"profile a, b"`), `before the text encoding was replaced: "level_origin" is text`},
		{"legacy side", replace(t, good, `"before":{"present":true,"revisions":[6]}`, `"before":"revision 6"`), `before the text encoding was replaced: "before/after" is text`},
		{"no reason", replace(t, good, `"reason":{"code":"custom","detail":"flagged"},`, ``), `has no "reason"`},
		{"no level origin", replace(t, good, `"level_origin":{"kind":"profile","profiles":["a","b"]},`, ``), `has no "level_origin"`},
		{"no side", replace(t, good, `"before":{"present":true,"revisions":[6]},`, ``), `has no "before"`},
		{"no after", replace(t, good, `"after":{"present":true},"before":{"present":false},"cluster":"0x00000006","endpoint":"light","id":"0x00000002"`, `"before":{"present":false},"cluster":"0x00000006","endpoint":"light","id":"0x00000002"`), `has no "after"`},
		{"number reason", replace(t, good, `"reason":{"code":"custom","detail":"flagged"}`, `"reason":1`), `"reason" is 1, not an object`},
		{"bad digest", replace(t, good, `"policies":"000102`, `"policies":"zz0102`), `is no SHA-256 digest`},
		{"null reason", replace(t, good, `"reason":{"code":"custom","detail":"flagged"}`, `"reason":null`), `has no "reason"`},
		{"unknown code", replace(t, good, `"code":"custom"`, `"code":"invented"`), `unknown surface.ReasonCode "invented"`},
		{"unknown overruled", replace(t, good, `"overruled":"absent-at-level"`, `"overruled":"invented"`), `unknown surface.ReasonCode "invented"`},
		{"unknown kind", replace(t, good, `"kind":"profile"`, `"kind":"invented"`), `unknown surface.LevelOriginKind "invented"`},
		{"unknown list", replace(t, good, `"list":"accepted"`, `"list":"invented"`), `unknown surface.CommandList "invented"`},
		{"overruled elsewhere", replace(t, good, `"code":"custom","detail":"flagged"`, `"code":"custom","detail":"flagged","overruled":"custom"`), `only "mandatory-at-pin" does`},
		{"detail without code", replace(t, good, `"code":"custom","detail":"flagged"`, `"detail":"flagged"`), `detail "flagged" and no code`},
		{"profile without profiles", replace(t, good, `{"kind":"profile","profiles":["a","b"]}`, `{"kind":"profile"}`), `kind "profile" has 0 profiles`},
		{"pin with profiles", replace(t, good, `{"kind":"profile","profiles":["a","b"]}`, `{"kind":"pin","profiles":["a"]}`), `kind "pin" has 1 profiles`},
		{"explicit with profiles", replace(t, good, `{"kind":"profile","profiles":["a","b"]}`, `{"kind":"explicit","profiles":["a"]}`), `kind "explicit" has 1 profiles`},
	} {
		var r surface.Report
		err := json.Unmarshal([]byte(tc.json), &r)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want an error with %q", tc.name, err, tc.want)
		}
	}
}

// replace returns b with old, which occurs once, replaced by repl.
func replace(t *testing.T, b []byte, old, repl string) string {
	t.Helper()
	if n := strings.Count(string(b), old); n != 1 {
		t.Fatalf("%q occurs %d times in %s", old, n, b)
	}
	return strings.Replace(string(b), old, repl, 1)
}

// TestChangeText: the display text of each side, rendered from its
// [surface.State] by [surface.Change.String].
func TestChangeText(t *testing.T) {
	changes := goldenReport().Changed[0].Changes
	got := make([]string, 0, len(changes))
	for _, ch := range changes {
		got = append(got, ch.String())
	}
	want := []string{
		`device type 0x0100 on endpoint "light": "revision 3" → "revision 3, revision 2"`,
		`device type 0x0013 on endpoint "light": "position 1" → "position 0"`,
		`cluster 0x0006 on endpoint "light": "revision 6" → ""`,
		`feature 0x2 of cluster 0x0006 on endpoint "light": "" → "set"`,
		`attribute 0x4001 of cluster 0x0006 on endpoint "light": "" → "served"`,
		`command 0x0002 of cluster 0x0006 on endpoint "light": "accepted" → ""`,
		`command 0x0005 of cluster 0x0006 on endpoint "light": "" → "generated"`,
		`event 0x0001 of cluster 0x0006 on endpoint "light": "served" → ""`,
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}
