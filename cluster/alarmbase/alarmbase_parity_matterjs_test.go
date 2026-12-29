// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package alarmbase_test

import (
	"testing"

	"thingfabric.dev/go-fabric/cluster/alarmbase"
	"thingfabric.dev/go-fabric/cluster/spec"
	dwa "thingfabric.dev/go-fabric/cluster/spec/dishwasheralarm"
	rfa "thingfabric.dev/go-fabric/cluster/spec/refrigeratoralarm"
	"thingfabric.dev/go-fabric/cluster/spec/spectest"
	tma "thingfabric.dev/go-fabric/cluster/spec/temperaturealarm"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/paritytest"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/schema"
)

// allThresholds answers every TemperatureAlarm threshold, in the order the
// constraints ask for (critical under < major under < minor under < minor
// over < major over < critical over).
var allThresholds = map[datatype.AttributeID]int16{
	tma.AttrCriticalUnderTemperatureThreshold: -1000,
	tma.AttrMajorUnderTemperatureThreshold:    -500,
	tma.AttrMinorUnderTemperatureThreshold:    0,
	tma.AttrMinorOverTemperatureThreshold:     5000,
	tma.AttrMajorOverTemperatureThreshold:     7000,
	tma.AttrCriticalOverTemperatureThreshold:  9000,
}

// TestParityMatterJS_AlarmBaseServers builds every derivation with every
// feature selection its definition allows (the TemperatureAlarm *ADJ
// features excepted, see ErrAdjustableThresholds) and both
// ModifyEnabledAlarms choices where that command is optional, and holds
// each server against the matter.js conformance of its definition.
func TestParityMatterJS_AlarmBaseServers(t *testing.T) {
	t.Parallel()
	commands := func(m bool) []datatype.CommandID {
		if m {
			return []datatype.CommandID{dwa.CmdModifyEnabledAlarms}
		}
		return nil
	}
	for _, d := range []struct {
		def      *spec.Cluster
		new      func(f uint32, modify bool) (*alarmbase.Server, error)
		features []uint32
		modify   []bool
	}{
		{dwa.Definition(versiontest.Profile()), func(f uint32, m bool) (*alarmbase.Server, error) {
			return alarmbase.NewDishwasherAlarm(alarmbase.DishwasherAlarmConfig{Version: versiontest.Profile(), Features: dwa.Feature(f), Supported: 1, Latch: 1, Mask: 1, Commands: commands(m)})
		}, []uint32{0, uint32(dwa.FeatureReset)}, []bool{false, true}},
		{rfa.Definition(versiontest.Profile()), func(uint32, bool) (*alarmbase.Server, error) {
			return alarmbase.NewRefrigeratorAlarm(alarmbase.RefrigeratorAlarmConfig{Version: versiontest.Profile(), Supported: 1, Mask: 1})
		}, []uint32{0}, []bool{false}},
		{tma.Definition(versiontest.Profile()), func(f uint32, m bool) (*alarmbase.Server, error) {
			return alarmbase.NewTemperatureAlarm(alarmbase.TemperatureAlarmConfig{Version: versiontest.Profile(), Features: tma.Feature(f), Supported: 1, Latch: 1, Mask: 1, Commands: commands(m), Thresholds: allThresholds})
		}, temperatureSelections(), []bool{false, true}},
	} {
		for _, f := range d.features {
			for _, m := range d.modify {
				srv, err := d.new(f, m)
				if err != nil {
					t.Fatalf("%s 0x%X modify=%v: %v", d.def.Name, f, m, err)
				}
				spectest.CheckServer(t, srv, d.def, f)
			}
		}
	}
}

// temperatureSelections lists the TemperatureAlarm FeatureMaps without the
// *ADJ bits that spec.CheckFeatures admits.
func temperatureSelections() []uint32 {
	base := []uint32{0, uint32(tma.FeatureReset)}
	var out []uint32
	for _, r := range base {
		for _, side := range []uint32{uint32(tma.FeatureOverTemperature), uint32(tma.FeatureUnderTemperature), uint32(tma.FeatureOverTemperature | tma.FeatureUnderTemperature)} {
			for _, lvl := range []uint32{0, uint32(tma.FeatureMajorThreshold), uint32(tma.FeatureMajorThreshold | tma.FeatureMinorThreshold)} {
				f := r | side | lvl
				if spec.CheckFeatures(tma.Definition(versiontest.Profile()), f) == nil {
					out = append(out, f)
				}
			}
		}
	}
	return out
}

