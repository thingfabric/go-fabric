// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package schema

import (
	"cmp"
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
// It is also where every fact of the version's model is looked up: names,
// access, order, the timed and Large Message qualities, the requirements of
// the device types. There is no lookup without a version. A cluster's whole
// definition is cluster/spec.DefinitionsOf(p); a server serves the
// ClusterRevision of that definition, which a test holds to the profile's.
//
// The profiles (version_profiles_gen.go) are generated from the versions'
// snapshots. A profile is immutable; the zero value is none.
type VersionProfile struct {
	line                     string
	level                    Level
	preview                  bool
	specificationVersion     uint32
	dataModelRevision        uint16
	interactionModelRevision datatype.InteractionModelRevision
	// tables hold the facts; a method reads them through facts.
	tables tables
}

// facts are the tables of p. A lookup without a version is a wiring fault: a
// part built without the Version of its configuration.
func (p *VersionProfile) facts() *tables {
	if p == nil {
		panic("schema: a model lookup without a Matter version: something was built from a configuration without its Version")
	}
	return &p.tables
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
// cluster the version does not have.
// Mirrors matter.js packages/model/src/standard/elements/<name>.element.ts
// ClusterRevision attribute defaults.
func (p *VersionProfile) ClusterRevision(id datatype.ClusterID) (uint16, bool) {
	rev, ok := p.facts().clusterRevisions[id]
	return rev, ok
}

// DeviceTypeRevision is the revision a Descriptor's DeviceTypeList states
// for the device type in the version; false for a device type the version
// does not have.
// Mirrors matter.js packages/node/src/devices/<name>.ts revision fields.
func (p *VersionProfile) DeviceTypeRevision(id datatype.DeviceTypeID) (uint16, bool) {
	rev, ok := p.facts().deviceTypeRevisions[id]
	return rev, ok
}

// Holds returns nil when other is p itself, and otherwise an error that names
// the two: what is built at one Matter version refuses a part built at
// another, or at none. It is no way to ask which version p is.
func (p *VersionProfile) Holds(other *VersionProfile) error {
	switch {
	case other == nil:
		return errors.New("schema: no Matter version")
	case other != p:
		return fmt.Errorf("schema: Matter %s, not %s", other.line, p.line)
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
	testPreviews.mu.RLock()
	defer testPreviews.mu.RUnlock()
	return nearestProfile(append(versionProfiles[:len(versionProfiles):len(versionProfiles)], testPreviews.ascending...), specificationVersion)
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
	mu        sync.RWMutex
	byLine    map[string]*VersionProfile
	ascending []*VersionProfile // by SpecificationVersion, each above the served ones
}

// addTestPreview adds p, a version above the served ones.
func addTestPreview(p *VersionProfile) {
	testPreviews.mu.Lock()
	defer testPreviews.mu.Unlock()
	if testPreviews.byLine == nil {
		testPreviews.byLine = map[string]*VersionProfile{}
	}
	if _, dup := testPreviews.byLine[p.line]; dup {
		return
	}
	testPreviews.byLine[p.line] = p
	if p.specificationVersion > versionProfiles[len(versionProfiles)-1].specificationVersion {
		testPreviews.ascending = append(testPreviews.ascending, p)
		slices.SortFunc(testPreviews.ascending, func(a, b *VersionProfile) int {
			return cmp.Compare(a.specificationVersion, b.specificationVersion)
		})
	}
}

func init() {
	versionseam.AddUnserved = func(line string) bool {
		i := slices.IndexFunc(unservedProfiles, func(p *VersionProfile) bool { return p.line == line })
		if i >= 0 {
			addTestPreview(unservedProfiles[i])
		}
		return i >= 0
	}
	versionseam.AddPreview = func(v versionseam.Preview) {
		if slices.ContainsFunc(slices.Concat(versionProfiles, unservedProfiles), func(p *VersionProfile) bool { return p.line == v.Line }) {
			panic(fmt.Sprintf("schema: the module has a definition of %q: it is no test preview", v.Line))
		}
		base := versionProfiles[len(versionProfiles)-1]
		facts := base.tables
		facts.deviceTypeRevisions = maps.Clone(facts.deviceTypeRevisions)
		maps.Copy(facts.deviceTypeRevisions, v.DeviceTypes)
		facts.deviceTypeDefinitions = maps.Clone(facts.deviceTypeDefinitions)
		for id, added := range v.AddedDeviceTypes {
			def := facts.deviceTypeDefinitions[added.As].clone()
			def.ID, def.Name = id, added.Name
			facts.deviceTypeDefinitions[id] = def
			facts.deviceTypeRevisions[id] = 1
		}
		versionseam.SetDefinitionLine(v.Line, base.line)
		addTestPreview(&VersionProfile{
			line: v.Line, level: Level(v.Level), preview: true,
			specificationVersion: v.SpecificationVersion, dataModelRevision: v.DataModelRevision,
			interactionModelRevision: v.InteractionModelRevision,
			tables:                   facts,
		})
	}
}
