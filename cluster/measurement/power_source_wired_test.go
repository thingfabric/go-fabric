// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package measurement_test

import (
	"context"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/cluster/measurement"
	"thingfabric.dev/go-fabric/cluster/spec"
	psdef "thingfabric.dev/go-fabric/cluster/spec/powersource"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// mainsSource is a mains-powered device's power source: it states the
// Wired selection and carries no battery reading.
type mainsSource struct{ current contract.WiredCurrent }

func (mainsSource) MatterMeasurementClass() contract.MeasurementClass {
	return contract.MeasurementBattery
}

func (m mainsSource) MatterPowerSourceSelection() contract.PowerSourceSelection {
	return contract.PowerSourceSelection{Wired: true, WiredCurrent: m.current}
}

// lowBattery is a battery reading that states the zero selection.
type lowBattery struct{ fakeBool }

func (lowBattery) MatterPowerSourceSelection() contract.PowerSourceSelection {
	return contract.PowerSourceSelection{}
}

// TestPowerSourceProjectionWired: a source whose selection is Wired
// materialises the Wired PowerSource — FeatureMap WIRED, WiredCurrentType
// from the selection (AC for the zero value, matter.js's default,
// PowerSourceServer.ts:57-61 at 2fc8945be), Description "Mains power", no
// battery attribute, EndpointList its endpoint; a source stating the zero
// selection is a battery.
func TestPowerSourceProjectionWired(t *testing.T) {
	t.Parallel()
	mc := contract.MeasurementContext{Version: versiontest.Current, EndpointID: 7}
	for _, c := range []struct {
		src  contract.PowerSourceSelectionSource
		want psdef.WiredCurrentTypeEnum
	}{
		{mainsSource{}, psdef.WiredCurrentTypeAc},
		{mainsSource{contract.WiredCurrentDC}, psdef.WiredCurrentTypeDc},
	} {
		if !c.src.MatterPowerSourceSelection().Wired {
			t.Fatal("the source states no Wired selection")
		}
		srvs := measurement.FromMeasurementClass(contract.MeasurementBattery, c.src, mc)
		if len(srvs) != 1 {
			t.Fatalf("%d servers, want 1", len(srvs))
		}
		s := srvs[0]
		if fm, _ := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), spec.AttrFeatureMap); fm != uint32(psdef.FeatureWired) {
			t.Errorf("FeatureMap %v, want WIRED", fm)
		}
		if v, _ := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), psdef.AttrWiredCurrentType); v != uint8(c.want) {
			t.Errorf("WiredCurrentType %v, want %v", v, c.want)
		}
		if v, _ := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), psdef.AttrDescription); v != "Mains power" {
			t.Errorf("Description %v", v)
		}
		if v, ok := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), psdef.AttrBatChargeLevel); ok {
			t.Errorf("BatChargeLevel reads %v on a wired source", v)
		}
		if v, _ := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), psdef.AttrEndpointList); !slices.Equal(v.([]datatype.EndpointNumber), []datatype.EndpointNumber{7}) {
			t.Errorf("EndpointList %v, want [7]", v)
		}
	}
	srvs := measurement.FromMeasurementClass(contract.MeasurementBattery, lowBattery{fakeBool{class: contract.MeasurementBattery, val: true, obs: true}}, mc)
	if fm, _ := srvs[0].MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), spec.AttrFeatureMap); fm != uint32(psdef.FeatureBattery) {
		t.Errorf("the zero selection: FeatureMap %v, want BAT", fm)
	}
}

// replaceableBattery is a battery reading that states its battery's
// replaceability.
type replaceableBattery struct {
	fakeBool
	r contract.BatteryReplaceability
}

func (b replaceableBattery) MatterPowerSourceSelection() contract.PowerSourceSelection {
	return contract.PowerSourceSelection{BatteryReplaceability: b.r}
}

// TestPowerSourceBatteryReplaceability: BatReplaceability is the host's
// statement on its selection, user replaceable when it states none.
func TestPowerSourceBatteryReplaceability(t *testing.T) {
	t.Parallel()
	mc := contract.MeasurementContext{Version: versiontest.Current, EndpointID: 7}
	for _, c := range []struct {
		src  any
		want psdef.BatReplaceabilityEnum
	}{
		{fakeBool{class: contract.MeasurementBattery}, psdef.BatReplaceabilityUserReplaceable},
		{lowBattery{fakeBool{class: contract.MeasurementBattery}}, psdef.BatReplaceabilityUserReplaceable},
		{replaceableBattery{fakeBool{class: contract.MeasurementBattery}, contract.BatteryNotReplaceable}, psdef.BatReplaceabilityNotReplaceable},
		{replaceableBattery{fakeBool{class: contract.MeasurementBattery}, contract.BatteryFactoryReplaceable}, psdef.BatReplaceabilityFactoryReplaceable},
		{replaceableBattery{fakeBool{class: contract.MeasurementBattery}, contract.BatteryReplaceabilityUnspecified}, psdef.BatReplaceabilityUnspecified},
	} {
		srvs := measurement.FromMeasurementClass(contract.MeasurementBattery, c.src, mc)
		if len(srvs) != 1 {
			t.Fatalf("%T: %d servers, want 1", c.src, len(srvs))
		}
		if v, _ := srvs[0].MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), psdef.AttrBatReplaceability); v != uint8(c.want) {
			t.Errorf("%T %+v: BatReplaceability %v, want %d", c.src, c.src, v, c.want)
		}
	}
}

// TestNewPowerSourceReplaceability: the public constructor takes the
// battery's replaceability, so a host building the server itself serves
// what the materializer would; a wired supply has no battery attribute to
// serve it on.
func TestNewPowerSourceReplaceability(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	for _, supply := range []measurement.PowerSupply{
		measurement.BatteryChargeLevel{Source: fakeBool{class: contract.MeasurementBattery}},
		measurement.BatteryPercentRemaining{Source: fakeFloat{class: contract.MeasurementBattery}},
	} {
		ps, err := measurement.NewPowerSource(measurement.PowerSourceConfig{Version: versiontest.Profile(), Supply: supply, Replaceability: contract.BatteryFactoryReplaceable})
		if err != nil {
			t.Fatal(err)
		}
		if v, _ := ps.MatterRead(ctx, psdef.AttrBatReplaceability); v != uint8(psdef.BatReplaceabilityFactoryReplaceable) {
			t.Errorf("%T: BatReplaceability %v, want FactoryReplaceable", supply, v)
		}
	}
	wired, err := measurement.NewPowerSource(measurement.PowerSourceConfig{Version: versiontest.Profile(), Supply: measurement.WiredSupply{}, Replaceability: contract.BatteryNotReplaceable})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := wired.MatterRead(ctx, psdef.AttrBatReplaceability); ok {
		t.Error("a wired supply serves BatReplaceability")
	}
}