// TestParityMatterJS_AlarmBaseDisallowed: the snapshot disallows Reset and
// ModifyEnabledAlarms on RefrigeratorAlarm ("X") — RefrigeratorAlarmConfig
// has no Features and no Commands to name them, and the server built from
// it advertises neither; the server refuses a TemperatureAlarm *ADJ
// feature.
func TestParityMatterJS_AlarmBaseDisallowed(t *testing.T) {
	t.Parallel()
	srv, err := alarmbase.NewRefrigeratorAlarm(alarmbase.RefrigeratorAlarmConfig{Version: versiontest.Profile()})
	if err != nil {
		t.Fatal(err)
	}
	if fm := srv.FeatureMap(); fm != 0 {
		t.Errorf("RefrigeratorAlarm FeatureMap 0x%X, want 0", fm)
	}
	if cmds := srv.MatterDescribe().AcceptedCommands; len(cmds) != 0 {
		t.Errorf("RefrigeratorAlarm accepts %v, want none", cmds)
	}
	if _, err := alarmbase.NewTemperatureAlarm(alarmbase.TemperatureAlarmConfig{Version: versiontest.Profile(), Features: tma.FeatureOverTemperature | tma.FeatureOverCriticalAdjustable, Thresholds: allThresholds}); err == nil {
		t.Error("TemperatureAlarm with OCRIADJ built")
	}
}

// TestParityMatterJS_AlarmBaseSnapshot pins the snapshot facts the server
// rests on: all three derive from AlarmBase with the same Mask, Latch,
// State and Supported ids, Reset (RESET) answered with a status, the
// ModifyEnabledAlarms id and a mandatory info Notify; one bit of each
// derivation's own bitmap; and the device types that offer each cluster.
func TestParityMatterJS_AlarmBaseSnapshot(t *testing.T) {
	t.Parallel()
	for _, id := range []uint32{uint32(dwa.ClusterID), uint32(rfa.ClusterID), uint32(tma.ClusterID)} {
		js := paritytest.ClusterSnapshot(t, datatype.ClusterID(id))
		if js.Base != "AlarmBase" {
			t.Errorf("0x%04X derives from %q", id, js.Base)
		}
		for name, want := range map[string]uint32{"Mask": uint32(dwa.AttrMask), "Latch": uint32(dwa.AttrLatch), "State": uint32(dwa.AttrState), "Supported": uint32(dwa.AttrSupported)} {
			if a := js.Attribute(t, name); datatype.AttributeID(a.ID) != datatype.AttributeID(want) {
				t.Errorf("0x%04X %s id %d", id, name, a.ID)
			}
		}
		if a := js.Attribute(t, "Latch"); a.Conformance != "RESET" || a.Quality != "F" {
			t.Errorf("0x%04X Latch %+v", id, a)
		}
		if c := js.Command(t, "Reset"); datatype.CommandID(c.ID) != dwa.CmdReset || c.Conformance != "RESET" || c.Response != "status" {
			t.Errorf("0x%04X Reset %+v", id, c)
		}
		if c := js.Command(t, "ModifyEnabledAlarms"); datatype.CommandID(c.ID) != dwa.CmdModifyEnabledAlarms {
			t.Errorf("0x%04X ModifyEnabledAlarms %+v", id, c)
		}
		if e := js.Event(t, "Notify"); datatype.EventID(e.ID) != dwa.EventNotify || e.Priority != "info" || e.Conformance != "M" {
			t.Errorf("0x%04X Notify %+v", id, e)
		}
	}
	for _, c := range []struct {
		dt      datatype.DeviceTypeID
		cluster datatype.ClusterID
	}{
		{0x0075, dwa.ClusterID}, // Dishwasher
		{0x0070, rfa.ClusterID}, // Refrigerator
		{0x0071, tma.ClusterID}, // TemperatureControlledCabinet
	} {
		if allowed, known := schema.DeviceTypeAllowsServerCluster(c.dt, c.cluster); !allowed || !known {
			t.Errorf("device type 0x%04X does not offer 0x%04X", c.dt, c.cluster)
		}
	}
	if dwa.AlarmDoorError != 1<<2 || rfa.AlarmDoorOpen != 1<<0 || tma.AlarmCriticalUnderTemperatureAlarm != 1<<5 {
		t.Error("AlarmBitmap bits moved")
	}
}
