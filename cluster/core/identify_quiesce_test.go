// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package core_test

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// The MatterClose tests below are this module's own. The cases of
// packages/node/test/behaviors/identify/IdentifyServerTest.ts:303-360
// (matter.js at 2fc8945be; close and reset) stand in
// identify_lifecycle_parity_matterjs_test.go and identify_close_test.go.
// Each test runs in a synctest bubble, on the server's default clock: the bubble's clock is virtual,
// and synctest.Test fails when a goroutine of the server is left behind.

// recordingIdentify (identify_handler_parity_matterjs_test.go) records
// what the host is called with.

// quiescedIdentify is a server with a recording host whose countdown runs
// from seconds, and the count of the changes it reported.
func quiescedIdentify(t *testing.T, seconds uint16) (*core.Identify, *recordingIdentify, *atomic.Int32) {
	t.Helper()
	id := mustNew(core.NewIdentify(core.IdentifyConfig{Version: versiontest.Profile()}))
	h := &recordingIdentify{}
	id.SetHandler(h)
	var reports atomic.Int32
	id.OnAttributeChange(func(context.Context, contract.Change) { reports.Add(1) })
	identifyFor(t, id, seconds)
	return id, h, &reports
}

func identifyFor(t *testing.T, id *core.Identify, seconds uint16) {
	t.Helper()
	if _, err := id.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x00, seconds); err != nil {
		t.Fatalf("MatterInvoke(Identify %d): %v", seconds, err)
	}
}

func identifyTimeOf(t *testing.T, id *core.Identify) uint16 {
	t.Helper()
	v, ok := id.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0000)
	if !ok {
		t.Fatal("IdentifyTime not readable")
	}
	return v.(uint16)
}

// TestIdentify_MatterCloseEndsTheCountdown: a quiesce mid-countdown ends
// its goroutine (the bubble exits), leaves IdentifyTime at 0 without a
// report — a stale non-zero value would claim an identify no timer drives
// — tells the host to stop once, as Close does, and leaves the
// server usable: a later Identify counts down again and reports its zero.
// A second quiesce, and one with no countdown running, call nothing.
func TestIdentify_MatterCloseEndsTheCountdown(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		id, h, reports := quiescedIdentify(t, 30)
		var q contract.Lifecycle = id
		time.Sleep(5*time.Second + time.Millisecond)
		synctest.Wait()
		if v := identifyTimeOf(t, id); v != 25 {
			t.Fatalf("IdentifyTime %d after 5 s, want 25", v)
		}
		before := id.MatterDataVersion()

		_ = q.MatterClose(context.Background())
		synctest.Wait()
		if v := identifyTimeOf(t, id); v != 0 {
			t.Errorf("IdentifyTime %d after MatterClose, want 0", v)
		}
		if n := reports.Load(); n != 0 {
			t.Errorf("%d changes reported by MatterClose, want none", n)
		}
		if id.MatterDataVersion() == before {
			t.Error("DataVersion did not advance with IdentifyTime's move to 0")
		}
		if got := h.seen(); !slices.Equal(got, []uint16{30, 0}) {
			t.Errorf("the host handled %v, want [30 0]", got)
		}

		_ = q.MatterClose(context.Background())
		synctest.Wait()
		time.Sleep(time.Minute)
		synctest.Wait()
		if got := h.seen(); !slices.Equal(got, []uint16{30, 0}) {
			t.Errorf("the host handled %v after a second quiesce and a minute, want [30 0]", got)
		}
		if v := identifyTimeOf(t, id); v != 0 {
			t.Errorf("IdentifyTime %d a minute after MatterClose, want 0", v)
		}

		identifyFor(t, id, 3)
		time.Sleep(3*time.Second + time.Millisecond)
		synctest.Wait()
		if v := identifyTimeOf(t, id); v != 0 {
			t.Errorf("IdentifyTime %d after the later Identify's 3 s, want 0", v)
		}
		if n := reports.Load(); n != 1 {
			t.Errorf("%d changes reported, want the later countdown's zero", n)
		}
		if got := h.seen(); !slices.Equal(got, []uint16{30, 0, 3, 0}) {
			t.Errorf("the host handled %v, want [30 0 3 0]", got)
		}
		id.Close()
	})
}

// TestIdentify_MatterCloseWithNoCountdownCallsNothing: a server with no
// countdown running is left as it is.
func TestIdentify_MatterCloseWithNoCountdownCallsNothing(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		id := mustNew(core.NewIdentify(core.IdentifyConfig{Version: versiontest.Profile()}))
		h := &recordingIdentify{}
		id.SetHandler(h)
		before := id.MatterDataVersion()
		_ = id.MatterClose(context.Background())
		synctest.Wait()
		if got := h.seen(); len(got) != 0 {
			t.Errorf("the host handled %v, want nothing", got)
		}
		if id.MatterDataVersion() != before {
			t.Error("DataVersion advanced with no countdown running")
		}
	})
}

