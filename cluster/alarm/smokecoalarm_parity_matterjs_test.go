// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package alarm_test

import (
	"slices"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/cluster"
	"thingfabric.dev/go-fabric/cluster/alarm"
	sdef "thingfabric.dev/go-fabric/cluster/spec/smokecoalarm"
	"thingfabric.dev/go-fabric/cluster/spec/spectest"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/paritytest"
	"thingfabric.dev/go-fabric/schema"
)

// The SmokeCoAlarm entry of parity/schema.json, the matter.js HEAD pin.
type (
	snapElement = *paritytest.Element
	snapCluster = *paritytest.Cluster
)

func smokeSnapshot(t *testing.T) snapCluster {
	t.Helper()
	return paritytest.ClusterSnapshot(t, alarm.ClusterID)
}

// conformance is the shared matter.js conformance evaluator.
var conformance = paritytest.Conformance

func featureNames(f alarm.Feature) map[string]bool {
	return map[string]bool{
		"SMOKE": f&alarm.FeatureSmokeAlarm != 0,
		"CO":    f&alarm.FeatureCOAlarm != 0,
	}
}

func byName(t *testing.T, elems []snapElement, name string) snapElement {
	t.Helper()
	for _, e := range elems {
		if e.Name == name {
			return e
		}
	}
	t.Fatalf("matter.js SmokeCoAlarm has no element %q", name)
	return nil
}

func TestParityMatterJS_SmokeCoAlarmRevisionAndIDs(t *testing.T) {
	t.Parallel()
	js := smokeSnapshot(t)
	if alarm.Revision() != js.Revision {
		t.Errorf("Revision = %d, want %d", alarm.Revision(), js.Revision)
	}
	for name, id := range map[string]uint32{
		"ExpressedState": uint32(alarm.AttrExpressedState), "SmokeState": uint32(alarm.AttrSmokeState),
		"CoState": uint32(alarm.AttrCOState), "BatteryAlert": uint32(alarm.AttrBatteryAlert),
		"DeviceMuted": uint32(alarm.AttrDeviceMuted), "TestInProgress": uint32(alarm.AttrTestInProgress),
		"HardwareFaultAlert": uint32(alarm.AttrHardwareFaultAlert), "EndOfServiceAlert": uint32(alarm.AttrEndOfServiceAlert),
		"InterconnectSmokeAlarm": uint32(alarm.AttrInterconnectSmokeAlarm), "InterconnectCoAlarm": uint32(alarm.AttrInterconnectCOAlarm),
		"ContaminationState": uint32(alarm.AttrContaminationState), "SmokeSensitivityLevel": uint32(alarm.AttrSmokeSensitivityLevel),
		"ExpiryDate": uint32(alarm.AttrExpiryDate), "Unmounted": uint32(alarm.AttrUnmounted),
	} {
		if got := byName(t, js.Attributes, name).ID; datatype.AttributeID(got) != datatype.AttributeID(id) {
			t.Errorf("attribute %s = 0x%04X, want 0x%04X", name, id, got)
		}
	}
	for name, id := range map[string]uint32{
		"SmokeAlarm": uint32(alarm.EventSmokeAlarm), "CoAlarm": uint32(alarm.EventCOAlarm), "LowBattery": uint32(alarm.EventLowBattery),
		"HardwareFault": uint32(alarm.EventHardwareFault), "EndOfService": uint32(alarm.EventEndOfService),
		"SelfTestComplete": uint32(alarm.EventSelfTestComplete), "AlarmMuted": uint32(alarm.EventAlarmMuted),
		"MuteEnded": uint32(alarm.EventMuteEnded), "InterconnectSmokeAlarm": uint32(alarm.EventInterconnectSmokeAlarm),
		"InterconnectCoAlarm": uint32(alarm.EventInterconnectCOAlarm), "AllClear": uint32(alarm.EventAllClear),
	} {
		if got := byName(t, js.Events, name).ID; datatype.AttributeID(got) != datatype.AttributeID(id) {
			t.Errorf("event %s = 0x%02X, want 0x%02X", name, id, got)
		}
	}
	cmd := byName(t, js.Commands, "SelfTestRequest")
	if datatype.CommandID(cmd.ID) != alarm.CmdSelfTestRequest || cmd.Response != "status" || cmd.Conformance != "O" {
		t.Errorf("SelfTestRequest = %+v; the server treats it as optional id 0 with a status response", cmd)
	}
	for _, f := range js.Features {
		want := map[string]alarm.Feature{"SMOKE": alarm.FeatureSmokeAlarm, "CO": alarm.FeatureCOAlarm}[f.Name]
		if want == 0 || uint32(want) != 1<<f.Bit {
			t.Errorf("feature %s bit %d has no matching constant", f.Name, f.Bit)
		}
	}
	// Writability: only SmokeSensitivityLevel is "RW".
	for _, a := range js.Attributes {
		if a.Access == "" {
			continue
		}
		writable := strings.HasPrefix(a.Access, "RW")
		if writable != (datatype.AttributeID(a.ID) == alarm.AttrSmokeSensitivityLevel) {
			t.Errorf("%s access %q disagrees with the server's single writable attribute", a.Name, a.Access)
		}
		if writable && !strings.Contains(a.Access, "VM") {
			t.Errorf("%s access %q: the server asks for Manage on write", a.Name, a.Access)
		}
	}
}

