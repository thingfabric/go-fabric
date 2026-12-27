// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package discovery

import (
	"reflect"
	"testing"

	"thingfabric.dev/go-fabric/datatype"
)

// TestIdentifierCriteria: an identifier reads back as what its constructor
// was given, one field alone, or a vendor with its product; the zero value
// reads back empty.
func TestIdentifierCriteria(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		id   Identifier
		want Criteria
	}{
		"instance":            {ByInstanceID("ABCD"), Criteria{InstanceID: new("ABCD")}},
		"long discriminator":  {ByLongDiscriminator(0), Criteria{LongDiscriminator: new(uint16(0))}},
		"short discriminator": {ByShortDiscriminator(15), Criteria{ShortDiscriminator: new(uint8(15))}},
		"vendor":              {ByVendor(0xFFF1), Criteria{VendorID: new(datatype.VendorID(0xFFF1))}},
		"vendor and product":  {ByVendorProduct(0xFFF1, 0), Criteria{VendorID: new(datatype.VendorID(0xFFF1)), ProductID: new(uint16(0))}},
		"product":             {ByProduct(0x8001), Criteria{ProductID: new(uint16(0x8001))}},
		"device type":         {ByDeviceType(0x100), Criteria{DeviceType: new(datatype.DeviceTypeID(0x100))}},
		"any":                 {AnyCommissionable(), Criteria{}},
	} {
		if got := tc.id.Criteria(); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: %+v, want %+v", name, got, tc.want)
		}
	}
}
