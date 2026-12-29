// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2024-2026 Project CHIP Authors, Apache-2.0.

package energy_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/contract"

	"thingfabric.dev/go-fabric/cluster/energy"
	ep "thingfabric.dev/go-fabric/cluster/spec/energypreference"
	mtrid "thingfabric.dev/go-fabric/cluster/spec/meteridentification"
	"thingfabric.dev/go-fabric/cluster/spec/spectest"
	whm "thingfabric.dev/go-fabric/cluster/spec/waterheatermanagement"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/paritytest"
	"thingfabric.dev/go-fabric/internal/versiontest"
	matterparity "thingfabric.dev/go-fabric/parity"
	"thingfabric.dev/go-fabric/schema"
)

// TestParityMatterJS_EnergyServers builds every feature selection of both
// servers and holds each against the matter.js conformance of its
// definition: FeatureMap, ClusterRevision, the attribute, command and
// event lists, the privileges and the read-only writes
// (spectest.CheckServer).
func TestParityMatterJS_EnergyServers(t *testing.T) {
	t.Parallel()
	for features := range whm.Feature(1 << 2) {
		srv, err := energy.NewWaterHeaterManagement(energy.WaterHeaterConfig{
			Version:  versiontest.Profile(),
			Features: features, HeaterTypes: whm.WaterHeaterHeatSourceImmersionElement1, Booster: &booster{},
		})
		if err != nil {
			t.Fatalf("WaterHeaterManagement 0b%02b: %v", features, err)
		}
		spectest.CheckServer(t, srv, whm.Definition(versiontest.Profile()), uint32(features))
	}
	for features := ep.Feature(1); features < 1<<2; features++ {
		srv, err := energy.NewEnergyPreference(preferenceConfig(features))
		if err != nil {
			t.Fatalf("EnergyPreference 0b%02b: %v", features, err)
		}
		spectest.CheckServer(t, srv, ep.Definition(versiontest.Profile()), uint32(features))
	}
	// BALA and LPMS are "O.a+": at least one.
	if _, err := energy.NewEnergyPreference(preferenceConfig(0)); err == nil {
		t.Error("EnergyPreference without a feature was built")
	}
}

// TestParityMatterJS_EnergySnapshot pins the snapshot facts the servers
// rest on: ids, revisions, the enum and bitmap values, the list
// constraints, the writable indexes' access, the commands' responses, and
// the device types that offer the clusters.
func TestParityMatterJS_EnergySnapshot(t *testing.T) {
	t.Parallel()
	w := paritytest.ClusterSnapshot(t, whm.ClusterID)
	if w.Revision != whm.Definition(versiontest.Profile()).Revision {
		t.Errorf("WaterHeaterManagement revision %d, generated %d", w.Revision, whm.Definition(versiontest.Profile()).Revision)
	}
	for _, name := range []string{"Boost", "CancelBoost"} {
		if c := w.Command(t, name); c.Response != "status" || c.Conformance != "M" {
			t.Errorf("%s %+v", name, c)
		}
	}
	for _, name := range []string{"BoostStarted", "BoostEnded"} {
		if e := w.Event(t, name); e.Conformance != "M" {
			t.Errorf("%s %+v", name, e)
		}
	}
	if a := w.Attribute(t, "TankPercentage"); a.Conformance != "TP" || a.Type != "percent" {
		t.Errorf("TankPercentage %+v", a)
	}
	whmEnums := snapshotDatatypes(t, whm.ClusterID)
	expectValues(t, "BoostStateEnum", whmEnums["BoostStateEnum"], map[string]uint64{
		"Inactive": uint64(whm.BoostStateInactive), "Active": uint64(whm.BoostStateActive),
	})
	expectValues(t, "WaterHeaterHeatSourceBitmap", whmEnums["WaterHeaterHeatSourceBitmap"], map[string]uint64{
		"ImmersionElement1": bit(whm.WaterHeaterHeatSourceImmersionElement1), "ImmersionElement2": bit(whm.WaterHeaterHeatSourceImmersionElement2),
		"HeatPump": bit(whm.WaterHeaterHeatSourceHeatPump), "Boiler": bit(whm.WaterHeaterHeatSourceBoiler), "Other": bit(whm.WaterHeaterHeatSourceOther),
	})

	p := paritytest.ClusterSnapshot(t, ep.ClusterID)
	if p.Revision != ep.Definition(versiontest.Profile()).Revision {
		t.Errorf("EnergyPreference revision %d, generated %d", p.Revision, ep.Definition(versiontest.Profile()).Revision)
	}
	for _, name := range []string{"CurrentEnergyBalance", "CurrentLowPowerModeSensitivity"} {
		if a := p.Attribute(t, name); a.Access != "RW VO" || a.Type != "uint8" {
			t.Errorf("%s %+v", name, a)
		}
	}
	for name, want := range map[string]string{"EnergyBalances": "2 to 10", "LowPowerModeSensitivities": "2 to 10", "EnergyPriorities": "2"} {
		if a := p.Attribute(t, name); a.Constraint != want {
			t.Errorf("%s constraint %q, want %q", name, a.Constraint, want)
		}
	}
	expectValues(t, "EnergyPriorityEnum", snapshotDatatypes(t, ep.ClusterID)["EnergyPriorityEnum"], map[string]uint64{
		"Comfort": uint64(ep.EnergyPriorityComfort), "Speed": uint64(ep.EnergyPrioritySpeed),
		"Efficiency": uint64(ep.EnergyPriorityEfficiency), "WaterConsumption": uint64(ep.EnergyPriorityWaterConsumption),
	})

	for _, c := range []struct {
		deviceType datatype.DeviceTypeID
		cluster    datatype.ClusterID
	}{
		{0x050F, whm.ClusterID}, // WaterHeater
		{0x0301, ep.ClusterID},  // Thermostat
	} {
		if allowed, known := schema.DeviceTypeAllowsServerCluster(c.deviceType, c.cluster); !allowed || !known {
			t.Errorf("device type 0x%04X does not offer 0x%04X", c.deviceType, c.cluster)
		}
	}
}

