// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package setup

import (
	"bytes"
	"regexp"
	"testing"

	"thingfabric.dev/go-fabric/internal/paritytest"
)

// qrTLVFromSpecs is a TLV structure PairingCodeSchemaTest.ts marks as taken
// from the specification.
var qrTLVFromSpecs = regexp.MustCompile(`Bytes\.fromHex\("([0-9A-F]+)"\); // from Specs`)

// TestQrCodeTlvDataPinnedParityMatterJS reads the two structures from the
// matter.js checkout at the pin: they decode as the structures
// TestQrCodeTlvDataParityMatterJS uses in their place, which have the same
// elements, tags and lengths. Without the checkout it skips
// (paritytest.PinnedMatterJS).
func TestQrCodeTlvDataPinnedParityMatterJS(t *testing.T) {
	src, missing, err := paritytest.PinnedMatterJS(t.Context(), "packages/types/test/schema/PairingCodeSchemaTest.ts")
	if err != nil {
		t.Fatal(err)
	}
	if missing != "" {
		t.Skipf("not run, no matter.js checkout to read: %s; make pinned-examples-check runs it", missing)
	}
	theirs := qrTLVFromSpecs.FindAllSubmatch(src, -1)
	ours := []string{"152C000A3430373138323235363318", "152C81065769646765742C000A3430373138323235363318"}
	if len(theirs) != len(ours) {
		t.Fatalf("matter.js marks %d structures, want %d", len(theirs), len(ours))
	}
	for i, m := range theirs {
		original, own := mustHex(t, string(m[1])), mustHex(t, ours[i])
		if len(original) != len(own) {
			t.Fatalf("structure %d: %d bytes, matter.js's %d", i, len(own), len(original))
		}
		a, err := DecodeExtra(own)
		if err != nil {
			t.Fatal(err)
		}
		b, err := DecodeExtra(original)
		if err != nil {
			t.Fatalf("matter.js's structure %d: %v", i, err)
		}
		if len(b.SerialNumber) != 10 || b.SerialNumberNumeric || len(a.SerialNumber) != 10 || a.SerialNumberNumeric {
			t.Errorf("structure %d: serial numbers %q and %q, want ten characters as strings", i, a.SerialNumber, b.SerialNumber)
		}
		if !bytes.Equal(b.Raw, original) || len(a.Vendor) != i || len(b.Vendor) != i {
			t.Errorf("structure %d: %+v and %+v", i, a, b)
		}
		// The vendor's element under tag 0x81 comes first in the second one.
		if i == 1 && (!bytes.Equal(own[:4], original[:4]) || !bytes.Equal(a.Vendor[0x81], own[1:10]) || !bytes.Equal(b.Vendor[0x81], original[1:10])) {
			t.Errorf("vendor elements %x and %x", a.Vendor[0x81], b.Vendor[0x81])
		}
	}
}
