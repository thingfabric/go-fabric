// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package schema_test

import (
	"encoding/json"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versionseam"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/parity"
	"thingfabric.dev/go-fabric/schema"
)

// TestNewestVersionProfileIsTheSnapshots: the newest served version states
// what parity/schema.json, the extract at the pin, says of itself: the three
// revisions and the revision of every cluster and device type.
func TestTheCompleteVersionProfileIsTheSnapshots(t *testing.T) {
	t.Parallel()
	type entry struct {
		ID       uint32 `json:"id"`
		Revision uint16 `json:"revision"`
	}
	var snap struct {
		Matter struct {
			Revision                 schema.Level                      `json:"revision"`
			SpecificationVersion     uint32                            `json:"specificationVersion"`
			DataModelRevision        uint16                            `json:"dataModelRevision"`
			InteractionModelRevision datatype.InteractionModelRevision `json:"interactionModelRevision"`
		} `json:"matter"`
		Clusters    []entry `json:"clusters"`
		DeviceTypes []entry `json:"deviceTypes"`
	}
	if err := json.Unmarshal(parity.SchemaJSON(), &snap); err != nil {
		t.Fatal(err)
	}
	p := versiontest.Profile()
	if p.Preview() || p.Level() != snap.Matter.Revision || !strings.HasPrefix(string(p.Level()), p.Line()+".") {
		t.Errorf("line %q, level %q, preview %t; the snapshot is %q", p.Line(), p.Level(), p.Preview(), snap.Matter.Revision)
	}
	if p.SpecificationVersion() != snap.Matter.SpecificationVersion || p.DataModelRevision() != snap.Matter.DataModelRevision ||
		p.InteractionModelRevision() != snap.Matter.InteractionModelRevision {
		t.Errorf("the profile states 0x%08X, %d, %d; the snapshot %+v", p.SpecificationVersion(), p.DataModelRevision(), p.InteractionModelRevision(), snap.Matter)
	}
	if len(snap.Clusters) == 0 || len(snap.DeviceTypes) == 0 {
		t.Fatal("the snapshot has no clusters or no device types")
	}
	for _, c := range snap.Clusters {
		if rev, ok := p.ClusterRevision(datatype.ClusterID(c.ID)); !ok || rev != c.Revision {
			t.Errorf("cluster 0x%04X: revision %d, %t; want %d", c.ID, rev, ok, c.Revision)
		}
	}
	for _, d := range snap.DeviceTypes {
		if rev, ok := p.DeviceTypeRevision(datatype.DeviceTypeID(d.ID)); !ok || rev != d.Revision {
			t.Errorf("device type 0x%04X: revision %d, %t; want %d", d.ID, rev, ok, d.Revision)
		}
	}
	if _, ok := p.ClusterRevision(0xFFFF_FFFF); ok {
		t.Error("an unknown cluster has a revision")
	}
}

// TestVersionProfileOf: a line resolves to its one profile, a test's preview
// once it was added; a preview is no served version, and none may take the
// line of one.
func TestVersionProfileOf(t *testing.T) {
	t.Parallel()
	for _, p := range schema.VersionProfiles() {
		if got, ok := schema.VersionProfileOf(p.Line()); !ok || got != p {
			t.Errorf("%s resolves to %v, %t", p.Line(), got, ok)
		}
	}
	if p, ok := schema.VersionProfileOf("0.1"); ok || p != nil {
		t.Errorf("0.1 resolves to %v", p)
	}
	preview := versiontest.Preview()
	if rev, _ := preview.DeviceTypeRevision(0x0016); !preview.Preview() || rev != versiontest.PreviewDeviceTypeRevision {
		t.Errorf("the preview: preview %t, RootNode revision %d", preview.Preview(), rev)
	}
	versionseam.AddPreview(versionseam.Preview{Line: versiontest.PreviewLine})
	if again, _ := schema.VersionProfileOf(versiontest.PreviewLine); again != preview {
		t.Error("adding the line again replaced the preview")
	}
	// A peer is described in a test's preview as in a served version, nearest
	// below its own, whatever order the previews came in.
	const between = "98.0"
	versionseam.AddPreview(versionseam.Preview{Line: between, SpecificationVersion: 0x6200_0000})
	for stated, want := range map[uint32]string{0x0106_FF00: versiontest.Current, 0x0107_0100: "1.7", 0x61FF_0000: "1.7", 0x6200_0100: between, preview.SpecificationVersion(): versiontest.PreviewLine} {
		if got := schema.VersionProfileNearest(stated).Line(); got != want {
			t.Errorf("a peer at 0x%08X is described in %s, want %s", stated, got, want)
		}
	}
	defer func() {
		if recover() == nil {
			t.Error("a preview took the line of a served version")
		}
	}()
	versionseam.AddPreview(versionseam.Preview{Line: versiontest.Current})
}

// TestALookupWithoutAVersionPanics: a lookup on no profile is a part built
// without the Version of its configuration, which the panic says.
func TestALookupWithoutAVersionPanics(t *testing.T) {
	t.Parallel()
	defer func() {
		if got, _ := recover().(string); !strings.Contains(got, "without a Matter version") {
			t.Errorf("panic %q, want one that names the missing version", got)
		}
	}()
	var none *schema.VersionProfile
	none.ClusterName(0x0006)
}
