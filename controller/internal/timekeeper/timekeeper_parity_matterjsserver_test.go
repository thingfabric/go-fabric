// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from matterjs-server, Copyright 2025-2026 Open Home Foundation, Apache-2.0.

package timekeeper

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/controller/timesync"
)

// pastStartup is past the first cycle's start of a controller with a node.
const pastStartup = startupBase + startupPerNode + time.Second

// nodes is the controller a Keeper serves. Node 11 is a long-idle-time one.
type nodes struct {
	t *testing.T
	*Keeper

	mu        sync.Mutex
	connected map[int]bool
	calls     []int
	err       error
	gate      chan struct{} // while set, a push waits for it or its end
	pushing   int
	change    func() (time.Duration, bool)
	counted   atomic.Int32
}

func newNodes(t *testing.T, connected ...int) *nodes {
	t.Helper()
	n := &nodes{t: t, connected: map[int]bool{}, change: func() (time.Duration, bool) { return 0, false }}
	for _, k := range connected {
		n.connected[k] = true
	}
	n.Keeper = New(Config{
		Clock: clock.System{}, Logger: slog.New(slog.DiscardHandler), Sync: n.sync,
		Connected:  func(id string) bool { n.mu.Lock(); defer n.mu.Unlock(); return n.connected[number(id)] },
		Deferred:   func(id string) bool { return len(id) > 1 },
		Nodes:      func() int { n.counted.Add(1); return 1 },
		NextChange: func() (time.Duration, bool) { return n.change() },
	})
	return n
}

// The nodes are numbers here, for lists that read well.
func (n *nodes) Register(k int)    { n.Keeper.Register(strconv.Itoa(k)) }
func (n *nodes) Unregister(k int)  { n.Keeper.Unregister(strconv.Itoa(k)) }
func (n *nodes) TimeFailure(k int) { n.Keeper.TimeFailure(strconv.Itoa(k)) }

func number(id string) int { k, _ := strconv.Atoi(id); return k }

func (n *nodes) sync(ctx context.Context, id string) (timesync.Result, error) {
	n.mu.Lock()
	n.calls = append(n.calls, number(id))
	gate, err := n.gate, n.err
	n.pushing++
	n.mu.Unlock()
	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			err = ctx.Err()
		}
	}
	n.mu.Lock()
	n.pushing--
	n.mu.Unlock()
	return timesync.Result{}, err
}

// hold makes every push from now on wait for the gate; fail makes them fail.
func (n *nodes) hold()          { n.mu.Lock(); defer n.mu.Unlock(); n.gate = make(chan struct{}) }
func (n *nodes) fail(err error) { n.mu.Lock(); defer n.mu.Unlock(); n.err = err }

func (n *nodes) connect(k int) { n.mu.Lock(); defer n.mu.Unlock(); n.connected[k] = true }

// completeStartup opens the window as the first cycle's start does.
func (n *nodes) completeStartup() { n.Keeper.mu.Lock(); defer n.Keeper.mu.Unlock(); n.open = true }

// after lets d pass and checks which nodes were pushed to until then.
func (n *nodes) after(d time.Duration, want ...int) {
	n.t.Helper()
	time.Sleep(d)
	synctest.Wait()
	n.mu.Lock()
	defer n.mu.Unlock()
	if !slices.Equal(n.calls, want) {
		n.t.Errorf("after %v: pushed to %v, want %v", d, n.calls, want)
	}
}

