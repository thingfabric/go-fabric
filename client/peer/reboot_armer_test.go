// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package peer

import (
	"slices"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/clock/clocktest"
)

// armerCalls are the effects of a [RebootResubscribeArmer] in their order.
type armerCalls struct {
	clk   *clocktest.Fake
	armer *RebootResubscribeArmer
	calls []string
	// since answers SessionsRegisteredSince.
	since func(ArmerSession) []ArmerSession
}

func newArmerCalls(t *testing.T) *armerCalls {
	t.Helper()
	c := &armerCalls{clk: clocktest.New(time.Unix(1, 0))}
	c.armer = NewRebootResubscribeArmer(RebootArmerContext{
		Clock:                             c.clk,
		ClosePeerSessionsRegisteredBefore: func(exchange.PeerAddress, ArmerSession) { c.calls = append(c.calls, "older") },
		SessionsRegisteredSince: func(s ArmerSession) []ArmerSession {
			if c.since == nil {
				return nil
			}
			return c.since(s)
		},
		PeerLost:           func(exchange.PeerAddress) { c.calls = append(c.calls, "lost") },
		CloseSubscriptions: func(exchange.PeerAddress) { c.calls = append(c.calls, "subscriptions") },
	})
	t.Cleanup(c.armer.Close)
	return c
}

func (c *armerCalls) want(t *testing.T, calls ...string) {
	t.Helper()
	if !slices.Equal(c.calls, calls) {
		t.Fatalf("calls %v, want %v", c.calls, calls)
	}
}

// TestRebootArmerWhileTheSessionsAreAsked: the armer asks for the return's
// sessions without its lock; what happens to the peer's arming meanwhile
// decides.
func TestRebootArmerWhileTheSessionsAreAsked(t *testing.T) {
	t.Parallel()
	returned := &armerTestSession{peer: armerPeer}
	t.Run("disarmed", func(t *testing.T) {
		t.Parallel()
		c := newArmerCalls(t)
		c.armer.Arm(armerPeer, 0)
		c.since = func(ArmerSession) []ArmerSession { c.armer.Disarm(armerPeer); return nil }
		c.armer.SessionAdded(returned)
		c.clk.Advance(time.Hour)
		c.want(t)
	})
	t.Run("armed again", func(t *testing.T) {
		t.Parallel()
		c := newArmerCalls(t)
		c.armer.Arm(armerPeer, 0)
		c.since = func(ArmerSession) []ArmerSession { c.armer.Arm(armerPeer, 0); return nil }
		c.armer.SessionAdded(returned)
		c.want(t)
		c.clk.Advance(RebootReturnTimeout(0))
		c.want(t, "lost", "subscriptions")
	})
	t.Run("another session announced the return", func(t *testing.T) {
		t.Parallel()
		c := newArmerCalls(t)
		c.armer.Arm(armerPeer, 0)
		c.since = func(ArmerSession) []ArmerSession {
			c.since = nil
			c.armer.SessionAdded(&armerTestSession{peer: armerPeer, position: 1})
			return nil
		}
		c.armer.SessionAdded(returned)
		c.want(t, "older")
		c.clk.Advance(RebootResubscribeGrace)
		c.want(t, "older", "subscriptions")
	})
	t.Run("both sessions of the return count, whichever reports", func(t *testing.T) {
		t.Parallel()
		c := newArmerCalls(t)
		c.armer.Arm(armerPeer, 0)
		c.since = func(ArmerSession) []ArmerSession {
			c.since = nil
			c.armer.SessionAdded(&armerTestSession{peer: armerPeer, position: 1})
			return nil
		}
		c.armer.SessionAdded(returned)
		c.armer.ReportStarted(returned)
		c.clk.Advance(RebootResubscribeGrace)
		c.want(t, "older")
	})
	t.Run("the return deadline had fired already", func(t *testing.T) {
		t.Parallel()
		c := newArmerCalls(t)
		c.armer.Arm(armerPeer, 0)
		w := c.armer.armed[armerPeer]
		// Its callback gets the lock only now: the peer is back all the same.
		c.since = func(ArmerSession) []ArmerSession { c.armer.returnTimedOut(armerPeer, w); return nil }
		c.armer.SessionAdded(returned)
		c.want(t, "older")
	})
	t.Run("a report over it", func(t *testing.T) {
		t.Parallel()
		c := newArmerCalls(t)
		c.armer.Arm(armerPeer, 0)
		c.since = func(s ArmerSession) []ArmerSession { c.armer.ReportStarted(s); return []ArmerSession{s} }
		c.armer.SessionAdded(returned)
		c.clk.Advance(RebootResubscribeGrace)
		c.want(t, "older")
	})
	t.Run("the return deadline does not run on", func(t *testing.T) {
		t.Parallel()
		c := newArmerCalls(t)
		c.armer.Arm(armerPeer, 0)
		c.clk.Advance(RebootReturnTimeout(0) - time.Second)
		c.since = func(ArmerSession) []ArmerSession {
			if n := c.clk.Pending(); n != 0 {
				t.Errorf("%d deadlines run", n)
			}
			return nil
		}
		c.armer.SessionAdded(returned)
		c.clk.Advance(time.Hour)
		c.want(t, "older", "subscriptions")
	})
}

// TestRebootArmerWithoutTheSessionTable: with no SessionsRegisteredSince only
// the sessions handed over are the return's; a report over another one is no
// evidence. Peers are armed each for itself.
func TestRebootArmerWithoutTheSessionTable(t *testing.T) {
	t.Parallel()
	other := exchange.PeerAddress{FabricIndex: 1, NodeID: 7}
	for _, tc := range []struct {
		name     string
		reporter func(announcing, later *armerTestSession) *armerTestSession
		evidence bool
	}{
		{"the announcing session", func(a, _ *armerTestSession) *armerTestSession { return a }, true},
		{"a later one", func(_, l *armerTestSession) *armerTestSession { return l }, true},
		{"one nobody handed over", func(_, _ *armerTestSession) *armerTestSession { return &armerTestSession{peer: armerPeer} }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			clk, closed := clocktest.New(time.Unix(1, 0)), []exchange.PeerAddress(nil)
			a := NewRebootResubscribeArmer(RebootArmerContext{Clock: clk, CloseSubscriptions: func(p exchange.PeerAddress) { closed = append(closed, p) }})
			t.Cleanup(a.Close)
			a.Arm(armerPeer, 0)
			a.Arm(other, 0)
			announcing, later := &armerTestSession{peer: armerPeer}, &armerTestSession{peer: armerPeer, initiator: true}
			a.SessionAdded(announcing)
			a.SessionAdded(later)
			a.ReportStarted(tc.reporter(announcing, later))
			clk.Advance(RebootResubscribeGrace)
			if (len(closed) == 0) != tc.evidence {
				t.Fatalf("subscriptions closed of %v", closed)
			}
			a.Close()
			if n := clk.Pending(); n != 0 {
				t.Fatalf("%d deadlines run after Close", n)
			}
		})
	}
}
