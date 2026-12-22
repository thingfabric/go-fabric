// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bdx

import (
	"bytes"
	"context"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"thingfabric.dev/go-fabric/clock"
)

type valueKey struct{}

// observed is a session whose values carry "v", as HandleExchange makes it.
func observed() *ServerSession {
	return &ServerSession{values: context.WithValue(context.Background(), valueKey{}, "v"), clock: clock.Or(nil)}
}

// events are the five events of a session: how an observer is registered,
// and how the session tells them.
var events = []struct {
	name string
	on   func(s *ServerSession, fn func(ctx context.Context))
	tell func(s *ServerSession)
}{
	{
		"progress", func(s *ServerSession, fn func(context.Context)) {
			s.OnProgress(func(ctx context.Context, transferred uint64, total *uint64) {
				if transferred == 7 && total != nil && *total == 9 {
					fn(ctx)
				}
			})
		},
		func(s *ServerSession) { s.progress(s.values, 7, new(uint64(9))) },
	},
	{
		"finished", func(s *ServerSession, fn func(context.Context)) {
			s.OnFinished(func(ctx context.Context, total uint64) {
				if total == 9 && s.ended.Load() {
					fn(ctx)
				}
			})
		},
		func(s *ServerSession) { s.finished(s.values, 9) },
	},
	{
		"cancelled", func(s *ServerSession, fn func(context.Context)) {
			s.OnCancelled(func(ctx context.Context) {
				if !s.ended.Load() {
					fn(ctx)
				}
			})
		},
		func(s *ServerSession) { s.ended.Store(false); s.cancelled(s.values) },
	},
	{
		"closed", func(s *ServerSession, fn func(context.Context)) { s.OnClosed(fn) },
		func(s *ServerSession) { s.closed() },
	},
	{
		"message", func(s *ServerSession, fn func(context.Context)) {
			s.OnMessage(func(e MessageEvent) {
				if e.Sent && e.Opcode == 3 {
					fn(s.values)
				}
			})
		},
		func(s *ServerSession) { s.message(MessageEvent{Sent: true, Opcode: 3}) },
	},
}

// TestSessionObserversRunInOrder: the observers of each event run in the
// order they were registered, under the session's values, with no lock
// held: one may read the session and register another, which the next
// telling reaches first.
func TestSessionObserversRunInOrder(t *testing.T) {
	t.Parallel()
	for _, ev := range events {
		t.Run(ev.name, func(t *testing.T) {
			t.Parallel()
			s := observed()
			var got []string
			add := func(tag string) {
				ev.on(s, func(ctx context.Context) {
					if ctx.Value(valueKey{}) != "v" {
						t.Errorf("%s ran without the session's values", tag)
					}
					got = append(got, tag)
				})
			}
			add("a")
			ev.on(s, func(context.Context) {
				_, _ = s.Negotiated()
				_ = s.Transferred()
				got = append(got, "b")
				add("late")
			})
			add("c")
			ev.tell(s)
			if want := []string{"a", "b", "c"}; !slices.Equal(got, want) {
				t.Fatalf("ran %v, want %v", got, want)
			}
			ev.tell(s)
			want := []string{"a", "b", "c", "a", "b", "c", "late"}
			if ev.name == "closed" {
				want = want[:3] // a session closes once
			}
			if !slices.Equal(got, want) {
				t.Fatalf("ran %v, want %v", got, want)
			}
		})
	}
}

// TestStartedListeners: the listeners of OnSessionStarted run in the order
// they were registered, with the session and its scope; one that
// unregisters itself or another while they run does not keep this telling
// from anyone, and is not in the next.
func TestStartedListeners(t *testing.T) {
	t.Parallel()
	r := NewResponder(nil)
	s := observed()
	s.scope = "ota"
	var got []string
	var offB, offC func()
	add := func(tag string, then func()) func() {
		return r.OnSessionStarted(func(ctx context.Context, x *ServerSession, scope string) {
			if x != s || scope != "ota" || ctx.Value(valueKey{}) != "v" {
				t.Errorf("%s got %p %q", tag, x, scope)
			}
			got = append(got, tag)
			then()
		})
	}
	add("a", func() {})
	offB = add("b", func() { offB(); offC() })
	offC = add("c", func() {})
	add("d", func() {})
	tell := func() { r.started.Emit(s.values, r.logger, observerPanic, "session_started", s) }
	tell()
	tell()
	if want := []string{"a", "b", "c", "d", "a", "d"}; !slices.Equal(got, want) {
		t.Fatalf("ran %v, want %v", got, want)
	}
}

// TestAPanickingObserver: a panic in one observer is logged; it neither
// unwinds the session's goroutine nor keeps the event from the observers
// after it.
func TestAPanickingObserver(t *testing.T) {
	t.Parallel()
	for _, ev := range events {
		t.Run(ev.name, func(t *testing.T) {
			t.Parallel()
			var log bytes.Buffer
			s := observed()
			s.logger = slog.New(slog.NewTextHandler(&log, nil))
			ran := false
			ev.on(s, func(context.Context) { panic("boom") })
			ev.on(s, func(context.Context) { ran = true })
			ev.tell(s)
			if !ran {
				t.Error("the observer after it did not run")
			}
			if out := log.String(); !strings.Contains(out, "event="+ev.name) || !strings.Contains(out, "panic=boom") {
				t.Errorf("logged %q", out)
			}
		})
	}
}

// TestObserversUnderConcurrentRegistration: registering and telling run
// side by side (the race detector judges).
func TestObserversUnderConcurrentRegistration(t *testing.T) {
	t.Parallel()
	r := NewResponder(nil)
	s := observed()
	var started, progressed atomic.Int64
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for range 50 {
				off := r.OnSessionStarted(func(context.Context, *ServerSession, string) { started.Add(1) })
				s.OnProgress(func(context.Context, uint64, *uint64) { progressed.Add(1) })
				r.started.Emit(s.values, r.logger, observerPanic, "session_started", s)
				s.progress(s.values, 1, nil)
				off()
			}
		})
	}
	wg.Wait()
	started.Store(0)
	progressed.Store(0)
	r.started.Emit(s.values, r.logger, observerPanic, "session_started", s)
	s.progress(s.values, 1, nil)
	if n := started.Load(); n != 0 {
		t.Errorf("%d removed observers still run", n)
	}
	if n := progressed.Load(); n != 200 {
		t.Errorf("%d progress observers ran, 200 are registered", n)
	}
}
