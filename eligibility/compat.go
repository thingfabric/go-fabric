// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package eligibility

import (
	"fmt"
	"sort"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiondef"
	"thingfabric.dev/go-fabric/schema"
)

// Ecosystem names the controller vendor a fabric belongs to. The
// distinction matters because the ecosystems disagree about which device
// types they support, and a device type one of them refuses is not an
// error the bridge can see — the entity simply never appears there.
type Ecosystem string

// Ecosystem values.
const (
	EcosystemApple         Ecosystem = "apple"
	EcosystemGoogle        Ecosystem = "google"
	EcosystemAmazon        Ecosystem = "amazon"
	EcosystemSmartThings   Ecosystem = "smartthings"
	EcosystemAqara         Ecosystem = "aqara"
	EcosystemHomeAssistant Ecosystem = "home_assistant"
	EcosystemUnknown       Ecosystem = "unknown"
)

// vendorEcosystems maps the CSA-assigned vendor id a controller writes
// into its fabric to the ecosystem it belongs to.
//
// The ids come from the CSA vendor registry; a fabric's VendorID is what
// the controller itself declared at commissioning, so this is the only
// reliable way to tell which ecosystem a given fabric represents.
//
// The ids are the ones the CSA Distributed Compliance Ledger carries.
// Two entries here were once wrong and had been shipped: 0x1037 is NXP
// Semiconductors rather than Aqara, and 0x125D is Tuya rather than Home
// Assistant. A wrong id costs twice — the real ecosystem's
// fabric falls through to unknown and is never warned about, and a
// fabric belonging to whoever owns the id is labelled as an ecosystem it
// has nothing to do with.
var vendorEcosystems = map[datatype.VendorID]Ecosystem{
	0x1349: EcosystemApple, // Apple Home
	0x1384: EcosystemApple, // Apple Keychain — Apple adds a second, management fabric
	0x6006: EcosystemGoogle,
	0x1217: EcosystemAmazon,
	0x110A: EcosystemSmartThings,
	0x115F: EcosystemAqara,
	0x134B: EcosystemHomeAssistant,
}

// EcosystemForVendor classifies a fabric's vendor id.
func EcosystemForVendor(vendorID datatype.VendorID) Ecosystem {
	if eco, ok := vendorEcosystems[vendorID]; ok {
		return eco
	}
	return EcosystemUnknown
}

// CompatFinding is one warning about how a commissioned ecosystem will
// treat what the bridge exposes.
type CompatFinding struct {
	Ecosystem Ecosystem
	Code      string
	Message   string
	// DeviceType is the Matter device type the finding concerns, zero
	// when it applies to the bridge as a whole.
	DeviceType datatype.DeviceTypeID
}

// Device types whose ecosystem support is reported to be uneven, their
// ids read from the schema snapshot by name. Each rule of [Compat] is a
// row of notes/parity/controller_profiles.md ("eligibility.Compat
// rules") with its confidence — Reported: an operator's report, not
// reproduced here. The failure mode is always the same shape: the bridge
// exposes the endpoint correctly and the ecosystem omits it.
var (
	deviceTypeWaterValve        = deviceTypeNamed("WaterValve")
	deviceTypeWaterLeakDetector = deviceTypeNamed("WaterLeakDetector")
)

// deviceTypeNamed is the id the schema snapshot gives the device type
// name; it panics at init for a name the snapshot does not list, a
// mistake of this file.
func deviceTypeNamed(name string) datatype.DeviceTypeID {
	id, ok := versiondef.Any(func(p *schema.VersionProfile) (datatype.DeviceTypeID, bool) {
		for id, n := range p.DeviceTypes() {
			if n == name {
				return id, true
			}
		}
		return 0, false
	})
	if ok {
		return id
	}
	panic("eligibility: the schema names no device type " + name)
}

// amazonEndpointCeiling is the number of bridged endpoints beyond which
// Amazon's bridge support is reported to become unreliable. It is not a
// documented limit; it is where field reports put the wall (Reported,
// notes/parity/controller_profiles.md).
const amazonEndpointCeiling = 90

// Compat reports what each commissioned ecosystem will do with the
// exposed topology that the bridge itself cannot observe.
//
// The whole class of problem here is invisible from this side: the
// endpoint is assembled, the cluster answers reads, the ecosystem
// commissions successfully — and the device is missing from the app, or
// the whole bridge goes unresponsive. Naming the combination is the only
// way an operator connects the two.
//
// Its device-side twin is the controller profile (surface.Profile):
// what an ecosystem tolerates of a node's served surface, generated
// from the evidence register notes/parity/controller_profiles.md.
func Compat(fabricVendorIDs []datatype.VendorID, deviceTypes map[datatype.DeviceTypeID]int, endpointCount int) []CompatFinding {
	var out []CompatFinding

	ecosystems := make(map[Ecosystem]struct{}, len(fabricVendorIDs))
	for _, vid := range fabricVendorIDs {
		ecosystems[EcosystemForVendor(vid)] = struct{}{}
	}

	if _, ok := ecosystems[EcosystemGoogle]; ok && deviceTypes[deviceTypeWaterValve] > 0 {
		out = append(out, CompatFinding{
			Ecosystem:  EcosystemGoogle,
			Code:       "device_type_unsupported",
			DeviceType: deviceTypeWaterValve,
			Message: fmt.Sprintf("%d valve endpoint(s) are exposed. Google Home is reported not to show the "+
				"water-valve device type, Apple Home and Aqara to show it.",
				deviceTypes[deviceTypeWaterValve]),
		})
	}
	if _, ok := ecosystems[EcosystemAmazon]; ok {
		if deviceTypes[deviceTypeWaterValve] > 0 {
			out = append(out, CompatFinding{
				Ecosystem:  EcosystemAmazon,
				Code:       "device_type_unsupported",
				DeviceType: deviceTypeWaterValve,
				Message: fmt.Sprintf("%d valve endpoint(s) are exposed. Alexa is reported not to show the "+
					"water-valve device type.", deviceTypes[deviceTypeWaterValve]),
			})
		}
		if deviceTypes[deviceTypeWaterLeakDetector] > 0 {
			out = append(out, CompatFinding{
				Ecosystem:  EcosystemAmazon,
				Code:       "device_type_breaks_bridge",
				DeviceType: deviceTypeWaterLeakDetector,
				Message: "A water-leak-detector endpoint is exposed. Alexa is reported to stop responding for the " +
					"entire bridge when it encounters this device type, not just for the endpoint " +
					"itself.",
			})
		}
		if endpointCount > amazonEndpointCeiling {
			out = append(out, CompatFinding{
				Ecosystem: EcosystemAmazon,
				Code:      "endpoint_count_near_ceiling",
				Message: fmt.Sprintf("%d endpoints are exposed. Alexa is reported to drop devices of bridges "+
					"beyond roughly %d without reporting an error; narrowing the "+
					"exposure allowlist is the remedy.", endpointCount, amazonEndpointCeiling),
			})
		}
	}

	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Ecosystem != out[j].Ecosystem {
			return out[i].Ecosystem < out[j].Ecosystem
		}
		return out[i].Code < out[j].Code
	})
	return out
}
