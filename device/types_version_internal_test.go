// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package device

import (
	"errors"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/schema"
	"thingfabric.dev/go-fabric/surface"
)

// TestTypesAreOfTheirVersion: a generated type names the version it was asked
// for, and each version has its own set.
func TestTypesAreOfTheirVersion(t *testing.T) {
	t.Parallel()
	for _, p := range []*schema.VersionProfile{versiontest.Profile(), versiontest.Preview()} {
		for _, ty := range Types(p) {
			if ty.Version != p {
				t.Fatalf("%s is not of Matter %s", ty.Name, p.Line())
			}
		}
		if ty := OnOffLightType(p); ty == nil || ty.Version != p {
			t.Errorf("OnOffLightType of Matter %s: %v", p.Line(), ty)
		}
	}
}

// TestTypesHaveTheVersionsRevisions holds the generated types to the revisions
// the version's profile states for them.
func TestTypesHaveTheVersionsRevisions(t *testing.T) {
	t.Parallel()
	for _, p := range schema.VersionProfiles() {
		types := Types(p)
		if len(types) < 60 {
			t.Errorf("Matter %s has %d device types, want at least 60", p.Line(), len(types))
		}
		for _, ty := range types {
			if want, ok := p.DeviceTypeRevision(ty.ID); !ok || ty.Revision != want {
				t.Errorf("%s is at revision %d, Matter %s has %d (known: %t)", ty.Name, ty.Revision, p.Line(), want, ok)
			}
		}
	}
}

// TestNewRefusesATypeOfAnotherVersion: the type's version is that of the
// policies; another one's, and none, are configuration errors that say so.
func TestNewRefusesATypeOfAnotherVersion(t *testing.T) {
	t.Parallel()
	none := OnOffLightType(versiontest.Profile())
	none.Version = nil
	for want, ty := range map[string]*Type{
		"schema: Matter " + versiontest.Preview().Line(): OnOffLightType(versiontest.Preview()),
		"no Matter version": none,
	} {
		if _, err := New(t.Context(), ty, testOptions("OnOffLight")); !errors.Is(err, ErrConfiguration) || !strings.Contains(err.Error(), want) {
			t.Errorf("New: %v, want ErrConfiguration with %q", err, want)
		}
	}
	if _, err := none.RequiredInitial(); !errors.Is(err, ErrConfiguration) {
		t.Errorf("RequiredInitial of a type without a version: %v", err)
	}
	if rows, err := OnOffLightType(versiontest.Preview()).RequiredInitial(); err != nil || len(rows) != 0 {
		t.Errorf("RequiredInitial at another version: %v, %v", rows, err)
	}
}

// TestATypeTheVersionLacksIsWithheld: the device is there and serves nothing,
// the error is the one of a level's withholding, and the one decision names
// the version.
func TestATypeTheVersionLacksIsWithheld(t *testing.T) {
	t.Parallel()
	ty := *OnOffLightType(versiontest.Preview())
	ty.ID, ty.Name = 0x7FF0, "Gadget"
	opts := testOptions("Gadget")
	d, err := withheldByVersion(&ty, Spec{Type: ty.ID, Options: opts})
	var w *surface.WithheldError
	if d == nil || !errors.Is(err, surface.ErrWithheld) || !errors.As(err, &w) {
		t.Fatalf("withheld device %v, %v", d, err)
	}
	r := d.Surface()
	if len(r.Withheld) != 1 || r.Withheld[0].ID != uint32(ty.ID) || len(w.Elements) != 1 || w.Report.Withheld == nil {
		t.Errorf("withheld %+v, in the error %+v", r.Withheld, w.Elements)
	}
	if len(r.Decisions) != 1 || r.Decisions[0].Reason.Code != surface.ReasonAbsentAtVersion ||
		r.Decisions[0].Reason.String() != "not in Matter "+versiontest.Current {
		t.Errorf("decisions %+v, want the one of the version", r.Decisions)
	}
	if len(d.Servers()) != 0 || len(r.Effective.Endpoints) != 0 {
		t.Error("a withheld device serves something")
	}
	opts.StableKey = nil
	if _, err := withheldByVersion(&ty, Spec{Type: ty.ID, Options: opts}); !errors.Is(err, ErrConfiguration) {
		t.Errorf("without a StableKey: %v", err)
	}
	if _, err := FromSpec(t.Context(), Spec{Type: 0x7FF1, Options: testOptions("x")}); !errors.Is(err, ErrConfiguration) {
		t.Errorf("a type of no version: %v", err)
	}
}
