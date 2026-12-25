// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2021 Project CHIP Authors, Apache-2.0.

package mdns

import (
	"bytes"
	"net"
	"testing"
)

// TestDiagnoseIgnoresANilAddressEntry pins the skip in the address walk.
// A Service assembled from partly-parsed input can carry a nil entry —
// net.ParseIP returns nil for anything it cannot read — and the walk has
// to step over it. Reading through a nil net.IP would panic inside the
// diagnostic, which is the one place that must stay usable when the
// advertisement is already malformed.
//
// The routable address alongside it must still be seen, so the record
// does not additionally report as address-less.
func TestDiagnoseIgnoresANilAddressEntry(t *testing.T) {
	t.Parallel()

	findings := Diagnose([]Service{{
		InstanceName: "x",
		ServiceType:  ServiceTypeOperational,
		Port:         5540,
		Addresses:    []net.IP{nil, net.ParseIP("192.168.1.40")},
	}})
	for _, code := range []string{"no_addresses", "container_internal_address"} {
		if hasCode(findings, code) {
			t.Errorf("a nil address entry produced %q; findings = %v", code, codes(findings))
		}
	}
}

// TestDiagnoseReportsARecordWithOnlyNilAddresses covers the other side of
// the same skip: when every entry is unreadable the record really does
// tell a controller nothing to connect to, and the diagnostic must say
// so rather than pass the record as healthy.
func TestDiagnoseReportsARecordWithOnlyNilAddresses(t *testing.T) {
	t.Parallel()

	findings := Diagnose([]Service{{
		InstanceName: "x",
		ServiceType:  ServiceTypeOperational,
		Port:         5540,
		Addresses:    []net.IP{nil},
	}})
	// The slice is non-empty, so the "no_addresses" arm does not fire;
	// some finding must, since a record with no readable address has no
	// AAAA. Which one is not checked.
	if len(findings) == 0 {
		t.Fatal("a record whose only address is unreadable produced no findings")
	}
}

// TestMustGenerateRotatingIDMatchesGenerateRotatingID pins the
// non-panicking path of the Must wrapper. It exists so first-boot wiring
// fails loudly on a short UniqueID; on a valid one it must return
// exactly what [GenerateRotatingID] returns, not a second derivation.
func TestMustGenerateRotatingIDMatchesGenerateRotatingID(t *testing.T) {
	t.Parallel()

	uniqueID := bytes.Repeat([]byte{0x5A}, RotatingIDUniqueIDLength)
	const counter uint16 = 7

	got := MustGenerateRotatingID(uniqueID, counter)
	if want := GenerateRotatingID(uniqueID, counter); got != want {
		t.Fatalf("MustGenerateRotatingID = %q, want %q", got, want)
	}
	// 2-byte counter prefix + 16-byte hash suffix, hex-encoded: 36
	// characters (chip AdditionalDataPayloadGenerator.cpp:105-107,
	// generateRotatingDeviceIdAsBinary).
	if len(got) != 36 {
		t.Errorf("rotating id length = %d, want 36 hex characters", len(got))
	}
}
