// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package surface_test

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/schema"
	"thingfabric.dev/go-fabric/surface"
)

// TestVersions: the served versions are 1.6, complete, at its newest patch, and
// 1.7, a preview; a version a test added resolves and is not among them.
func TestVersions(t *testing.T) {
	t.Parallel()
	preview := versiontest.Preview()
	got := surface.Versions()
	want := []surface.VersionInfo{
		{Version: surface.Matter16, State: surface.VersionComplete, Level: "1.6.1"},
		{Version: surface.Matter17, State: surface.VersionPreview, Level: "1.7"},
	}
	if !slices.Equal(got, want) {
		t.Errorf("Versions() = %+v, want %+v", got, want)
	}
	p, err := surface.Version(versiontest.PreviewLine).Profile()
	if err != nil || p != preview {
		t.Errorf("the test preview resolves to %v, %v", p, err)
	}
}

// TestPoliciesVersion: policies without a version, or with one the module
// does not serve, are refused with the served ones and their state in the
// text; a level may not pass the version's newest patch; the version is part
// of the digest.
func TestPoliciesVersion(t *testing.T) {
	t.Parallel()
	versiontest.Preview()
	for name, tc := range map[string]struct {
		p    surface.Policies
		want error
	}{
		"none":                        {surface.Policies{}, surface.ErrNoVersion},
		"a level alone":               {surface.Policies{Level: "1.6.1"}, surface.ErrNoVersion},
		"one never served":            {surface.Policies{Version: "1.5"}, surface.ErrUnsupportedVersion},
		"a patch for a line":          {surface.Policies{Version: "1.6.1"}, surface.ErrUnsupportedVersion},
		"a level above the version":   {surface.Policies{Version: surface.Matter16, Level: "1.7"}, surface.ErrLevelAboveVersion},
		"1.7, a preview":              {surface.Policies{Version: surface.Matter17}, nil},
		"1.6":                         {surface.Policies{Version: surface.Matter16}, nil},
		"1.6 at its newest patch":     {surface.Policies{Version: surface.Matter16, Level: "1.6.1"}, nil},
		"1.6 at an earlier level":     {surface.Policies{Version: surface.Matter16, Level: "1.4.2"}, nil},
		"another version, same level": {surface.Policies{Version: versiontest.PreviewLine, Level: "1.4.2"}, nil},
	} {
		err := tc.p.Validate()
		if !errors.Is(err, tc.want) || (err == nil) != (tc.want == nil) {
			t.Errorf("%s: %v, want %v", name, err, tc.want)
		}
		if (errors.Is(err, surface.ErrNoVersion) || errors.Is(err, surface.ErrUnsupportedVersion)) &&
			(!strings.Contains(err.Error(), "1.6 (complete), 1.7 (preview)") || strings.Contains(err.Error(), versiontest.PreviewLine)) {
			t.Errorf("%s: %q does not list the served versions", name, err)
		}
	}
	a := surface.Policies{Version: surface.Matter16, Level: "1.4.2"}
	b := surface.Policies{Version: versiontest.PreviewLine, Level: "1.4.2"}
	if a.Digest() == b.Digest() {
		t.Error("two versions at one level have one digest")
	}
}

// TestVersionStateText: the states' texts round-trip through JSON, and a
// state that is none of them does not encode as one.
func TestVersionStateText(t *testing.T) {
	t.Parallel()
	for s, want := range map[surface.VersionState]string{surface.VersionComplete: "complete", surface.VersionPreview: "preview"} {
		b, err := json.Marshal(s)
		if err != nil || string(b) != `"`+want+`"` || s.String() != want {
			t.Errorf("%d encodes as %s, %v (String %q), want %q", s, b, err, s, want)
		}
		var back surface.VersionState
		if err := json.Unmarshal(b, &back); err != nil || back != s {
			t.Errorf("%s decodes as %v, %v", b, back, err)
		}
	}
	var s surface.VersionState
	if err := json.Unmarshal([]byte(`"finished"`), &s); err == nil {
		t.Error("an unknown state decodes")
	}
}

// TestVersionProfilesAreTheSchemas: a served version's profile is the
// schema's, at the level the module implements.
func TestVersionProfilesAreTheSchemas(t *testing.T) {
	t.Parallel()
	for v, line := range map[surface.Version]string{surface.Matter16: "1.6", surface.Matter17: "1.7"} {
		want, ok := schema.VersionProfileOf(line)
		if p, err := v.Profile(); err != nil || !ok || p != want {
			t.Errorf("%s resolves to %v, %v; want the schema's profile of %s", v, p, err, line)
		}
	}
}

// TestAbsentAtVersion: an element the version does not have is removed, a
// device type kept, since it withholds its endpoint; both name the version.
func TestAbsentAtVersion(t *testing.T) {
	t.Parallel()
	for kind, verdict := range map[surface.Kind]surface.Verdict{surface.KindCluster: surface.Remove, surface.KindDeviceType: surface.Keep} {
		el := surface.Element{Endpoint: "lamp", Kind: kind, ID: 0x63}
		d := surface.AbsentAtVersion(el, surface.Matter16)
		if d.Element != el || d.Verdict != verdict || d.Policy != "version" || d.Reason.Code != surface.ReasonAbsentAtVersion || d.Reason.Detail != "1.6" {
			t.Errorf("%v: %+v", kind, d)
		}
	}
}