// TestIdentify_MatterCloseAndCloseInEitherOrder: a quiesce followed by
// Close, and Close followed by a quiesce, each end the countdown once and
// tell the host to stop once. Close stays terminal after a quiesce: a later
// Identify starts no countdown. A quiesce after Close changes nothing:
// Close leaves IdentifyTime where it was.
func TestIdentify_MatterCloseAndCloseInEitherOrder(t *testing.T) {
	t.Parallel()

	t.Run("quiesce, then Close", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			id, h, _ := quiescedIdentify(t, 30)
			time.Sleep(2*time.Second + time.Millisecond)
			_ = id.MatterClose(context.Background())
			id.Close()
			synctest.Wait()
			if got := h.seen(); !slices.Equal(got, []uint16{30, 0}) {
				t.Errorf("the host handled %v, want [30 0]", got)
			}
			identifyFor(t, id, 10)
			time.Sleep(time.Minute)
			synctest.Wait()
			if v := identifyTimeOf(t, id); v != 10 {
				t.Errorf("IdentifyTime %d a minute after an Identify on the closed server, want 10 — no countdown", v)
			}
		})
	})

	t.Run("Close, then quiesce", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			id, h, reports := quiescedIdentify(t, 30)
			time.Sleep(2*time.Second + time.Millisecond)
			id.Close()
			_ = id.MatterClose(context.Background())
			synctest.Wait()
			if got := h.seen(); !slices.Equal(got, []uint16{30, 0}) {
				t.Errorf("the host handled %v, want [30 0]", got)
			}
			if v := identifyTimeOf(t, id); v != 28 {
				t.Errorf("IdentifyTime %d, want 28 — Close leaves it, the quiesce after it changes nothing", v)
			}
			if n := reports.Load(); n != 0 {
				t.Errorf("%d changes reported, want none", n)
			}
		})
	})
}

// TestIdentify_MatterCloseConcurrentWithRequests: quiesces racing
// Identify commands and TriggerEffect (run under -race) leave no goroutine
// behind, and a final quiesce leaves the server and the host agreeing:
// IdentifyTime 0, the host's last call a stop.
func TestIdentify_MatterCloseConcurrentWithRequests(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		id, h, _ := quiescedIdentify(t, 5)
		var wg sync.WaitGroup
		for w := range 4 {
			wg.Go(func() {
				for n := range 20 {
					identifyFor(t, id, uint16(1+(w*20+n)%7))
					if n%3 == 0 {
						time.Sleep(time.Second)
					}
				}
			})
			wg.Go(func() {
				for range 20 {
					_ = id.MatterClose(context.Background())
					if _, err := id.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x40, nil); err != nil {
						t.Errorf("TriggerEffect: %v", err)
					}
				}
			})
		}
		wg.Wait()
		_ = id.MatterClose(context.Background())
		synctest.Wait()
		if v := identifyTimeOf(t, id); v != 0 {
			t.Errorf("IdentifyTime %d after the last quiesce, want 0", v)
		}
		got := h.seen()
		if len(got) == 0 || got[len(got)-1] != 0 {
			t.Errorf("the host's last call of %v is not a stop", got)
		}
		id.Close()
	})
}

// gatedStopClock is the system clock whose first ticker's Stop waits for
// release after closing entered: the countdown that ticker paces has
// ended, and its goroutine is held on its way out.
type gatedStopClock struct {
	clock.Clock
	gated            atomic.Bool
	entered, release chan struct{}
}

func (c *gatedStopClock) NewTicker(d time.Duration) clock.Ticker {
	tk := c.Clock.NewTicker(d)
	if c.gated.CompareAndSwap(false, true) {
		return gatedTicker{Ticker: tk, c: c}
	}
	return tk
}

type gatedTicker struct {
	clock.Ticker
	c *gatedStopClock
}

func (g gatedTicker) Stop() {
	g.Ticker.Stop()
	close(g.c.entered)
	<-g.c.release
}

// TestIdentify_RequestDuringTheQuiesceStands: a request that lands while
// MatterClose waits for the ended countdown's goroutine stands — its
// IdentifyTime is not overwritten by the quiesce's 0, its countdown runs,
// and the host is not told to stop after it. The ended countdown's
// goroutine is held in its ticker's Stop, so the request lands in that
// window every run; a MatterClose that zeroed IdentifyTime once the
// goroutine returned would do so after the request.
func TestIdentify_RequestDuringTheQuiesceStands(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		clk := &gatedStopClock{Clock: clock.System{}, entered: make(chan struct{}), release: make(chan struct{})}
		id := mustNew(core.NewIdentify(core.IdentifyConfig{Version: versiontest.Profile(), Clock: clk}))
		h := &recordingIdentify{}
		id.SetHandler(h)
		identifyFor(t, id, 5)

		quiesced := make(chan struct{})
		go func() {
			_ = id.MatterClose(context.Background())
			close(quiesced)
		}()
		<-clk.entered // the countdown ended; its goroutine is on its way out
		identifyFor(t, id, 9)
		close(clk.release)
		<-quiesced
		synctest.Wait() // the quiesce's stop goroutine has run

		if v := identifyTimeOf(t, id); v != 9 {
			t.Fatalf("IdentifyTime %d after a request during the quiesce, want the request's 9", v)
		}
		if got := h.seen(); !slices.Equal(got, []uint16{5, 9}) {
			t.Errorf("the host saw %v, want [5 9]: the request's identify stands", got)
		}
		time.Sleep(time.Second)
		synctest.Wait()
		if v := identifyTimeOf(t, id); v != 8 {
			t.Errorf("IdentifyTime %d a second later, want 8: the request's countdown runs", v)
		}
		id.Close()
	})
}
