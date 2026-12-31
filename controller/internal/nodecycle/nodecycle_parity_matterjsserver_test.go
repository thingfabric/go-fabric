// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from matterjs-server, Copyright 2025-2026 Open Home Foundation, Apache-2.0.

package nodecycle

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/clock"
)

const (
	cycleDelay     = time.Minute
	pastCycleDelay = cycleDelay + time.Second
	pastNodeDelay  = Spacing + 100*time.Millisecond
)

// processor records the nodes a Cycle processed. Nodes from 11 on are
// long-idle-time ones; gate holds them in Process until release or the
// cycle's end.
type processor struct {
	t *testing.T
	*Cycle
	cfg Config

	mu       sync.Mutex
	started  []int
	offline  bool
	gate     chan struct{}
	inFlight int
	serial   map[int]bool
}

func newProcessor(t *testing.T, edit func(*Config)) *processor {
	t.Helper()
	p := &processor{t: t, serial: map[int]bool{}}
	locked := func(f func() bool) bool { p.mu.Lock(); defer p.mu.Unlock(); return f() }
	p.cfg = Config{
		Clock: clock.System{}, Logger: slog.New(slog.DiscardHandler), Interval: cycleDelay,
		First:    func() time.Duration { return cycleDelay },
		Eligible: func(string) bool { return locked(func() bool { return !p.offline }) },
		Deferred: func(id string) bool { return locked(func() bool { return len(id) > 1 && !p.serial[number(id)] }) },
		Process:  p.process,
	}
	if edit != nil {
		edit(&p.cfg)
	}
	p.Cycle = New(p.cfg)
	t.Cleanup(p.closes)
	return p
}

func (p *processor) closes() {
	p.t.Helper()
	if err := p.Close(context.Background()); err != nil {
		p.t.Error(err)
	}
}

// The nodes are numbers here, for a list that reads and sorts well.
func (p *processor) Register(k int) bool   { return p.Cycle.Register(strconv.Itoa(k)) }
func (p *processor) Unregister(k int) bool { return p.Cycle.Unregister(strconv.Itoa(k)) }

func number(id string) int { k, _ := strconv.Atoi(id); return k }

func (p *processor) process(ctx context.Context, id string) {
	k := number(id)
	p.mu.Lock()
	p.started = append(p.started, k)
	gate := p.gate
	p.inFlight++
	p.mu.Unlock()
	if gate != nil && k > 10 {
		select {
		case <-gate:
		case <-ctx.Done():
		}
	}
	p.mu.Lock()
	p.inFlight--
	p.mu.Unlock()
}

func (p *processor) running() int { p.mu.Lock(); defer p.mu.Unlock(); return p.inFlight }

// after lets d pass and checks what was processed until then.
func (p *processor) after(d time.Duration, want ...int) {
	p.t.Helper()
	time.Sleep(d)
	synctest.Wait()
	p.mu.Lock()
	defer p.mu.Unlock()
	got := slices.Clone(p.started)
	if len(want) > 1 && want[len(want)-1] > 10 && want[len(want)-2] > 10 {
		slices.Sort(got) // deferred nodes run beside each other
	}
	if !slices.Equal(got, want) {
		p.t.Errorf("after %v: processed %v, want %v", d, got, want)
	}
}

// TestCycleParityMatterjsServer are the cases of matterjs-server's
// packages/ws-controller/test/NodeProcessorTest.ts at 9df552b, by name.
func TestCycleParityMatterjsServer(t *testing.T) {
	t.Parallel()
	run := func(name string, f func(p *processor)) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) { f(newProcessor(t, nil)) })
		})
	}
	run("processes registered peers serially, spaced apart", func(p *processor) {
		p.Register(1)
		p.Register(2)
		p.after(pastCycleDelay, 1)
		p.after(pastNodeDelay, 1, 2)
	})
	run("processes long idle time peers after the serial loop", func(p *processor) {
		p.Register(11)
		p.Register(1)
		p.after(pastCycleDelay, 1, 11)
	})
	run("processes long idle time peers concurrently", func(p *processor) {
		p.gate = make(chan struct{})
		p.Register(11)
		p.Register(12)
		p.after(pastCycleDelay, 11, 12)
		if got := p.running(); got != 2 {
			t.Errorf("%d in flight, want both", got)
		}
	})
	run("keeps the cycle running while a long idle time batch is still in flight", func(p *processor) {
		p.gate = make(chan struct{})
		p.Register(11)
		p.Register(1)
		p.after(pastCycleDelay, 1, 11)
		p.after(pastCycleDelay, 1, 11, 1)
	})
	run("does not stack a second long idle time batch on an unfinished one", func(p *processor) {
		p.gate = make(chan struct{})
		p.Register(11)
		p.after(pastCycleDelay, 11)
		p.after(3*pastCycleDelay, 11)
		close(p.gate)
		synctest.Wait()
		p.after(pastCycleDelay, 11, 11)
	})
	// "does not await a long idle time batch on stop()": here Close ends the
	// batch, and then nothing runs any more.
	run("ends a long idle time batch on Close", func(p *processor) {
		p.gate = make(chan struct{})
		p.Register(11)
		p.after(pastCycleDelay, 11)
		if p.running() != 1 {
			t.Fatal("no batch in flight")
		}
		p.closes()
		if p.running() != 0 {
			t.Error("the batch outlived Close")
		}
	})
	run("moves a peer back into the serial loop when it re-registers as non-LIT", func(p *processor) {
		p.Register(11)
		p.mu.Lock()
		p.serial[11] = true
		p.mu.Unlock()
		p.Register(2)
		p.after(pastCycleDelay, 11)
		p.after(pastNodeDelay, 11, 2)
	})
	run("skips a serial peer that unregistered during the inter-node delay", func(p *processor) {
		p.Register(1)
		p.Register(2)
		p.after(pastCycleDelay, 1)
		p.Unregister(2)
		p.after(pastNodeDelay, 1)
	})
	run("skips a serial peer that went offline during the inter-node delay", func(p *processor) {
		p.Register(1)
		p.Register(2)
		p.after(pastCycleDelay, 1)
		p.mu.Lock()
		p.offline = true
		p.mu.Unlock()
		p.after(pastNodeDelay, 1)
	})
	run("skips a long idle time peer that unregistered while the cycle was running", func(p *processor) {
		p.Register(11)
		p.Register(1)
		p.Register(2)
		p.after(pastCycleDelay, 1)
		p.Unregister(11)
		p.after(pastNodeDelay, 1, 2)
	})
}

