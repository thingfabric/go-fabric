// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core

import (
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/datatype"
)

// TestParityMatterJS_BridgedIdentityIsRefused pins matter.js
// basic-information-validators.ts:32-40 at effbe2151 (validateBasicInfoAttributes,
// which the bridged server runs): a vendorId that is set and 0 or above
// 0xfff4, and a productId of 0, are an ImplementationError — refused, not
// warned (W2-D5c).
func TestParityMatterJS_BridgedIdentityIsRefused(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		vid    datatype.VendorID
		stated bool
		ok     bool
	}{
		{0, false, true}, {0, true, false}, {1, true, true}, {0xFFF4, true, true}, {0xFFF5, true, false}, {0xFFFF, true, false},
	} {
		if err := CheckBridgedVendorID(c.vid, c.stated); (err == nil) != c.ok || (err != nil && !errors.Is(err, ErrBridgedIdentity)) {
			t.Errorf("VendorID 0x%04X stated=%v: %v, want ok=%v", uint16(c.vid), c.stated, err, c.ok)
		}
	}
	for _, c := range []struct {
		pid    uint16
		stated bool
		ok     bool
	}{{0, false, true}, {0, true, false}, {1, true, true}, {0xFFFF, true, true}} {
		if err := CheckBridgedProductID(c.pid, c.stated); (err == nil) != c.ok {
			t.Errorf("ProductID 0x%04X stated=%v: %v, want ok=%v", c.pid, c.stated, err, c.ok)
		}
	}
	if _, err := NewBridgedDeviceBasicInformation(BridgedConfig{UniqueID: "u", VendorID: 0xFFF5}); !errors.Is(err, ErrBridgedIdentity) {
		t.Errorf("a server with VendorID 0xFFF5: %v, want ErrBridgedIdentity", err)
	}
}
