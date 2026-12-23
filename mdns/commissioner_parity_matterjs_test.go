// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package mdns_test

// The commissioner cases of matter.js packages/protocol/test/mdns/
// MdnsTest.ts at effbe2151 (:554, :645): the `_matterd._udp` record
// BuildCommissionerService yields carries the instance, the PTR subtypes
// and the TXT values CommissionerMdnsAdvertisement broadcasts. The packets
// the responder builds from it are pinned by TestMdnsAdvertisementParity.

import (
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/mdns"
)

// testCommissioner is MdnsTest.ts:557-562: ServiceDescription.Commissioner
// with name "Test Commissioner", device type 1, vendor 1, product 0x8000,
// on the instance 8080808080808080 the test's mock crypto yields.
func testCommissioner(masked bool) mdns.CommissionerServiceConfig {
	return mdns.CommissionerServiceConfig{
		InstanceID:    [8]byte{0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80},
		DeviceName:    "Test Commissioner",
		DeviceTypeID:  1,
		VendorID:      1,
		ProductID:     0x8000,
		PrivacyMasked: masked,
		Port:          5540,
		HostName:      "00B0D063C2260000",
	}
}

func TestCommissionerAdvertisementParity(t *testing.T) {
	t.Parallel()
	t.Run("broadcasts the controller commissioner on one port", func(t *testing.T) {
		t.Parallel()
		svc := mdns.BuildCommissionerService(testCommissioner(false))
		if err := svc.Validate(); err != nil {
			t.Fatal(err)
		}
		// MdnsTest.ts:571-573, :594-602: the SRV/TXT owner and the service PTR.
		if got := svc.FQDN(); got != "8080808080808080._matterd._udp.local." {
			t.Errorf("FQDN %q", got)
		}
		if svc.Port != 5540 || svc.HostName != "00B0D063C2260000" {
			t.Errorf("SRV port %d target %q", svc.Port, svc.HostName)
		}
		// MdnsTest.ts:583: ["VP=1+32768", "DT=1", "DN=Test Commissioner"]; the order
		// of TXT strings carries no meaning (MarshalTXT sorts).
		want := []string{"DN=Test Commissioner", "DT=1", "VP=1+32768"}
		if got := svc.MarshalTXT(); !slices.Equal(got, want) {
			t.Errorf("TXT %v, want %v", got, want)
		}
		// MdnsTest.ts:603-634: the _V1 and _T1 subtypes.
		if !slices.Equal(svc.Subtypes, []string{"_V1", "_T1"}) {
			t.Errorf("subtypes %v, want [_V1 _T1]", svc.Subtypes)
		}
	})
	t.Run("omits vendor details from commissioner broadcasts when privacy masked", func(t *testing.T) {
		t.Parallel()
		svc := mdns.BuildCommissionerService(testCommissioner(true))
		// MdnsTest.ts:676: ["DT=1", "DN=Test Commissioner"]; :696-711: _T1 only.
		if got, want := svc.MarshalTXT(), []string{"DN=Test Commissioner", "DT=1"}; !slices.Equal(got, want) {
			t.Errorf("TXT %v, want %v", got, want)
		}
		if !slices.Equal(svc.Subtypes, []string{"_T1"}) {
			t.Errorf("subtypes %v, want [_T1]", svc.Subtypes)
		}
	})
	t.Run("omits DT and the _T subtype without a device type", func(t *testing.T) {
		t.Parallel()
		// CommissionerMdnsAdvertisement.ts:47-52 (deviceType undefined)
		// and the undefined filter of MdnsAdvertisement.ts:161-164.
		cfg := testCommissioner(false)
		cfg.DeviceTypeID = 0
		svc := mdns.BuildCommissionerService(cfg)
		if got, want := svc.MarshalTXT(), []string{"DN=Test Commissioner", "VP=1+32768"}; !slices.Equal(got, want) {
			t.Errorf("TXT %v, want %v", got, want)
		}
		if !slices.Equal(svc.Subtypes, []string{"_V1"}) {
			t.Errorf("subtypes %v, want [_V1]", svc.Subtypes)
		}
	})
}