// TestParityMatterJS_SmokeCoAlarmConformance runs every feature and
// optional-attribute combination the constructor accepts and checks the
// published attribute and event lists against the matter.js conformance
// of each element: every mandatory element is there, nothing disallowed
// is.
func TestParityMatterJS_SmokeCoAlarmConformance(t *testing.T) {
	t.Parallel()
	js := smokeSnapshot(t)
	optionals := []alarm.Optional{
		alarm.OptionalDeviceMuted, alarm.OptionalInterconnectSmokeAlarm, alarm.OptionalInterconnectCOAlarm,
		alarm.OptionalContaminationState, alarm.OptionalSmokeSensitivityLevel, alarm.OptionalExpiryDate,
		alarm.OptionalUnmounted,
	}
	built := 0
	for features := alarm.Feature(0); features <= 3; features++ {
		for mask := range 1 << len(optionals) {
			var opt alarm.Optional
			for i, o := range optionals {
				if mask&(1<<i) != 0 {
					opt |= o
				}
			}
			srv, err := alarm.NewServer(alarm.Config{Source: &device{}, Features: features, Optional: opt})
			if err != nil {
				continue
			}
			built++
			names := featureNames(features)
			if fm, _ := srv.MatterRead(cluster.AttrGlobalFeatureMap); fm != uint32(features) {
				t.Fatalf("FeatureMap = %v, want %d", fm, features)
			}
			check := func(kind string, elems []snapElement, served []uint32) {
				for _, e := range elems {
					if e.ID >= 0xFFF0 {
						continue
					}
					required, allowed := conformance(t, e.Conformance, names)
					has := slices.Contains(served, e.ID)
					if required && !has {
						t.Errorf("features %d optionals 0x%X: mandatory %s %s (%q) not published", features, opt, kind, e.Name, e.Conformance)
					}
					if has && !allowed {
						t.Errorf("features %d optionals 0x%X: %s %s (%q) published but not allowed", features, opt, kind, e.Name, e.Conformance)
					}
				}
			}
			check("attribute", js.Attributes, paritytest.Uint32s(srv.MatterAttributes()))
			check("event", js.Events, paritytest.Uint32s(srv.MatterEvents()))
		}
	}
	if built == 0 {
		t.Fatal("no configuration was accepted")
	}
	// The "O.a+" choice: no configuration without a feature is accepted.
	if _, err := alarm.NewServer(alarm.Config{Source: &device{}}); err == nil {
		t.Error("a SmokeCoAlarm without SMOKE and CO was accepted")
	}
}

// TestParityMatterJS_SmokeCoAlarmEventPriorities checks every emitted
// event carries the priority matter.js declares for it.
func TestParityMatterJS_SmokeCoAlarmEventPriorities(t *testing.T) {
	t.Parallel()
	js := smokeSnapshot(t)
	want := map[uint32]contract.EventPriority{}
	for _, e := range js.Events {
		switch e.Priority {
		case "critical":
			want[e.ID] = contract.EventPriorityCritical
		case "info":
			want[e.ID] = contract.EventPriorityInfo
		default:
			want[e.ID] = contract.EventPriorityDebug
		}
	}
	d := &device{}
	srv := newFull(t, d)
	rec := &recorder{}
	srv.SetMatterEventEmitter(rec)
	d.set(func(s *sdef.State) {
		*s = sdef.State{
			SmokeState: alarm.AlarmWarning, CoState: alarm.AlarmWarning, BatteryAlert: alarm.AlarmWarning,
			DeviceMuted: alarm.Muted, HardwareFaultAlert: true, EndOfServiceAlert: alarm.EndOfServiceExpired,
			InterconnectSmokeAlarm: alarm.AlarmWarning, InterconnectCoAlarm: alarm.AlarmWarning, TestInProgress: true,
		}
	})
	srv.Refresh()
	d.set(func(s *sdef.State) { *s = sdef.State{} })
	srv.Refresh()
	seen := map[uint32]bool{}
	for _, e := range rec.take() {
		seen[uint32(e.event)] = true
		if e.priority != want[uint32(e.event)] {
			t.Errorf("event 0x%02X priority %d, want %d (matter.js)", e.event, e.priority, want[uint32(e.event)])
		}
	}
	for _, id := range srv.MatterEvents() {
		if !seen[uint32(id)] {
			t.Errorf("event 0x%02X is listed but no transition emitted it", id)
		}
	}
}