// TestParityChip_EnergyPreferenceIndexWrites: a Current… write at or
// beyond its list's length is CONSTRAINT_ERROR and leaves the value; the
// last index is accepted (connectedhomeip EnergyPreferenceCluster.cpp:113-116; TC_EPREF_2_1.py steps 4a/4b, 7a/7b).
func TestParityChip_EnergyPreferenceIndexWrites(t *testing.T) {
	t.Parallel()
	cfg := preferenceConfig(ep.FeatureEnergyBalance | ep.FeatureLowPowerModeSensitivity)
	srv, err := energy.NewEnergyPreference(cfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		attr datatype.AttributeID
		n    int
	}{
		{ep.AttrCurrentEnergyBalance, len(cfg.EnergyBalances)},
		{ep.AttrCurrentLowPowerModeSensitivity, len(cfg.LowPowerModeSensitivities)},
	} {
		for _, bad := range []uint64{uint64(c.n), uint64(c.n) + 1, 255} {
			wantStatus(t, func() error {
				_, err := srv.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), c.attr, bad)
				return err
			}(), contract.StatusConstraintError)
		}
		if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), c.attr); v != uint8(0) {
			t.Errorf("0x%04X after refused writes = %v, want 0", c.attr, v)
		}
		if _, err := srv.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), c.attr, uint64(c.n-1)); err != nil {
			t.Errorf("0x%04X write of the last index: %v", c.attr, err)
		}
		if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), c.attr); v != uint8(c.n-1) { //nolint:gosec // a short test list
			t.Errorf("0x%04X = %v, want %d", c.attr, v, c.n-1)
		}
	}
}

// TestParityChip_BoostFieldRules: chip's HandleBoost
// (WaterHeaterManagementCluster.cpp:154-191 at 043d5633) answers
// INVALID_COMMAND to a target percentage or reheat above 100, a reheat
// without a percentage or with OneShot, and either field without TP; the
// host is not called.
func TestParityChip_BoostFieldRules(t *testing.T) {
	t.Parallel()
	p := func(v uint8) *uint8 { return &v }
	yes := true
	for _, c := range []struct {
		name     string
		features whm.Feature
		info     whm.WaterHeaterBoostInfoStruct
	}{
		{"percentage over 100", whm.FeatureTankPercent, whm.WaterHeaterBoostInfoStruct{Duration: 60, TargetPercentage: p(101)}},
		{"reheat over 100", whm.FeatureTankPercent, whm.WaterHeaterBoostInfoStruct{Duration: 60, TargetPercentage: p(100), TargetReheat: p(101)}},
		{"reheat without percentage", whm.FeatureTankPercent, whm.WaterHeaterBoostInfoStruct{Duration: 60, TargetReheat: p(50)}},
		{"reheat with one-shot", whm.FeatureTankPercent, whm.WaterHeaterBoostInfoStruct{Duration: 60, TargetPercentage: p(80), TargetReheat: p(50), OneShot: &yes}},
		{"percentage without TP", 0, whm.WaterHeaterBoostInfoStruct{Duration: 60, TargetPercentage: p(80)}},
		{"reheat without TP", 0, whm.WaterHeaterBoostInfoStruct{Duration: 60, TargetReheat: p(50)}},
	} {
		host := &booster{}
		srv := newWaterHeater(t, c.features, host)
		_, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), whm.CmdBoost, whm.BoostRequest{BoostInfo: c.info})
		wantStatus(t, err, contract.StatusInvalidCommand)
		if host.boosts != 0 || srv.BoostState() != whm.BoostStateInactive {
			t.Errorf("%s: host called %d times, BoostState %d", c.name, host.boosts, srv.BoostState())
		}
	}
	// The accepted boundary: TP, percentage and reheat at 100, no OneShot.
	host := &booster{}
	srv := newWaterHeater(t, whm.FeatureTankPercent, host)
	if _, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), whm.CmdBoost, whm.BoostRequest{BoostInfo: whm.WaterHeaterBoostInfoStruct{Duration: 1, TargetPercentage: p(100), TargetReheat: p(100)}}); err != nil {
		t.Errorf("boundary Boost: %v", err)
	}
}

