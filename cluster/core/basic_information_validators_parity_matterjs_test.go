// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// A port of matter.js packages/node/test/behaviors/basic-information/BasicInformationValidatorsTest.ts
// at 2fc8945be: the VendorID/ProductID identity check of
// validateBasicInfoAttributes (basic-information-validators.ts:29-40).
//
// matter.js calls the validator directly; BasicInformationServer.ts:118 and
// BridgedDeviceBasicInformationServer.ts:45 call it from initialize. The Go
// validators run in the constructors (core.NewBasicInformation,
// core.NewBridgedDeviceBasicInformation), so a thrown ImplementationError is
// a constructor error here. The five identity cases are
// TestBasicInfo_ValidationVendorIDZero, …AboveFFF4, …ProductIDZero,
// …VendorID0001Accepted and …VendorIDFFF4Accepted (basic_information_test.go),
// the last with the upper bound 0xFFF4 where matter.js accepts 0xFFF1;
// this file ports the sixth.
package core_test

import (
	"context"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/core"
	bdbidef "thingfabric.dev/go-fabric/cluster/spec/bridgeddevicebasicinformation"
	"thingfabric.dev/go-fabric/datatype"
)

// TestBasicInformationValidatorsSkipsAbsentIdentity ports "skips the check
// when VendorID/ProductID are absent (optional on bridged devices)"
// (BasicInformationValidatorsTest.ts:40-42): a state with uniqueId "abc"
// and serialNumber "def" and no vendorId/productId passes. On a Go bridged
// device an absent VendorID/ProductID is one not stated; the constructor
// accepts it and the two attributes are not served.
func TestBasicInformationValidatorsSkipsAbsentIdentity(t *testing.T) {
	t.Parallel()
	b, err := core.NewBridgedDeviceBasicInformation(core.BridgedConfig{
		Version:  versiontest.Profile(),
		UniqueID: "abc", Stated: bdbidef.Patch{SerialNumber: new("def")}, NodeLabel: "bridged", Reachable: true,
	})
	if err != nil {
		t.Fatalf("NewBridgedDeviceBasicInformation without VendorID/ProductID: %v, want no error", err)
	}
	attrs := b.MatterDescribe().Attributes
	for _, id := range []uint32{0x0002, 0x0004} { // VendorID, ProductID
		if slices.Contains(attrs, datatype.AttributeID(id)) {
			t.Errorf("attribute 0x%04X served although absent", id)
		}
	}
	if v, ok := b.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x000F); !ok || v != "def" { // SerialNumber
		t.Errorf("SerialNumber = %v, %v; want def", v, ok)
	}
}
