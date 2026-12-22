// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package boolcfg_test

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"

	"thingfabric.dev/go-fabric/cluster/boolcfg"
	def "thingfabric.dev/go-fabric/cluster/spec/booleanstateconfiguration"
)

// TestPublishedAlarmsFollowTheServersState (R2-C2-conc-1551): a command
// and a host setter that store AlarmsActive in one order and publish it in
// the other leave the served value at the state's, not at the older one.
// Before the fix EnableDisableAlarm stored Visual, the host stored and
// published 0, and the command then published Visual: a read served an
// alarm the device had cleared.
func TestPublishedAlarmsFollowTheServersState(t *testing.T) {
	t.Parallel()
	s, err := boolcfg.New(boolcfg.Config{
		Features: def.FeatureVisual | def.FeatureAudible, Attributes: []datatype.AttributeID{def.AttrAlarmsEnabled},
		AlarmsSupported: def.AlarmModeVisual | def.AlarmModeAudible, AlarmsEnabled: def.AlarmModeVisual | def.AlarmModeAudible,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetAlarmsActive(context.Background(), def.AlarmModeVisual|def.AlarmModeAudible); err != nil {
		t.Fatal(err)
	}
	entered, release := make(chan struct{}), make(chan struct{})
	// The command's publish of AlarmsActive waits; its first publish,
	// AlarmsEnabled, does not.
	boolcfg.HoldNextPublish(s, def.AttrAlarmsActive, entered, release)
	done := make(chan error, 1)
	go func() {
		// Disabling Audible clears it from AlarmsActive: Visual stored.
		_, err := s.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), def.CmdEnableDisableAlarm,
			def.EnableDisableAlarmRequest{AlarmsToEnableDisable: def.AlarmModeVisual})
		done <- err
	}()
	<-entered
	// The device clears every alarm meanwhile: stored and published 0.
	if err := s.SetAlarmsActive(context.Background(), 0); err != nil {
		t.Fatal(err)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	state := s.State().AlarmsActive
	served, _ := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), def.AttrAlarmsActive)
	if served != any(uint8(state)) && served != any(state) {
		t.Errorf("AlarmsActive serves %v while the server's state is 0x%02X", served, state)
	}
}
