// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package device

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/internal/versiondef"
	"thingfabric.dev/go-fabric/schema"
	"thingfabric.dev/go-fabric/surface"
)

// Spec is a device as data: its device type by id, its [Options], its
// [Declaration]s and its parts — what a host whose devices come from a
// configuration file builds per device, and what every generated
// constructor (NewDimmableLight, …) builds for its type. Nothing in it is
// reflective: the declarations are the generated <cluster>def.Declare
// values and the kit's options, as in code.
type Spec struct {
	// Type is the device type id (DimmableLightID, …): a generated type
	// ([Lookup]).
	Type datatype.DeviceTypeID
	// Options are the host's statements about the device.
	Options Options
	// Declarations are the device's cluster declarations and the kit's
	// options, in order.
	Declarations []Declaration
	// Parts are the device's parts, endpoints below it ([Device.AddPart]),
	// in order: a composed device (a power strip's outlets, a composite's
	// components). A composite type's mandatory components are among them,
	// found by their device type.
	Parts []Spec
}

// FromSpec returns the device s describes: [New] with the generated device
// type of s.Type, and each of s.Parts built the same way and added as a
// part. It builds what the generated constructor of the type builds:
// FromSpec(Spec{Type: DimmableLightID, Options: o, Declarations: d}) and
// NewDimmableLight(o, d...) build the same device, and for a composite
// (FloodlightCamera, VideoDoorbell) the components the constructor takes
// as arguments come from s.Parts — a missing one is refused with the
// constructor's [ErrComposition]. A part that is refused refuses the
// device.
//
// The type is the one of the Matter version in s.Options.Surface. For a type
// that version does not have but another served one does, FromSpec returns the
// device withheld, as [New] does for a type its level does not know, and the
// report's decision names the version (surface.ReasonAbsentAtVersion): a host
// is written once, and its operator chooses the version.
func FromSpec(ctx context.Context, s Spec) (*Device, error) {
	t, has, err := typeOfSpec(s)
	if err != nil {
		return nil, err
	}
	if !has {
		return withheldByVersion(t, s)
	}
	if missing := missingComponents(t, s.Parts); len(missing) > 0 {
		return nil, fmt.Errorf("%w: %s needs its components %s", ErrComposition, t.Name, strings.Join(missing, " and "))
	}
	d, err := newOfSpec(ctx, s)
	if d == nil || err != nil {
		// A device the specification level withheld comes with its
		// error ([New]) and without parts.
		return d, err
	}
	for i := range s.Parts {
		p, err := FromSpec(ctx, s.Parts[i])
		if err != nil {
			return nil, fmt.Errorf("%s: part %d: %w", t.Name, i, err)
		}
		if err := d.AddPart(p); err != nil {
			return nil, err
		}
	}
	return d, nil
}

// typeOfSpec is the generated type s names and whether s's Matter version has
// it; else the type is the first served version's that does.
func typeOfSpec(s Spec) (t *Type, has bool, err error) {
	version, err := s.Options.Surface.Version.Profile()
	if err != nil {
		return nil, false, fmt.Errorf("device type 0x%04X: %w", uint32(s.Type), err)
	}
	if t := typeAt(version, s.Type); t != nil {
		return t, true, nil
	}
	t, ok := versiondef.Any(func(p *schema.VersionProfile) (*Type, bool) { return Lookup(p, s.Type) })
	if !ok {
		return nil, false, fmt.Errorf("%w: no generated device type 0x%04X", ErrConfiguration, uint32(s.Type))
	}
	return t, false, nil
}

// withheldByVersion is the device s describes when its Matter version does
// not have the type t: it serves nothing and reports the decision, with the
// *surface.WithheldError a level gives.
func withheldByVersion(t *Type, s Spec) (*Device, error) {
	if s.Options.StableKey == nil {
		return nil, fmt.Errorf("%w: %s needs a StableKey", ErrConfiguration, t.Name)
	}
	if err := s.Options.Surface.Validate(); err != nil {
		return nil, fmt.Errorf("%s: %w", t.Name, err)
	}
	version, err := s.Options.Surface.Version.Profile()
	if err != nil {
		return nil, fmt.Errorf("%s: %w", t.Name, err)
	}
	el := surface.Element{Endpoint: endpoint.RenderSourceKey(s.Options.StableKey), Kind: surface.KindDeviceType, ID: uint32(t.ID), Provenance: surface.ProvenanceDeviceType, Mandatory: true}
	return withheldDevice(t, s.Options, version, []surface.Decision{surface.AbsentAtVersion(el, s.Options.Surface.Version)})
}

// withheldDevice is a device of type t that serves nothing: it reports the
// decisions, and the elements the version policy kept among them withhold it.
func withheldDevice(t *Type, opts Options, version *schema.VersionProfile, decisions []surface.Decision) (*Device, error) {
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	clk := &deviceClock{}
	d := &Device{version: version, typ: t, opts: opts, clock: clk, queue: newQueue(clk, logger)}
	d.source = d
	d.report = opts.Surface.Report()
	d.report.Decisions = decisions
	for i := range decisions {
		if decisions[i].Verdict == surface.Keep {
			d.report.Withheld = append(d.report.Withheld, decisions[i].Element)
		}
	}
	return d, fmt.Errorf("%s: %w", t.Name, &surface.WithheldError{
		Endpoint: endpoint.RenderSourceKey(opts.StableKey), Elements: slices.Clone(d.report.Withheld), Report: d.report.Clone(),
	})
}

// newOfSpec is [New] with s's type, options and declarations — no parts
// and no component check: what a generated constructor builds before it
// adds the components it took as arguments.
func newOfSpec(ctx context.Context, s Spec) (*Device, error) {
	t, has, err := typeOfSpec(s)
	if err != nil {
		return nil, err
	}
	if !has {
		return withheldByVersion(t, s)
	}
	return New(ctx, t, s.Options, s.Declarations...)
}

// missingComponents names t's mandatory components no part of parts is of,
// in t's order.
func missingComponents(t *Type, parts []Spec) []string {
	var missing []string
	for _, c := range t.components {
		if !slices.ContainsFunc(parts, func(p Spec) bool { return p.Type == c }) {
			name := fmt.Sprintf("0x%04X", uint32(c))
			if ct, ok := typesAt(t.Version).byID[c]; ok {
				name = ct.Name
			}
			missing = append(missing, name)
		}
	}
	return missing
}
