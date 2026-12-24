// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2021 Project CHIP Authors, Apache-2.0.

// Parity tests for mDNS server query-handling behaviour against matter.js HEAD.
//
// matter.js reference: packages/protocol/test/mdns/MdnsServerTest.ts
//
// go-fabric mapping:
//   The wire-level cases of MdnsServerTest.ts run against the
//   [Responder]'s answer engine in responder_server_parity_matterjs_test.go.
//   This file keeps the structural anchors on the [Advertiser] contract
//   (the record is in the Active set, an unknown name is not, the record
//   content the builders produce) that hold for every advertiser, [Noop]
//   included.

package mdns_test

import (
	"context"
	"net"
	"testing"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/mdns"
)

// ─── Server responds to standard queries ─────────────────────────────────────

// TestParityMdnsServer_RespondsToANYQuery verifies that after publishing a
// service the advertiser's Active() set reflects the record.
//
// Mirrors matter.js packages/protocol/test/mdns/MdnsServerTest.ts:109 at effbe2151
// (case "server responds to an ANY query with different Query messageTypes (Query)").
//
// Note: wire-level DNS encode/decode is not exposed in the go-fabric
// Advertiser interface; the test validates the structural invariant
// (record is in Active set) rather than the wire bytes.
func TestParityMdnsServer_RespondsToANYQuery(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	adv := mdns.NewNoop()
	svc := buildMdnsParityTestService(t, 0x01)

	if err := adv.Publish(ctx, svc); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	if len(adv.Active()) != 1 {
		t.Fatalf("Active() after Publish: len=%d, want 1", len(adv.Active()))
	}
}

// ─── Unknown names and host names ────────────────────────────────────────────

// TestParityMdnsServer_NoResponseForUnknownName: Active lists the published
// service and no name that was not published. The answer engine's side,
// matter.js's case "does not respond to queries for names we do not serve"
// (MdnsServerTest.ts:1343 at effbe2151), is ported in
// responder_server_parity_matterjs_test.go.
func TestParityMdnsServer_NoResponseForUnknownName(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	adv := mdns.NewNoop()

	svc := buildMdnsParityTestService(t, 0x02)
	if err := adv.Publish(ctx, svc); err != nil {
		t.Fatalf("Publish: %v", err)
	}

	// The active set should contain only the published service, not unrelated names.
	active := adv.Active()
	for _, a := range active {
		if a.InstanceName == "UNKNOWN-INSTANCE" {
			t.Error("unexpected UNKNOWN-INSTANCE found in Active()")
		}
	}
}

// TestParityMdnsServer_RespondsToHostARecordByHostname: the service in
// Active carries a host name. The query for it, matter.js's case "responds
// to A-record host name even though it differs from the service qname"
// (MdnsServerTest.ts:1373 at effbe2151), is ported in
// responder_server_parity_matterjs_test.go.
func TestParityMdnsServer_RespondsToHostARecordByHostname(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	adv := mdns.NewNoop()

	svc := buildMdnsParityTestService(t, 0x03)
	if err := adv.Publish(ctx, svc); err != nil {
		t.Fatalf("Publish: %v", err)
	}

	active := adv.Active()
	if len(active) != 1 {
		t.Fatalf("Active() len=%d, want 1", len(active))
	}
	if active[0].HostName == "" {
		t.Error("HostName must be non-empty for A-record lookup")
	}
}

// TestParityMdnsServer_RecordsGeneratorReplacement: after a service is
// withdrawn and another published, Active lists the new name alone. The
// queries for both names, matter.js's case "picks up new names after the
// records generator is replaced" (MdnsServerTest.ts:1558 at effbe2151), are
// ported in responder_server_parity_matterjs_test.go.
func TestParityMdnsServer_RecordsGeneratorReplacement(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	adv := mdns.NewNoop()

	old := buildMdnsParityTestService(t, 0x04)
	if err := adv.Publish(ctx, old); err != nil {
		t.Fatalf("Publish old: %v", err)
	}

	// Withdraw the old record and publish a new one with a different name.
	if err := adv.Withdraw(ctx, old.InstanceName, old.ServiceType); err != nil {
		t.Fatalf("Withdraw old: %v", err)
	}

	newSvc := buildMdnsParityTestService(t, 0x05)
	if err := adv.Publish(ctx, newSvc); err != nil {
		t.Fatalf("Publish new: %v", err)
	}

	active := adv.Active()
	if len(active) != 1 {
		t.Fatalf("Active() len=%d, want 1 (old replaced by new)", len(active))
	}
	// Old name must no longer be in the active set.
	if active[0].InstanceName == old.InstanceName {
		t.Errorf("old instance name still in Active() after replacement")
	}
}

// ─── Commissionable TXT-schema lock ──────────────────────────────────────────

