// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package outbox_test

import (
	"bytes"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/internal/observe"
	"thingfabric.dev/go-fabric/internal/outbox"
)

// lanePatience is how long a Tell waits in these tests, in a bubble's time.
const lanePatience = time.Second

// laneRig is a lane whose listener notes the event before it returns. A "slow"
// event returns when the test lets it go, an event with "panic" in its name panics
// then.
type laneRig struct {
	outbox.Lane[string]
	journal
	letGo chan struct{}
	logMu sync.Mutex
	buf   bytes.Buffer
}

func newLaneRig() *laneRig {
	r := &laneRig{letGo: make(chan struct{})}
	logger := slog.New(slog.NewTextHandler(&r.buf, nil))
	r.Patience, r.Event = lanePatience, "moved"
	r.Listener = func(v string) {
		if strings.HasPrefix(v, "slow") {
			<-r.letGo
		}
		r.add(v)()
		if strings.Contains(v, "panic") {
			panic(v)
		}
	}
	r.Log = func(_ string, f func(*slog.Logger)) {
		r.logMu.Lock()
		defer r.logMu.Unlock()
		f(logger)
	}
	return r
}

// logged counts the lines with text.
func (r *laneRig) logged(text string) int {
	r.logMu.Lock()
	defer r.logMu.Unlock()
	return strings.Count(r.buf.String(), text)
}

// TestALaneTellsAsACallDoes: an event whose callback returns in time is told when
// Tell returns, and its panic is raised there.
func TestALaneTellsAsACallDoes(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newLaneRig()
		r.Tell("a")
		r.is(t, "a")
		p := observe.Catch(func() { r.Tell("panic b") })
		if p == nil || p.String() != "panic b" {
			t.Errorf("Tell raised %v, want the callback's panic", p)
		}
		r.Tell("c")
		r.is(t, "a", "panic b", "c")
		if n := r.logged("level="); n != 0 {
			t.Errorf("%d lines logged, want none", n)
		}
	})
}

// TestALateListenerHoldsUpItselfAlone: Tell waits no longer than its patience; what
// comes behind a late callback waits for it in order, a panic on the way is logged
// and ends nothing, and once all is told an event is told at once again.
func TestALateListenerHoldsUpItselfAlone(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newLaneRig()
		began := time.Now()
		r.Tell("slow panic")
		if took := time.Since(began); took != lanePatience {
			t.Errorf("Tell returned after %v, want %v", took, lanePatience)
		}
		for _, v := range []string{"b", "panic c", "d"} {
			r.Tell(v)
		}
		if took := time.Since(began); took != lanePatience {
			t.Errorf("an event behind a late one was waited for: %v", took)
		}
		r.is(t)
		if n := r.logged("matter.callbacks.late"); n != 1 {
			t.Errorf("%d lines about the late callback, want one", n)
		}
		close(r.letGo)
		synctest.Wait()
		r.is(t, "slow panic", "b", "panic c", "d")
		if n := r.logged("matter.callbacks.panic"); n != 2 {
			t.Errorf("%d panics logged, want two", n)
		}
		r.Tell("e")
		r.is(t, "slow panic", "b", "panic c", "d", "e")
	})
}

// TestTheLastLateCallbackTellsWhatWaits: two goroutines may tell at once, and both
// callbacks may be late; what waits is told when none runs any more.
func TestTheLastLateCallbackTellsWhatWaits(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newLaneRig()
		go r.Tell("slow")
		go r.Tell("slow")
		time.Sleep(lanePatience)
		synctest.Wait()
		r.Tell("b")
		r.letGo <- struct{}{}
		synctest.Wait()
		r.is(t, "slow")
		r.letGo <- struct{}{}
		synctest.Wait()
		r.is(t, "slow", "slow", "b")
	})
}

// TestALaneKeepsNoMoreThanItsBound: beyond it the oldest event goes, which is logged
// once; a lane that folds makes one event of the newest two and loses none.
func TestALaneKeepsNoMoreThanItsBound(t *testing.T) {
	t.Parallel()
	const beyond = 2
	for name, tc := range map[string]struct {
		fold                func(older, newer string) string
		second, last, lines any
	}{
		"dropped": {nil, strconv.Itoa(beyond), strconv.Itoa(outbox.LaneBound + beyond - 1), 1},
		"folded": {
			func(older, newer string) string { return older + "+" + newer }, "0",
			fmt.Sprintf("%d+%d+%d", outbox.LaneBound-1, outbox.LaneBound, outbox.LaneBound+1), 0,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newLaneRig()
				r.Fold = tc.fold
				r.Tell("slow")
				for i := range outbox.LaneBound + beyond {
					r.Tell(strconv.Itoa(i))
				}
				close(r.letGo)
				synctest.Wait()
				if n := len(r.log); n != 1+outbox.LaneBound {
					t.Fatalf("%d events told, want the late one and %d", n, outbox.LaneBound)
				}
				if r.log[1] != tc.second || r.log[outbox.LaneBound] != tc.last {
					t.Errorf("told from %q to %q, want %q to %q", r.log[1], r.log[outbox.LaneBound], tc.second, tc.last)
				}
				if n := r.logged("matter.callbacks.dropped"); n != tc.lines {
					t.Errorf("%d lines about it, want %d", n, tc.lines)
				}
			})
		})
	}
}

// TestAClosedLaneKeepsNothing: what waits for a late listener that is removed is not
// told, nor is what comes after.
func TestAClosedLaneKeepsNothing(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newLaneRig()
		r.Tell("slow")
		r.Tell("b")
		r.Close()
		r.Tell("c")
		close(r.letGo)
		synctest.Wait()
		r.is(t, "slow")
	})
}

// TestACallbackThatReturnsAsThePatienceEnds: whichever of the two is seen first, the
// event is told once, its panic is raised or logged and not both, and the lane is
// not left behind. Both end at the same instant, in many rounds.
func TestACallbackThatReturnsAsThePatienceEnds(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const rounds = 1000
		r := newLaneRig()
		told, raised := 0, 0
		r.Listener = func(string) {
			time.Sleep(lanePatience)
			told++
			panic("at the end")
		}
		for range rounds {
			if observe.Catch(func() { r.Tell("a") }) != nil {
				raised++
			}
			synctest.Wait()
		}
		if logged := r.logged("matter.callbacks.panic"); told != rounds || raised+logged != rounds {
			t.Errorf("%d told, %d panics raised and %d logged; want %d of each in all", told, raised, logged, rounds)
		}
	})
}