// TestDelaysParityMatterjsServer are the startupDelay and resyncDelay cases
// of matterjs-server's packages/ws-controller/test/TimeSyncManagerTest.ts at
// 9df552b. A delay that is no number does not exist here.
func TestDelaysParityMatterjsServer(t *testing.T) {
	t.Parallel()
	for nodes, want := range map[int]time.Duration{0: 3 * time.Minute, 12: 5 * time.Minute, 100: 3*time.Minute + 1000*time.Second} {
		if got := startupDelay(nodes); got != want {
			t.Errorf("is 3 minutes plus 10 seconds per commissioned node: %d nodes: %v, want %v", nodes, got, want)
		}
	}
	for _, c := range []struct {
		name  string
		until time.Duration
		ok    bool
		want  time.Duration
	}{
		{"uses the full interval when no offset change is in view", 0, false, resyncInterval},
		{"lands a minute past an offset change inside the interval", 5 * time.Hour, true, 5*time.Hour + time.Minute},
		{"uses the full interval when the change falls beyond it", 30 * time.Hour, true, resyncInterval},
		{"uses the full interval when the change falls at it", 24 * time.Hour, true, resyncInterval},
		{"still clears the floor for a change moments away, via the margin", time.Second, true, time.Minute + time.Second},
		{"still clears the floor for a change now", 0, true, time.Minute},
		{"defers a change whose instant has already passed", -time.Hour, true, resyncInterval},
		{"defers a change that has just passed", -2 * time.Minute, true, resyncInterval},
	} {
		if got := resyncDelay(c.until, c.ok); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

// TestKeeperParityMatterjsServer are the TimeSyncManager cases of
// matterjs-server's packages/ws-controller/test/TimeSyncManagerTest.ts at
// 9df552b, by name. The two that register a node without the cluster are the
// controller's, which reads the cluster.
func TestKeeperParityMatterjsServer(t *testing.T) {
	t.Parallel()
	run := func(name string, connected []int, f func(n *nodes)) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				n := newNodes(t, connected...)
				defer n.closes()
				f(n)
			})
		})
	}
	one := []int{1}
	// started is a keeper past the window with node 1, connected only now, so
	// that no push has been made for it.
	started := func(name string, f func(n *nodes)) {
		run(name, nil, func(n *nodes) {
			n.Register(1)
			n.completeStartup()
			n.connect(1)
			f(n)
		})
	}
	reconnect := func(n *nodes) { n.Register(1) }

	run("does not sync during the startup window even when connected", one, func(n *nodes) {
		n.Register(1)
		n.after(0)
	})
	run("does not sync when node is not connected, even after startup", nil, func(n *nodes) {
		n.completeStartup()
		n.Register(1)
		n.after(0)
	})
	run("syncs immediately once startupComplete is set and node is connected", one, func(n *nodes) {
		n.completeStartup()
		n.Register(1)
		n.after(0, 1)
	})
	started("does not call syncTime for an unregistered peer", func(n *nodes) {
		n.connect(2)
		n.TimeFailure(2)
		n.after(0)
	})
	started("deduplicates when a sync is already in flight", func(n *nodes) {
		n.hold()
		reconnect(n)
		reconnect(n)
		n.TimeFailure(1)
		n.after(0, 1)
		close(n.gate)
		n.after(0, 1)
	})
	started("clears the in-flight marker after completion so periodic resync is not blocked", func(n *nodes) {
		n.hold()
		reconnect(n)
		close(n.gate)
		n.after(2*time.Minute, 1)
		n.after(2*time.Minute, 1, 1)
	})

	run("does not re-push a peer the periodic cycle just handled", []int{1, 2}, func(n *nodes) {
		n.Register(1)
		n.Register(2)
		n.after(pastStartup, 1)
		n.Register(1)
		n.after(0, 1)
	})
	run("still answers a timeFailure from a peer the cycle just handled", []int{1, 2}, func(n *nodes) {
		n.Register(1)
		n.Register(2)
		n.after(pastStartup, 1)
		n.TimeFailure(1)
		n.after(0, 1, 1)
	})
	run("syncs a node that registers while the cycle is already running", []int{1, 2, 3}, func(n *nodes) {
		n.Register(1)
		n.Register(2)
		n.Register(3)
		n.after(pastStartup, 1)
		n.connect(4)
		n.Register(4)
		n.after(0, 1, 4)
	})
	run("hands the timer a delay just past an imminent change, and the interval otherwise", one, func(n *nodes) {
		n.change = func() (time.Duration, bool) { return 5 * time.Hour, true }
		n.Register(1)
		n.after(pastStartup, 1)
		n.after(5*time.Hour, 1)
		n.after(time.Minute, 1, 1)
	})
	run("is read only while the startup delay can still change", one, func(n *nodes) {
		n.Register(1)
		n.Register(2)
		n.Register(1)
		if n.counted.Load() != 1 {
			t.Errorf("the nodes were counted %d times", n.counted.Load())
		}
	})
	run("defers a trigger sync until the first periodic cycle", one, func(n *nodes) {
		n.Register(1)
		n.TimeFailure(1)
		n.after(0)
		n.after(pastStartup, 1)
	})

	started("skips a second trigger sync within the 24h cooldown", func(n *nodes) {
		reconnect(n)
		n.after(0, 1)
		reconnect(n)
		n.after(0, 1)
	})
	started("answers a timeFailure long before a reconnect would be allowed again", func(n *nodes) {
		reconnect(n)
		n.after(time.Hour, 1, 1) // the cycle's among them
		reconnect(n)
		n.after(0, 1, 1)
		n.TimeFailure(1)
		n.after(0, 1, 1, 1)
	})
	started("does not let a failed reconnect attempt spend the timeFailure leash", func(n *nodes) {
		n.fail(errors.New("no"))
		reconnect(n)
		n.after(0, 1)
		n.fail(nil)
		n.TimeFailure(1)
		n.after(0, 1, 1)
	})
	started("absorbs a burst of timeFailure events from one loss", func(n *nodes) {
		n.TimeFailure(1)
		n.after(0, 1)
		for _, d := range []time.Duration{9 * time.Second, 20 * time.Second, 20 * time.Second} {
			time.Sleep(d)
			n.TimeFailure(1)
			n.after(0, 1)
		}
	})
	started("answers a node that lost its clock minutes after its last timeFailure sync (#938)", func(n *nodes) {
		n.TimeFailure(1)
		n.after(15*time.Minute+31*time.Second, 1, 1)
		n.TimeFailure(1)
		n.after(0, 1, 1, 1)
	})
	started("allows a trigger sync after the 24h cooldown elapses", func(n *nodes) {
		reconnect(n)
		n.after(24*time.Hour, 1, 1)
		reconnect(n)
		n.after(0, 1, 1, 1)
	})
	// "does not cool down the periodic resync path" is the second push of the
	// case above.

	started("clears the trigger cooldown so a re-registered peer syncs again", func(n *nodes) {
		reconnect(n)
		n.after(0, 1)
		n.Unregister(1)
		n.Register(1)
		n.after(0, 1, 1)
	})
	started("makes syncNode a no-op for the removed peer", func(n *nodes) {
		n.Unregister(1)
		n.TimeFailure(1)
		n.after(0)
	})
	run("consults the lookup when scheduling the cycle that follows a sync", one, func(n *nodes) {
		var asked atomic.Int32
		n.change = func() (time.Duration, bool) { asked.Add(1); return 0, false }
		n.Register(1)
		if asked.Load() != 0 {
			t.Error("asked before the first cycle")
		}
		n.after(pastStartup, 1)
		if asked.Load() != 1 {
			t.Errorf("asked %d times", asked.Load())
		}
	})

	run("skips disconnected nodes during resync", one, func(n *nodes) {
		n.Register(1)
		n.Register(2)
		n.after(pastStartup+time.Minute, 1)
	})
	started("skips peers that already have an in-flight sync", func(n *nodes) {
		n.hold()
		reconnect(n)
		n.after(pastStartup, 1)
	})
	run("skips a trigger sync while a periodic sync for the same peer is in flight", one, func(n *nodes) {
		n.hold()
		n.Register(1)
		n.after(pastStartup, 1)
		n.TimeFailure(1)
		n.after(0, 1)
	})
	run("enables immediate syncs on reconnect after the startup cycle completes", nil, func(n *nodes) {
		n.Register(1)
		n.after(pastStartup)
		n.connect(1)
		n.Register(1)
		n.after(0, 1)
	})
	run("resyncs again after 24 hours", one, func(n *nodes) {
		n.Register(1)
		n.after(pastStartup, 1)
		n.after(24*time.Hour, 1, 1)
	})
	// The stop cases: the reference waits for a push under way, but not for
	// one to a long-idle-time node. Here Close ends each push and waits for all.
	run("interrupts a periodic cycle mid-batch and skips remaining nodes", []int{1, 2}, func(n *nodes) {
		n.hold()
		n.Register(1)
		n.Register(2)
		n.after(pastStartup, 1)
		n.closes()
		n.after(time.Hour, 1)
	})
	started("ends in-flight syncs before completing", func(n *nodes) {
		n.hold()
		reconnect(n)
		n.after(0, 1)
		n.closes()
	})
	run("ends an in-flight sync of a long idle time node, unregistered or not", []int{11, 12}, func(n *nodes) {
		n.hold()
		n.completeStartup()
		n.Register(11)
		synctest.Wait()
		n.Register(12)
		n.after(0, 11, 12)
		n.Unregister(12)
		n.closes()
	})
}