// TestParityMatterJS_SmokeCoAlarmDeviceType pins the device type the
// server is mounted on: SmokeCoAlarm (0x0076) mandates the cluster.
func TestParityMatterJS_SmokeCoAlarmDeviceType(t *testing.T) {
	t.Parallel()
	if name, _ := schema.DeviceTypeName(alarm.DeviceTypeSmokeCoAlarm); name != "SmokeCoAlarm" {
		t.Errorf("device type 0x%04X is %q", alarm.DeviceTypeSmokeCoAlarm, name)
	}
	if !schema.DeviceTypeRequiresServerCluster(alarm.DeviceTypeSmokeCoAlarm, alarm.ClusterID) {
		t.Error("SmokeCoAlarm does not mandate the SmokeCoAlarm cluster in the snapshot")
	}
}

// TestParityMatterJS_SmokeCoAlarmEnumValues pins the enum values
// against smoke-co-alarm-cluster.element.ts:75-120 (the snapshot does
// not carry datatypes).
func TestParityMatterJS_SmokeCoAlarmEnumValues(t *testing.T) {
	t.Parallel()
	got := []uint8{
		uint8(alarm.AlarmNormal), uint8(alarm.AlarmWarning), uint8(alarm.AlarmCritical),
		uint8(alarm.SensitivityHigh), uint8(alarm.SensitivityStandard), uint8(alarm.SensitivityLow),
		uint8(alarm.ExpressedNormal), uint8(alarm.ExpressedSmokeAlarm), uint8(alarm.ExpressedCOAlarm),
		uint8(alarm.ExpressedBatteryAlert), uint8(alarm.ExpressedTesting), uint8(alarm.ExpressedHardwareFault),
		uint8(alarm.ExpressedEndOfService), uint8(alarm.ExpressedInterconnectSmoke), uint8(alarm.ExpressedInterconnectCO),
		uint8(alarm.ExpressedInoperative),
		uint8(alarm.NotMuted), uint8(alarm.Muted),
		uint8(alarm.EndOfServiceNormal), uint8(alarm.EndOfServiceExpired),
		uint8(alarm.ContaminationNormal), uint8(alarm.ContaminationLow), uint8(alarm.ContaminationWarning), uint8(alarm.ContaminationCritical),
	}
	want := []uint8{0, 1, 2, 0, 1, 2, 0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 0, 1, 0, 1, 0, 1, 2, 3}
	if !slices.Equal(got, want) {
		t.Errorf("enum values %v, want %v", got, want)
	}
}

// TestServerMatchesTheGeneratedDefinition holds every feature selection,
// bare and with every optional element its features admit, against
// matter.js smoke-co-alarm-cluster.element.ts (spectest.CheckServer).
func TestServerMatchesTheGeneratedDefinition(t *testing.T) {
	t.Parallel()
	all := alarm.OptionalDeviceMuted | alarm.OptionalInterconnectSmokeAlarm | alarm.OptionalInterconnectCOAlarm |
		alarm.OptionalExpiryDate | alarm.OptionalUnmounted
	for _, f := range []alarm.Feature{alarm.FeatureSmokeAlarm, alarm.FeatureCOAlarm, alarm.FeatureSmokeAlarm | alarm.FeatureCOAlarm} {
		opts := []alarm.Optional{0, all}
		if f&alarm.FeatureSmokeAlarm != 0 {
			opts = append(opts, all|alarm.OptionalContaminationState|alarm.OptionalSmokeSensitivityLevel)
		}
		for _, o := range opts {
			srv, err := alarm.NewServer(alarm.Config{Source: &device{}, Features: f, Optional: o})
			if err != nil {
				t.Fatalf("features 0x%X optional 0x%X: %v", f, o, err)
			}
			spectest.CheckServer(t, srv, sdef.Definition, uint32(f))
		}
	}
}
