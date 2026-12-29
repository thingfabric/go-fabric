// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package alarm_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/cluster/alarm"
	"thingfabric.dev/go-fabric/cluster/spec"
	sdef "thingfabric.dev/go-fabric/cluster/spec/smokecoalarm"
	"thingfabric.dev/go-fabric/cluster/spec/spectest"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/paritytest"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/schema"
)

// The SmokeCoAlarm entry of parity/schema.json, the matter.js HEAD pin.
type (
	snapElement = *paritytest.Element
	snapCluster = *paritytest.Cluster
)

func smokeSnapshot(t *testing.T) snapCluster {
	t.Helper()
	return paritytest.ClusterSnapshot(t, sdef.ClusterID)
}

// conformance is the shared matter.js conformance evaluator.
var conformance = paritytest.Conformance

func featureNames(f sdef.Feature) map[string]bool {
	return map[string]bool{
		"SMOKE": f&sdef.FeatureSmokeAlarm != 0,
		"CO":    f&sdef.FeatureCoAlarm != 0,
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
	if sdef.Definition(versiontest.Profile()).Revision != js.Revision {
		t.Errorf("Revision = %d, want %d", sdef.Definition(versiontest.Profile()).Revision, js.Revision)
	}
	for name, id := range map[string]uint32{
		"ExpressedState": uint32(sdef.AttrExpressedState), "SmokeState": uint32(sdef.AttrSmokeState),
		"CoState": uint32(sdef.AttrCoState), "BatteryAlert": uint32(sdef.AttrBatteryAlert),
		"DeviceMuted": uint32(sdef.AttrDeviceMuted), "TestInProgress": uint32(sdef.AttrTestInProgress),
		"HardwareFaultAlert": uint32(sdef.AttrHardwareFaultAlert), "EndOfServiceAlert": uint32(sdef.AttrEndOfServiceAlert),
		"InterconnectSmokeAlarm": uint32(sdef.AttrInterconnectSmokeAlarm), "InterconnectCoAlarm": uint32(sdef.AttrInterconnectCoAlarm),
		"ContaminationState": uint32(sdef.AttrContaminationState), "SmokeSensitivityLevel": uint32(sdef.AttrSmokeSensitivityLevel),
		"ExpiryDate": uint32(sdef.AttrExpiryDate), "Unmounted": uint32(sdef.AttrUnmounted),
	} {
		if got := byName(t, js.Attributes, name).ID; datatype.AttributeID(got) != datatype.AttributeID(id) {
			t.Errorf("attribute %s = 0x%04X, want 0x%04X", name, id, got)
		}
	}
	for name, id := range map[string]uint32{
		"SmokeAlarm": uint32(sdef.EventSmokeAlarm), "CoAlarm": uint32(sdef.EventCoAlarm), "LowBattery": uint32(sdef.EventLowBattery),
		"HardwareFault": uint32(sdef.EventHardwareFault), "EndOfService": uint32(sdef.EventEndOfService),
		"SelfTestComplete": uint32(sdef.EventSelfTestComplete), "AlarmMuted": uint32(sdef.EventAlarmMuted),
		"MuteEnded": uint32(sdef.EventMuteEnded), "InterconnectSmokeAlarm": uint32(sdef.EventInterconnectSmokeAlarm),
		"InterconnectCoAlarm": uint32(sdef.EventInterconnectCoAlarm), "AllClear": uint32(sdef.EventAllClear),
	} {
		if got := byName(t, js.Events, name).ID; datatype.AttributeID(got) != datatype.AttributeID(id) {
			t.Errorf("event %s = 0x%02X, want 0x%02X", name, id, got)
		}
	}
	cmd := byName(t, js.Commands, "SelfTestRequest")
	if datatype.CommandID(cmd.ID) != sdef.CmdSelfTestRequest || cmd.Response != "status" || cmd.Conformance != "O" {
		t.Errorf("SelfTestRequest = %+v; the server treats it as optional id 0 with a status response", cmd)
	}
	for _, f := range js.Features {
		want := map[string]sdef.Feature{"SMOKE": sdef.FeatureSmokeAlarm, "CO": sdef.FeatureCoAlarm}[f.Name]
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
		if writable != (datatype.AttributeID(a.ID) == sdef.AttrSmokeSensitivityLevel) {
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
	optionals := []datatype.AttributeID{
		sdef.AttrDeviceMuted, sdef.AttrInterconnectSmokeAlarm, sdef.AttrInterconnectCoAlarm,
		sdef.AttrContaminationState, sdef.AttrSmokeSensitivityLevel, sdef.AttrExpiryDate,
		sdef.AttrUnmounted,
	}
	built := 0
	for features := sdef.Feature(0); features <= 3; features++ {
		for mask := range 1 << len(optionals) {
			var opt []datatype.AttributeID
			for i, o := range optionals {
				if mask&(1<<i) != 0 {
					opt = append(opt, o)
				}
			}
			srv, err := alarm.New(alarm.Config{Version: versiontest.Profile(), Source: &device{}, Features: features, Attributes: opt})
			if err != nil {
				continue
			}
			built++
			names := featureNames(features)
			if fm, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), spec.AttrFeatureMap); fm != uint32(features) {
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
			check("attribute", js.Attributes, paritytest.Uint32s(srv.MatterDescribe().Attributes))
			check("event", js.Events, paritytest.Uint32s(srv.MatterDescribe().Events))
		}
	}
	if built == 0 {
		t.Fatal("no configuration was accepted")
	}
	// The "O.a+" choice: no configuration without a feature is accepted.
	if _, err := alarm.New(alarm.Config{Version: versiontest.Profile(), Source: &device{}}); err == nil {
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
			SmokeState: sdef.AlarmStateWarning, CoState: sdef.AlarmStateWarning, BatteryAlert: sdef.AlarmStateWarning,
			DeviceMuted: sdef.MuteStateMuted, HardwareFaultAlert: true, EndOfServiceAlert: sdef.EndOfServiceExpired,
			InterconnectSmokeAlarm: sdef.AlarmStateWarning, InterconnectCoAlarm: sdef.AlarmStateWarning, TestInProgress: true,
		}
	})
	srv.Refresh(context.Background())
	d.set(func(s *sdef.State) { *s = sdef.State{} })
	srv.Refresh(context.Background())
	seen := map[uint32]bool{}
	for _, e := range rec.take() {
		seen[uint32(e.event)] = true
		if e.priority != want[uint32(e.event)] {
			t.Errorf("event 0x%02X priority %d, want %d (matter.js)", e.event, e.priority, want[uint32(e.event)])
		}
	}
	for _, id := range srv.MatterDescribe().Events {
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
	if !schema.DeviceTypeRequiresServerCluster(alarm.DeviceTypeSmokeCoAlarm, sdef.ClusterID) {
		t.Error("SmokeCoAlarm does not mandate the SmokeCoAlarm cluster in the snapshot")
	}
}

// TestParityMatterJS_SmokeCoAlarmEnumValues pins the enum values
// against smoke-co-alarm-cluster.element.ts:75-120 (paritytest.Cluster
// does not read the snapshot's datatypes).
func TestParityMatterJS_SmokeCoAlarmEnumValues(t *testing.T) {
	t.Parallel()
	got := []uint8{
		uint8(sdef.AlarmStateNormal), uint8(sdef.AlarmStateWarning), uint8(sdef.AlarmStateCritical),
		uint8(sdef.SensitivityHigh), uint8(sdef.SensitivityStandard), uint8(sdef.SensitivityLow),
		uint8(sdef.ExpressedStateNormal), uint8(sdef.ExpressedStateSmokeAlarm), uint8(sdef.ExpressedStateCoAlarm),
		uint8(sdef.ExpressedStateBatteryAlert), uint8(sdef.ExpressedStateTesting), uint8(sdef.ExpressedStateHardwareFault),
		uint8(sdef.ExpressedStateEndOfService), uint8(sdef.ExpressedStateInterconnectSmoke), uint8(sdef.ExpressedStateInterconnectCo),
		uint8(sdef.ExpressedStateInoperative),
		uint8(sdef.MuteStateNotMuted), uint8(sdef.MuteStateMuted),
		uint8(sdef.EndOfServiceNormal), uint8(sdef.EndOfServiceExpired),
		uint8(sdef.ContaminationStateNormal), uint8(sdef.ContaminationStateLow), uint8(sdef.ContaminationStateWarning), uint8(sdef.ContaminationStateCritical),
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
	all := []datatype.AttributeID{
		sdef.AttrDeviceMuted, sdef.AttrInterconnectSmokeAlarm, sdef.AttrInterconnectCoAlarm,
		sdef.AttrExpiryDate, sdef.AttrUnmounted,
	}
	for _, f := range []sdef.Feature{sdef.FeatureSmokeAlarm, sdef.FeatureCoAlarm, sdef.FeatureSmokeAlarm | sdef.FeatureCoAlarm} {
		opts := [][]datatype.AttributeID{nil, all}
		if f&sdef.FeatureSmokeAlarm != 0 {
			opts = append(opts, append(slices.Clone(all), sdef.AttrContaminationState, sdef.AttrSmokeSensitivityLevel))
		}
		for _, o := range opts {
			srv, err := alarm.New(alarm.Config{Version: versiontest.Profile(), Source: &device{}, Features: f, Attributes: o})
			if err != nil {
				t.Fatalf("features 0x%X optional %v: %v", f, o, err)
			}
			spectest.CheckServer(t, srv, sdef.Definition(versiontest.Profile()), uint32(f))
		}
	}
}
