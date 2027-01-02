// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package onoff_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/cluster/onoff"
	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/specbase"
	"thingfabric.dev/go-fabric/internal/timedstate"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// timedLight is an OnOff server on a fake clock.
type timedLight struct {
	*onoff.Server
	t     *testing.T
	clock *fakeClock
	sink  *recSink
}

func newTimedLight(t *testing.T, clock *fakeClock, edit func(*onoff.Config)) *timedLight {
	t.Helper()
	l := &timedLight{t: t, clock: clock, sink: &recSink{}}
	cfg := onoff.Config{Version: versiontest.Profile(), Features: onoffdef.FeatureLighting, Bridged: true, TimeSource: clock, Sink: l.sink}
	if edit != nil {
		edit(&cfg)
	}
	srv, err := onoff.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	l.Server = srv
	return l
}

func (l *timedLight) start() *timedLight {
	l.t.Helper()
	if err := l.MatterStart(l.t.Context()); err != nil {
		l.t.Fatal(err)
	}
	return l
}

func (l *timedLight) close() *timedLight {
	l.t.Helper()
	if err := l.MatterClose(l.t.Context()); err != nil {
		l.t.Fatal(err)
	}
	return l
}

func (l *timedLight) invoke(cmd datatype.CommandID, fields any) *timedLight {
	l.t.Helper()
	if _, err := l.MatterInvoke(l.t.Context(), cmd, fields); err != nil {
		l.t.Fatal(err)
	}
	return l
}

// sent are the sink calls so far.
func (l *timedLight) sent() []bool {
	l.sink.mu.Lock()
	defer l.sink.mu.Unlock()
	return slices.Clone(l.sink.calls)
}

// onFor is OnWithTimedOff with a guard of 20 s after the off.
func (l *timedLight) onFor(d time.Duration) *timedLight {
	l.t.Helper()
	return l.invoke(onoffdef.CmdOnWithTimedOff, onoffdef.OnWithTimedOffRequest{OnTime: uint16(d / (100 * time.Millisecond)), OffWaitTime: 200})
}

// wants checks OnOff, OnTime, OffWaitTime and the kept duration.
func (l *timedLight) wants(when string, on bool, onTime, offWait uint16, kept time.Duration) {
	l.t.Helper()
	gotOn, _ := l.MatterRead(l.t.Context(), onoffdef.AttrOnTime)
	gotOff, _ := l.MatterRead(l.t.Context(), onoffdef.AttrOffWaitTime)
	if l.OnOff() != on || gotOn != onTime || gotOff != offWait || timedOf(l).State.Duration() != kept {
		l.t.Fatalf("%s: OnOff %t, OnTime %v, OffWaitTime %v, %v kept; want %t, %d, %d, %v", when, l.OnOff(), gotOn, gotOff, timedOf(l).State.Duration(), on, onTime, offWait, kept)
	}
}

// waitsFor is the state a start finds stored.
func waitsFor(d time.Duration) timedstate.Taken { return timedstate.Taken{Duration: d} }

// TestStartGivesATimedOnItsWholeTime: a device that is on when the server starts,
// with a duration an earlier run left, goes off after all of it, and shows it in
// OnTime.
func TestStartGivesATimedOnItsWholeTime(t *testing.T) {
	t.Parallel()
	l := newTimedLight(t, newFakeClock(), func(c *onoff.Config) { c.Initial = onoffdef.Patch{OnOff: new(true)} })
	timedOf(l).Continue(t.Context(), waitsFor(30*time.Second))
	l.wants("before the start", true, 0, 0, 30*time.Second)
	l.start().wants("at the start", true, 300, 0, 30*time.Second)
	l.clock.Advance(20 * time.Second)
	l.start().wants("20 s later", true, 100, 0, 30*time.Second)
	l.clock.Advance(10 * time.Second)
	l.wants("30 s later", false, 0, 0, 0)
	if got := l.sent(); len(got) != 1 || got[0] {
		t.Errorf("sink calls %v, want one Off", got)
	}
}

// TestHostOffEndsAResumedTimedOn: the host says the device is off after all, and a
// later on of the host's has no limit.
func TestHostOffEndsAResumedTimedOn(t *testing.T) {
	t.Parallel()
	l := newTimedLight(t, newFakeClock(), func(c *onoff.Config) { c.Initial = onoffdef.Patch{OnOff: new(true)} })
	timedOf(l).Continue(t.Context(), waitsFor(30*time.Second))
	l.start().clock.Advance(10 * time.Second)
	l.Set(t.Context(), false)
	l.wants("after the host's off", false, 0, 0, 0)
	l.Set(t.Context(), true)
	l.clock.Advance(time.Hour)
	l.wants("an hour after its on", true, 0, 0, 0)
	if got := l.sent(); len(got) != 0 {
		t.Errorf("sink calls %v, want none", got)
	}
}

