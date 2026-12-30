// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package core

import (
	"errors"
	"testing"

	bdbidef "thingfabric.dev/go-fabric/cluster/spec/bridgeddevicebasicinformation"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/datatype"
)

// TestParityMatterJS_BridgedIdentityIsRefused pins matter.js
// basic-information-validators.ts:32-40 at 2fc8945be (validateBasicInfoAttributes,
// which the bridged server runs): a vendorId that is set and 0 or above
// 0xfff4, and a productId of 0, are an ImplementationError — refused, not
// warned.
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
	for name, st := range map[string]bdbidef.Patch{
		"VendorID 0xFFF5": {VendorId: new(datatype.VendorID(0xFFF5))},
		"VendorID 0":      {VendorId: new(datatype.VendorID(0))},
		"ProductID 0":     {ProductId: new(uint16(0))},
		"no UniqueID":     {UniqueId: new("")},
	} {
		if _, err := NewBridgedDeviceBasicInformation(BridgedConfig{Version: versiontest.Profile(), UniqueID: "u", Stated: st}); !errors.Is(err, ErrBridgedIdentity) {
			t.Errorf("a server with %s: %v, want ErrBridgedIdentity", name, err)
		}
	}
}
