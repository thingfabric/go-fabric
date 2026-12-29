// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package schema

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versionseam"
)

// VersionProfile is what a Matter version states about itself: the
// SpecificationVersion, the DataModelRevision, the InteractionModelRevision
// and the revisions of the device types and clusters (ADR 0039). A node and
// a controller resolve their version to its profile once, when they are
// built, and every layer below them takes a value from the profile: none
// compares a version.
//
// The table (version_profiles_gen.go) is generated from parity/schema.json.
// A profile is immutable; the zero value is none.
//
// A server does NOT yet serve its ClusterRevision from the profile: it
// serves the one of its cluster's definition (cluster/spec/<cluster>), of
// which there is one for all versions. [VersionProfile.ClusterRevision]
// states the version's, a test holds the definitions to it, and it becomes
// the source once the definitions exist by version. The device type
// revisions are served from the profile.
type VersionProfile struct {
	line                     string
	level                    Level
	preview                  bool
	specificationVersion     uint32
	dataModelRevision        uint16
	interactionModelRevision datatype.InteractionModelRevision
	clusterRevisions         map[datatype.ClusterID]uint16
	deviceTypeRevisions      map[datatype.DeviceTypeID]uint16
}

// Line is the version as a host names it, a line such as "1.6".
func (p *VersionProfile) Line() string { return p.line }

// Level is the newest patch of the line the module implements, "1.6.1":
// the level a node of the version has when its policies set none.
func (p *VersionProfile) Level() Level { return p.level }

// Preview reports a version whose definitions are not complete.
func (p *VersionProfile) Preview() bool { return p.preview }

// SpecificationVersion is the version as BasicInformation and the session
// parameters state it (Matter §11.1.5.22): major, minor, patch and a
// reserved byte, 0x01060100 for 1.6.1.
func (p *VersionProfile) SpecificationVersion() uint32 { return p.specificationVersion }

// DataModelRevision is the DataModelRevision of BasicInformation and the
// session parameters.
func (p *VersionProfile) DataModelRevision() uint16 { return p.dataModelRevision }

// InteractionModelRevision is the revision every Interaction Model message
// and the session parameters state.
func (p *VersionProfile) InteractionModelRevision() datatype.InteractionModelRevision {
	return p.interactionModelRevision
}

// ClusterRevision is the cluster's revision in the version; false for a
// cluster the version does not have. It is not yet what a server serves;
// see [VersionProfile].
func (p *VersionProfile) ClusterRevision(id datatype.ClusterID) (uint16, bool) {
	rev, ok := p.clusterRevisions[id]
	return rev, ok
}

// DeviceTypeRevision is the revision a Descriptor's DeviceTypeList states
// for the device type in the version; false for a device type the version
// does not have.
func (p *VersionProfile) DeviceTypeRevision(id datatype.DeviceTypeID) (uint16, bool) {
	rev, ok := p.deviceTypeRevisions[id]
	return rev, ok
}

// Holds returns nil when other is p itself, and otherwise an error that names
// the two: what is built at one Matter version refuses a part built at
// another, or at none. It is no way to ask which version p is.
func (p *VersionProfile) Holds(other *VersionProfile) error {
	switch {
	case other == nil:
		return errors.New("it has no Matter version")
	case other != p:
		return fmt.Errorf("it is at Matter %s, not %s", other.line, p.line)
	}
	return nil
}

// VersionProfiles returns the profile of every Matter version the module
// serves, ascending.
func VersionProfiles() []*VersionProfile { return slices.Clone(versionProfiles) }

// VersionProfileOf returns the profile of the line, false for one the
// module does not serve.
func VersionProfileOf(line string) (*VersionProfile, bool) {
	for _, p := range versionProfiles {
		if p.line == line {
			return p, true
		}
	}
	testPreviews.mu.RLock()
	defer testPreviews.mu.RUnlock()
	p, ok := testPreviews.byLine[line]
	return p, ok
}

// VersionProfileNearest returns the served version a peer is described in
// that states specificationVersion in its session parameters or its
// BasicInformation: its own line where the module serves it, for a peer of a
// line between two served ones the older of them, for one older than every
// served version — a peer that states none included — the oldest, for one
// newer the newest. Only the line counts, a patch does not. Never nil.
//
// It says how a peer's data is read, never what may be sent to it: what a
// peer has, its own lists state.
func VersionProfileNearest(specificationVersion uint32) *VersionProfile {
	return nearestProfile(versionProfiles, specificationVersion)
}

func nearestProfile(ascending []*VersionProfile, specificationVersion uint32) *VersionProfile {
	near := ascending[0]
	for _, p := range ascending[1:] {
		if specificationVersion>>16 >= p.specificationVersion>>16 {
			near = p
		}
	}
	return near
}

// testPreviews are the versions a test added (internal/versionseam); empty
// outside the module's tests.
var testPreviews struct {
	mu     sync.RWMutex
	byLine map[string]*VersionProfile
}

func init() {
	versionseam.AddPreview = func(v versionseam.Preview) {
		if slices.ContainsFunc(versionProfiles, func(p *VersionProfile) bool { return p.line == v.Line }) {
			panic(fmt.Sprintf("schema: the module serves %q: it is no test preview", v.Line))
		}
		base := versionProfiles[len(versionProfiles)-1]
		types := maps.Clone(base.deviceTypeRevisions)
		maps.Copy(types, v.DeviceTypes)
		testPreviews.mu.Lock()
		defer testPreviews.mu.Unlock()
		if testPreviews.byLine == nil {
			testPreviews.byLine = map[string]*VersionProfile{}
		}
		if _, dup := testPreviews.byLine[v.Line]; dup {
			return
		}
		versionseam.SetDefinitionLine(v.Line, base.line)
		testPreviews.byLine[v.Line] = &VersionProfile{
			line: v.Line, level: Level(v.Level), preview: true,
			specificationVersion: v.SpecificationVersion, dataModelRevision: v.DataModelRevision,
			interactionModelRevision: v.InteractionModelRevision,
			clusterRevisions:         base.clusterRevisions, deviceTypeRevisions: types,
		}
	}
}