// closes checks that Close returns at once and leaves no push running.
func (n *nodes) closes() {
	n.t.Helper()
	start := time.Now()
	if err := n.Close(n.t.Context()); err != nil {
		n.t.Error(err)
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if d := time.Since(start); d != 0 || n.pushing != 0 {
		n.t.Errorf("Close took %v and left %d pushes", d, n.pushing)
	}
}

// TestKeeperSlotIsThePushs: a node that left and came back while its push
// runs gets no second one beside it.
func TestKeeperSlotIsThePushs(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		n := newNodes(t, 1)
		defer n.closes()
		n.hold()
		n.completeStartup()
		n.Register(1)
		n.after(0, 1)
		n.Unregister(1)
		n.Register(1)
		n.after(0, 1)
	})
}

// TestKeeperForgetsANodeThatLeft: a node that leaves as a push for it is about
// to start leaves no stamp behind, and gets the time when it comes back.
func TestKeeperForgetsANodeThatLeft(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		n := newNodes(t, 1)
		defer n.closes()
		n.completeStartup()
		ask, left := n.cfg.Connected, false
		n.cfg.Connected = func(id string) bool {
			if !left {
				left = true
				n.Unregister(1)
			}
			return ask(id)
		}
		n.Register(1)
		n.after(0)
		n.Register(1)
		n.after(0, 1)
	})
}

