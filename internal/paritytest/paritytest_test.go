// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package paritytest

import (
	"encoding/json"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/schema"
)

func TestConformance(t *testing.T) {
	t.Parallel()
	names := map[string]bool{"SPD": true, "Pause": true}
	cases := []struct {
		expr              string
		required, allowed bool
	}{
		{"M", true, true},
		{"O", false, true},
		{"X", false, false},
		{"D", false, false},
		{"SPD", true, true},
		{"[SPD]", false, true},
		{"AUTO", false, false},
		{"AUTO, [SPD]", false, true},
		{"PRSCONST, [AUTO]", false, false},
		{"Pause, O", true, true},
		{"Start, O", false, true},
		{"Pause | Stop | Start | Resume", true, true},
		{"Stop | Start", false, false},
		{"O.a+", false, true},
		{"SPD.a+", true, true},
		{"[Rev >= v2]", false, true},
		{"", false, false},
	}
	for _, tc := range cases {
		if r, a := Conformance(t, tc.expr, names); r != tc.required || a != tc.allowed {
			t.Errorf("Conformance(%q) = (%v, %v), want (%v, %v)", tc.expr, r, a, tc.required, tc.allowed)
		}
	}
}

// TestCustomSnapshots: the clusters outside the Matter model and what is added
// to the standard ones are read from the snapshot a host names.
func TestCustomSnapshots(t *testing.T) {
	t.Parallel()
	const path = "../../script/clustergen/testdata/host/custom.json"
	if c := CustomClusterSnapshot(t, path, 0xFFF1_FC20); c.Name != "AcmeLampCluster" || len(c.Attributes) != 3 {
		t.Errorf("0xFFF1FC20 = %+v", c)
	}
	if c := CustomExtensionSnapshot(t, path, 0x0006); c.Name != "OnOff" || c.Revision != 0 || len(c.Attributes) != 1 {
		t.Errorf("the extension of 0x0006 = %+v", c)
	}
}

func TestClusterSnapshot(t *testing.T) {
	t.Parallel()
	c := ClusterSnapshot(t, 0x0060)
	if c.Name != "OperationalState" || c.Revision == 0 {
		t.Fatalf("0x0060 = %+v", c)
	}
	if a := c.Attribute(t, "CountdownTime"); a.ID != 0x0002 || a.Quality != "X Q" {
		t.Errorf("CountdownTime = %+v", a)
	}
	if cmd := c.Command(t, "Resume"); cmd.Conformance != "Pause, O" || cmd.Response != "OperationalCommandResponse" {
		t.Errorf("Resume = %+v", cmd)
	}
	if e := c.Event(t, "OperationalError"); e.Priority != "critical" {
		t.Errorf("OperationalError = %+v", e)
	}
	if f := ClusterSnapshot(t, 0x0054).Features; len(f) == 0 {
		t.Error("RvcRunMode carries no features")
	}
}

// fatalRecorder records Fatalf instead of stopping the test.
type fatalRecorder struct {
	testing.TB
	failed bool
}

func (r *fatalRecorder) Helper()               {}
func (r *fatalRecorder) Fatalf(string, ...any) { r.failed = true }
func (r *fatalRecorder) Fatal(...any)          { r.failed = true }

func TestLookupsFailOnUnknownNames(t *testing.T) {
	t.Parallel()
	c := ClusterSnapshot(t, 0x0060)
	for name, lookup := range map[string]func(testing.TB){
		"attribute": func(tb testing.TB) { tb.Helper(); c.Attribute(tb, "Nope") },
		"command":   func(tb testing.TB) { tb.Helper(); c.Command(tb, "Nope") },
		"event":     func(tb testing.TB) { tb.Helper(); c.Event(tb, "Nope") },
		"cluster":   func(tb testing.TB) { tb.Helper(); ClusterSnapshot(tb, 0xFFFF_0000) },
		"file":      func(tb testing.TB) { tb.Helper(); readFile(tb, filepath.Join(t.TempDir(), "none.json")) },
	} {
		rec := &fatalRecorder{TB: t}
		lookup(rec)
		if !rec.failed {
			t.Errorf("unknown %s did not fail", name)
		}
	}
}

