// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package specserver_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/spec"
	hepa "thingfabric.dev/go-fabric/cluster/spec/hepafiltermonitoring"
	"thingfabric.dev/go-fabric/cluster/spec/icdmanagement"
	"thingfabric.dev/go-fabric/cluster/spec/smokecoalarm"
	"thingfabric.dev/go-fabric/cluster/spec/temperaturemeasurement"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/datatype"
)

// TestServerDefaults starts a served attribute the host gives no value at
// its model default (a uint16 0, a bool false), and leaves one whose
// definition states no default absent.
func TestServerDefaults(t *testing.T) {
	t.Parallel()
	temp, err := specserver.New(temperaturemeasurement.Definition(versiontest.Profile()), specserver.Selection{Attributes: []datatype.AttributeID{temperaturemeasurement.AttrTolerance}}, specserver.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if v, ok := temp.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), temperaturemeasurement.AttrTolerance); !ok || v != uint16(0) {
		t.Errorf("Tolerance %#v (%v)", v, ok)
	}
	if v, ok := temp.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), temperaturemeasurement.AttrMeasuredValue); ok {
		t.Errorf("MeasuredValue states no default, got %#v", v)
	}
	smoke, err := specserver.New(smokecoalarm.Definition(versiontest.Profile()), specserver.Selection{Features: uint32(smokecoalarm.FeatureSmokeAlarm), Attributes: []datatype.AttributeID{smokecoalarm.AttrUnmounted}}, specserver.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if v, ok := smoke.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), smokecoalarm.AttrUnmounted); !ok || v != false {
		t.Errorf("Unmounted %#v (%v)", v, ok)
	}
	if _, err := specserver.New(icdmanagement.Definition(versiontest.Profile()), specserver.Selection{}, specserver.Config{}); err != nil {
		t.Errorf("an unserved fabric-scoped attribute does not matter: %v", err)
	}
}

// TestServerListAndStructConstraints holds a list value to its length
// constraint and each struct entry to its field constraints.
func TestServerListAndStructConstraints(t *testing.T) {
	t.Parallel()
	srv := hepaServer(t, specserver.Config{})
	for _, c := range []struct {
		name  string
		value any
	}{
		{"six entries, max 5", slices.Repeat(products, 6)},
		{"identifier longer than 20", spec.List[hepa.ReplacementProductStruct]{{ProductIdentifierValue: "123456789012345678901"}}},
		{"identifier type not defined", spec.List[hepa.ReplacementProductStruct]{{ProductIdentifierType: 9}}},
		{"not a list", "x"},
		{"entries not structs", []int{1}},
	} {
		if err := srv.Set(context.Background(), hepa.AttrReplacementProductList, c.value); !errors.Is(err, specserver.ErrInvalidValue) {
			t.Errorf("%s: %v", c.name, err)
		}
	}
	if err := srv.Set(context.Background(), hepa.AttrReplacementProductList, slices.Repeat(products, 5)); err != nil {
		t.Errorf("five entries: %v", err)
	}
	if _, err := srv.CheckValue(0x30, nil, nil); statusOf(err) != contract.StatusUnsupportedAttribute {
		t.Errorf("an attribute the cluster does not define: %v", err)
	}
}
