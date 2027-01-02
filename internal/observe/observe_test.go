// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package observe_test

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/internal/observe"
)

// recorder collects the values its callbacks see, tagged by callback.
type recorder struct {
	mu   sync.Mutex
	seen []string
}

func (r *recorder) fn(tag string) func(int) {
	return func(v int) {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.seen = append(r.seen, tag+string(rune('0'+v)))
	}
}

func (r *recorder) take() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := r.seen
	r.seen = nil
	return out
}

func discard() *slog.Logger { return slog.New(slog.DiscardHandler) }

func TestEmitRunsCallbacksInRegistrationOrder(t *testing.T) {
	var l observe.Listeners[int]
	var r recorder
	l.Add(r.fn("a"))
	l.Add(r.fn("b"))
	l.Add(r.fn("c"))
	l.Emit(discard(), "x.panic", "ev", 1)
	if got, want := r.take(), []string{"a1", "b1", "c1"}; !slices.Equal(got, want) {
		t.Fatalf("Emit order = %v, want %v", got, want)
	}
}

func TestZeroValueEmitsNothing(t *testing.T) {
	var l observe.Listeners[int]
	var buf bytes.Buffer
	l.Emit(slog.New(slog.NewTextHandler(&buf, nil)), "x.panic", "ev", 1)
	if buf.Len() != 0 {
		t.Fatalf("an empty Listeners logged %q", buf.String())
	}
}

func TestNilCallbackRegistersNothing(t *testing.T) {
	var l observe.Listeners[int]
	var r recorder
	stop := l.Add(nil)
	if stop == nil {
		t.Fatal("Add(nil) returned a nil stop")
	}
	l.Add(r.fn("a"))
	l.Emit(discard(), "x.panic", "ev", 2) // a nil entry would panic and be logged
	stop()
	stop()
	if got, want := r.take(), []string{"a2"}; !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestPanickingCallbackIsLoggedAndOthersRun(t *testing.T) {
	var l observe.Listeners[int]
	var r recorder
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, nil))
	l.Add(r.fn("a"))
	l.Add(func(int) { panic("boom") })
	l.Add(r.fn("c"))
	l.Emit(logger, "x.observer.panic", "sample", 3)
	if got, want := r.take(), []string{"a3", "c3"}; !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	line := buf.String()
	for _, want := range []string{"level=ERROR", "msg=x.observer.panic", "event=sample", "panic=boom"} {
		if !strings.Contains(line, want) {
			t.Errorf("log %q lacks %q", line, want)
		}
	}
}

func TestContainWithNilLoggerUsesDefault(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	observe.Contain(nil, "x.observer.panic", "ev", func() { panic("p") })
	if !strings.Contains(buf.String(), "msg=x.observer.panic") {
		t.Fatalf("default logger did not record the panic: %q", buf.String())
	}
}

// TestContainedIsContainForAClock: the function made is the one a clock calls;
// nothing runs before.
func TestContainedIsContainForAClock(t *testing.T) {
	var buf bytes.Buffer
	fn := observe.Contained(slog.New(slog.NewTextHandler(&buf, nil)), "x.panic", "timer", func() { panic("p") })
	if buf.Len() != 0 {
		t.Fatalf("ran before it was called: %q", buf.String())
	}
	fn()
	if !strings.Contains(buf.String(), "msg=x.panic event=timer") {
		t.Errorf("log %q", buf.String())
	}
}

func TestContainWithoutPanicLogsNothing(t *testing.T) {
	var buf bytes.Buffer
	ran := false
	observe.Contain(slog.New(slog.NewTextHandler(&buf, nil)), "x.panic", "ev", func() { ran = true })
	if !ran || buf.Len() != 0 {
		t.Fatalf("ran = %v, log = %q", ran, buf.String())
	}
}