// TestTakenTimedOnGoesOn: what a closed server had left goes on in the one that
// takes it over, without the guard after the off.
func TestTakenTimedOnGoesOn(t *testing.T) {
	t.Parallel()
	for name, gap := range map[string]time.Duration{"time left": 5 * time.Second, "run out": time.Minute} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			clock := newFakeClock()
			old := newTimedLight(t, clock, nil).start().onFor(30 * time.Second)
			clock.Advance(10 * time.Second)
			old.close()
			clock.Advance(gap)
			next := newTimedLight(t, clock, func(c *onoff.Config) { c.Initial = onoffdef.Patch{OnOff: new(true)} })
			timedOf(next).Continue(t.Context(), timedOf(old).Take(t.Context(), nil))
			next.start()
			left := uint16(1)
			if gap == 5*time.Second {
				left = 150
			}
			next.wants("taken over", true, left, 0, 30*time.Second)
			clock.Advance(time.Duration(left) * 100 * time.Millisecond)
			next.wants("when the time is over", false, 0, 0, 0)
			if got := old.sent(); len(got) != 1 {
				t.Errorf("the closed server switched: %v", got)
			}
		})
	}
	t.Run("a command was quicker", func(t *testing.T) {
		t.Parallel()
		l := newTimedLight(t, newFakeClock(), nil).start().invoke(onoffdef.CmdOn, nil)
		timedOf(l).Continue(t.Context(), timedstate.Taken{Duration: 30 * time.Second, Running: true, Remaining: time.Second})
		l.wants("after the command", true, 0, 0, 0)
	})
	t.Run("without the Lighting feature", func(t *testing.T) {
		t.Parallel()
		l := newTimedLight(t, newFakeClock(), func(c *onoff.Config) { c.Features = 0 })
		timedOf(l).Continue(t.Context(), waitsFor(30*time.Second))
		if d := timedOf(l).State.Duration(); d != 0 {
			t.Errorf("%v kept by a server without OnTime", d)
		}
	})
}

// TestKeptDurationFollowsTheCountdown: each operation that changes the time of a
// timed on changes what is kept of it.
func TestKeptDurationFollowsTheCountdown(t *testing.T) {
	t.Parallel()
	write := func(attr datatype.AttributeID, v any) func(*timedLight) {
		return func(l *timedLight) {
			l.t.Helper()
			if _, err := l.MatterWrite(l.t.Context(), attr, v); err != nil {
				l.t.Fatal(err)
			}
		}
	}
	for name, c := range map[string]struct {
		do   func(*timedLight)
		kept time.Duration
	}{
		"On keeps the countdown":  {func(l *timedLight) { l.t.Helper(); l.invoke(onoffdef.CmdOn, nil) }, 30 * time.Second},
		"a longer OnWithTimedOff": {func(l *timedLight) { l.t.Helper(); l.onFor(time.Minute) }, time.Minute},
		"Off":                     {func(l *timedLight) { l.t.Helper(); l.invoke(onoffdef.CmdOff, nil) }, 0},
		"Toggle":                  {func(l *timedLight) { l.t.Helper(); l.invoke(onoffdef.CmdToggle, nil) }, 0},
		"a write of OnTime":       {write(onoffdef.AttrOnTime, uint16(50)), 5 * time.Second},
		"a write that parks it":   {write(onoffdef.AttrOnTime, uint16(0)), 0},
		"a write of another one":  {write(onoffdef.AttrStartUpOnOff, uint8(onoffdef.StartUpOnOffOn)), 30 * time.Second},
		"the host's off":          {func(l *timedLight) { l.Set(l.t.Context(), false) }, 0},
		"the host's on":           {func(l *timedLight) { l.Set(l.t.Context(), true) }, 30 * time.Second},
		"the host's OnTime": {func(l *timedLight) {
			l.t.Helper()
			if err := l.SetAttributes(l.t.Context(), specbase.Values{onoffdef.AttrOnTime: uint16(70)}); err != nil {
				l.t.Fatal(err)
			}
		}, 7 * time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			l := newTimedLight(t, newFakeClock(), nil).start().onFor(30 * time.Second)
			l.clock.Advance(10 * time.Second)
			told := 0
			defer timedOf(l).OnChange(func(context.Context) { told++ })()
			c.do(l)
			want := 0
			if c.kept != 30*time.Second {
				want = 1
			}
			if got := timedOf(l).State.Duration(); got != c.kept || told != want {
				t.Errorf("%v kept, told %d times; want %v and %d", got, told, c.kept, want)
			}
		})
	}
}

