// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matterjs-server, Copyright 2025-2026 Open Home Foundation, Apache-2.0.

package nodecycle

import (
	"context"
	"log/slog"
	"slices"
	"strconv"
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
	p := &processor{serial: map[int]bool{}}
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
	t.Cleanup(p.Close)
	return p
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
func (p *processor) after(t *testing.T, d time.Duration, want ...int) {
	t.Helper()
	time.Sleep(d)
	synctest.Wait()
	p.mu.Lock()
	defer p.mu.Unlock()
	got := slices.Clone(p.started)
	if len(want) > 1 && want[len(want)-1] > 10 && want[len(want)-2] > 10 {
		slices.Sort(got) // deferred nodes run beside each other
	}
	if !slices.Equal(got, want) {
		t.Errorf("after %v: processed %v, want %v", d, got, want)
	}
}

// TestCycleParityMatterjsServer are the cases of matterjs-server's
// packages/ws-controller/test/NodeProcessorTest.ts at 9df552b, by name.
func TestCycleParityMatterjsServer(t *testing.T) {
	t.Parallel()
	run := func(name string, f func(t *testing.T, p *processor)) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) { f(t, newProcessor(t, nil)) })
		})
	}
	run("processes registered peers serially, spaced apart", func(t *testing.T, p *processor) {
		p.Register(1)
		p.Register(2)
		p.after(t, pastCycleDelay, 1)
		p.after(t, pastNodeDelay, 1, 2)
	})
	run("processes long idle time peers after the serial loop", func(t *testing.T, p *processor) {
		p.Register(11)
		p.Register(1)
		p.after(t, pastCycleDelay, 1, 11)
	})
	run("processes long idle time peers concurrently", func(t *testing.T, p *processor) {
		p.gate = make(chan struct{})
		p.Register(11)
		p.Register(12)
		p.after(t, pastCycleDelay, 11, 12)
		if got := p.running(); got != 2 {
			t.Errorf("%d in flight, want both", got)
		}
	})
	run("keeps the cycle running while a long idle time batch is still in flight", func(t *testing.T, p *processor) {
		p.gate = make(chan struct{})
		p.Register(11)
		p.Register(1)
		p.after(t, pastCycleDelay, 1, 11)
		p.after(t, pastCycleDelay, 1, 11, 1)
	})
	run("does not stack a second long idle time batch on an unfinished one", func(t *testing.T, p *processor) {
		p.gate = make(chan struct{})
		p.Register(11)
		p.after(t, pastCycleDelay, 11)
		p.after(t, 3*pastCycleDelay, 11)
		close(p.gate)
		synctest.Wait()
		p.after(t, pastCycleDelay, 11, 11)
	})
	// "does not await a long idle time batch on stop()": here Close ends the
	// batch, and then nothing runs any more.
	run("ends a long idle time batch on Close", func(t *testing.T, p *processor) {
		p.gate = make(chan struct{})
		p.Register(11)
		p.after(t, pastCycleDelay, 11)
		if p.running() != 1 {
			t.Fatal("no batch in flight")
		}
		p.Close()
		if p.running() != 0 {
			t.Error("the batch outlived Close")
		}
	})
	run("moves a peer back into the serial loop when it re-registers as non-LIT", func(t *testing.T, p *processor) {
		p.Register(11)
		p.mu.Lock()
		p.serial[11] = true
		p.mu.Unlock()
		p.Register(2)
		p.after(t, pastCycleDelay, 11)
		p.after(t, pastNodeDelay, 11, 2)
	})
	run("skips a serial peer that unregistered during the inter-node delay", func(t *testing.T, p *processor) {
		p.Register(1)
		p.Register(2)
		p.after(t, pastCycleDelay, 1)
		p.Unregister(2)
		p.after(t, pastNodeDelay, 1)
	})
	run("skips a serial peer that went offline during the inter-node delay", func(t *testing.T, p *processor) {
		p.Register(1)
		p.Register(2)
		p.after(t, pastCycleDelay, 1)
		p.mu.Lock()
		p.offline = true
		p.mu.Unlock()
		p.after(t, pastNodeDelay, 1)
	})
	run("skips a long idle time peer that unregistered while the cycle was running", func(t *testing.T, p *processor) {
		p.Register(11)
		p.Register(1)
		p.Register(2)
		p.after(t, pastCycleDelay, 1)
		p.Unregister(11)
		p.after(t, pastNodeDelay, 1, 2)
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
		p.after(t, 2*time.Hour)
		p.Register(1)
		p.Register(2)
		p.after(t, 13*time.Second, 1, 2)
		p.Unregister(1)
		p.Unregister(2)
		p.after(t, 2*time.Hour, 1, 2)
		p.Register(3)
		p.after(t, 11*time.Second, 1, 2, 3)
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
		p.after(t, pastCycleDelay, 1)
		p.after(t, 5*time.Second, 1, 1)
		p.after(t, 50*time.Second, 1, 1)
		p.after(t, 11*time.Second, 1, 1, 1)
	})
}

// TestCycleClose: Close ends the pause between two nodes and arms nothing.
func TestCycleClose(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		p := newProcessor(t, nil)
		p.Register(1)
		p.Register(2)
		p.after(t, pastCycleDelay, 1)
		start := time.Now()
		p.Close()
		if d := time.Since(start); d != 0 {
			t.Errorf("Close took %v", d)
		}
		if p.Register(3) {
			t.Error("a closed cycle took a node")
		}
		p.after(t, time.Hour, 1)
	})
}