// TestParityMdnsServer_CommissionableTXTSchemaLock verifies the keys
// BuildCommissionableService always writes for a device with a vendor id: D,
// VP, CM, DT, SII, SAI, SAT and PH. Of these the specification makes VP
// (§4.3.1.6), DT (§4.3.1.8), PH (§4.3.1.11) and the three intervals (§4.3.4)
// optional.
//
// matter.js writes D, CM, DT and PH always and VP unless the record is
// privacy masked
// (packages/protocol/src/advertisement/mdns/CommissionableMdnsAdvertisement.ts:73-99
// at effbe2151), and SII, SAI and SAT only off their defaults
// (MdnsAdvertisement.ts:187-208, an ICD apart); the builder writes those
// three always (BD-mDNS-SAT-AlwaysEmitted). connectedhomeip knows the same
// key names (txtFieldInfo, src/lib/dnssd/TxtFields.h:96-109 at 043d5633).
func TestParityMdnsServer_CommissionableTXTSchemaLock(t *testing.T) {
	t.Parallel()

	svc := mdns.BuildCommissionableService(mdns.CommissionableServiceConfig{
		InstanceID:        [8]byte{0xAA, 0xBB, 0xCC, 0xDD, 0xEE, 0xFF, 0x00, 0x44},
		Discriminator:     0x0ABC,
		VendorID:          0xFFF1,
		ProductID:         0x8001,
		CommissioningMode: 1,
		DeviceTypeID:      0x000E,
		Port:              5540,
		HostName:          "testbridge",
		Addresses:         []net.IP{net.ParseIP("192.0.2.1")},
		// Zero SII/SAI/SAT/PH → must resolve to spec defaults, not omit the keys.
	})

	// Build a map of TXT key → value for O(1) lookup.
	txtMap := make(map[string]string, len(svc.TXT))
	for _, rec := range svc.TXT {
		txtMap[rec.Key] = rec.Value
	}

	// The keys the builder always writes for a device with a vendor id:
	required := []string{"D", "VP", "CM", "DT", "SII", "SAI", "SAT", "PH"}
	for _, key := range required {
		if _, ok := txtMap[key]; !ok {
			t.Errorf("commissionable TXT missing key %q, which BuildCommissionableService always writes", key)
		}
	}

	// SAI default must be 300 ms (not 0) per matter.js SessionIntervals.defaults.activeInterval.
	if sai := txtMap["SAI"]; sai == "0" || sai == "" {
		t.Errorf("commissionable SAI=%q, want 300 (matter.js SessionIntervals.defaults)", sai)
	}
	// SII default must resolve to a non-zero value (500 ms — matter.js
	// SessionIntervals.defaults.idleInterval), not be omitted.
	if sii := txtMap["SII"]; sii == "0" || sii == "" {
		t.Errorf("commissionable SII=%q, want the 500 ms idle default (matter.js SessionIntervals)", sii)
	}
}

// ─── Operational SII and SAI defaults ────────────────────────────────────────

// TestParityMdnsServer_OperationalSIIFloor500ms verifies that the operational
// `_matter._tcp` record carries SII=500 and SAI=300 when the caller passes
// zero, the module's "use the default".
//
// The values are matter.js's SessionIntervals.defaults, 500 ms idle and
// 300 ms active (packages/protocol/src/session/SessionIntervals.ts:45-49 at
// effbe2151). matter.js leaves a key at its default out of the record
// (MdnsAdvertisement.ts:192-208); the builder writes it
// (BD-mDNS-SAT-AlwaysEmitted).
func TestParityMdnsServer_OperationalSIIFloor500ms(t *testing.T) {
	t.Parallel()

	svc := mdns.BuildOperationalService(mdns.OperationalServiceConfig{
		CompressedFabricID: [8]byte{0xAA, 0xBB, 0xCC, 0xDD, 0xEE, 0xFF, 0x00, 0x55},
		NodeID:             0x0000000099887766,
		Port:               5540,
		HostName:           "testbridge",
		Addresses:          []net.IP{net.ParseIP("192.0.2.1")},
		// Zeros resolve to the defaults, 500 and 300.
		SessionIdleInterval:   0,
		SessionActiveInterval: 0,
	})

	txtMap := make(map[string]string, len(svc.TXT))
	for _, rec := range svc.TXT {
		txtMap[rec.Key] = rec.Value
	}

	// SII must be 500 ms, the default.
	sii := txtMap["SII"]
	if sii != "500" {
		t.Errorf("operational SII=%q, want 500 (matter.js SessionIntervals.defaults.idleInterval)", sii)
	}

	// SAI must be 300ms.
	sai := txtMap["SAI"]
	if sai != "300" {
		t.Errorf("operational SAI=%q, want 300 (matter.js SessionIntervals.defaults.activeInterval)", sai)
	}

	// 5000 ms is no default of either record.
	if sii == "5000" {
		t.Errorf("operational SII=5000ms, want the 500 ms default")
	}
}

// ─── helpers ──────────────────────────────────────────────────────────────────

// buildMdnsParityTestService builds a minimal operational service record for
// parity tests. seed differentiates concurrent test instances.
func buildMdnsParityTestService(t *testing.T, seed byte) mdns.Service {
	t.Helper()
	var cfabric [8]byte
	cfabric[0] = seed
	return mdns.BuildOperationalService(mdns.OperationalServiceConfig{
		CompressedFabricID:    cfabric,
		NodeID:                datatype.NodeID(uint64(seed)*0x1000 + 1),
		Port:                  5540,
		HostName:              "testbridge",
		Addresses:             []net.IP{net.ParseIP("192.0.2.1")},
		SessionIdleInterval:   5000,
		SessionActiveInterval: 300,
	})
}