// TestRefusedOffOfAResumedTimedOn: a device the host cannot reach yet when its
// time is over gets it again once the host says it is on.
func TestRefusedOffOfAResumedTimedOn(t *testing.T) {
	t.Parallel()
	l := newTimedLight(t, newFakeClock(), func(c *onoff.Config) { c.Initial = onoffdef.Patch{OnOff: new(true)} })
	l.sink.refuse = true
	timedOf(l).Continue(t.Context(), waitsFor(30*time.Second))
	l.start().clock.Advance(time.Hour)
	if !l.OnOff() || timedOf(l).State.Duration() != 30*time.Second {
		t.Fatalf("OnOff %t, %v kept after the refusal", l.OnOff(), timedOf(l).State.Duration())
	}
	l.sink.mu.Lock()
	l.sink.refuse = false
	l.sink.mu.Unlock()
	l.Set(t.Context(), true)
	for end := time.Now().Add(10 * time.Second); l.clock.Pending() == 0 && time.Now().Before(end); {
		l.clock.Yield()
	}
	l.clock.Advance(29 * time.Second)
	if !l.OnOff() {
		t.Fatal("off before the time was over")
	}
	l.clock.Advance(time.Second)
	l.wants("30 s after the host's on", false, 0, 0, 0)
}

// TestAStartEndsTheOldCountdown: what a close cut short is the next server's only
// until this one starts again.
func TestAStartEndsTheOldCountdown(t *testing.T) {
	t.Parallel()
	l := newTimedLight(t, newFakeClock(), nil).start().onFor(30 * time.Second)
	l.Set(t.Context(), false) // the duration goes, the countdown runs on
	l.close().start().clock.Advance(time.Hour)
	l.Set(t.Context(), true)
	if got := timedOf(l.close()).Take(t.Context(), nil); got != (timedstate.Taken{}) {
		t.Errorf("taken %+v, want nothing", got)
	}
}

// TestAResumedTimedOnStaysOneWhenHandedOn: the time a start gave anew ends with the
// host's off in the server it was handed to as well.
func TestAResumedTimedOnStaysOneWhenHandedOn(t *testing.T) {
	t.Parallel()
	on := func(c *onoff.Config) { c.Initial = onoffdef.Patch{OnOff: new(true)} }
	clock := newFakeClock()
	first := newTimedLight(t, clock, on)
	timedOf(first).Continue(t.Context(), waitsFor(30*time.Second))
	first.start().close()
	next := newTimedLight(t, clock, on)
	timedOf(next).Continue(t.Context(), timedOf(first).Take(t.Context(), nil))
	next.start()
	next.Set(t.Context(), false)
	next.Set(t.Context(), true)
	clock.Advance(time.Hour)
	next.wants("an hour after the host's off and on", true, 0, 0, 0)
}

// TestAPlaceholderOffIsNotJudged: a waiting duration asks for OnOff once the server
// is served.
func TestAPlaceholderOffIsNotJudged(t *testing.T) {
	t.Parallel()
	l := newTimedLight(t, newFakeClock(), nil)
	timedOf(l).Continue(t.Context(), waitsFor(30*time.Second))
	l.Set(t.Context(), false)
	l.Set(t.Context(), true)
	l.start().wants("at the start", true, 300, 0, 30*time.Second)
}

// TestACommandPastTheTakePassesItsTimeOn: a server whose state was taken, while the
// device carries out a command or before, gives away what the command limits, and
// nothing for one that limits nothing.
func TestACommandPastTheTakePassesItsTimeOn(t *testing.T) {
	t.Parallel()
	want := timedstate.Taken{Duration: 30 * time.Second, Running: true, Remaining: 30 * time.Second}
	t.Run("taken before", func(t *testing.T) {
		t.Parallel()
		l := newTimedLight(t, newFakeClock(), nil).start().close()
		var late []timedstate.Taken
		timedOf(l).Take(t.Context(), func(_ context.Context, s timedstate.Taken) { late = append(late, s) })
		l.invoke(onoffdef.CmdOn, nil)
		if len(late) != 0 {
			t.Fatalf("passed on %+v for an On", late)
		}
		l.onFor(30 * time.Second)
		if !slices.Equal(late, []timedstate.Taken{want}) {
			t.Errorf("passed on %+v, want %+v", late, want)
		}
	})
	t.Run("taken meanwhile", func(t *testing.T) {
		t.Parallel()
		sink := &takingSink{}
		l := newTimedLight(t, newFakeClock(), func(c *onoff.Config) { c.Sink = sink }).start()
		var late []timedstate.Taken
		sink.do = func(ctx context.Context) {
			if got := timedOf(l).Take(ctx, func(_ context.Context, s timedstate.Taken) { late = append(late, s) }); got != (timedstate.Taken{}) {
				t.Errorf("taken %+v before the command ended", got)
			}
		}
		l.onFor(30 * time.Second)
		if !slices.Equal(late, []timedstate.Taken{want}) {
			t.Errorf("passed on %+v, want %+v", late, want)
		}
	})
}

// takingSink runs do in a call.
type takingSink struct{ do func(ctx context.Context) }

func (s *takingSink) SetOnOff(ctx context.Context, _ bool) error {
	s.do(ctx)
	return nil
}

// timedOf is srv's timed state as it is stored and handed over.
func timedOf(srv contract.KeptStateKeeper) timedstate.Kept {
	for _, s := range srv.MatterKeptStates() {
		if k, ok := s.(timedstate.Kept); ok {
			return k
		}
	}
	return timedstate.Kept{}
}
