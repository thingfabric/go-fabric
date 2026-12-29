// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package onoff_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/cluster/onoff"
	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// lateClock is the fake clock of a busy machine: every timer fires late by
// what late says of it, the first timer being 0.
type lateClock struct {
	*fakeClock
	late func(timer int) time.Duration
	n    int
}

func (c *lateClock) AfterFunc(d time.Duration, f func()) clock.Timer {
	late := c.late(c.n)
	c.n++
	return c.fakeClock.AfterFunc(d+late, f)
}

// countdown is a lighting server on c with the values either countdown takes,
// oldest first.
type countdown struct {
	*onoff.Server
	onTime, offWait []uint16
}

func newCountdown(t *testing.T, c clock.Clock) *countdown {
	t.Helper()
	srv, err := onoff.New(onoff.Config{Version: versiontest.Profile(), Features: onoffdef.FeatureLighting, TimeSource: c})
	if err != nil {
		t.Fatal(err)
	}
	s := &countdown{Server: srv}
	srv.OnAttributeChange(func(ctx context.Context, change contract.Change) {
		for id, to := range map[uint32]*[]uint16{uint32(onoffdef.AttrOnTime): &s.onTime, uint32(onoffdef.AttrOffWaitTime): &s.offWait} {
			for _, changed := range change.Attributes {
				if uint32(changed) == id {
					v, _ := srv.MatterRead(ctx, changed)
					*to = append(*to, v.(uint16))
				}
			}
		}
	})
	return s
}

func (s *countdown) invoke(t *testing.T, onTime, offWait uint16) {
	t.Helper()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	if _, err := s.MatterInvoke(ctx, onoffdef.CmdOnWithTimedOff, onoffdef.OnWithTimedOffRequest{OnTime: onTime, OffWaitTime: offWait}); err != nil {
		t.Fatal(err)
	}
}

func (s *countdown) off(t *testing.T) {
	t.Helper()
	if _, err := s.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), onoffdef.CmdOff, onoffdef.OffRequest{}); err != nil {
		t.Fatal(err)
	}
}

// TestCountdownsFollowTheClock: a countdown of 30 seconds ends after 30
// seconds, however late its ticks come (TC-OO-2.3 reads OffWaitTime 0 half a
// second after them), and every value is still taken while no tick is late by
// a whole one.
func TestCountdownsFollowTheClock(t *testing.T) {
	t.Parallel()
	down := make([]uint16, 0, 300)
	for v := uint16(299); ; v-- {
		if down = append(down, v); v == 0 {
			break
		}
	}
	for name, late := range map[string]time.Duration{"on time": 0, "5 ms late": 5 * time.Millisecond, "90 ms late": 90 * time.Millisecond} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			clk := &lateClock{fakeClock: newFakeClock(), late: func(int) time.Duration { return late }}

			s := newCountdown(t, clk)
			s.invoke(t, 300, 300)
			s.onTime = nil
			clk.Advance(30*time.Second + late)
			if s.OnOff() || !slices.Equal(s.onTime, down) {
				t.Errorf("OnTime: on %v, %d values, the last %v; want off after 299 to 0", s.OnOff(), len(s.onTime), s.onTime[max(0, len(s.onTime)-1):])
			}

			s = newCountdown(t, clk)
			s.invoke(t, 300, 300)
			clk.Advance(5 * time.Second)
			s.off(t)
			s.offWait = nil
			clk.Advance(30*time.Second + late)
			if !slices.Equal(s.offWait, down) {
				t.Errorf("OffWaitTime: %d values, the last %v; want 299 to 0", len(s.offWait), s.offWait[max(0, len(s.offWait)-1):])
			}
		})
	}
}

// TestCountdownAfterAStall: a tick that comes late by several periods takes them
// off at once, the next ones are on time again, and a value a command sets
// counts from the command.
func TestCountdownAfterAStall(t *testing.T) {
	t.Parallel()
	stall := func(timer int) time.Duration {
		if timer == 1 {
			return 450 * time.Millisecond
		}
		return 0
	}
	clk := &lateClock{fakeClock: newFakeClock(), late: stall}
	s := newCountdown(t, clk)
	s.invoke(t, 20, 0)
	clk.Advance(800 * time.Millisecond) // the second tick, due at 200 ms, runs at 650 ms
	if want := []uint16{20, 19, 14, 13, 12}; !slices.Equal(s.onTime, want) {
		t.Errorf("OnTime took %v, want %v", s.onTime, want)
	}

	clk = &lateClock{fakeClock: newFakeClock(), late: stall}
	s = newCountdown(t, clk)
	s.invoke(t, 20, 0)
	clk.Advance(600 * time.Millisecond)
	s.invoke(t, 100, 0)
	clk.Advance(100 * time.Millisecond)
	if want := []uint16{20, 19, 100, 99}; !slices.Equal(s.onTime, want) {
		t.Errorf("OnTime took %v, want %v: the new value counts from its command", s.onTime, want)
	}

	// So does the value the attribute has already, set again after a stall of
	// five periods.
	clk = &lateClock{fakeClock: newFakeClock(), late: func(timer int) time.Duration {
		if timer == 1 {
			return 550 * time.Millisecond
		}
		return 0
	}}
	s = newCountdown(t, clk)
	s.invoke(t, 20, 0)
	clk.Advance(700 * time.Millisecond) // the second tick, due at 200 ms, has not run
	s.invoke(t, 19, 0)
	clk.Advance(100 * time.Millisecond)
	if want := []uint16{20, 19, 18}; !slices.Equal(s.onTime, want) {
		t.Errorf("OnTime took %v, want %v: the same value set again loses nothing", s.onTime, want)
	}

	// A stall past the end ends the countdown.
	s = newCountdown(t, &lateClock{fakeClock: clk.fakeClock, late: func(int) time.Duration { return time.Second }})
	s.invoke(t, 5, 0)
	clk.Advance(1100 * time.Millisecond)
	if s.OnOff() || s.onTime[len(s.onTime)-1] != 0 {
		t.Errorf("on %v, OnTime %v after its end", s.OnOff(), s.onTime)
	}
}