// TestKeeperLogsTheOutcome: a node that keeps its own time is no failure, a
// zone that did not arrive is one.
func TestKeeperLogsTheOutcome(t *testing.T) {
	t.Parallel()
	for want, res := range map[string]timesync.Result{
		"level=INFO msg=matter.controller.time.declined node=1":                {Declined: true},
		"level=INFO msg=matter.controller.time.synced node=1":                  {},
		"level=WARN msg=matter.controller.time.zone_failed node=1 err=no zone": {Zone: errors.New("no zone")},
	} {
		synctest.Test(t, func(t *testing.T) {
			var log strings.Builder
			k := New(Config{
				Clock: clock.System{}, Logger: slog.New(slog.NewTextHandler(&log, nil)),
				Sync:      func(context.Context, string) (timesync.Result, error) { return res, nil },
				Connected: func(string) bool { return true }, Deferred: func(string) bool { return false },
				Nodes: func() int { return 1 }, NextChange: func() (time.Duration, bool) { return 0, false },
			})
			k.Register("1")
			time.Sleep(startupDelay(1) + time.Second)
			if err := k.Close(t.Context()); err != nil {
				t.Error(err)
			}
			if got := strings.ReplaceAll(log.String(), `"`, ""); !strings.Contains(got, want) {
				t.Errorf("logged %q, want %q", got, want)
			}
		})
	}
}