// TestConformanceFailsOnUnmodelledForms: a negation, a conjunction, a group
// or a comparison fails the caller instead of reading as "not allowed".
func TestConformanceFailsOnUnmodelledForms(t *testing.T) {
	t.Parallel()
	for _, expr := range []string{"!OFFONLY", "[MS & !AS]", "(LT | DF)", "O, MaxPresets > 0", "[!LT]"} {
		rec := &fatalRecorder{TB: t}
		Conformance(rec, expr, map[string]bool{"OFFONLY": true, "MS": true})
		if !rec.failed {
			t.Errorf("Conformance(%q) did not fail", expr)
		}
	}
}

// TestConformanceChoiceAndRevisionForms: a bracketed term with a choice
// suffix is the optional term it brackets; a revision term is held to
// the "Rev >= vN" form — inside a conjunction or as another comparison
// it is an unmodelled form, not "allowed".
func TestConformanceChoiceAndRevisionForms(t *testing.T) {
	t.Parallel()
	if req, allowed := Conformance(t, "[ICTL].b+", map[string]bool{"ICTL": true}); req || !allowed {
		t.Errorf("[ICTL].b+ with ICTL: required %v allowed %v, want optional", req, allowed)
	}
	if req, allowed := Conformance(t, "[ICTL].b+", nil); req || allowed {
		t.Errorf("[ICTL].b+ without ICTL: required %v allowed %v, want not allowed", req, allowed)
	}
	if req, allowed := Conformance(t, "Rev >= v2", nil); req || !allowed {
		t.Errorf("Rev >= v2: required %v allowed %v, want optional", req, allowed)
	}
	for _, expr := range []string{"P, [Rev >= v2 & ICTL & !ImageRotation].b+", "Rev < v2", "[Rev > v1]"} {
		rec := &fatalRecorder{TB: t}
		Conformance(rec, expr, map[string]bool{"ICTL": true})
		if !rec.failed {
			t.Errorf("Conformance(%q) did not fail", expr)
		}
	}
}

// TestUint32s: a typed id list compares with the snapshot's plain ids
// element by element; an empty list is empty, not nil.
func TestUint32s(t *testing.T) {
	t.Parallel()
	if got := Uint32s([]datatype.AttributeID{0, 0xFFFB}); !slices.Equal(got, []uint32{0, 0xFFFB}) {
		t.Errorf("Uint32s = %v", got)
	}
	if got := Uint32s([]datatype.CommandID(nil)); got == nil || len(got) != 0 {
		t.Errorf("Uint32s(nil) = %#v, want an empty list", got)
	}
}

// TestClusterSnapshotAt: the snapshot of a version is the one its definitions
// are generated from.
func TestClusterSnapshotAt(t *testing.T) {
	t.Parallel()
	const onOff = 0x0006
	if got, want := ClusterSnapshotAt(t, versiontest.Profile(), onOff), ClusterSnapshot(t, onOff); got.ID != onOff || !reflect.DeepEqual(got, want) {
		t.Errorf("the snapshot of Matter %s states %+v, want %+v", versiontest.Current, got, want)
	}
	next := ClusterSnapshotAt(t, versiontest.NextProfile(), onOff)
	if got, want := next.Revision, ClusterSnapshot(t, onOff).Revision; got <= want {
		t.Errorf("Matter %s has OnOff at revision %d, Matter %s at %d", versiontest.Next, got, versiontest.Current, want)
	}
	var s struct {
		Matter struct {
			Revision string `json:"revision"`
		} `json:"matter"`
	}
	for _, p := range []*schema.VersionProfile{versiontest.Profile(), versiontest.NextProfile()} {
		if err := json.Unmarshal(SnapshotAt(t, p), &s); err != nil || s.Matter.Revision != string(p.Level()) {
			t.Errorf("the snapshot of Matter %s states revision %q (%v), want %s", p.Line(), s.Matter.Revision, err, p.Level())
		}
	}
	rec := &fatalRecorder{TB: t}
	clusterSnapshotAt(rec, "0.1", onOff)
	if !rec.failed {
		t.Error("a line without a snapshot did not fail")
	}
}
