// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2020-2023 Project CHIP Authors, Apache-2.0.

// Withdraw and Close of an [mdns.Advertiser], beside matter.js's
// packages/protocol/src/mdns/MdnsServer.ts at 2fc8945be: the withdrawal of a
// service takes it out of the registrations and has every interface say goodbye
// to it (#withdraw, MdnsServer.ts:172-185); its end stops the answers and closes
// the interfaces, without a goodbye for what is still registered (#close,
// MdnsServer.ts:442-452).
//
// go-fabric mapping:
//   [Noop] advertiser implements Withdraw via in-memory delete only
//   (no multicast TTL=0 packets — Noop is test / boot-phase only).
//   [Responder] says goodbye, with TTL 0, on Withdraw and Close to the
//   records peers may cache that no remaining service publishes
//   (publication.go goodbyesLocked; the packets are pinned by
//   TestMdnsAdvertisementParity and TestSubtypePTRTTLParity). This file
//   covers the structural contract that [Advertiser.Withdraw] removes the
//   record from the active set so subsequent [Advertiser.Active] no longer
//   lists it — the semantic invariant that any goodbye-capable advertiser
//   must satisfy.

package mdns_test

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"testing"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/mdns"
)

// TestParityMatterJS_Goodbye_WithdrawRemovesFromActive verifies that
// Withdraw removes the service from the active set.
//
// As matter.js's #withdraw takes the registration out before it says goodbye
// (#unregister, MdnsServer.ts:188-196), so the record is served no
// longer; Active() reflects this immediately.
func TestParityMatterJS_Goodbye_WithdrawRemovesFromActive(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	adv := mdns.NewNoop()

	svc := buildGoodbyeTestService(t)
	if err := adv.Publish(ctx, svc, mdns.EventStartup); err != nil {
		t.Fatalf("Publish: %v", err)
	}

	if len(adv.Active()) != 1 {
		t.Fatalf("Active() after Publish: len=%d, want 1", len(adv.Active()))
	}

	if err := adv.Withdraw(ctx, svc.InstanceName, svc.ServiceType); err != nil {
		t.Fatalf("Withdraw: %v", err)
	}

	if len(adv.Active()) != 0 {
		t.Errorf("Active() after Withdraw: len=%d, want 0 (record must be gone after goodbye)", len(adv.Active()))
	}
}

// TestParityMatterJS_Goodbye_WithdrawUnknownReturnsError verifies that
// Withdraw on an instance that was never published returns an error.
// matter.js's #withdraw returns without an error for a registration the
// server does not hold (#withdraw, MdnsServer.ts:172-185); this module
// returns ErrServiceNotFound.
func TestParityMatterJS_Goodbye_WithdrawUnknownReturnsError(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	adv := mdns.NewNoop()
	err := adv.Withdraw(ctx, "UNKNOWN-INSTANCE", mdns.ServiceTypeOperational)
	if err == nil {
		t.Fatal("Withdraw on unknown instance should return error, got nil")
	}
	if !errors.Is(err, mdns.ErrServiceNotFound) {
		t.Errorf("error = %v, want ErrServiceNotFound in chain", err)
	}
}