// TestCycleStartsOver: without nodes nothing is armed, and the node after
// the last one left waits for First, not for the interval.
func TestCycleStartsOver(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		firsts := 0
		p := newProcessor(t, func(c *Config) {
			c.First = func() time.Duration { firsts++; return 10 * time.Second }
			c.Interval = time.Hour
		})
		p.after(2 * time.Hour)
		p.Register(1)
		p.Register(2)
		p.after(13*time.Second, 1, 2)
		p.Unregister(1)
		p.Unregister(2)
		p.after(2*time.Hour, 1, 2)
		p.Register(3)
		p.after(11*time.Second, 1, 2, 3)
		if firsts != 2 {
			t.Errorf("First was asked %d times, want once per start", firsts)
		}
	})
}

// TestCycleNextDelay: the delay is asked as the cycle starts and counts from
// its end; one that is not positive leaves the interval.
func TestCycleNextDelay(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		delays := []time.Duration{5 * time.Second, 0, -time.Second}
		p := newProcessor(t, func(c *Config) {
			c.NextDelay = func() time.Duration { d := delays[0]; delays = delays[1:]; return d }
		})
		p.Register(1)
		p.after(pastCycleDelay, 1)
		p.after(5*time.Second, 1, 1)
		p.after(50*time.Second, 1, 1)
		p.after(11*time.Second, 1, 1, 1)
	})
}

// TestCycleCloseWithinItsContext: work that does not end holds Close as long
// as its context, a later Close waits for it, and nothing starts any more.
func TestCycleCloseWithinItsContext(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		p := newProcessor(t, nil)
		release := make(chan struct{})
		p.Go(func(context.Context) { <-release })
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if err := p.Close(ctx); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("Close = %v, want its context's error", err)
		}
		p.Go(func(context.Context) { t.Error("a closed cycle ran work") })
		close(release)
		p.closes()
	})
}

// TestCycleClose: Close ends the pause between two nodes and arms nothing.
func TestCycleClose(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		p := newProcessor(t, nil)
		p.Register(1)
		p.Register(2)
		p.after(pastCycleDelay, 1)
		start := time.Now()
		p.closes()
		if d := time.Since(start); d != 0 {
			t.Errorf("Close took %v", d)
		}
		if p.Register(3) {
			t.Error("a closed cycle took a node")
		}
		p.after(time.Hour, 1)
	})
}

// TestCycleGoesOnWithoutAnOverdueNode: work on a node that does not end by itself
// is ended after NodeLimit, and the others are processed, in this cycle and in the
// next; the cycle's end is not taken for it.
func TestCycleGoesOnWithoutAnOverdueNode(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var log bytes.Buffer
		var p *processor
		p = newProcessor(t, func(c *Config) {
			c.Logger = slog.New(slog.NewTextHandler(&log, nil))
			c.Process = func(ctx context.Context, id string) {
				p.process(ctx, id)
				if id == "1" {
					<-ctx.Done()
				}
			}
		})
		p.Register(1)
		p.Register(2)
		p.after(pastCycleDelay, 1)
		p.after(NodeLimit-2*time.Second, 1)
		p.after(pastNodeDelay+time.Second, 1, 2)
		p.after(pastCycleDelay, 1, 2, 1)
		p.closes()
		if n := strings.Count(log.String(), "node_overdue"); n != 1 {
			t.Errorf("%d overdue nodes logged, want the first cycle's:\n%s", n, log.String())
		}
	})
}

// TestDeferredNodeHoldsOnlyItself: a deferred node whose work goes on is not
// processed a second time, and keeps no other deferred node from its next turn.
func TestDeferredNodeHoldsOnlyItself(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var p *processor
		p = newProcessor(t, func(c *Config) {
			c.Process = func(ctx context.Context, id string) {
				p.process(ctx, id)
				if id == "11" {
					<-ctx.Done()
				}
			}
		})
		p.Register(11)
		p.Register(12)
		p.after(pastCycleDelay, 11, 12)
		p.after(pastCycleDelay+2*NodeLimit, append([]int{11}, slices.Repeat([]int{12}, 12)...)...)
	})
}
