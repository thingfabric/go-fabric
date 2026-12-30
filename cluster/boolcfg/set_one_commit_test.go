// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package boolcfg_test

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/contract"

	"thingfabric.dev/go-fabric/cluster/boolcfg"
	def "thingfabric.dev/go-fabric/cluster/spec/booleanstateconfiguration"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/paritytest"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestSetAttributesIsOneCommit: one host set of CurrentSensitivityLevel,
// AlarmsActive and SensorFault — stored, then the alarm state and the
// fault told on their own paths — is one commit.
func TestSetAttributesIsOneCommit(t *testing.T) {
	t.Parallel()
	srv, err := boolcfg.New(boolcfg.Config{
		Version:    versiontest.Profile(),
		Features:   def.FeatureSensitivityLevel | def.FeatureVisual | def.FeatureFaultEvents,
		Attributes: []datatype.AttributeID{def.AttrSensorFault, def.AttrAlarmsEnabled}, SupportedSensitivityLevels: 3,
		AlarmsSupported: def.AlarmModeVisual, AlarmsEnabled: def.AlarmModeVisual,
	})
	if err != nil {
		t.Fatal(err)
	}
	level, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), def.AttrCurrentSensitivityLevel)
	next := uint8(1)
	if level == next {
		next = 2
	}
	paritytest.SetIsOneCommit(t, "*boolcfg.Server", srv, map[datatype.AttributeID]any{
		def.AttrCurrentSensitivityLevel: next,
		def.AttrAlarmsActive:            uint8(def.AlarmModeVisual),
		def.AttrSensorFault:             uint16(def.SensorFaultGeneralFault),
	})
}
