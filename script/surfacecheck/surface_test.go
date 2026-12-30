// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"maps"
	"os"
	"regexp"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/surface"
)

// readSnapshot is a committed snapshot, parsed and as its two files.
func readSnapshot(t *testing.T, s snapshot) (rep surface.Report, md []byte) {
	t.Helper()
	raw, err := os.ReadFile(s.surfaceFile())
	if err != nil {
		t.Fatal(err)
	}
	if md, err = os.ReadFile(s.summaryFile()); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &rep); err != nil {
		t.Fatal(err)
	}
	return rep, md
}

// TestCommittedSnapshot: per version the committed surface parses, is of that
// version, the digest the summary states is its effective surface's, the
// summary is what the report renders to, and the surface does not differ from
// itself. No ratchet constant: the snapshot is the ratchet (make
// surface-check).
func TestCommittedSnapshot(t *testing.T) {
	for _, s := range snapshots {
		t.Run(string(s.version), func(t *testing.T) {
			rep, md := readSnapshot(t, s)
			if rep.Version != s.version {
				t.Fatalf("%s is a surface at Matter %s", s.surfaceFile(), rep.Version)
			}
			m := regexp.MustCompile("\\| " + regexp.QuoteMeta(digestLabel) + " \\| `([0-9a-f]{64})` \\|").FindSubmatch(md)
			if m == nil {
				t.Fatalf("%s states no effective surface digest", s.summaryFile())
			}
			digest := rep.Effective.Digest()
			if got := hex.EncodeToString(digest[:]); got != string(m[1]) {
				t.Fatalf("summary digest %s, %s's %s: regenerate with make surface", m[1], s.surfaceFile(), got)
			}
			if !bytes.Equal(s.summary(rep), md) {
				t.Fatalf("%s is not what %s renders to: regenerate with make surface", s.summaryFile(), s.surfaceFile())
			}
			if d := surface.Diff(rep.Effective, rep.Effective); len(d) != 0 {
				t.Fatalf("the surface differs from itself: %v", d)
			}
			if len(rep.Effective.Endpoints) == 0 || len(rep.Effective.Root.Clusters) == 0 {
				t.Fatal("the snapshot holds no surface")
			}
		})
	}
}

// TestEveryVersionHasASnapshot: a version the module serves is not left
// without one.
func TestEveryVersionHasASnapshot(t *testing.T) {
	same := func(s snapshot, v surface.VersionInfo) bool { return s.version == v.Version }
	if !slices.EqualFunc(snapshots, surface.Versions(), same) {
		t.Errorf("snapshots %v, the module serves %v", snapshots, surface.Versions())
	}
}

// TestVersionsServeTheSameEndpoints: the daemon has the same devices at every
// version, each endpoint with the same device types, and no version withholds
// more than features of the clusters they serve.
func TestVersionsServeTheSameEndpoints(t *testing.T) {
	types := func(rep surface.Report) map[string][]datatype.DeviceTypeID {
		out := map[string][]datatype.DeviceTypeID{}
		for _, ep := range append([]surface.Endpoint{rep.Effective.Root}, rep.Effective.Endpoints...) {
			ids := []datatype.DeviceTypeID{}
			for _, dt := range ep.DeviceTypes {
				ids = append(ids, dt.ID)
			}
			out[ep.Key] = ids
		}
		return out
	}
	first, _ := readSnapshot(t, snapshots[0])
	want := types(first)
	for _, s := range snapshots {
		rep, _ := readSnapshot(t, s)
		if got := types(rep); !maps.EqualFunc(got, want, slices.Equal) {
			t.Errorf("Matter %s serves the endpoints %v, Matter %s %v", s.version, got, snapshots[0].version, want)
		}
		for _, el := range rep.Withheld {
			if el.Kind != surface.KindFeature {
				t.Errorf("Matter %s withholds %s", s.version, el)
			}
		}
	}
}
