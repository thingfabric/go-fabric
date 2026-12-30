// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package boolcfg_test

import (
	"context"
	"fmt"
	"strconv"
	"sync"
	"testing"
	"testing/synctest"

	"thingfabric.dev/go-fabric/cluster/boolcfg"
	def "thingfabric.dev/go-fabric/cluster/spec/booleanstateconfiguration"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// gatedEnableDelegate holds the first AlarmsEnabledChanged it hears until
// release closes, and records every value in the order it heard them.
type gatedEnableDelegate struct {
	mu      sync.Mutex
	heard   []def.AlarmModeBitmap
	entered chan struct{}
	release chan struct{}
}

func (*gatedEnableDelegate) CurrentSensitivityLevelChanged(context.Context, uint8) error { return nil }

func (d *gatedEnableDelegate) AlarmsEnabledChanged(_ context.Context, enabled def.AlarmModeBitmap) error {
	d.mu.Lock()
	d.heard = append(d.heard, enabled)
	first := len(d.heard) == 1
	d.mu.Unlock()
	if first {
		close(d.entered)
		<-d.release
	}
	return nil
}

func (*gatedEnableDelegate) AlarmsActiveChanged(context.Context, def.AlarmModeBitmap) error {
	return nil
}

func (*gatedEnableDelegate) AlarmsSuppressedChanged(context.Context, def.AlarmModeBitmap) error {
	return nil
}

func newGatedEnable(t *testing.T) (*boolcfg.Server, *gatedEnableDelegate) {
	t.Helper()
	d := &gatedEnableDelegate{entered: make(chan struct{}), release: make(chan struct{})}
	srv, err := boolcfg.New(boolcfg.Config{
		Version:         versiontest.Profile(),
		Features:        def.FeatureVisual | def.FeatureAudible,
		Attributes:      []datatype.AttributeID{def.AttrAlarmsEnabled},
		AlarmsSupported: def.AlarmModeVisual | def.AlarmModeAudible,
		AlarmsEnabled:   def.AlarmModeVisual | def.AlarmModeAudible,
		Delegate:        d,
	})
	if err != nil {
		t.Fatal(err)
	}
	return srv, d
}

func enableDisable(ctx context.Context, srv *boolcfg.Server, alarms def.AlarmModeBitmap, done chan<- error) {
	_, err := srv.MatterInvoke(ctx, def.CmdEnableDisableAlarm, def.EnableDisableAlarmRequest{AlarmsToEnableDisable: alarms})
	done <- err
}

// TestEnableDisableAlarmStoresInTheOrderTheDelegateHeard: two
// EnableDisableAlarm invokes that run concurrently leave AlarmsEnabled at
// the value the Delegate heard last. Before the fix the second invoke ran
// its Delegate call and its store while the first one's Delegate call was
// still running, and the first one's store then landed last.
func TestEnableDisableAlarmStoresInTheOrderTheDelegateHeard(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		srv, d := newGatedEnable(t)
		doneA, doneB := make(chan error, 1), make(chan error, 1)
		go enableDisable(context.Background(), srv, def.AlarmModeVisual, doneA)
		<-d.entered
		go enableDisable(context.Background(), srv, def.AlarmModeAudible, doneB)
		synctest.Wait() // B is through, or waits behind A
		close(d.release)
		for _, done := range []chan error{doneA, doneB} {
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		}
		last := d.heard[len(d.heard)-1]
		if got := srv.State().AlarmsEnabled; got != last {
			t.Errorf("AlarmsEnabled 0x%02X; the Delegate heard 0x%02X last (order %v)", got, last, d.heard)
		}
		if got, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), def.AttrAlarmsEnabled); fmt.Sprint(got) != strconv.FormatUint(uint64(last), 10) {
			t.Errorf("AlarmsEnabled serves %v; the Delegate heard 0x%02X last", got, last)
		}
	})
}

// TestWaitingAlarmCommandEndsWithItsContext: a command waiting behind a
// running one returns when its request context ends and reaches neither
// the Delegate nor the state; a change listener that invokes a command
// on the caller's goroutine is not held by the command it was told from.
func TestWaitingAlarmCommandEndsWithItsContext(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		srv, d := newGatedEnable(t)
		doneA := make(chan error, 1)
		go enableDisable(context.Background(), srv, def.AlarmModeVisual, doneA)
		<-d.entered
		ctx, cancel := context.WithCancel(context.Background())
		doneB := make(chan error, 1)
		go enableDisable(ctx, srv, def.AlarmModeAudible, doneB)
		synctest.Wait()
		cancel()
		if err := <-doneB; err == nil {
			t.Error("an EnableDisableAlarm whose context ended while it waited was carried out")
		}
		again := true
		srv.OnAttributeChange(func(context.Context, contract.Change) {
			if again {
				again = false
				done := make(chan error, 1)
				enableDisable(context.Background(), srv, def.AlarmModeVisual|def.AlarmModeAudible, done)
				<-done
			}
		})
		close(d.release)
		if err := <-doneA; err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if got := srv.State().AlarmsEnabled; got != def.AlarmModeVisual|def.AlarmModeAudible {
			t.Errorf("AlarmsEnabled 0x%02X after the listener's EnableDisableAlarm(0x03)", got)
		}
		if len(d.heard) != 2 || d.heard[1] != def.AlarmModeVisual|def.AlarmModeAudible {
			t.Errorf("the Delegate heard %v, want [0x01 0x03]", d.heard)
		}
	})
}
