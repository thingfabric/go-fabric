// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package cover_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/cluster/cover"
	wcdef "thingfabric.dev/go-fabric/cluster/spec/windowcovering"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestTravelStaysInsideTheRangeAfterAHostPosition: a host position
// reported during a simulated travel moves the base the remaining steps
// add to; no step passes the target or leaves 0..10000.
func TestTravelStaysInsideTheRangeAfterAHostPosition(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const step = time.Second
		s := mustServer(cover.New(cover.Config{Version: versiontest.Profile(), Features: 0b101, InitialPositionPercent100ths: 10000, MoveStep: step}))
		if _, err := s.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), wcdef.CmdUpOrOpen, nil); err != nil {
			t.Fatal(err)
		}
		time.Sleep(step)
		synctest.Wait()
		low := uint16(100)
		s.SetCurrentPosition(context.Background(), &low, nil)
		for range 6 {
			time.Sleep(step)
			synctest.Wait()
			cur, _ := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), wcdef.AttrCurrentPositionLiftPercent100ths)
			if n, _ := cur.(uint16); n > 100 {
				t.Fatalf("CurrentPositionLiftPercent100ths %d: a step went past the target 0 from the host's 100", n)
			}
		}
		if cur, _ := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), wcdef.AttrCurrentPositionLiftPercent100ths); cur != uint16(0) {
			t.Errorf("the travel ended at %v, want the target 0", cur)
		}
	})
}

// TestMatterCloseEndsATravel: MatterClose stops a travel in progress
// where it is; no step runs and nothing is reported after it, and a
// later command moves the covering again.
func TestMatterCloseEndsATravel(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const step = time.Second
		s := mustServer(cover.New(cover.Config{Version: versiontest.Profile(), Features: 0b101, InitialPositionPercent100ths: 10000, MoveStep: step}))
		q, ok := any(s).(contract.Lifecycle)
		if !ok {
			t.Fatal("WindowCoveringServer has no MatterClose: its step timer outlives the bridge's use of it")
		}
		var reports atomic.Int32
		s.OnAttributeChange(func(context.Context, contract.Change) { reports.Add(1) })
		if _, err := s.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), wcdef.CmdUpOrOpen, nil); err != nil {
			t.Fatal(err)
		}
		time.Sleep(step)
		synctest.Wait()
		before, _ := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), wcdef.AttrCurrentPositionLiftPercent100ths)
		_ = q.MatterClose(context.Background())
		n := reports.Load()
		time.Sleep(10 * step)
		synctest.Wait()
		if got := reports.Load(); got != n {
			t.Errorf("%d reports after MatterClose, want none", got-n)
		}
		if after, _ := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), wcdef.AttrCurrentPositionLiftPercent100ths); after != before {
			t.Errorf("the position moved from %v to %v after MatterClose", before, after)
		}
		if _, err := s.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), wcdef.CmdDownOrClose, nil); err != nil {
			t.Fatal(err)
		}
		time.Sleep(6 * step)
		synctest.Wait()
		if cur, _ := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), wcdef.AttrCurrentPositionLiftPercent100ths); cur != uint16(10000) {
			t.Errorf("a command after MatterClose left the position at %v, want 10000", cur)
		}
	})
}

// TestNewRefusesAnInitialPositionAboveTheRange: New holds the initial
// positions of a position-aware axis to the attribute's "max 10000", as
// the host's reports are held.
func TestNewRefusesAnInitialPositionAboveTheRange(t *testing.T) {
	t.Parallel()
	for _, cfg := range []cover.Config{
		{Version: versiontest.Profile(), Features: 0b101, InitialPositionPercent100ths: 12000},
		{Version: versiontest.Profile(), Type: 7, EndProductType: 9, Features: 0b10010, InitialTiltPositionPercent100ths: 10001}, // tilt only
	} {
		if _, err := cover.New(cfg); !errors.Is(err, specserver.ErrInvalidValue) {
			t.Errorf("New(%+v) = %v, want specserver.ErrInvalidValue", cfg, err)
		}
	}
	// Without the position-aware feature, or with an unknown position, the
	// value is not served and not judged.
	for _, cfg := range []cover.Config{
		{Version: versiontest.Profile(), Features: 0b1, InitialPositionPercent100ths: 12000},
		{Version: versiontest.Profile(), Features: 0b101, InitialPositionPercent100ths: 12000, InitialPositionUnknown: true},
		{Version: versiontest.Profile(), Features: 0b101, InitialPositionPercent100ths: 10000},
	} {
		if _, err := cover.New(cfg); err != nil {
			t.Errorf("New(%+v) = %v, want a server", cfg, err)
		}
	}
}
