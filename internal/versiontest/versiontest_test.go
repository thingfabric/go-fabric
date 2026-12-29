// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package versiontest

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"testing"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/schema"
	"thingfabric.dev/go-fabric/tlv"
)

// TestThePreviewIsNoServedVersion: the preview resolves, its three revisions
// and its device types' differ from every served version's, and the list of
// the served versions does not name it.
func TestThePreviewIsNoServedVersion(t *testing.T) {
	t.Parallel()
	p := Preview()
	if again := Preview(); again != p {
		t.Error("a second Preview is another profile")
	}
	if !p.Preview() || p.Level() != PreviewLevel || p.Line() != PreviewLine {
		t.Errorf("the preview is %s at %s, preview %t", p.Line(), p.Level(), p.Preview())
	}
	const rootNode = 0x0016
	rev, _ := p.DeviceTypeRevision(rootNode)
	for _, v := range schema.VersionProfiles() {
		served, _ := v.DeviceTypeRevision(rootNode)
		if v.Line() == p.Line() || v.SpecificationVersion() == p.SpecificationVersion() || v.DataModelRevision() == p.DataModelRevision() ||
			v.InteractionModelRevision() == p.InteractionModelRevision() || served == rev {
			t.Errorf("the served version %s shares a value with the preview", v.Line())
		}
	}
}

// TestAtIsTheCurrentRevision: At hands the encoder the current revision.
func TestAtIsTheCurrentRevision(t *testing.T) {
	t.Parallel()
	var got datatype.InteractionModelRevision
	At(func(_ *tlv.Encoder, rev datatype.InteractionModelRevision) { got = rev })(tlv.NewEncoder())
	if got == 0 || got != IM() {
		t.Errorf("At encodes at revision %d, want %d", got, IM())
	}
}

// identity reads the id and the revision a generated definition states: a
// cluster's (`ClusterID … = 0x0006`, `Revision uint16 = 6`) or a device
// type's (`FanID … = 0x002B`, `FanRevision uint16 = 5`).
var (
	idLine       = regexp.MustCompile(`(?m)^\s*\w*ID\s+datatype\.(?:Cluster|DeviceType)ID\s*=\s*(0x[0-9A-F]+)$`)
	revisionLine = regexp.MustCompile(`(?m)^\s*\w*Revision\s+uint16\s*=\s*(\d+)$`)
)

// TestDefinitionsHaveTheVersionsRevisions holds the generated definitions —
// every cluster's under cluster/spec, every device type's under device — to
// the current version's profile: until the definitions exist by version, a
// server states its definition's ClusterRevision, so the two must agree
// (schema.VersionProfile).
func TestDefinitionsHaveTheVersionsRevisions(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		glob     string
		floor    int
		revision func(id uint32) (uint16, bool)
	}{
		{"../../cluster/spec/*/definition_gen.go", 100, func(id uint32) (uint16, bool) { return Profile().ClusterRevision(datatype.ClusterID(id)) }},
		{"../../device/*_gen.go", 60, func(id uint32) (uint16, bool) { return Profile().DeviceTypeRevision(datatype.DeviceTypeID(id)) }},
	} {
		files, err := filepath.Glob(tc.glob)
		if err != nil {
			t.Fatal(err)
		}
		held := 0
		for _, f := range files {
			src, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			id, rev := idLine.FindSubmatch(src), revisionLine.FindSubmatch(src)
			if id == nil || rev == nil {
				continue // not a definition: no id and revision of its own
			}
			n, err := strconv.ParseUint(string(id[1]), 0, 32)
			if err != nil {
				t.Fatal(err)
			}
			held++
			if want, ok := tc.revision(uint32(n)); !ok || strconv.Itoa(int(want)) != string(rev[1]) {
				t.Errorf("%s states revision %s of 0x%04X, Matter %s has %d (known: %t)", f, rev[1], n, Current, want, ok)
			}
		}
		if held < tc.floor {
			t.Errorf("%s: %d definitions held, want at least %d: the pattern no longer reads them", tc.glob, held, tc.floor)
		}
	}
}