func TestStopRemovesOnlyItsRegistrationAndIsIdempotent(t *testing.T) {
	var l observe.Listeners[int]
	var r recorder
	fn := r.fn("a")
	stop1 := l.Add(fn)
	l.Add(fn) // the same function twice: two registrations
	l.Add(r.fn("b"))
	stop1()
	stop1()
	l.Emit(discard(), "x.panic", "ev", 4)
	if got, want := r.take(), []string{"a4", "b4"}; !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestStopDuringEmit(t *testing.T) {
	var l observe.Listeners[int]
	var r recorder
	var stopB, stopSelf func()
	l.Add(func(v int) {
		r.fn("a")(v)
		stopB() // b's turn has not come: this Emit still calls it
	})
	stopSelf = l.Add(func(v int) {
		r.fn("s")(v)
		stopSelf() // a callback may stop itself without deadlocking
	})
	stopB = l.Add(r.fn("b"))
	l.Emit(discard(), "x.panic", "ev", 5)
	if got, want := r.take(), []string{"a5", "s5", "b5"}; !slices.Equal(got, want) {
		t.Fatalf("first Emit = %v, want %v", got, want)
	}
	l.Emit(discard(), "x.panic", "ev", 6)
	if got, want := r.take(), []string{"a6"}; !slices.Equal(got, want) {
		t.Fatalf("second Emit = %v, want %v", got, want)
	}
}

func TestAddDuringEmitIsCalledByTheNextEmit(t *testing.T) {
	var l observe.Listeners[int]
	var r recorder
	var once sync.Once
	l.Add(func(int) { once.Do(func() { l.Add(r.fn("n")) }) })
	l.Emit(discard(), "x.panic", "ev", 1)
	if got := r.take(); len(got) != 0 {
		t.Fatalf("first Emit called the new callback: %v", got)
	}
	l.Emit(discard(), "x.panic", "ev", 2)
	if got, want := r.take(), []string{"n2"}; !slices.Equal(got, want) {
		t.Fatalf("second Emit = %v, want %v", got, want)
	}
}

// TestConcurrentAddStopEmit is for -race: registrations, stops and
// emissions from many goroutines at once.
func TestConcurrentAddStopEmit(t *testing.T) {
	var l observe.Listeners[int]
	var calls sync.Map // goroutine → whether its own callback saw its emission
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			for range 100 {
				seen := false
				stop := l.Add(func(v int) {
					if v == i {
						seen = true
					}
				})
				l.Emit(discard(), "x.panic", "ev", i)
				stop()
				stop()
				calls.Store(i, seen)
				if !seen {
					return
				}
			}
		})
	}
	wg.Wait()
	for i := range 8 {
		if v, _ := calls.Load(i); v != true {
			t.Errorf("goroutine %d: its callback missed its own emission", i)
		}
	}
}

func TestLenCountsTheRegistered(t *testing.T) {
	t.Parallel()
	var l observe.Listeners[int]
	a, b := l.Add(func(int) {}), l.Add(func(int) {})
	if l.Len() != 2 {
		t.Fatalf("%d registered, want 2", l.Len())
	}
	a()
	a()
	if l.Len() != 1 {
		t.Fatalf("%d registered, want 1", l.Len())
	}
	b()
	if l.Len() != 0 {
		t.Fatalf("%d registered, want 0", l.Len())
	}
}

// TestContextListeners: the callbacks get the event's values without its
// cancellation, a nil context as the background one, in registration order;
// a nil callback registers nothing.
func TestContextListeners(t *testing.T) {
	t.Parallel()
	type key struct{}
	var l observe.ContextListeners[int]
	l.Add(nil)()
	var got []string
	on := func(tag string) func() {
		return l.Add(func(ctx context.Context, v int) {
			if ctx.Err() != nil {
				t.Errorf("%s ran under a cancelled context", tag)
			}
			got = append(got, fmt.Sprintf("%s%d %v", tag, v, ctx.Value(key{})))
		})
	}
	stop := on("a")
	on("b")
	ctx, cancel := context.WithCancel(context.WithValue(t.Context(), key{}, "v"))
	cancel()
	l.Emit(ctx, discard(), "m", "e", 1)
	stop()
	l.Emit(nil, discard(), "m", "e", 2) //nolint:staticcheck // the nil context is the case
	if want := []string{"a1 v", "b1 v", "b2 <nil>"}; fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("ran %q, want %q", got, want)
	}
}

// TestLogToNamesTheLoggerOfAnEmission: an emission without a logger logs its
// panics to the first one a callback names, wherever that callback stands
// among them, and one with a logger keeps its own.
func TestLogToNamesTheLoggerOfAnEmission(t *testing.T) {
	t.Parallel()
	text := func(b *bytes.Buffer) *slog.Logger { return slog.New(slog.NewTextHandler(b, nil)) }
	var own, named, late bytes.Buffer
	var l observe.ContextListeners[int]
	var kept context.Context
	l.Add(func(context.Context, int) { panic("first") })
	l.Add(func(ctx context.Context, _ int) { observe.LogTo(ctx, text(&named)); kept = ctx })
	l.Add(func(ctx context.Context, _ int) { observe.LogTo(ctx, text(&late)); panic("third") })
	l.Emit(t.Context(), nil, "x.panic", "ev", 1)
	if s := named.String(); !strings.Contains(s, "first") || !strings.Contains(s, "third") || late.Len() != 0 {
		t.Errorf("named logger %q, the later one %q", s, late.String())
	}
	if kept == nil || kept.Value(struct{}{}) != nil {
		t.Error("the callback got no context")
	}
	named.Reset()
	l.Emit(t.Context(), text(&own), "x.panic", "ev", 1)
	if s := own.String(); !strings.Contains(s, "first") || !strings.Contains(s, "third") || named.Len() != 0 {
		t.Errorf("own logger %q, the named one %q", s, named.String())
	}
	observe.LogTo(t.Context(), text(&own)) // no emission: nothing to name it for
}

