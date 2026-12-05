// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package boolcfg_test

import (
	"testing"

	"thingfabric.dev/go-fabric/cluster/boolcfg"
	def "thingfabric.dev/go-fabric/cluster/spec/booleanstateconfiguration"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/paritytest"
)

// TestSetAttributesIsOneCommit: one host set of CurrentSensitivityLevel,
// AlarmsActive and SensorFault — stored, then the alarm state and the
// fault told on their own paths — is one commit (F-db91886c-10).
func TestSetAttributesIsOneCommit(t *testing.T) {
	t.Parallel()
	srv, err := boolcfg.New(boolcfg.Config{
		Features: boolcfg.FeatureSensitivityLevel | boolcfg.FeatureVisual | boolcfg.FeatureFaultEvents,
		Optional: boolcfg.OptionalSensorFault | boolcfg.OptionalAlarmsEnabled, SupportedSensitivityLevels: 3,
		AlarmsSupported: boolcfg.AlarmVisual, AlarmsEnabled: boolcfg.AlarmVisual,
	})
	if err != nil {
		t.Fatal(err)
	}
	level, _ := srv.MatterRead(def.AttrCurrentSensitivityLevel)
	next := uint8(1)
	if level == next {
		next = 2
	}
	paritytest.SetIsOneCommit(t, "*boolcfg.Server", srv, map[datatype.AttributeID]any{
		def.AttrCurrentSensitivityLevel: next,
		def.AttrAlarmsActive:            uint8(boolcfg.AlarmVisual),
		def.AttrSensorFault:             uint16(boolcfg.SensorFaultGeneral),
	})
}
