// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package controller

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/internal/diagrecord"
)

// TestOTACutOncePerKey: one cut of a key runs at a time; ends that
// arrive while it runs cut once more after it — never in parallel, never
// lost (wave E review L5).
func TestOTACutOncePerKey(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	started := make(chan struct{}, 4)
	var (
		mu            sync.Mutex
		calls, active int
		overlap       bool
	)
	rec := &otaRecorder{pending: map[diagrecord.OTAKey]bool{}}
	rec.report = func(context.Context, diagrecord.OTAKey) error {
		mu.Lock()
		calls++
		active++
		overlap = overlap || active > 1
		first := calls == 1
		mu.Unlock()
		started <- struct{}{}
		if first {
			<-release
		}
		mu.Lock()
		active--
		mu.Unlock()
		return nil
	}
	k := diagrecord.OTAKey{Fabric: 1, Node: 0x55}
	rec.cut(k)
	<-started
	rec.cut(k)
	rec.cut(k)
	close(release)
	rec.wg.Wait()
	if calls != 2 || overlap {
		t.Errorf("%d cuts (overlapping %v), want 2 in turn", calls, overlap)
	}
	rec.cut(k)
	rec.wg.Wait()
	if calls != 3 {
		t.Errorf("%d cuts after the run ended, want 3", calls)
	}
}

// otaLifeKey is a value New's context carries.
type otaLifeKey struct{}

// TestOTACutUnderControllerLifetime: an update's report the recorder cuts
// on its own runs under New's values, and a lifetime Close already ended
// does not end it (issue 814).
func TestOTACutUnderControllerLifetime(t *testing.T) {
	t.Parallel()
	life, end := context.WithCancel(context.WithValue(context.Background(), otaLifeKey{}, "daemon"))
	end()
	type cutUnder struct {
		value string
		err   error
	}
	got := make(chan cutUnder, 1)
	rec := &otaRecorder{c: &Controller{life: life}, pending: map[diagrecord.OTAKey]bool{}}
	rec.report = func(ctx context.Context, _ diagrecord.OTAKey) error {
		v, _ := ctx.Value(otaLifeKey{}).(string)
		got <- cutUnder{v, ctx.Err()}
		return nil
	}
	rec.cut(diagrecord.OTAKey{Node: 1})
	rec.wg.Wait()
	if c := <-got; c.value != "daemon" || c.err != nil {
		t.Fatalf("cut under value %q, err %v; want New's %q and no end", c.value, c.err, "daemon")
	}
}

// TestOTACutBoundOnTheConfiguredClock: the bound of a report the recorder cuts
// on its own runs on Config.Clock.
func TestOTACutBoundOnTheConfiguredClock(t *testing.T) {
	t.Parallel()
	clk := clocktest.New(time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC))
	rec := &otaRecorder{c: &Controller{clock: clk}, pending: map[diagrecord.OTAKey]bool{}}
	under := make(chan context.Context)
	rec.report = func(ctx context.Context, _ diagrecord.OTAKey) error {
		under <- ctx
		<-ctx.Done()
		return ctx.Err()
	}
	rec.cut(diagrecord.OTAKey{Node: 1})
	passBound(<-under, t, clk, otaCutLimit)
	rec.wg.Wait()
}

// passBound fails unless ctx, or the one it derives from, ends by a bound of d on
// clk, and not before.
func passBound(ctx context.Context, t *testing.T, clk *clocktest.Fake, d time.Duration) {
	t.Helper()
	if armed := clk.Armed(); !slices.Contains(armed, d) {
		t.Fatalf("the clock holds %v, want the bound of %v", armed, d)
	}
	clk.Advance(d - time.Nanosecond)
	if err := ctx.Err(); err != nil {
		t.Errorf("before the bound: %v", err)
	}
	clk.Advance(time.Nanosecond)
	<-ctx.Done()
	if err := context.Cause(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("at the bound: %v", err)
	}
}
