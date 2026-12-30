// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package core_test

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// gatedIdentify is a host IdentifyHandler that does not return from the
// IdentifyTime it gates on until the test lets it — a handler that is slow,
// or waits for a lock the goroutine closing the server holds. It records an
// IdentifyTime when its handling of it returns.
type gatedIdentify struct {
	gate    uint16
	entered chan struct{} // closed when the gated call is first in the handler
	release chan struct{} // closed by the test to let it return
	once    sync.Once

	mu       sync.Mutex
	returned []uint16
}

func newGatedIdentify(gate uint16) *gatedIdentify {
	return &gatedIdentify{gate: gate, entered: make(chan struct{}), release: make(chan struct{})}
}

func (h *gatedIdentify) MatterIdentify(_ context.Context, t uint16) error {
	if t == h.gate {
		h.once.Do(func() { close(h.entered) })
		<-h.release
	}
	h.mu.Lock()
	h.returned = append(h.returned, t)
	h.mu.Unlock()
	return nil
}

func (h *gatedIdentify) MatterTriggerEffect(context.Context, uint8, uint8) error { return nil }

func (h *gatedIdentify) handled() []uint16 {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.returned)
}

// await fails the test unless ch is closed before ctx ends.
func await(ctx context.Context, t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-ctx.Done():
		t.Fatalf("%s: not within the test's bound", what)
	}
}

// armedIdentify returns a server on a fake clock whose countdown runs
// from seconds, with its ticker armed.
func armedIdentify(t *testing.T, h contract.IdentifyHandler, seconds uint16) (*core.Identify, *clocktest.Fake) {
	t.Helper()
	clk := clocktest.New(time.Date(2026, 11, 13, 12, 0, 0, 0, time.UTC))
	id := mustNew(core.NewIdentify(core.IdentifyConfig{Version: versiontest.Profile(), Clock: clk}))
	id.SetHandler(h)
	if _, err := id.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x00, seconds); err != nil {
		t.Fatalf("MatterInvoke(Identify %d): %v", seconds, err)
	}
	for range 10_000 { // the countdown arms its ticker on its own goroutine
		if clk.Pending() > 0 {
			break
		}
		clk.Yield()
	}
	if clk.Pending() != 1 {
		t.Fatalf("%d timers armed, want the countdown's ticker", clk.Pending())
	}
	return id, clk
}

// TestIdentify_CloseDoesNotWaitForTheHostsHandler: Close ends the
// countdown and returns while the host's MatterIdentify is still running —
// for a request's handler the countdown's tick waits behind, and for the
// stop the countdown itself reports. A Close that waited there would wait
// for as long as the handler takes, and for ever when the handler needs a
// lock the closing goroutine holds (an endpoint removed under the host's
// device-model lock).
func TestIdentify_CloseDoesNotWaitForTheHostsHandler(t *testing.T) {
	t.Parallel()

	t.Run("a request in the handler, the countdown's tick behind it", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		h := newGatedIdentify(10)
		id, clk := armedIdentify(t, h, 5)

		requested := make(chan error, 1)
		go func() {
			_, err := id.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x00, uint16(10))
			requested <- err
		}()
		await(ctx, t, h.entered, "the request reaching the host's handler")
		// A second passes inside the handler: the tick now waits for the
		// request. The yields let the countdown goroutine take the tick
		// before Close — without them a Close that waits could pass by
		// winning the race, never fail for it.
		clk.Advance(time.Second)
		for range 20 {
			clk.Yield()
		}

		closed := make(chan struct{})
		go func() {
			id.Close()
			close(closed)
		}()
		await(ctx, t, closed, "Close while a request's handler is in flight")
		if n := clk.Pending(); n != 0 {
			t.Errorf("%d timers armed after Close, want 0 — the countdown still runs", n)
		}

		close(h.release)
		select {
		case err := <-requested:
			if err != nil {
				t.Fatalf("the request: %v", err)
			}
		case <-ctx.Done():
			t.Fatal("the request did not return once its handler did")
		}
		// The tick that waited gave up with the Close: nothing counted
		// the new time down. The countdown Close ended is reported once
		// as a stop, after the request's handler.
		if v, _ := id.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0000); v != uint16(10) {
			t.Errorf("IdentifyTime %v after the request, want 10", v)
		}
		for len(h.handled()) < 3 && ctx.Err() == nil {
			clk.Yield()
		}
		if got := h.handled(); !slices.Equal(got, []uint16{5, 10, 0}) {
			t.Errorf("the host handled %v, want [5 10 0]", got)
		}
	})

	t.Run("the countdown's own stop in the handler", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		h := newGatedIdentify(0)
		id, clk := armedIdentify(t, h, 1)
		reported := make(chan struct{})
		var once sync.Once
		id.OnAttributeChange(func(context.Context, contract.Change) { once.Do(func() { close(reported) }) })

		clk.Advance(time.Second)
		await(ctx, t, h.entered, "the countdown's stop reaching the host's handler")

		closed := make(chan struct{})
		go func() {
			id.Close()
			close(closed)
		}()
		await(ctx, t, closed, "Close while the countdown's stop is in the host's handler")
		if n := clk.Pending(); n != 0 {
			t.Errorf("%d timers armed after Close, want 0 — the countdown still runs", n)
		}
		// The zero was stored and reported without the host's answer: the
		// countdown's goroutine, which Close waited for, did both.
		select {
		case <-reported:
		default:
			t.Error("IdentifyTime reaching 0 was not reported while the host still handles the stop")
		}
		if v, _ := id.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0000); v != uint16(0) {
			t.Errorf("IdentifyTime %v while the host handles the stop, want 0", v)
		}
		close(h.release)
	})
}

