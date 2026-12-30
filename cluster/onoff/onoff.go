// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package onoff carries the OnOff cluster's Matter identity for every
// projection that exposes it.
//
// Four device projections declared this block independently — a generic
// switch plus the switch, light and siren profiles — with the matter.js
// citation copied along rather than the values. They had already drifted: the
// siren omitted Toggle while advertising the FeatureMap that makes it
// mandatory, which is the shape a controller can end a commissioning over.
// A revision bump or a newly feature-gated attribute had four edit sites and
// nothing tying them together.
//
// Nothing here is transcribed any more: the ids, the revision and the two
// Lighting lists come from the generated OnOff definition
// (cluster/spec/onoff, generated from matter.js on-off.element.ts, ADR 0013).
// Linking this package registers that definition, so the bridge decodes the
// OnOff request payloads into its typed request structs
// ([onoffdef.OnWithTimedOffRequest], [onoffdef.OffWithEffectRequest], …)
// with the statuses matter.js's request schema answers a rejected payload
// with.
package onoff

import (
	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/schema"
)

// lighting describes the definition of p's version bound to the LT feature: the mandatory
// elements of a Lighting OnOff cluster that is not OffOnly. The generated
// definition admits LT on its own, so New has nothing to refuse;
// TestLightingSetsAreOrderedAndComplete holds the lists it yields.
func lighting(p *schema.VersionProfile) contract.ClusterDescription {
	inst, _ := specserver.NewElements(onoffdef.Definition(p), specserver.Selection{Features: uint32(onoffdef.FeatureLighting)})
	return inst.MatterDescribe()
}

// LightingAttributes returns the attribute ids an OnOff cluster advertising
// [onoffdef.FeatureLighting] must expose in the Matter version p, in id order.
func LightingAttributes(p *schema.VersionProfile) []datatype.AttributeID {
	return lighting(p).Attributes
}

// LightingCommands returns the accepted command ids for an OnOff cluster
// advertising [onoffdef.FeatureLighting] and not OffOnly in the Matter version p, in id order.
func LightingCommands(p *schema.VersionProfile) []datatype.CommandID {
	return lighting(p).AcceptedCommands
}
