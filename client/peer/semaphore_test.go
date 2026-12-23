// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package peer

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
)

// obtainAsync requests a slot of s and returns once the request waits; the
// slot arrives on the channel, nil for a refused request.
func obtainAsync(ctx context.Context, s *Semaphore) <-chan *Slot {
	got := make(chan *Slot, 1)
	go func() {
		sl, _ := s.Obtain(ctx)
		got <- sl
	}()
	synctest.Wait()
	return got
}

func granted(ch <-chan *Slot) bool {
	synctest.Wait()
	return len(ch) == 1
}

// TestSemaphorePauses: when a waiting request gets its slot while the
// semaphore has a delay between grants.
func TestSemaphorePauses(t *testing.T) {
	t.Parallel()
	const delay = 100 * time.Millisecond
	t.Run("one waiter per delay, in arrival order", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			clk := clocktest.New(time.Unix(1, 0))
			s := NewSemaphore(clk, 9, delay, 0)
			if _, err := s.Obtain(t.Context()); err != nil {
				t.Fatal(err)
			}
			waiting := []<-chan *Slot{obtainAsync(t.Context(), s), obtainAsync(t.Context(), s), obtainAsync(t.Context(), s)}
			for next := range waiting {
				clk.Advance(delay - 1)
				if granted(waiting[next]) {
					t.Fatalf("request %d granted before the delay was over", next)
				}
				clk.Advance(1)
				for i, w := range waiting {
					if granted(w) != (i <= next) {
						t.Fatalf("after %d delays request %d: granted %v", next+1, i, granted(w))
					}
				}
			}
		})
	})
	t.Run("a freed slot rests for the delay before a waiter gets it", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			clk := clocktest.New(time.Unix(1, 0))
			s := NewSemaphore(clk, 1, delay, 0)
			first, err := s.Obtain(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			w := obtainAsync(t.Context(), s)
			clk.Advance(time.Hour) // the delay of the first grant is long over
			first.Close()
			clk.Advance(delay - 1)
			if granted(w) {
				t.Fatal("granted at once")
			}
			clk.Advance(1)
			if !granted(w) {
				t.Fatal("not granted after the delay")
			}
		})
	})
	t.Run("a free slot nobody waits for is granted at once", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			clk := clocktest.New(time.Unix(1, 0))
			s := NewSemaphore(clk, 1, delay, 0)
			first, _ := s.Obtain(t.Context())
			clk.Advance(delay)
			first.Close()
			if clk.Pending() != 0 {
				t.Fatal("a pause runs for nobody")
			}
			if !granted(obtainAsync(t.Context(), s)) {
				t.Fatal("not granted")
			}
		})
	})
	t.Run("a pause outlives the request it was for", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			clk := clocktest.New(time.Unix(1, 0))
			s := NewSemaphore(clk, 2, delay, 0)
			_, _ = s.Obtain(t.Context())
			ctx, cancel := context.WithCancel(t.Context())
			gone := obtainAsync(ctx, s)
			clk.Advance(delay / 2)
			cancel()
			if sl := <-gone; sl != nil {
				t.Fatal("an abandoned request got a slot")
			}
			w := obtainAsync(t.Context(), s)
			clk.Advance(delay/2 - 1)
			if granted(w) {
				t.Fatal("granted inside the pause")
			}
			clk.Advance(1)
			if !granted(w) {
				t.Fatal("not granted when the pause was over")
			}
		})
	})
}

// TestSemaphoreClosing: a slot is released once however often it is closed,
// also after the semaphore, and a closed semaphore leaves no timer.
func TestSemaphoreClosing(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		clk := clocktest.New(time.Unix(1, 0))
		s := NewSemaphore(clk, 0, time.Second, time.Minute)
		first, err := s.Obtain(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		w := obtainAsync(t.Context(), s)
		if n := s.Granted(); n != 1 {
			t.Errorf("%d slots granted", n)
		}
		s.Close()
		if sl := <-w; sl != nil {
			t.Fatal("a closed semaphore granted a slot")
		}
		first.Close()
		first.Close()
		(*Slot)(nil).Close()
		if n := s.Running(); n != 0 {
			t.Errorf("%d slots held", n)
		}
		if n := clk.Pending(); n != 0 {
			t.Errorf("%d timers left", n)
		}
		ended, cancel := context.WithCancel(t.Context())
		cancel()
		if _, err := s.Obtain(ended); !errors.Is(err, context.Canceled) {
			t.Errorf("a request whose context is over: %v", err)
		}
	})
}
