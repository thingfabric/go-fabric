// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// A port of matter.js packages/node/test/node/ClientEventNotificationTest.ts
// at 2fc8945be: the delivery of a peer's events to the controller's
// observers and the event number the client node stores. matter.js's
// observers are peer.eventsOf(...) and the ChangeNotificationService; the
// Go client node has one event, OnEvent, whose observers receive every event
// with its decoded payload, and stores the number after it returns
// (client.MaxEventNumber is matter.js's NetworkClient maxEventNumber).
// matter.js mounts the switch on the root; the Go root serves no Switch,
// so the port's switch is a bridged GenericSwitch.
package client_test

import (
	"context"
	"slices"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/fabrictestseam"

	"thingfabric.dev/go-fabric/client/interaction"
	basicinfo "thingfabric.dev/go-fabric/cluster/spec/basicinformation"
	swdef "thingfabric.dev/go-fabric/cluster/spec/switchcluster"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/surface"
)

// seenEvent is an event the hook received, with the number the node had
// stored while the hook ran.
type seenEvent struct {
	event  datatype.EventID
	number uint64
	stored uint64
	value  any
}

// switchPair is ClientEventNotificationTest.ts:334-356 switchPair: a
// commissioned pair whose device has a momentary switch with release (and
// multi-press when multi), the client node subscribed, the hook recording
// the switch's events.
type switchPair struct {
	site *fabrictest.Site
	pair *fabrictest.Pair
	node *client.Node
	sw   *device.GenericSwitch
	ep   datatype.EndpointNumber

	mu     sync.Mutex
	events []seenEvent
	nodeOf func() *client.Node
}

func newSwitchPair(t *testing.T, multi bool) *switchPair {
	t.Helper()
	site := quietSite(t)
	features := uint32(swdef.FeatureMomentarySwitch | swdef.FeatureMomentarySwitchRelease)
	if multi {
		features |= uint32(swdef.FeatureMomentarySwitchMultiPress)
	}
	sw, err := device.NewGenericSwitch(context.Background(), device.Options{Surface: surface.Policies{Version: surface.Matter16}, StableKey: endpoint.StringKey("switch:1"), Name: "switch:1"},
		swdef.Declare{Features: swdef.Feature(features)})
	if err != nil {
		t.Fatal(err)
	}
	sp := &switchPair{site: site, sw: sw}
	sp.nodeOf = func() *client.Node {
		sp.mu.Lock()
		defer sp.mu.Unlock()
		return sp.node
	}
	sp.pair = site.UncommissionedPair(fabrictest.PairOptions{
		Device: fabrictest.Topology{Bridged: []node.Endpoint{sw}},
		Controller: fabrictest.ControllerOptions{Observe: func(r *client.Registry) {
			r.OnNodeCommissioned(func(_ context.Context, n *client.Node) { client.ObserveRequests(n, nil) })
			observeHooks(r, nodeHooks{Event: func(_ datatype.EndpointNumber, cluster datatype.ClusterID, event datatype.EventID, e interaction.EventData, v any) {
				if cluster != swdef.ClusterID {
					return
				}
				var stored uint64
				if n := sp.nodeOf(); n != nil {
					stored = uint64(client.MaxEventNumber(n))
				}
				sp.mu.Lock()
				sp.events = append(sp.events, seenEvent{event, uint64(e.Number), stored, v})
				sp.mu.Unlock()
			}})
		}},
	})
	n, err := sp.pair.Controller.CommissionNode(parityCtx(t), sp.pair.Device, client.CommissionOptions{OnAttestationFailure: unjudged})
	if err != nil {
		t.Fatal(err)
	}
	sp.mu.Lock()
	sp.node = n
	sp.mu.Unlock()
	if err := site.Eventually(parityCtx(t), "the default subscription", n.SubscriptionActive); err != nil {
		t.Fatal(err)
	}
	sp.ep, _ = sp.pair.Device.EndpointOf("switch:1")
	return sp
}

