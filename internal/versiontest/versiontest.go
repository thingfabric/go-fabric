// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package versiontest names the Matter versions the module's tests build
// with: the profile of the current version, the next one, which the module
// does not serve yet, and a preview no release has, whose revisions differ
// from every served version's.
package versiontest

import (
	"sync"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versionseam"
	"thingfabric.dev/go-fabric/schema"
	"thingfabric.dev/go-fabric/tlv"
)

// Current is the line the tests build with where the version does not
// matter; an untyped constant, so it is a surface.Version too.
const Current = "1.6"

// Next is the line above [Current] the module holds the definitions of and
// does not serve; [NextProfile] makes it resolve.
const Next = "1.7"

// NextProfile is [Next]'s profile. From the first call on the line resolves
// in this process like a served one.
func NextProfile() *schema.VersionProfile { return Of(Next) }

// Profile is [Current]'s profile.
func Profile() *schema.VersionProfile { return mustProfile(Current) }

// Of is the profile of a line the module holds the definitions of. One it
// does not serve resolves from the first call on. A generated test names the
// lines its cluster has a definition in.
func Of(line string) *schema.VersionProfile { return mustProfile(line) }

// IM is [Current]'s Interaction Model revision.
func IM() datatype.InteractionModelRevision { return Profile().InteractionModelRevision() }

// At is the encoding of a message at [IM], for a helper that takes one of
// an encoder alone.
func At(marshal func(*tlv.Encoder, datatype.InteractionModelRevision)) func(*tlv.Encoder) {
	return func(enc *tlv.Encoder) { marshal(enc, IM()) }
}

// The preview's values. They are made up: each differs from the served
// versions', and the Interaction Model revision is above the one from which
// a sender may leave a false request flag out.
const (
	// PreviewLine is the preview's line. It resolves once [Preview] was
	// called.
	PreviewLine = "99.0"
	// PreviewLevel is its newest patch.
	PreviewLevel = "99.0.1"
	// PreviewSpecificationVersion is its SpecificationVersion.
	PreviewSpecificationVersion uint32 = 0x63000100
	// PreviewDataModelRevision is its DataModelRevision.
	PreviewDataModelRevision uint16 = 98
	// PreviewInteractionModelRevision is its InteractionModelRevision.
	PreviewInteractionModelRevision datatype.InteractionModelRevision = 99
	// PreviewDeviceTypeRevision is the revision it gives the device types
	// RootNode, Aggregator, BridgedNode, OtaRequestor and OnOffLight.
	PreviewDeviceTypeRevision uint16 = 97
	// PreviewDeviceType is a device type only it has, an Aggregator but for
	// its name.
	PreviewDeviceType     datatype.DeviceTypeID = 0x0FFF
	PreviewDeviceTypeName                       = "PreviewAggregator"
)

var addPreview = sync.OnceFunc(func() {
	versionseam.AddPreview(versionseam.Preview{
		Line:                     PreviewLine,
		Level:                    PreviewLevel,
		SpecificationVersion:     PreviewSpecificationVersion,
		DataModelRevision:        PreviewDataModelRevision,
		InteractionModelRevision: PreviewInteractionModelRevision,
		DeviceTypes: map[datatype.DeviceTypeID]uint16{
			0x0016: PreviewDeviceTypeRevision, // RootNode
			0x000E: PreviewDeviceTypeRevision, // Aggregator
			0x0013: PreviewDeviceTypeRevision, // BridgedNode
			0x0012: PreviewDeviceTypeRevision, // OtaRequestor
			0x0100: PreviewDeviceTypeRevision, // OnOffLight
		},
		AddedDeviceTypes: map[datatype.DeviceTypeID]versionseam.AddedDeviceType{
			PreviewDeviceType: {Name: PreviewDeviceTypeName, As: 0x000E},
		},
	})
})

// Preview makes the preview resolve in this process and returns its
// profile.
func Preview() *schema.VersionProfile {
	addPreview()
	return mustProfile(PreviewLine)
}

func mustProfile(line string) *schema.VersionProfile {
	p, ok := schema.VersionProfileOf(line)
	if !ok && versionseam.AddUnserved(line) {
		p, ok = schema.VersionProfileOf(line)
	}
	if !ok {
		panic("versiontest: no profile for " + line)
	}
	return p
}
