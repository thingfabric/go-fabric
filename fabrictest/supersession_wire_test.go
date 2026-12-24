// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package fabrictest_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/fabrictestseam"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/secure/operational"
)

// errDroppedOnController is the cause the controller drops its sessions
// with — matter.js's dropSessionsOnController (ServerSubscriptionSessionTest.ts
// at effbe2151), which closes them without telling the device.
var errDroppedOnController = errors.New("test: dropped on the controller")

// dropSessionsOnController leaves the device with sessions the controller has
// forgotten.
func dropSessionsOnController(p *fabrictest.Pair) {
	for _, s := range fabrictestseam.PairOf(p).Peer().Sessions() {
		s.HandlePeerLoss(errDroppedOnController)
	}
}

// deviceSessions is the device's CASE sessions, by id, with their
// subscriptions.
func deviceSessions(t *testing.T, p *fabrictest.Pair) map[uint16][]uint32 {
	t.Helper()
	out := map[uint16][]uint32{}
	if err := p.Device.Act(func(n *node.Node) error {
		sessions := n.SessionDiagnostics().Sessions
		for i := range sessions {
			if !sessions[i].PASE {
				out[uint16(sessions[i].ID)] = slices.Clone(sessions[i].SubscriptionIDs)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

// subscriptionSession is the device session that holds subscription id,
// or false.
func subscriptionSession(t *testing.T, p *fabrictest.Pair, id uint32) (uint16, bool) {
	t.Helper()
	for sid, subs := range deviceSessions(t, p) {
		if slices.Contains(subs, id) {
			return sid, true
		}
	}
	return 0, false
}

// awaitDeviceSessionState waits on the site's clock until the device's
// CASE sessions satisfy cond. The device completes a new session after
// the Success that lets the controller go on, lists it only then
// (operational.Manager.Sessions), and moves subscriptions and evicts
// sessions just after (Manager.CompleteEstablishment): a request on the
// new session can come back before that.
func awaitDeviceSessionState(ctx context.Context, t *testing.T, site *fabrictest.Site, p *fabrictest.Pair, what string, cond func(map[uint16][]uint32) bool) {
	t.Helper()
	if err := site.Eventually(ctx, what, func() bool { return cond(deviceSessions(t, p)) }); err != nil {
		t.Fatal(err)
	}
}

// newestListed is the controller's newest session's id on the device,
// once the device lists it.
func newestListed(ctx context.Context, t *testing.T, site *fabrictest.Site, p *fabrictest.Pair) uint16 {
	t.Helper()
	newest := fabrictestseam.PairOf(p).Peer().NewestSession().PeerSessionID()
	awaitDeviceSessionState(ctx, t, site, p, "the newest session on the device", func(m map[uint16][]uint32) bool {
		_, ok := m[uint16(newest)]
		return ok
	})
	return uint16(newest)
}

// TestServerSubscriptionSessionSupersessionOverTheWire ports by meaning, over
// the site's wire, three cases of matter.js at effbe2151 where a subscription
// meets another CASE session of its subscriber: beside one the controller
// dropped it reports on its own; onto a newer one it moves
// (SessionManager.ts:750-769, ServerSubscription.ts:819-834) — and so
// survives the eviction of the session it was set up on.
func TestServerSubscriptionSessionSupersessionOverTheWire(t *testing.T) {
	t.Parallel()

	// packages/node/test/node/ServerSubscriptionSessionTest.ts:156.
	t.Run("reports on its own session when a session the controller dropped was active at the same time", func(t *testing.T) {
		t.Parallel()
		site, p, pl, ep := pairWithPlug(t, fabrictest.Options{})
		ctx := testContext(t)
		first, err := fabrictest.Subscribe(ctx, p, interaction.SubscribeRequest{
			Attributes: []im.ConcreteAttributePath{onOffPath(ep)}, MinIntervalFloor: interaction.Interval(time.Second), MaxIntervalCeiling: interaction.Interval(time.Minute),
			Updated: func(context.Context, *interaction.Report) error { return nil },
		})
		if err != nil {
			t.Fatalf("Subscribe: %v", err)
		}
		before := deviceSessions(t, p)
		if len(before) != 1 {
			t.Fatalf("device sessions %v; want one", before)
		}

		dropSessionsOnController(p)
		first.Close()
		reports := make(chan *interaction.Report, 64)
		second, err := fabrictest.Subscribe(ctx, p, interaction.SubscribeRequest{
			Attributes: []im.ConcreteAttributePath{onOffPath(ep)}, MinIntervalFloor: interaction.Interval(time.Second), MaxIntervalCeiling: interaction.Interval(time.Minute),
			Updated: func(ctx context.Context, r *interaction.Report) error { reports <- r; return nil },
		})
		if err != nil {
			t.Fatalf("Subscribe on a new session: %v", err)
		}
		t.Cleanup(second.Close)

		newestListed(ctx, t, site, p)
		after := deviceSessions(t, p)
		if len(after) != 2 {
			t.Fatalf("device sessions %v; want the former session still open beside the new one", after)
		}
		newSession, ok := subscriptionSession(t, p, second.ID())
		if !ok {
			t.Fatalf("the new subscription %d is on no device session (%v)", second.ID(), after)
		}
		if _, former := before[newSession]; former {
			t.Fatalf("the new subscription is on the former session %d", newSession)
		}
		waitOnReported(ctx, t, site, p, pl, ep, reports)
	})

	// packages/node/test/node/ServerSubscriptionSessionTest.ts:176, by
	// meaning: the controller reconnects twice, and each time the device
	// moves the subscription onto the session established, leaving none on
	// the former ones; their close does not end it, and the subscriber
	// still gets its reports. Whether the new session is resumed or a full
	// CASE session is the controller's choice here; the move does not
	// depend on it. "Announced once" — SessionsBehavior's subscriptionAdded
	// not raised again by a move — has no counterpart: the node announces
	// a move as a change of both sessions' subscriptions.
	t.Run("moves to each resumed session once the controller confirms it, announced once", func(t *testing.T) {
		t.Parallel()
		site, p, pl, ep := pairWithPlug(t, fabrictest.Options{})
		ctx := testContext(t)
		reports := make(chan *interaction.Report, 64)
		sub, err := fabrictest.Subscribe(ctx, p, interaction.SubscribeRequest{
			Attributes: []im.ConcreteAttributePath{onOffPath(ep)}, MinIntervalFloor: interaction.Interval(time.Second), MaxIntervalCeiling: interaction.Interval(time.Hour),
			Updated: func(ctx context.Context, r *interaction.Report) error { reports <- r; return nil },
		})
		if err != nil {
			t.Fatalf("Subscribe: %v", err)
		}
		t.Cleanup(sub.Close)
		former, ok := subscriptionSession(t, p, sub.ID())
		if !ok {
			t.Fatal("the subscription is on no device session")
		}
		holders := make([]uint16, 0, 3)
		holders = append(holders, former)
		for range 2 {
			dropSessionsOnController(p)
			if _, err := fabrictest.Read(ctx, p, onOffPath(ep)); err != nil {
				t.Fatalf("read on a new session: %v", err)
			}
			now := newestListed(ctx, t, site, p)
			awaitDeviceSessionState(ctx, t, site, p, "the subscription on the newest session", func(m map[uint16][]uint32) bool {
				return slices.Contains(m[now], sub.ID())
			})
			on, ok := subscriptionSession(t, p, sub.ID())
			if !ok || on != now {
				t.Fatalf("the subscription is on session %d (%v); want the newest, %d", on, ok, now)
			}
			for sid, subs := range deviceSessions(t, p) {
				if sid != now && len(subs) != 0 {
					t.Fatalf("session %d still holds %v after the move", sid, subs)
				}
			}
			holders = append(holders, now)
		}
		for _, sid := range holders[:2] {
			if err := p.Device.Act(func(n *node.Node) error { return n.Sessions().Close(datatype.SessionID(sid)) }); err != nil {
				t.Fatalf("close session %d: %v", sid, err)
			}
		}
		if _, ok := subscriptionSession(t, p, sub.ID()); !ok {
			t.Fatal("the subscription ended with its former sessions")
		}
		waitOnReported(ctx, t, site, p, pl, ep, reports)
	})

	// packages/node/test/node/ServerSubscriptionTest.ts:1882 — there
	// with sessions of other CATs in between, which do not supersede; here
	// the controller's sessions all carry its CATs, so the subscription
	// follows each newer session, and the eviction of the session it was
	// set up on, the least recently used, leaves it alive.
	t.Run("keeps a subscription alive when eviction closes its least recently used session for a newer one (characterization)", func(t *testing.T) {
		t.Parallel()
		site, p, _, ep := pairWithPlug(t, fabrictest.Options{})
		ctx := testContext(t)
		sub, err := fabrictest.Subscribe(ctx, p, interaction.SubscribeRequest{
			Attributes: []im.ConcreteAttributePath{onOffPath(ep)}, MinIntervalFloor: interaction.Interval(time.Second), MaxIntervalCeiling: interaction.Interval(time.Hour),
			Updated: func(context.Context, *interaction.Report) error { return nil },
		})
		if err != nil {
			t.Fatalf("Subscribe: %v", err)
		}
		t.Cleanup(sub.Close)
		setUpOn, ok := subscriptionSession(t, p, sub.ID())
		if !ok {
			t.Fatal("the subscription is on no device session")
		}
		// Five newer sessions: the device holds at most five of the peer's
		// and evicts the least recently used when the sixth is established.
		var newest uint16
		for i := range operational.MaxSessionsPerPeer {
			if err := site.Step(ctx, time.Second); err != nil {
				t.Fatal(err)
			}
			dropSessionsOnController(p)
			if _, err := fabrictest.Read(ctx, p, onOffPath(ep)); err != nil {
				t.Fatalf("read %d on a new session: %v", i, err)
			}
			newest = newestListed(ctx, t, site, p)
		}
		awaitDeviceSessionState(ctx, t, site, p, "the eviction of the session the subscription was set up on", func(m map[uint16][]uint32) bool {
			_, still := m[setUpOn]
			return !still
		})
		sessions := deviceSessions(t, p)
		if _, still := sessions[setUpOn]; still {
			t.Fatalf("the session the subscription was set up on (%d) was not evicted: %v", setUpOn, sessions)
		}
		on, ok := subscriptionSession(t, p, sub.ID())
		if !ok {
			t.Fatalf("the subscription closed with the evicted session: %v", sessions)
		}
		if on != newest {
			t.Fatalf("the subscription is on session %d; want the newest, %d", on, newest)
		}
	})
}
