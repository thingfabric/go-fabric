// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package boolcfg_test

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/boolcfg"
	def "thingfabric.dev/go-fabric/cluster/spec/booleanstateconfiguration"
)

// TestPublishedAlarmsFollowTheServersState: a command whose changes are
// still being told and a host setter meanwhile leave the served value at
// the state's, not at the older one, and the listeners are told in the
// order the changes were stored.
func TestPublishedAlarmsFollowTheServersState(t *testing.T) {
	t.Parallel()
	s, err := boolcfg.New(boolcfg.Config{
		Version:  versiontest.Profile(),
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
	var told []contract.Origin
	s.OnAttributeChange(func(_ context.Context, c contract.Change) {
		if slices.Contains(c.Attributes, def.AttrAlarmsEnabled) {
			close(entered)
			<-release
			return
		}
		told = append(told, c.Origin)
	})
	done := make(chan error, 1)
	go func() {
		// Disabling Audible clears it from AlarmsActive: Visual stored.
		_, err := s.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), def.CmdEnableDisableAlarm,
			def.EnableDisableAlarmRequest{AlarmsToEnableDisable: def.AlarmModeVisual})
		done <- err
	}()
	<-entered
	// The device clears every alarm meanwhile.
	if err := s.SetAlarmsActive(context.Background(), 0); err != nil {
		t.Fatal(err)
	}
	if served, _ := s.MatterRead(t.Context(), def.AttrAlarmsActive); fmt.Sprint(served) != "0" {
		t.Errorf("AlarmsActive serves %v once the setter returned, want 0", served)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if want := []contract.Origin{contract.OriginCommand, contract.OriginHostSet}; !slices.Equal(told, want) {
		t.Errorf("AlarmsActive told from %v, want %v", told, want)
	}
	if served, _ := s.MatterRead(t.Context(), def.AttrAlarmsActive); fmt.Sprint(served) != "0" || s.State().AlarmsActive != 0 {
		t.Errorf("AlarmsActive serves %v, the state is 0x%02X, want 0", served, s.State().AlarmsActive)
	}
}

// faultLog records the faults of the SensorFault events; the first event
// waits for release before it is recorded.
type faultLog struct {
	mu               sync.Mutex
	faults           []def.SensorFaultBitmap
	later            atomic.Bool
	entered, release chan struct{}
}

func (l *faultLog) MatterEmitEvent(_ context.Context, _ datatype.EndpointNumber, _ datatype.ClusterID, _ datatype.EventID, data any, _ contract.EventPriority) {
	if l.later.CompareAndSwap(false, true) {
		close(l.entered)
		<-l.release
	}
	ev, _ := data.(def.SensorFaultEvent)
	l.mu.Lock()
	l.faults = append(l.faults, ev.SensorFault)
	l.mu.Unlock()
}

// TestSensorFaultEventsKeepTheOrderOfTheFaults: two faults reported at once
// go out in the order the server recorded them, so the last event names the
// fault the attribute holds.
func TestSensorFaultEventsKeepTheOrderOfTheFaults(t *testing.T) {
	t.Parallel()
	s, err := boolcfg.New(boolcfg.Config{Version: versiontest.Profile(), Features: def.FeatureFaultEvents, Attributes: []datatype.AttributeID{def.AttrSensorFault}})
	if err != nil {
		t.Fatal(err)
	}
	log := &faultLog{entered: make(chan struct{}), release: make(chan struct{})}
	s.SetEndpoint(1)
	s.SetMatterEventEmitter(log)
	done := make(chan struct{})
	go func() {
		s.SetSensorFault(context.Background(), def.SensorFaultGeneralFault)
		close(done)
	}()
	<-log.entered
	s.SetSensorFault(context.Background(), 0)
	close(log.release)
	<-done
	log.mu.Lock()
	defer log.mu.Unlock()
	if want := []def.SensorFaultBitmap{def.SensorFaultGeneralFault, 0}; !slices.Equal(log.faults, want) {
		t.Errorf("events %v, want %v", log.faults, want)
	}
}