// TestIdentify_ARequestWaitsForTheCountdownsStop: the stop the countdown
// reports and a request that follows reach the host one after the other —
// the request's MatterIdentify does not start before the stop returned, so
// the host's last instruction is the request's, never a late "stop"
// (kept when the stop moved off the countdown's goroutine).
func TestIdentify_ARequestWaitsForTheCountdownsStop(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	h := newGatedIdentify(0)
	id, clk := armedIdentify(t, h, 1)
	t.Cleanup(id.Close)

	clk.Advance(time.Second)
	await(ctx, t, h.entered, "the countdown's stop reaching the host's handler")

	requested := make(chan error, 1)
	go func() {
		_, err := id.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x00, uint16(7))
		requested <- err
	}()
	// Room for a request that did not wait to run its handler to the end;
	// one that waits is still waiting after any number of yields.
	for range 20 {
		clk.Yield()
	}
	if got := h.handled(); !slices.Equal(got, []uint16{1}) {
		t.Fatalf("the host handled %v while the stop was in flight, want [1]: the request overtook the stop", got)
	}
	close(h.release)
	select {
	case err := <-requested:
		if err != nil {
			t.Fatalf("the request: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("the request did not return once the stop did")
	}
	if got := h.handled(); !slices.Equal(got, []uint16{1, 0, 7}) {
		t.Fatalf("the host handled %v, want [1 0 7]", got)
	}
	if v, _ := id.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0000); v != uint16(7) {
		t.Errorf("IdentifyTime %v after the request, want 7", v)
	}
}

// identifyRecorder records every IdentifyTime its host handler is called
// with.
type identifyRecorder struct {
	mu    sync.Mutex
	calls []uint16
}

func (r *identifyRecorder) MatterIdentify(_ context.Context, t uint16) error {
	r.mu.Lock()
	r.calls = append(r.calls, t)
	r.mu.Unlock()
	return nil
}

func (*identifyRecorder) MatterTriggerEffect(context.Context, uint8, uint8) error { return nil }

func (r *identifyRecorder) handled() []uint16 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.calls)
}