// emit emits a switch event on the device.
func (sp *switchPair) emit(t *testing.T, event datatype.EventID, payload any) {
	t.Helper()
	if err := sp.sw.Switch().Underlying().(interface {
		EmitEvent(context.Context, datatype.EventID, any) error
	}).EmitEvent(context.Background(), event, payload); err != nil {
		t.Fatal(err)
	}
}

// press is switchPair's press: an InitialPress at position 1.
func (sp *switchPair) press(t *testing.T) {
	t.Helper()
	sp.emit(t, swdef.EventInitialPress, swdef.InitialPressEvent{NewPosition: 1})
}

// seen waits for at least n switch events and returns them.
func (sp *switchPair) seen(t *testing.T, n int) []seenEvent {
	t.Helper()
	if err := sp.site.Eventually(parityCtx(t), "the switch events", func() bool {
		sp.mu.Lock()
		defer sp.mu.Unlock()
		return len(sp.events) >= n
	}); err != nil {
		t.Fatal(err)
	}
	if err := sp.site.Settle(parityCtx(t)); err != nil {
		t.Fatal(err)
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	return append([]seenEvent(nil), sp.events...)
}

func TestClientEventNotificationEventsOfParity(t *testing.T) {
	t.Parallel()

	t.Run("delivers MS initialPress to client", func(t *testing.T) {
		t.Parallel()
		sp := newSwitchPair(t, false)
		sp.press(t)
		if ev, ok := sp.seen(t, 1)[0].value.(swdef.InitialPressEvent); !ok || ev.NewPosition != 1 {
			t.Fatalf("InitialPress %#v", sp.seen(t, 1)[0].value)
		}
	})

	t.Run("delivers MS, MSR and MSM events to client", func(t *testing.T) {
		t.Parallel()
		sp := newSwitchPair(t, true)
		sp.emit(t, swdef.EventInitialPress, swdef.InitialPressEvent{NewPosition: 1})
		sp.emit(t, swdef.EventShortRelease, swdef.ShortReleaseEvent{PreviousPosition: 1})
		sp.emit(t, swdef.EventMultiPressComplete, swdef.MultiPressCompleteEvent{PreviousPosition: 1, TotalNumberOfPressesCounted: 2})
		got := sp.seen(t, 3)
		want := []any{
			swdef.InitialPressEvent{NewPosition: 1},
			swdef.ShortReleaseEvent{PreviousPosition: 1},
			swdef.MultiPressCompleteEvent{PreviousPosition: 1, TotalNumberOfPressesCounted: 2},
		}
		if len(got) != 3 {
			t.Fatalf("%d events, want 3", len(got))
		}
		for i := range want {
			if got[i].value != want[i] {
				t.Fatalf("event %d %#v, want %#v", i, got[i].value, want[i])
			}
		}
	})
}

func TestClientEventNotificationEventNumbersParity(t *testing.T) {
	t.Parallel()

	t.Run("stores the number of a default subscription event only after observers received it", func(t *testing.T) {
		t.Parallel()
		sp := newSwitchPair(t, false)
		sp.press(t)
		got := sp.seen(t, 1)
		if len(got) != 1 || got[0].stored >= got[0].number {
			t.Fatalf("events %+v: the number was stored before the observer received it", got)
		}
		if n := client.MaxEventNumber(sp.node); n != datatype.EventNumber(got[0].number) {
			t.Fatalf("stored %d, want %d", n, got[0].number)
		}
	})

	t.Run("emits a default subscription event to observers once", func(t *testing.T) {
		t.Parallel()
		sp := newSwitchPair(t, false)
		sp.press(t)
		got := sp.seen(t, 1)
		if len(got) != 1 || client.MaxEventNumber(sp.node) != datatype.EventNumber(got[0].number) {
			t.Fatalf("events %+v, stored %d", got, client.MaxEventNumber(sp.node))
		}
	})

	t.Run("does not deliver the commissioning read's events again with the subscription", func(t *testing.T) {
		t.Parallel()
		site := quietSite(t)
		var mu sync.Mutex
		var startUps []uint64
		p := site.UncommissionedPair(fabrictest.PairOptions{Controller: fabrictest.ControllerOptions{Observe: func(r *client.Registry) {
			observeHooks(r, nodeHooks{Event: func(_ datatype.EndpointNumber, cluster datatype.ClusterID, event datatype.EventID, e interaction.EventData, _ any) {
				if cluster == basicinfo.ClusterID && event == basicinfo.EventStartUp {
					mu.Lock()
					startUps = append(startUps, uint64(e.Number))
					mu.Unlock()
				}
			}})
		}}})
		n, err := p.Controller.CommissionNode(parityCtx(t), p.Device, client.CommissionOptions{OnAttestationFailure: unjudged})
		if err != nil {
			t.Fatal(err)
		}
		if err := site.Eventually(parityCtx(t), "the default subscription", n.SubscriptionActive); err != nil {
			t.Fatal(err)
		}
		if err := site.Settle(parityCtx(t)); err != nil {
			t.Fatal(err)
		}
		mu.Lock()
		defer mu.Unlock()
		if len(startUps) != 1 || client.MaxEventNumber(n) < datatype.EventNumber(startUps[0]) {
			t.Fatalf("StartUp events %v, stored %d", startUps, client.MaxEventNumber(n))
		}
	})

	t.Run("resubscribes the default subscription above the number it stored", func(t *testing.T) {
		t.Parallel()
		sp := newSwitchPair(t, false)
		sp.press(t)
		first := sp.seen(t, 1)[0].number
		var mu sync.Mutex
		var mins []uint64
		client.ObserveRequests(sp.node, func(r interaction.SubscribeRequest) {
			if len(r.EventFilters) == 1 {
				mu.Lock()
				mins = append(mins, uint64(r.EventFilters[0].EventMin))
				mu.Unlock()
			}
		})
		// matter.js closes the device's sessions; the port loses the
		// underlying subscription on the controller (as TestLiveClientNode).
		subs := fabrictestseam.ControllerOf(sp.pair.Controller).Subscriptions()
		subs.CloseForPeer(subs.Active()[0].Peer())
		if err := sp.site.Eventually(parityCtx(t), "the replacement subscription", func() bool {
			mu.Lock()
			defer mu.Unlock()
			return len(mins) > 0 && sp.node.SubscriptionActive()
		}); err != nil {
			t.Fatal(err)
		}
		// The refreshed request the seam sees keeps the default
		// subscription's own filter; the sustained subscription raises it
		// past the event it delivered on the wire (first+1), as matter.js
		// applies #requestNewEvents after refreshRequest
		// (SustainedSubscription.ts:126, :379-384). The delivery below shows
		// the wire minimum: event first is not delivered again.
		mu.Lock()
		min0 := mins[0]
		mu.Unlock()
		if min0 > first+1 {
			t.Fatalf("the replacement asks for events from %d, above %d", min0, first+1)
		}
		sp.press(t)
		got := sp.seen(t, 2)
		if len(got) != 2 || got[1].number <= got[0].number || client.MaxEventNumber(sp.node) != datatype.EventNumber(got[1].number) {
			t.Fatalf("events %+v, stored %d", got, client.MaxEventNumber(sp.node))
		}
	})

	// ClientEventNotificationTest.ts:1004-1032 at 2fc8945be: the
	// device drops the subscription, its sessions stay, and the two events
	// are not delivered again: the replacement asks above the highest event
	// number seen, as matter.js's does (#requestNewEvents,
	// SustainedSubscription.ts:379-384).
	t.Run("does not deliver events again when the device drops the subscription and the session stays", func(t *testing.T) {
		t.Parallel()
		sp := newSwitchPair(t, false)
		sp.press(t)
		sp.press(t)
		got := sp.seen(t, 2)
		if len(got) != 2 || client.MaxEventNumber(sp.node) != datatype.EventNumber(got[1].number) {
			t.Fatalf("events %+v, stored %d", got, client.MaxEventNumber(sp.node))
		}
		var mu sync.Mutex
		resubscribed := 0
		client.ObserveRequests(sp.node, func(r interaction.SubscribeRequest) {
			if len(r.EventFilters) == 1 {
				mu.Lock()
				resubscribed++
				mu.Unlock()
			}
		})
		sessionIDs := func() []uint16 {
			sessions := sp.pair.Device.Node().SessionDiagnostics().Sessions
			ids := make([]uint16, 0, len(sessions))
			for _, s := range sessions {
				ids = append(ids, uint16(s.ID))
			}
			return ids
		}
		sessions := sessionIDs()
		// matter.js runs session.closeSubscriptions() on every device
		// session: the subscriptions end, the sessions stay
		// (subscription.Manager.CloseSession closes, never terminates).
		if err := sp.pair.Device.Act(func(n *node.Node) error {
			for _, id := range sessions {
				n.Subscriptions().CloseSession(datatype.SessionID(id))
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if err := sp.site.Eventually(parityCtx(t), "the replacement subscription", func() bool {
			mu.Lock()
			defer mu.Unlock()
			return resubscribed > 0 && sp.node.SubscriptionActive() && sp.pair.Device.Node().Subscriptions().Active() > 0
		}); err != nil {
			t.Fatal(err)
		}
		if err := sp.site.Settle(parityCtx(t)); err != nil {
			t.Fatal(err)
		}
		if after := sessionIDs(); !slices.Equal(after, sessions) {
			t.Fatalf("device sessions %v, want %v", after, sessions)
		}
		if got := sp.seen(t, 2); len(got) != 2 {
			t.Fatalf("%d events after the replacement, want 2: %+v", len(got), got)
		}
		sp.press(t)
		got = sp.seen(t, 3)
		if len(got) != 3 || got[2].number <= got[1].number {
			t.Fatalf("events %+v, want a third above %d", got, got[1].number)
		}
	})

	t.Run("never lowers the stored number", func(t *testing.T) {
		t.Parallel()
		sp := newSwitchPair(t, false)
		sp.press(t)
		number := sp.seen(t, 1)[0].number
		client.DeliverEvent(sp.node, interaction.EventData{Path: im.ConcreteEventPath{Endpoint: sp.ep, Cluster: swdef.ClusterID, Event: swdef.EventInitialPress}, Number: 1})
		if got := client.MaxEventNumber(sp.node); got != datatype.EventNumber(number) {
			t.Fatalf("stored %d after a lower event, want %d", got, number)
		}
	})

	t.Run("resubscribes above the stored number after a restart", func(t *testing.T) {
		t.Parallel()
		sp := newSwitchPair(t, false)
		sp.press(t)
		number := sp.seen(t, 1)[0].number
		id := sp.node.ID()
		c := sp.pair.Controller
		if err := c.Restart(parityCtx(t)); err != nil {
			t.Fatal(err)
		}
		restored := c.Registry().Get(id)
		if restored == nil || client.MaxEventNumber(restored) != datatype.EventNumber(number) {
			t.Fatalf("restored node %v, stored %d", restored, client.MaxEventNumber(restored))
		}
		var mu sync.Mutex
		var mins []uint64
		client.ObserveRequests(restored, func(r interaction.SubscribeRequest) {
			if len(r.EventFilters) == 1 {
				mu.Lock()
				mins = append(mins, uint64(r.EventFilters[0].EventMin))
				mu.Unlock()
			}
		})
		sp.mu.Lock()
		before := len(sp.events)
		sp.node = restored
		sp.mu.Unlock()
		if err := sp.site.Run(parityCtx(t), func(ctx context.Context) error { return restored.Start(ctx) }); err != nil {
			t.Fatal(err)
		}
		if err := sp.site.Eventually(parityCtx(t), "the restored subscription", restored.SubscriptionActive); err != nil {
			t.Fatal(err)
		}
		if err := sp.site.Settle(parityCtx(t)); err != nil {
			t.Fatal(err)
		}
		mu.Lock()
		defer mu.Unlock()
		sp.mu.Lock()
		replayed := len(sp.events) - before
		sp.mu.Unlock()
		if replayed != 0 || len(mins) == 0 || mins[0] != number+1 || client.MaxEventNumber(restored) != datatype.EventNumber(number) {
			t.Fatalf("replayed %d, asked from %v, stored %d; want none, %d, %d", replayed, mins, client.MaxEventNumber(restored), number+1, number)
		}
	})
}
