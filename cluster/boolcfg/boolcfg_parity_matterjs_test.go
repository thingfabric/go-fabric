// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package boolcfg_test

import (
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/cluster/boolcfg"
	def "thingfabric.dev/go-fabric/cluster/spec/booleanstateconfiguration"
	"thingfabric.dev/go-fabric/cluster/spec/spectest"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/paritytest"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestParityMatterJS_BooleanStateConfigurationServers builds every feature
// selection and optional set and holds each server against the matter.js
// conformance of its definition (spectest.CheckServer): FeatureMap,
// ClusterRevision, the attribute, command and event lists, the privileges
// and the read-only writes. A selection with SPRS but neither VIS nor AUD
// breaks SPRS's "[VIS | AUD]" and is refused.
func TestParityMatterJS_BooleanStateConfigurationServers(t *testing.T) {
	t.Parallel()
	for features := range def.Feature(1 << 5) {
		for mask := range 1 << 3 {
			var optional []datatype.AttributeID
			for i, id := range []datatype.AttributeID{def.AttrDefaultSensitivityLevel, def.AttrAlarmsEnabled, def.AttrSensorFault} {
				if mask&(1<<i) != 0 {
					optional = append(optional, id)
				}
			}
			srv, err := boolcfg.New(boolcfg.Config{Version: versiontest.Profile(), Features: features, Attributes: optional, SupportedSensitivityLevels: 3})
			sprsOnly := features&def.FeatureAlarmSuppress != 0 && features&(def.FeatureVisual|def.FeatureAudible) == 0
			if sprsOnly {
				if !errors.Is(err, boolcfg.ErrInvalidConfig) {
					t.Errorf("0b%05b: SPRS without VIS or AUD accepted (%v)", features, err)
				}
				continue
			}
			if err != nil {
				t.Fatalf("0b%05b %v: %v", features, optional, err)
			}
			spectest.CheckServer(t, srv, def.Definition(versiontest.Profile()), uint32(features))
		}
	}
}

// TestParityMatterJS_BooleanStateConfigurationSnapshot pins the snapshot
// facts the server rests on: the revision, the conformance and bound of
// the sensitivity level, the bound of the supported levels, and the two
// status-only commands with their conformance. The two events survive a
// round trip through the generated definition.
func TestParityMatterJS_BooleanStateConfigurationSnapshot(t *testing.T) {
	t.Parallel()
	js := paritytest.ClusterSnapshot(t, def.ClusterID)
	if js.Revision != def.Definition(versiontest.Profile()).Revision {
		t.Errorf("revision %d, generated %d", js.Revision, def.Definition(versiontest.Profile()).Revision)
	}
	if a := js.Attribute(t, "CurrentSensitivityLevel"); a.Conformance != "SENSLVL" || a.Constraint != "max supportedSensitivityLevels - 1" {
		t.Errorf("CurrentSensitivityLevel %+v", a)
	}
	if a := js.Attribute(t, "SupportedSensitivityLevels"); a.Constraint != "2 to 10" {
		t.Errorf("SupportedSensitivityLevels %+v", a)
	}
	if c := js.Command(t, "SuppressAlarm"); c.Response != "status" || c.Conformance != "SPRS" {
		t.Errorf("SuppressAlarm %+v", c)
	}
	if c := js.Command(t, "EnableDisableAlarm"); c.Response != "status" || c.Conformance != "VIS | AUD" {
		t.Errorf("EnableDisableAlarm %+v", c)
	}
	spectest.RoundTripEvent(t, def.Definition(versiontest.Profile()), def.EventAlarmsStateChanged, def.AlarmsStateChangedEvent{AlarmsActive: def.AlarmModeVisual, AlarmsSuppressed: spectest.Ptr(def.AlarmModeVisual)})
	spectest.RoundTripEvent(t, def.Definition(versiontest.Profile()), def.EventSensorFault, def.SensorFaultEvent{SensorFault: def.SensorFaultGeneralFault})
}