func bit(b whm.WaterHeaterHeatSourceBitmap) uint64 {
	for n := range uint64(8) {
		if b == 1<<n {
			return n
		}
	}
	return 99
}

func expectValues(t *testing.T, what string, js, want map[string]uint64) {
	t.Helper()
	if len(js) != len(want) {
		t.Errorf("%s: snapshot has %d values, the server names %d", what, len(js), len(want))
	}
	for name, v := range want {
		if got, ok := js[name]; !ok || got != v {
			t.Errorf("%s.%s = %d, matter.js %d (present %v)", what, name, v, got, ok)
		}
	}
}

func wantStatus(t *testing.T, err error, want contract.Status) {
	t.Helper()
	var sce im.StatusCodeError
	if !errors.As(err, &sce) || sce.MatterStatusCode() != want {
		t.Errorf("answered %v, want %s", err, want)
	}
}

// snapshotDatatypes maps each datatype of the cluster to its value (enum)
// or bit (bitmap) per name, read from the embedded snapshot.
func snapshotDatatypes(t *testing.T, clusterID datatype.ClusterID) map[string]map[string]uint64 {
	t.Helper()
	var s struct {
		Clusters []struct {
			ID        uint32 `json:"id"`
			Datatypes []struct {
				Name   string `json:"name"`
				Type   string `json:"type"`
				Fields []struct {
					ID         uint64 `json:"id"`
					Name       string `json:"name"`
					Constraint *struct {
						Value *uint64 `json:"value"`
					} `json:"constraint"`
				} `json:"fields"`
			} `json:"datatypes"`
		} `json:"clusters"`
	}
	if err := json.Unmarshal(matterparity.SchemaJSON(), &s); err != nil {
		t.Fatal(err)
	}
	for _, c := range s.Clusters {
		if datatype.ClusterID(c.ID) != clusterID {
			continue
		}
		out := map[string]map[string]uint64{}
		for _, d := range c.Datatypes {
			out[d.Name] = map[string]uint64{}
			for _, f := range d.Fields {
				v := f.ID
				if f.Constraint != nil && f.Constraint.Value != nil {
					v = *f.Constraint.Value // a bitmap member's bit
				}
				out[d.Name][f.Name] = v
			}
		}
		return out
	}
	t.Fatalf("no cluster 0x%04X in the snapshot", clusterID)
	return nil
}

// TestParityMatterJS_MeterIdentification holds the MeterIdentification
// server against its definition and reads the identification back; a nil
// field is null, ProtocolVersion is served only when given, and a value
// outside the model is refused.
func TestParityMatterJS_MeterIdentification(t *testing.T) {
	t.Parallel()
	utility, serial, version := mtrid.MeterTypeUtility, "M-1", "DLMS 1"
	srv, err := energy.NewMeterIdentification(energy.MeterConfig{Version: versiontest.Profile(), MeterType: &utility, MeterSerialNumber: &serial})
	if err != nil {
		t.Fatal(err)
	}
	spectest.CheckServer(t, srv, mtrid.Definition(versiontest.Profile()), 0)
	for id, want := range map[datatype.AttributeID]any{mtrid.AttrMeterType: uint8(mtrid.MeterTypeUtility), mtrid.AttrMeterSerialNumber: "M-1", mtrid.AttrPointOfDelivery: nil} {
		if v, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), id); !ok || v != want {
			t.Errorf("0x%04X = %v (%v), want %v", id, v, ok, want)
		}
	}
	if _, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), mtrid.AttrProtocolVersion); ok {
		t.Error("ProtocolVersion served without a value")
	}
	pod := "DE0001"
	srv, err = energy.NewMeterIdentification(energy.MeterConfig{Version: versiontest.Profile(), PointOfDelivery: &pod, ProtocolVersion: &version})
	if err != nil {
		t.Fatal(err)
	}
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), mtrid.AttrProtocolVersion); v != version {
		t.Errorf("ProtocolVersion %v", v)
	}
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), mtrid.AttrPointOfDelivery); v != pod {
		t.Errorf("PointOfDelivery %v", v)
	}
	bad := mtrid.MeterTypeEnum(9)
	if _, err := energy.NewMeterIdentification(energy.MeterConfig{Version: versiontest.Profile(), MeterType: &bad}); err == nil {
		t.Error("an undefined MeterType was accepted")
	}
	if allowed, known := schema.DeviceTypeAllowsServerCluster(0x0511, mtrid.ClusterID); !allowed || !known {
		t.Error("ElectricalUtilityMeter does not offer MeterIdentification")
	}
}