// TestParityMatterJS_Goodbye_CloseDoesNotError verifies that Close on a
// live advertiser returns nil.
//
// matter.js sends no goodbye at its end for the services still registered
// (#close, MdnsServer.ts:442-452). The [Responder]'s Close does
// (notes/parity/by_design.md BD-mDNS-Close-Goodbye); the [Noop] advertiser
// of this test sends no packets at all.
func TestParityMatterJS_Goodbye_CloseDoesNotError(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	adv := mdns.NewNoop()

	// Publish two independent services (different NodeIDs produce different instance names).
	svc1 := mdns.BuildOperationalService(mdns.OperationalServiceConfig{
		CompressedFabricID:    [8]byte{0xAA, 0xBB, 0xCC, 0xDD, 0xEE, 0xFF, 0x00, 0x11},
		NodeID:                0x0000000011111111,
		Port:                  5540,
		HostName:              "testbridge",
		Addresses:             []net.IP{net.ParseIP("192.0.2.1")},
		SessionIdleInterval:   5000,
		SessionActiveInterval: 300,
	})
	svc2 := mdns.BuildOperationalService(mdns.OperationalServiceConfig{
		CompressedFabricID:    [8]byte{0xAA, 0xBB, 0xCC, 0xDD, 0xEE, 0xFF, 0x00, 0x22},
		NodeID:                0x0000000022222222,
		Port:                  5540,
		HostName:              "testbridge",
		Addresses:             []net.IP{net.ParseIP("192.0.2.1")},
		SessionIdleInterval:   5000,
		SessionActiveInterval: 300,
	})
	if err := adv.Publish(ctx, svc1, mdns.EventStartup); err != nil {
		t.Fatalf("Publish svc1: %v", err)
	}
	if err := adv.Publish(ctx, svc2, mdns.EventStartup); err != nil {
		t.Fatalf("Publish svc2: %v", err)
	}

	if len(adv.Active()) != 2 {
		t.Fatalf("Active() before Close: len=%d, want 2", len(adv.Active()))
	}

	if err := adv.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

// TestParityMatterJS_Goodbye_CloseIsIdempotent verifies that calling Close
// twice does not panic or return an error.
// matter.js's close may be called again too: every call returns the promise of
// the first (#closing, MdnsServer.ts:437-440).
func TestParityMatterJS_Goodbye_CloseIsIdempotent(t *testing.T) {
	t.Parallel()

	adv := mdns.NewNoop()
	if err := adv.Close(); err != nil {
		t.Fatalf("first Close: %v", err)
	}
	if err := adv.Close(); err != nil {
		t.Fatalf("second Close (idempotent): %v", err)
	}
}

// TestParityMatterJS_Goodbye_WithdrawOperationalLeavesCommissionable
// verifies that withdrawing one service type does not affect a
// co-published service of a different type.
//
// matter.js registers each service by itself and withdraws one of them
// (#withdraw, MdnsServer.ts:172-185).
func TestParityMatterJS_Goodbye_WithdrawOperationalLeavesCommissionable(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	adv := mdns.NewNoop()

	opSvc := buildGoodbyeTestService(t)
	commSvc := mdns.BuildCommissionableService(mdns.CommissionableServiceConfig{
		InstanceID:        [8]byte{0x5A, 0x17, 0xC4, 0x9E, 0x20, 0xB3, 0x6D, 0xF8},
		Discriminator:     0x100,
		VendorID:          0xFFF1,
		ProductID:         0x8001,
		CommissioningMode: 1,
		DeviceTypeID:      0x000E,
		Port:              5540,
		HostName:          "testbridge",
		Addresses:         []net.IP{net.ParseIP("192.0.2.1")},
	})

	if err := adv.Publish(ctx, opSvc, mdns.EventStartup); err != nil {
		t.Fatalf("Publish operational: %v", err)
	}
	if err := adv.Publish(ctx, commSvc, mdns.EventStartup); err != nil {
		t.Fatalf("Publish commissionable: %v", err)
	}
	if len(adv.Active()) != 2 {
		t.Fatalf("Active() before Withdraw: len=%d, want 2", len(adv.Active()))
	}

	// Withdraw only the operational record.
	if err := adv.Withdraw(ctx, opSvc.InstanceName, opSvc.ServiceType); err != nil {
		t.Fatalf("Withdraw operational: %v", err)
	}

	active := adv.Active()
	if len(active) != 1 {
		t.Fatalf("Active() after Withdraw operational: len=%d, want 1", len(active))
	}
	if active[0].ServiceType != mdns.ServiceTypeCommissionable {
		t.Errorf("remaining service type=%q, want %q",
			active[0].ServiceType, mdns.ServiceTypeCommissionable)
	}
}

// buildGoodbyeTestService builds a minimal valid operational service
// record for use in goodbye parity tests.
func buildGoodbyeTestService(t *testing.T) mdns.Service {
	t.Helper()
	return mdns.BuildOperationalService(mdns.OperationalServiceConfig{
		CompressedFabricID:    [8]byte{0xAA, 0xBB, 0xCC, 0xDD, 0xEE, 0xFF, 0x00, 0x11},
		NodeID:                0x0000000012345678,
		Port:                  5540,
		HostName:              "testbridge",
		Addresses:             []net.IP{net.ParseIP("192.0.2.1")},
		SessionIdleInterval:   5000,
		SessionActiveInterval: 300,
	})
}

// TestParityMatterJS_OperationalInstanceQName pins the operational instance
// name client/discovery's OperationalQName queries to matter.js
// packages/protocol/src/mdns/MdnsConsts.ts:36-37 (getOperationalDeviceQname):
// the global fabric id and the node id in capital hexadecimal digits, a hyphen
// between them, under _matter._tcp.local — and to the name this module advertises for the same identity.
func TestParityMatterJS_OperationalInstanceQName(t *testing.T) {
	t.Parallel()
	// The compressed fabric id of connectedhomeip's
	// src/crypto/tests/TestChipCryptoPAL.cpp:2644 at 043d5633.
	cfid := [8]byte{0x87, 0xE1, 0xB0, 0x04, 0xE2, 0x35, 0xA1, 0x30}
	const node = uint64(0x0000_0000_0000_0A0B)
	const want = "87E1B004E235A130-0000000000000A0B._matter._tcp.local."
	if got := mdns.OperationalInstanceQName(cfid, datatype.NodeID(node)); got != want {
		t.Fatalf("qname = %q, want %q", got, want)
	}
	svc := mdns.BuildOperationalService(mdns.OperationalServiceConfig{CompressedFabricID: cfid, NodeID: datatype.NodeID(node), Port: 5540})
	if svc.FQDN() != want {
		t.Fatalf("advertised FQDN %q differs from the queried name %q", svc.FQDN(), want)
	}
}

// TestParityMatterJS_AddressSelectionPreference pins
// packages/general/src/net/ServerAddress.ts:SelectionPreference —
// IPV6_LINK_LOCAL < IPV6_ULA < IPV6 < IPV4.
func TestParityMatterJS_AddressSelectionPreference(t *testing.T) {
	t.Parallel()
	for ip, want := range map[string]int{
		"fe80::1":     0,
		"fd12::1":     1,
		"fc00::1":     1,
		"2001:db8::1": 2,
		"192.168.0.1": 3,
	} {
		addr := netip.MustParseAddr(ip)
		if got := mdns.SelectionPreference(addr); got != want {
			t.Errorf("SelectionPreference(%s) = %d, want %d", ip, got, want)
		}
	}
}
