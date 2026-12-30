// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package surface

import (
	"errors"
	"fmt"
	"strings"

	"thingfabric.dev/go-fabric/schema"
)

// Version names the Matter version a node, its devices and a controller
// are built at: a line, "1.6", served at the newest patch the module
// implements (ADR 0039). It decides the whole profile
// ([schema.VersionProfile]): the SpecificationVersion, the data model and
// Interaction Model revisions and the device type revisions. It is a
// setting apart from [Policies].Level, which limits optional elements
// within it.
//
// There is no default: a host always names one of [Versions], and "" is
// refused.
type Version string

// Matter16 is Matter 1.6.
const Matter16 Version = "1.6"

// Matter17 is Matter 1.7, a preview ([VersionPreview]): what it holds can
// change without being announced as a break.
const Matter17 Version = "1.7"

// ErrNoVersion is returned where a host names no version: by
// [Policies.Validate], and by device.New, node.New and controller.New
// through it or [Version.Profile]. The text lists the versions served.
var ErrNoVersion = errors.New("surface: no Matter version named")

// ErrUnsupportedVersion is returned for a version the module does not
// serve, one that has left the support included. The text lists the
// versions served.
var ErrUnsupportedVersion = errors.New("surface: unsupported Matter version")

// VersionState says how much of a version the module promises.
type VersionState uint8

// Version states. The zero value is no state.
const (
	// VersionComplete is a version whose definitions are the module's own
	// and have no open gap.
	VersionComplete VersionState = iota + 1
	// VersionPreview is a version being built: neither complete nor
	// stable, a change of it is no break of the API.
	VersionPreview
)

var versionStateNames = map[VersionState]string{VersionComplete: "complete", VersionPreview: "preview"}

// String returns the state's name ("complete", "preview").
func (s VersionState) String() string { return enumName(versionStateNames, s) }

// MarshalText implements [encoding.TextMarshaler].
func (s VersionState) MarshalText() ([]byte, error) { return marshalEnum(versionStateNames, s) }

// UnmarshalText implements [encoding.TextUnmarshaler].
func (s *VersionState) UnmarshalText(b []byte) error { return unmarshalEnum(versionStateNames, s, b) }

// VersionInfo is one version the module serves.
type VersionInfo struct {
	Version Version
	State   VersionState
	// Level is the newest patch of the version the module implements.
	Level schema.Level
}

// Versions returns the versions the module serves, ascending: what a host
// that leaves the choice to its user offers.
func Versions() []VersionInfo {
	profiles := schema.VersionProfiles()
	out := make([]VersionInfo, 0, len(profiles))
	for _, p := range profiles {
		out = append(out, VersionInfo{Version: Version(p.Line()), State: stateOf(p), Level: p.Level()})
	}
	return out
}

func stateOf(p *schema.VersionProfile) VersionState {
	if p.Preview() {
		return VersionPreview
	}
	return VersionComplete
}

// versionState is the state of p's version; 0 for one that does not
// resolve.
func (p Policies) versionState() VersionState {
	if v, err := p.Version.Profile(); err == nil {
		return stateOf(v)
	}
	return 0
}

// Profile resolves v to what the version states: [ErrNoVersion] for "",
// [ErrUnsupportedVersion] for one the module does not serve.
func (v Version) Profile() (*schema.VersionProfile, error) {
	if p, ok := schema.VersionProfileOf(string(v)); ok {
		return p, nil
	}
	infos := Versions()
	served := make([]string, 0, len(infos))
	for _, i := range infos {
		served = append(served, fmt.Sprintf("%s (%s)", i.Version, i.State))
	}
	known := strings.Join(served, ", ")
	if v == "" {
		return nil, fmt.Errorf("%w: name one of %s", ErrNoVersion, known)
	}
	return nil, fmt.Errorf("%w: %q (versions: %s)", ErrUnsupportedVersion, string(v), known)
}
