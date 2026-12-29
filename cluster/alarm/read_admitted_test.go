// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package alarm_test

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/alarm"
	smokedef "thingfabric.dev/go-fabric/cluster/spec/smokecoalarm"
	"thingfabric.dev/go-fabric/datatype"
)

// TestReadServesOnlyDefinedEnumValues: a host value outside an
// attribute's enum never goes on the wire. The last defined value the
// host reported is served, the first value of the enum before any.
func TestReadServesOnlyDefinedEnumValues(t *testing.T) {
	t.Parallel()
	d := &device{}
	srv, err := alarm.New(alarm.Config{
		Version:    versiontest.Profile(),
		Source:     d,
		Features:   smokedef.FeatureSmokeAlarm | smokedef.FeatureCoAlarm,
		Attributes: everyOptional,
	})
	if err != nil {
		t.Fatal(err)
	}
	attrs := []datatype.AttributeID{
		smokedef.AttrSmokeState, smokedef.AttrCoState, smokedef.AttrBatteryAlert, smokedef.AttrDeviceMuted,
		smokedef.AttrEndOfServiceAlert, smokedef.AttrInterconnectSmokeAlarm, smokedef.AttrInterconnectCoAlarm,
		smokedef.AttrContaminationState, smokedef.AttrSmokeSensitivityLevel,
	}
	read := func(id uint32) uint8 {
		v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), datatype.AttributeID(id))
		return v.(uint8)
	}
	// Undefined before any defined value: the enum's first value.
	d.set(func(st *smokedef.State) {
		st.SmokeState, st.CoState, st.BatteryAlert, st.DeviceMuted = 7, 7, 7, 9
		st.EndOfServiceAlert, st.InterconnectSmokeAlarm, st.InterconnectCoAlarm = 9, 7, 7
		st.ContaminationState, st.SmokeSensitivityLevel = 9, 9
	})
	for _, id := range attrs {
		if v := read(uint32(id)); v != 0 {
			t.Errorf("attribute 0x%04X reads %d before any defined value, want 0", id, v)
		}
	}
	// A defined value, then an undefined one: the defined one stays.
	d.set(func(st *smokedef.State) {
		st.SmokeState, st.CoState, st.BatteryAlert, st.DeviceMuted = 1, 1, 1, 1
		st.EndOfServiceAlert, st.InterconnectSmokeAlarm, st.InterconnectCoAlarm = 1, 1, 1
		st.ContaminationState, st.SmokeSensitivityLevel = 1, 1
	})
	for _, id := range attrs {
		_ = read(uint32(id))
	}
	d.set(func(st *smokedef.State) {
		st.SmokeState, st.CoState, st.BatteryAlert, st.DeviceMuted = 7, 7, 7, 9
		st.EndOfServiceAlert, st.InterconnectSmokeAlarm, st.InterconnectCoAlarm = 9, 7, 7
		st.ContaminationState, st.SmokeSensitivityLevel = 9, 9
	})
	for _, id := range attrs {
		if v := read(uint32(id)); v != 1 {
			t.Errorf("attribute 0x%04X reads %d after an undefined value, want the last defined 1", id, v)
		}
	}
}