// TestIdentify_CloseReportsARunningCountdownsStop: an endpoint removed
// while it identifies tells the host to stop — its handler hears 0 once
// — and leaves IdentifyTime and the version alone; a Close with no
// countdown running, and a second Close, tell nothing. Mirrors
// matter.js IdentifyServer.ts:134-138 → #emitStop (:118-123, only for a
// start without a stop yet) at 2fc8945be.
func TestIdentify_CloseReportsARunningCountdownsStop(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	h := &identifyRecorder{}
	id, clk := armedIdentify(t, h, 5)
	var reported atomic.Bool
	id.OnAttributeChange(func(context.Context, contract.Change) { reported.Store(true) })
	before := id.MatterDataVersion()
	id.Close()
	for len(h.handled()) < 2 && ctx.Err() == nil {
		clk.Yield()
	}
	if got := h.handled(); !slices.Equal(got, []uint16{5, 0}) {
		t.Fatalf("the host handled %v, want [5 0]: the removal's stop", got)
	}
	if v, _ := id.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0000); v != uint16(5) {
		t.Errorf("IdentifyTime %v after Close, want it unchanged (5)", v)
	}
	if id.MatterDataVersion() != before || reported.Load() {
		t.Errorf("Close changed the version (%d → %d) or reported (%v)", before, id.MatterDataVersion(), reported.Load())
	}
	id.Close()
	for range 20 {
		clk.Yield()
	}
	if got := h.handled(); len(got) != 2 {
		t.Errorf("a second Close told the host %v", got[2:])
	}

	idle := &identifyRecorder{}
	quiet := mustNew(core.NewIdentify(core.IdentifyConfig{Version: versiontest.Profile()}))
	quiet.SetHandler(idle)
	quiet.Close()
	for range 20 {
		clk.Yield()
	}
	if got := idle.handled(); len(got) != 0 {
		t.Errorf("a Close without a countdown told the host %v", got)
	}
}

// TestParityMatterJS_IdentifyServerCloseBeforeTheStartCommits ports
// matter.js packages/node/test/behaviors/identify/IdentifyServerTest.ts
// "stops identifying at close when the start has not finished its commit"
// at 2fc8945be: a Close while the Identify command's host call is in
// flight — the start told, its countdown not yet running — reports the
// stop once the call returned, as matter.js's [Symbol.asyncDispose]
// emits stopIdentifying for a start it emitted
// (packages/node/src/behaviors/identify/IdentifyServer.ts:118-123,
// :134-138). The host's MatterIdentify stands for start (10) and stop (0).
func TestParityMatterJS_IdentifyServerCloseBeforeTheStartCommits(t *testing.T) {
	t.Parallel()
	t.Run("stops identifying at close when the start has not finished its commit", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		clk := clocktest.New(time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC))
		id := mustNew(core.NewIdentify(core.IdentifyConfig{Version: versiontest.Profile(), Clock: clk}))
		h := newGatedIdentify(10)
		id.SetHandler(h)

		requested := make(chan error, 1)
		go func() {
			_, err := id.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x00, uint16(10))
			requested <- err
		}()
		await(ctx, t, h.entered, "the request reaching the host's handler")

		closed := make(chan struct{})
		go func() {
			id.Close()
			close(closed)
		}()
		await(ctx, t, closed, "Close while the start's host call is in flight")

		close(h.release)
		select {
		case err := <-requested:
			if err != nil {
				t.Fatalf("the request: %v", err)
			}
		case <-ctx.Done():
			t.Fatal("the request did not return once its handler did")
		}
		for len(h.handled()) < 2 && ctx.Err() == nil {
			clk.Yield()
		}
		if got := h.handled(); !slices.Equal(got, []uint16{10, 0}) {
			t.Errorf("the host handled %v, want [10 0]", got)
		}
		if n := clk.Pending(); n != 0 {
			t.Errorf("%d timers armed after Close, want 0", n)
		}
		// One stop: a later Close reports none.
		id.Close()
		for range 20 {
			clk.Yield()
		}
		if got := h.handled(); len(got) != 2 {
			t.Errorf("the host handled %v after a second Close, want [10 0]", got)
		}
	})
}

// panickingIdentify panics when it is told to stop.
type panickingIdentify struct{ identifyRecorder }

func (p *panickingIdentify) MatterIdentify(ctx context.Context, t uint16) error {
	_ = p.identifyRecorder.MatterIdentify(ctx, t)
	if t == 0 {
		panic("handler")
	}
	return nil
}

// TestIdentify_PanicOfTheHostsStopIsContained: the server tells the host to
// stop on a goroutine of its own, where a panic of the host's handler ends
// the call and not the process.
func TestIdentify_PanicOfTheHostsStopIsContained(t *testing.T) {
	t.Parallel()
	h := &panickingIdentify{}
	id, clk := armedIdentify(t, h, 5)
	id.Close()
	for range 10_000 {
		if len(h.handled()) == 2 {
			break
		}
		clk.Yield()
	}
	if got := h.handled(); !slices.Equal(got, []uint16{5, 0}) {
		t.Errorf("the host heard %v, want the start and the stop", got)
	}
}
