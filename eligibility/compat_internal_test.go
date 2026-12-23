// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package eligibility

import (
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/datatype"
)

// TestCompatWarnsOnlyForCommissionedEcosystems: a finding names an ecosystem
// only when one of the bridge's fabrics is of it.
func TestCompatWarnsOnlyForCommissionedEcosystems(t *testing.T) {
	t.Parallel()

	valves := map[datatype.DeviceTypeID]int{deviceTypeWaterValve: 2}

	appleOnly := Compat([]datatype.VendorID{0x1349}, valves, 10)
	if len(appleOnly) != 0 {
		t.Errorf("an Apple-only fabric produced %d finding(s); no rule names "+
			"Apple Home", len(appleOnly))
	}

	withGoogle := Compat([]datatype.VendorID{0x1349, 0x6006}, valves, 10)
	if len(withGoogle) == 0 {
		t.Error("a Google fabric with valve endpoints must warn: Google Home is reported not " +
			"to show the water-valve device type")
	}
}

// TestCompatFlagsALeakDetectorOnAlexa: Alexa is reported to become
// unresponsive for the whole bridge when it meets a water-leak detector
// (notes/parity/controller_profiles.md; not reproduced).
func TestCompatFlagsALeakDetectorOnAlexa(t *testing.T) {
	t.Parallel()

	findings := Compat([]datatype.VendorID{0x1217}, map[datatype.DeviceTypeID]int{deviceTypeWaterLeakDetector: 1}, 5)
	var found *CompatFinding
	for i := range findings {
		if findings[i].Code == "device_type_breaks_bridge" {
			found = &findings[i]
			break
		}
	}
	if found == nil {
		t.Fatalf("no device_type_breaks_bridge finding for a leak detector on an Alexa fabric; got %+v", findings)
	}
	if found.Ecosystem != EcosystemAmazon {
		t.Errorf("ecosystem = %q, want amazon", found.Ecosystem)
	}
	if found.DeviceType != deviceTypeWaterLeakDetector {
		t.Errorf("device type = %#x, want the leak detector", found.DeviceType)
	}
}

// TestCompatWarnsNearTheAlexaEndpointCeiling: the finding comes with the
// first endpoint past amazonEndpointCeiling, about which Alexa is reported to
// drop devices without an error (notes/parity/controller_profiles.md).
func TestCompatWarnsNearTheAlexaEndpointCeiling(t *testing.T) {
	t.Parallel()

	if got := Compat([]datatype.VendorID{0x1217}, nil, amazonEndpointCeiling); len(got) != 0 {
		t.Errorf("at the ceiling itself nothing is reported; got %+v", got)
	}
	over := Compat([]datatype.VendorID{0x1217}, nil, amazonEndpointCeiling+1)
	if len(over) == 0 {
		t.Error("one endpoint past the ceiling must warn: Alexa is reported to drop devices " +
			"beyond it without an error")
	}
}

// TestCompatMessagesSayWhatIsReported holds every message to its evidence:
// each rule is Reported (notes/parity/controller_profiles.md), so its text
// says so and states no fact about the ecosystem.
func TestCompatMessagesSayWhatIsReported(t *testing.T) {
	t.Parallel()

	types := map[datatype.DeviceTypeID]int{deviceTypeWaterValve: 1, deviceTypeWaterLeakDetector: 1}
	findings := Compat([]datatype.VendorID{0x6006, 0x1217}, types, amazonEndpointCeiling+1)
	if len(findings) != 4 {
		t.Fatalf("%d findings, want one per rule (4): %+v", len(findings), findings)
	}
	for _, f := range findings {
		if !strings.Contains(f.Message, "is reported") {
			t.Errorf("%s/%s: %q does not say that it is a report", f.Ecosystem, f.Code, f.Message)
		}
	}
}

// TestEcosystemForVendorFallsBackToUnknown pins that an unrecognised
// controller is reported as unknown rather than silently classified,
// since a wrong classification would attach warnings to the wrong
// ecosystem.
func TestEcosystemForVendorFallsBackToUnknown(t *testing.T) {
	t.Parallel()

	if got := EcosystemForVendor(0x1349); got != EcosystemApple {
		t.Errorf("0x1349 = %q, want apple", got)
	}
	if got := EcosystemForVendor(0xFFF1); got != EcosystemUnknown {
		t.Errorf("the CSA test vendor id = %q, want unknown", got)
	}
}
