// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package device

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/contract"

	"thingfabric.dev/go-fabric/cluster/spec"
	ecodef "thingfabric.dev/go-fabric/cluster/spec/ecosysteminformation"
	"thingfabric.dev/go-fabric/datatype"
)

// TestFabricScopedDefaults: Binding and EcosystemInformation, whose
// generated server refuses a fabric-scoped attribute, default to the core
// servers (matter.js BindingServer where Base mandates Binding,
// EcosystemInformationServer); OtaSoftwareUpdateRequestor stays the host's.
func TestFabricScopedDefaults(t *testing.T) {
	t.Parallel()
	bell, err := NewDoorbell(context.Background(), testOptions("bell"))
	if err != nil {
		t.Fatal(err)
	}
	if bell.Binding() == nil {
		t.Error("Doorbell mounts no default Binding")
	}
	if v, ok := bell.Binding().Underlying().MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0000); !ok || v == nil {
		t.Errorf("Binding list %v, %v", v, ok)
	}

	node, err := NewBridgedNode(context.Background(), testOptions("node"), ecodef.Declare{})
	if err != nil {
		t.Fatal(err)
	}
	eco := node.EcosystemInformation()
	if eco == nil {
		t.Fatal("BridgedNode mounts no EcosystemInformation when opted in")
	}
	for _, attr := range []datatype.AttributeID{ecodef.AttrDeviceDirectory, ecodef.AttrLocationDirectory} {
		v, ok := eco.Underlying().MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), attr)
		list, isList := v.(spec.List[spec.Encodable])
		if !ok || !isList || len(list) != 0 {
			t.Errorf("attribute 0x%04X = %v (%T), want an empty list", attr, v, v)
		}
	}

	if _, err := NewDoorbell(context.Background(), testOptions("b2"), withInitial(0x001E, map[datatype.AttributeID]any{0: nil})); !errors.Is(err, ErrConfiguration) {
		t.Errorf("initial values for Binding: %v, want ErrConfiguration", err)
	}
	if _, err := NewOtaRequestor(context.Background(), testOptions("ota")); !errors.Is(err, ErrNoDefaultServer) {
		t.Errorf("OtaRequestor without its requestor: %v, want ErrNoDefaultServer", err)
	}
}