// TestLogWaitsForTheEmissionsLogger: a line logged from a callback goes to the logger
// a later callback names, one logged after the emission to the same one at once, and
// one under another context to the default logger.
func TestLogWaitsForTheEmissionsLogger(t *testing.T) { //nolint:paralleltest // replaces slog's default
	line := func(s string) func(*slog.Logger) { return func(l *slog.Logger) { l.Info(s) } }
	var named, std bytes.Buffer
	saved := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&std, nil)))
	defer slog.SetDefault(saved)

	var l observe.ContextListeners[int]
	var kept context.Context
	l.Add(func(ctx context.Context, _ int) {
		kept = ctx
		observe.Log(ctx, line("inside"))
		if named.Len()+std.Len() != 0 {
			t.Error("logged before every callback had its turn")
		}
	})
	l.Add(func(ctx context.Context, _ int) { observe.LogTo(ctx, slog.New(slog.NewTextHandler(&named, nil))) })
	l.Emit(t.Context(), nil, "x.panic", "ev", 1)
	observe.Log(kept, line("afterwards"))
	if s := named.String(); !strings.Contains(s, "inside") || !strings.Contains(s, "afterwards") || std.Len() != 0 {
		t.Errorf("the named logger has %q, the default one %q", s, std.String())
	}
	observe.Log(t.Context(), line("elsewhere"))
	if s := std.String(); !strings.Contains(s, "elsewhere") {
		t.Errorf("the default logger has %q", s)
	}
}

// TestARaisedPanicIsTheOneCaught: a panic taken to another goroutine keeps its value
// and the stack it was raised on, and no panic raises none.
func TestARaisedPanicIsTheOneCaught(t *testing.T) {
	t.Parallel()
	first := observe.Catch(func() { panic("here") })
	if again := observe.Catch(first.Raise); again != first || again.String() != "here" {
		t.Errorf("caught %v, want the first panic", again)
	}
	if p := observe.Catch(observe.Catch(func() {}).Raise); p != nil {
		t.Errorf("raised %v without a panic", p)
	}
}

// TestACaughtPanicIsAnErrorUntilItIsRaised: a caller undoes what it did as after any
// error, also where others have wrapped it, and raises the panic that was caught; an
// error without one raises nothing.
func TestACaughtPanicIsAnErrorUntilItIsRaised(t *testing.T) {
	err := fmt.Errorf("undone: %w", observe.Caught(func() error { panic("broken") }))
	if !observe.Panicked(err) || !strings.Contains(err.Error(), "broken") {
		t.Errorf("caught %v, want the panic's value in an error that carries it", err)
	}
	if p := observe.Catch(func() { observe.Raise(err) }); p == nil || p.String() != "broken" {
		t.Errorf("raised %v, want the panic that was caught", p)
	}
	plain := observe.Caught(func() error { return context.Canceled })
	if plain != context.Canceled || observe.Panicked(plain) || observe.Caught(func() error { return nil }) != nil { //nolint:errorlint // the very error
		t.Errorf("an error without a panic came back as %v", plain)
	}
	observe.Raise(plain)
	observe.Raise(nil)
}

// TestLogPanicLogsOnlyAPanic: the panic an error carries is logged with its event and
// value; an error without one, and none, log nothing.
func TestLogPanicLogsOnlyAPanic(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, nil))
	observe.LogPanic(logger, "x.panic", "ev", context.Canceled)
	observe.LogPanic(logger, "x.panic", "ev", nil)
	if buf.Len() != 0 {
		t.Errorf("logged without a panic: %s", buf.String())
	}
	observe.LogPanic(logger, "x.panic", "ev", fmt.Errorf("undone: %w", observe.Caught(func() error { panic("broken") })))
	if got := buf.String(); !strings.Contains(got, "msg=x.panic event=ev panic=broken stack=") {
		t.Errorf("logged %q, want the panic", got)
	}
}
