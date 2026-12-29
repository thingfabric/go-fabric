// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package onoff_test

import (
	"context"
	"sync/atomic"
	"testing"

	"thingfabric.dev/go-fabric/cluster/onoff"
	"thingfabric.dev/go-fabric/cluster/spec"
	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/specbase"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// setsAgain registers a change observer on s that, on its first change,
// sets OnOff to false from inside the notification — the host's "Set(ctx,
// …) from OnChanged(ctx, …)".
func setsAgain(s *onoff.Server) *atomic.Int32 {
	var fired atomic.Int32
	specserver.Changes(s, func(ctx context.Context, _ contract.Change) {
		if fired.Add(1) == 1 {
			s.Set(ctx, false)
		}
	})
	return &fired
}

// TestObserverSetsAgainWithoutDeadlock: a change observer that sets the
// server again, synchronously, completes — for the host's Set, a
// command's change and a restore — because OnOff tells its listeners
// after it released its own lock (specserver.Server's lock rule).
func TestObserverSetsAgainWithoutDeadlock(t *testing.T) {
	t.Parallel()
	t.Run("host Set", func(t *testing.T) {
		t.Parallel()
		s, err := onoff.New(onoff.Config{Version: versiontest.Profile()})
		if err != nil {
			t.Fatal(err)
		}
		fired := setsAgain(s)
		within(t, "a Set whose observer sets again", func() { s.Set(context.Background(), true) })
		if fired.Load() < 2 || s.OnOff() {
			t.Errorf("fired %d, OnOff %v: want the observer's Set told and stored", fired.Load(), s.OnOff())
		}
	})
	t.Run("command", func(t *testing.T) {
		t.Parallel()
		s, err := onoff.New(onoff.Config{Version: versiontest.Profile(), Sink: funcSink(func(context.Context, bool) error { return nil })})
		if err != nil {
			t.Fatal(err)
		}
		fired := setsAgain(s)
		within(t, "an On whose observer sets again", func() {
			if _, err := s.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), onoffdef.CmdOn, nil); err != nil {
				t.Error(err)
			}
		})
		if fired.Load() < 2 || s.OnOff() {
			t.Errorf("fired %d, OnOff %v: want the observer's Set told and stored", fired.Load(), s.OnOff())
		}
	})
	t.Run("restore", func(t *testing.T) {
		t.Parallel()
		on := uint8(onoffdef.StartUpOnOffOn)
		s, err := onoff.New(onoff.Config{
			Version:  versiontest.Profile(),
			Features: onoffdef.FeatureLighting,
			Initial:  onoffdef.Patch{OnOff: new(false), StartUpOnOff: new(spec.ValueOf(onoffdef.StartUpOnOffEnum(on)))},
		})
		if err != nil {
			t.Fatal(err)
		}
		s.Set(context.Background(), false)
		fired := setsAgain(s)
		within(t, "a restore whose observer sets again", func() {
			if err := s.RestoreAttributes(context.Background(), specbase.Values{onoffdef.AttrOnOff: false}); err != nil {
				t.Error(err)
			}
		})
		if fired.Load() < 2 {
			t.Errorf("fired %d: want the restore's start-up change and the observer's Set told", fired.Load())
		}
	})
}
