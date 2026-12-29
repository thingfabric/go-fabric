// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/core"
	bidef "thingfabric.dev/go-fabric/cluster/spec/basicinformation"
	bdbidef "thingfabric.dev/go-fabric/cluster/spec/bridgeddevicebasicinformation"
	"thingfabric.dev/go-fabric/datatype"
)

// TestBridgedBasicInfoServesNodeLabelAndSerialNumberOnlyWhenStated:
// SerialNumber and NodeLabel are optional and served only
// when the host stated them — no SerialNumber is derived from UniqueID; a
// NodeLabel the host did not state is not listed, not read and not
// writable; an empty label the host stated is served.
func TestBridgedBasicInfoServesNodeLabelAndSerialNumberOnlyWhenStated(t *testing.T) {
	t.Parallel()
	b, err := core.NewBridgedDeviceBasicInformation(core.BridgedConfig{Version: versiontest.Profile(), UniqueID: "0123456789abcdef0123456789abcdef", Reachable: true})
	if err != nil {
		t.Fatal(err)
	}
	attrs := b.MatterDescribe().Attributes
	for _, a := range []datatype.AttributeID{bdbidef.AttrSerialNumber, bdbidef.AttrNodeLabel} {
		if slices.Contains(attrs, a) {
			t.Errorf("attribute 0x%04X listed although the host stated none", a)
		}
		if _, ok := b.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), a); ok {
			t.Errorf("attribute 0x%04X read although the host stated none", a)
		}
	}
	if slices.Contains(b.MatterDescribe().Reportable, bdbidef.AttrNodeLabel) {
		t.Error("NodeLabel reportable although not served")
	}
	_, err = b.MatterWrite(contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1}), bdbidef.AttrNodeLabel, "kitchen")
	if statusOf(err) != contract.StatusUnsupportedAttribute {
		t.Errorf("NodeLabel write when not served: %v, want UNSUPPORTED_ATTRIBUTE", err)
	}

	stated, err := core.NewBridgedDeviceBasicInformation(core.BridgedConfig{Version: versiontest.Profile(), UniqueID: "0123456789abcdef0123456789abcdef", Stated: bdbidef.Patch{NodeLabel: new(""), SerialNumber: new("SN-1")}})
	if err != nil {
		t.Fatal(err)
	}
	if v, ok := stated.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), bdbidef.AttrNodeLabel); !ok || v != "" {
		t.Errorf("stated empty NodeLabel = %v, %v; want served as empty", v, ok)
	}
	if v, ok := stated.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), bdbidef.AttrSerialNumber); !ok || v != "SN-1" {
		t.Errorf("stated SerialNumber = %v, %v", v, ok)
	}
}

// TestBridgedBasicInfoRefusesValuesBeyondTheirConstraint: a description with
// a value its attribute does not admit is refused, at construction and when
// the server is described anew, which then keeps what it served.
func TestBridgedBasicInfoRefusesValuesBeyondTheirConstraint(t *testing.T) {
	t.Parallel()
	long := func(n int) *string { return new(strings.Repeat("x", n)) }
	b, err := core.NewBridgedDeviceBasicInformation(core.BridgedConfig{Version: versiontest.Profile(), UniqueID: "u", Stated: bdbidef.Patch{SerialNumber: new("SN-1")}})
	if err != nil {
		t.Fatal(err)
	}
	for name, cfg := range map[string]core.BridgedConfig{
		"UniqueId stated":       {Version: versiontest.Profile(), UniqueID: "u", Stated: bdbidef.Patch{UniqueId: long(33)}},
		"UniqueId":              {Version: versiontest.Profile(), UniqueID: *long(33)},
		"ManufacturingDate":     {Version: versiontest.Profile(), UniqueID: "u", Stated: bdbidef.Patch{ManufacturingDate: new("2026")}},
		"HardwareVersionString": {Version: versiontest.Profile(), UniqueID: "u", Stated: bdbidef.Patch{HardwareVersionString: new("")}},
		"SoftwareVersionString": {Version: versiontest.Profile(), UniqueID: "u", Stated: bdbidef.Patch{SoftwareVersionString: long(65)}},
		"VendorName":            {Version: versiontest.Profile(), UniqueID: "u", Stated: bdbidef.Patch{VendorName: long(33)}},
		"ProductName":           {Version: versiontest.Profile(), UniqueID: "u", Stated: bdbidef.Patch{ProductName: long(33)}},
		"ProductLabel":          {Version: versiontest.Profile(), UniqueID: "u", Stated: bdbidef.Patch{ProductLabel: long(65)}},
		"PartNumber":            {Version: versiontest.Profile(), UniqueID: "u", Stated: bdbidef.Patch{PartNumber: long(33)}},
		"ProductUrl":            {Version: versiontest.Profile(), UniqueID: "u", Stated: bdbidef.Patch{ProductUrl: long(257)}},
		"SerialNumber":          {Version: versiontest.Profile(), UniqueID: "u", Stated: bdbidef.Patch{SerialNumber: long(33)}},
		"NodeLabel":             {Version: versiontest.Profile(), UniqueID: "u", Stated: bdbidef.Patch{NodeLabel: long(33)}},
		"ProductAppearance":     {Version: versiontest.Profile(), UniqueID: "u", Stated: bdbidef.Patch{ProductAppearance: &bidef.ProductAppearanceStruct{Finish: 200}}},
	} {
		attribute, _, _ := strings.Cut(name, " ")
		if _, err := core.NewBridgedDeviceBasicInformation(cfg); err == nil || !strings.Contains(err.Error(), attribute) {
			t.Errorf("%s: construction: %v, want a refusal naming the attribute", name, err)
		}
		if err := b.Describe(cfg); err == nil {
			t.Errorf("%s: Describe took it", name)
		}
	}
	if v, _ := b.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), bdbidef.AttrSerialNumber); v != "SN-1" {
		t.Errorf("SerialNumber %v after the refused descriptions, want the one served before", v)
	}
	if _, err := core.NewBridgedDeviceBasicInformation(core.BridgedConfig{Version: versiontest.Profile(), UniqueID: *long(32), Stated: bdbidef.Patch{ManufacturingDate: long(8), ProductUrl: long(256)}}); err != nil {
		t.Errorf("values at their bounds: %v", err)
	}
}
