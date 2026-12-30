// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package versiontest

import (
	"strings"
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

// TestOf: a served line is its profile, another one a panic that names it.
func TestOf(t *testing.T) {
	t.Parallel()
	for _, p := range schema.VersionProfiles() {
		if Of(p.Line()) != p {
			t.Errorf("Of(%q) is another profile", p.Line())
		}
	}
	defer func() {
		if msg, _ := recover().(string); !strings.Contains(msg, "0.1") {
			t.Errorf("the panic %q does not name the line", msg)
		}
	}()
	Of("0.1")
}

// TestTheNextVersionIsNotServed: the next line resolves to a preview, and the
// list of the served versions does not name it.
func TestTheNextVersionIsNotServed(t *testing.T) {
	t.Parallel()
	p := NextProfile()
	if p.Line() != Next || !p.Preview() || NextProfile() != p {
		t.Errorf("the next version is %s, preview %t", p.Line(), p.Preview())
	}
	for _, v := range schema.VersionProfiles() {
		if v.Line() == Next {
			t.Errorf("%s is served", Next)
		}
	}
}
