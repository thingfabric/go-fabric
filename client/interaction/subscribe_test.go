// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2021 Project CHIP Authors, Apache-2.0.

package interaction_test

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/tlv"
)

type subscribeResult struct {
	sub *interaction.Subscription
	err error
}

func subscribeAsync(c *interaction.Interaction, req interaction.SubscribeRequest) <-chan subscribeResult {
	ch := make(chan subscribeResult, 1)
	go func() {
		sub, err := c.Subscribe(context.Background(), req)
		ch <- subscribeResult{sub, err}
	}()
	return ch
}

func subscribeResponse(t *testing.T, id uint32, maxInterval uint16) []byte {
	t.Helper()
	return encode(t, func(e *tlv.Encoder) {
		im.SubscribeResponse{SubscriptionID: id, MaxInterval: maxInterval}.MarshalTLV(e, versiontest.IM())
	})
}

// subscribed runs a subscription to OnOff on the scripted peer: the
// request, a one-chunk priming report, the SubscribeResponse.
func subscribed(t *testing.T, s *scripted, c *interaction.Interaction, req interaction.SubscribeRequest, id uint32) *interaction.Subscription {
	t.Helper()
	done := subscribeAsync(c, req)
	r := s.next(t)
	if r.proto.Opcode != im.OpcodeSubscribeRequest {
		t.Fatalf("opcode 0x%02X", r.proto.Opcode)
	}
	s.reply(t, r, im.InteractionModelProtocolID, im.OpcodeReportData, reportChunk(t, false, false,
		data(onOff, func(e *tlv.Encoder, tag tlv.Tag) { e.PutBool(tag, false) })))
	ack := s.next(t)
	if ack.proto.Opcode != im.OpcodeStatusResponse {
		t.Fatalf("priming acknowledgement opcode 0x%02X", ack.proto.Opcode)
	}
	s.reply(t, ack, im.InteractionModelProtocolID, im.OpcodeSubscribeResponse, subscribeResponse(t, id, 30))
	res := await(t, done)
	if res.err != nil {
		t.Fatal(res.err)
	}
	return res.sub
}

var onOff = im.ConcreteAttributePath{Endpoint: 1, Cluster: 0x0006, Attribute: 0, HasEndpoint: true, HasCluster: true, HasAttribute: true}

// TestSubscribe: the SubscribeRequest's shape (TlvSubscribeRequest:
// keepSubscriptions, the intervals in seconds, the paths, fabric-filtered),
// the priming report in two chunks, each acknowledged, handed to Updated
// once merged (ClientInteraction.ts:1099, InteractionMessenger.ts:1038-1075), the
// SubscribeResponse, and the subscription registered by (peer, id)
// (ClientInteraction.ts:1117-1131).
func TestSubscribe(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newScripted(t)
		reg := interaction.NewSubscriptions(interaction.SubscriptionsConfig{Clock: s.clock})
		c := interaction.Bind(interaction.SessionProvider(s.mgr, s.session), interaction.Config{Subscriptions: reg})
		updates := make(chan *interaction.Report, 4)
		done := subscribeAsync(c, interaction.SubscribeRequest{
			Attributes: []im.ConcreteAttributePath{onOff}, MinIntervalFloor: interaction.Interval(0), MaxIntervalCeiling: interaction.Interval(time.Hour),
			Updated: func(_ context.Context, r *interaction.Report) error { updates <- r; return nil },
		})
		req := s.next(t)
		sr, err := im.UnmarshalSubscribeRequestTLV(tlv.NewDecoder(req.payload))
		if err != nil || !sr.KeepSubscriptions || sr.MinIntervalFloor != 0 || sr.MaxIntervalCeiling != 3600 || len(sr.AttributeRequests) != 1 || !sr.FabricFiltered {
			t.Fatalf("SubscribeRequest %+v (%v)", sr, err)
		}
		s.reply(t, req, im.InteractionModelProtocolID, im.OpcodeReportData, reportChunk(t, true, false,
			data(onOff, func(e *tlv.Encoder, tag tlv.Tag) { e.PutBool(tag, true) })))
		ack := s.next(t)
		if ack.proto.Opcode != im.OpcodeStatusResponse || decodeStatus(t, ack.payload) != contract.StatusSuccess {
			t.Fatalf("first chunk acknowledgement 0x%02X", ack.proto.Opcode)
		}
		if len(updates) != 0 {
			t.Fatal("Updated before the report's last chunk")
		}
		level := im.ConcreteAttributePath{Endpoint: 1, Cluster: 0x0008, Attribute: 0, HasEndpoint: true, HasCluster: true, HasAttribute: true}
		s.reply(t, ack, im.InteractionModelProtocolID, im.OpcodeReportData, reportChunk(t, false, false,
			data(level, func(e *tlv.Encoder, tag tlv.Tag) { e.PutUint(tag, 7) })))
		final := s.next(t)
		if final.proto.Opcode != im.OpcodeStatusResponse {
			t.Fatalf("final acknowledgement 0x%02X", final.proto.Opcode)
		}
		s.reply(t, final, im.InteractionModelProtocolID, im.OpcodeSubscribeResponse, subscribeResponse(t, 0x0101_0101, 30))
		res := await(t, done)
		if res.err != nil {
			t.Fatal(res.err)
		}
		sub := res.sub
		if sub.ID() != 0x0101_0101 || sub.MaxInterval() != 30*time.Second || sub.Peer() != (exchange.PeerAddress{FabricIndex: 1, NodeID: 0x2222}) {
			t.Fatalf("subscription %d, %v, %+v", sub.ID(), sub.MaxInterval(), sub.Peer())
		}
		if interaction.PeerSubscription(reg, sub.Peer(), sub.ID()) != sub || len(reg.Active()) != 1 {
			t.Fatal("not registered")
		}
		r := <-updates
		if v, ok := r.Value(1, 6, 0); !ok || !v.El.Bool || len(r.Attributes) != 2 {
			t.Fatalf("priming report %+v", r)
		}
		if r.Session != s.session {
			t.Fatalf("priming report over session %p, want %p", r.Session, s.session)
		}
		sub.Close()
		sub.Close()
		<-sub.Done()
		if interaction.PeerSubscription(reg, sub.Peer(), sub.ID()) != nil || len(reg.Active()) != 0 {
			t.Fatal("a closed subscription stays registered")
		}
	})
}

// TestSubscriptionLiveness: each subscription is due after the maximum
// interval plus twice the maximum peer response time of a 10 s processing
// time (timeout, PeerSubscription.ts:43-45; maxPeerResponseTime,
// ClientInteraction.ts:1127); one past that closes (timedOut,
// PeerSubscription.ts:47-58), by a timer of its own where matter.js runs one
// for all (ClientSubscriptions.ts:224-277). CloseForPeer closes the peer's
// subscriptions (closeForPeer, ClientSubscriptions.ts:160-171 at 2fc8945be);
// Close closes everything (close, ClientSubscriptions.ts:200-222).
func TestSubscriptionLiveness(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newScripted(t)
		reg := interaction.NewSubscriptions(interaction.SubscriptionsConfig{Clock: s.clock})
		c := interaction.Bind(interaction.SessionProvider(s.mgr, s.session), interaction.Config{Subscriptions: reg})
		closed := make(chan struct{}, 4)
		req := interaction.SubscribeRequest{Attributes: []im.ConcreteAttributePath{onOff}, Closed: func(_ context.Context) { closed <- struct{}{} }}
		sub := subscribed(t, s, c, req, 1)
		timeout := 30*time.Second + 2*c.MaximumPeerResponseTime(interaction.SubscriptionProcessingTime, false)
		s.clock.waitTimer(t, timeout)
		s.clock.Advance(timeout - time.Second)
		select {
		case <-sub.Done():
			t.Fatal("closed before its deadline")
		default:
		}
		s.clock.Advance(time.Second)
		select {
		case <-sub.Done():
		case <-time.After(5 * time.Second):
			t.Fatal("the subscription did not time out")
		}
		<-closed
		if interaction.PeerSubscription(reg, sub.Peer(), 1) != nil {
			t.Fatal("a timed-out subscription stays registered")
		}

		second := subscribed(t, s, c, req, 2)
		reg.CloseForPeer(second.Peer())
		<-second.Done()
		third := subscribed(t, s, c, req, 3)
		if err := reg.Close(context.Background()); err != nil {
			t.Fatal(err)
		}
		<-third.Done()
		if !interaction.Blocked(reg) {
			t.Fatal("a closed registry is not blocked")
		}
	})
}

// TestSubscribeReplaces: ReplaceSubscriptions sends keepSubscriptions
// false and closes our earlier subscription with the peer first
// (ClientInteraction.ts:1044-1056, Subscribe.ts:44).
func TestSubscribeReplaces(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newScripted(t)
		reg := interaction.NewSubscriptions(interaction.SubscriptionsConfig{Clock: s.clock})
		c := interaction.Bind(interaction.SessionProvider(s.mgr, s.session), interaction.Config{Subscriptions: reg})
		first := subscribed(t, s, c, interaction.SubscribeRequest{Attributes: []im.ConcreteAttributePath{onOff}}, 1)
		done := subscribeAsync(c, interaction.SubscribeRequest{Attributes: []im.ConcreteAttributePath{onOff}, ReplaceSubscriptions: true})
		req := s.next(t)
		sr, err := im.UnmarshalSubscribeRequestTLV(tlv.NewDecoder(req.payload))
		if err != nil || sr.KeepSubscriptions {
			t.Fatalf("SubscribeRequest %+v (%v)", sr, err)
		}
		select {
		case <-first.Done():
		default:
			t.Fatal("the earlier subscription is still open")
		}
		s.reply(t, req, im.InteractionModelProtocolID, im.OpcodeStatusResponse, statusResponse(t, contract.StatusInvalidAction))
		var se *interaction.StatusError
		if r := await(t, done); !errors.As(r.err, &se) || se.Status != contract.StatusInvalidAction {
			t.Fatalf("refused subscribe: %v", r.err)
		}
	})
}

// TestSubscribeRefused: a request without paths is refused
// (`subscriptionPathsCount`, ClientInteraction.ts:1024-1027), and so are a
// maximum interval below the floor (`maxIntervalCeiling`,
// ClientInteraction.ts:1063-1069), an interval out of range
// (Subscribe.ts:46-60), an unsecured session (`peerAddress` undefined,
// ClientInteraction.ts:1039-1042) and an interaction without a registry.
func TestSubscribeRefused(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newScripted(t)
		reg := interaction.NewSubscriptions(interaction.SubscriptionsConfig{Clock: s.clock})
		c := interaction.Bind(interaction.SessionProvider(s.mgr, s.session), interaction.Config{Subscriptions: reg})
		paths := []im.ConcreteAttributePath{onOff}
		for name, req := range map[string]interaction.SubscribeRequest{
			"no paths":            {},
			"ceiling below floor": {Attributes: paths, MinIntervalFloor: interaction.Interval(time.Minute), MaxIntervalCeiling: interaction.Interval(time.Second)},
			"floor out of range":  {Attributes: paths, MinIntervalFloor: interaction.Interval(70000 * time.Second)},
			"negative":            {Attributes: paths, MaxIntervalCeiling: interaction.Interval(-time.Second)},
		} {
			if _, err := c.Subscribe(context.Background(), req); !errors.Is(err, interaction.ErrMalformedRequest) {
				t.Errorf("%s: %v", name, err)
			}
		}
		if _, err := interaction.Bind(interaction.SessionProvider(s.mgr, s.session), interaction.Config{}).Subscribe(context.Background(), interaction.SubscribeRequest{Attributes: paths}); !errors.Is(err, interaction.ErrNoSubscriptions) {
			t.Errorf("without a registry: %v", err)
		}
		handshake := interaction.Bind(interaction.SessionProvider(s.mgr, unsecured(t, s)), interaction.Config{Subscriptions: reg})
		if _, err := handshake.Subscribe(context.Background(), interaction.SubscribeRequest{Attributes: paths}); !errors.Is(err, interaction.ErrUncommissioned) {
			t.Errorf("uncommissioned: %v", err)
		}
	})
}

// TestSubscriptionDisplacedByTheSameIDCloses: a peer that grants a second
// subscription the id of one still registered displaces the first; the
// first is closed — its Closed runs, a sustained one re-establishes —
// instead of being left outside the liveness timer, where no report and no
// timeout would reach it. connectedhomeip's subscription that loses its id
// still ends at its own liveness timeout (src/app/ReadClient.cpp:1026-1043
// at 043d5633); matter.js replaces the entry silently
// (ClientSubscriptions.ts:140 at 2fc8945be).
func TestSubscriptionDisplacedByTheSameIDCloses(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s, reg, c, _ := handlerRig(t)
		closed := make(chan struct{}, 2)
		req := interaction.SubscribeRequest{
			Attributes: []im.ConcreteAttributePath{onOff},
			Updated:    func(context.Context, *interaction.Report) error { return nil },
			Closed:     func(_ context.Context) { closed <- struct{}{} },
		}
		first := subscribed(t, s, c, req, 5)
		second := subscribed(t, s, c, req, 5)
		select {
		case <-first.Done():
		case <-time.After(time.Second):
			t.Fatal("the displaced subscription was not closed")
		}
		select {
		case <-second.Done():
			t.Fatal("the subscription that took the id was closed")
		default:
		}
		if got := interaction.PeerSubscription(reg, first.Peer(), 5); got != second {
			t.Fatalf("the registry holds %p under the id, want the second subscription %p", got, second)
		}
	})
}

// closeOnSubscribed is a slog handler that, at the record a subscription
// logs once register returned, closes the peer's subscriptions — a Close
// landing between the registration and Subscribe's return.
type closeOnSubscribed struct {
	reg  *interaction.Subscriptions
	peer exchange.PeerAddress
}

func (h closeOnSubscribed) Enabled(context.Context, slog.Level) bool { return true }

func (h closeOnSubscribed) Handle(_ context.Context, r slog.Record) error {
	if r.Message == "matter.controller.interaction.subscribed" {
		h.reg.CloseForPeer(h.peer)
	}
	return nil
}

func (h closeOnSubscribed) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h closeOnSubscribed) WithGroup(string) slog.Handler      { return h }

// TestSubscribeClosedBeforeReturnLeavesNothingActive: a plain
// subscription closed after it was registered by (peer, id) and before
// Subscribe returned is not left in the active set. A subscription that
// joined the set in a second step, after the Close removed it, would be.
func TestSubscribeClosedBeforeReturnLeavesNothingActive(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newScripted(t)
		reg := interaction.NewSubscriptions(interaction.SubscriptionsConfig{Clock: s.clock})
		peer := exchange.PeerAddress{FabricIndex: 1, NodeID: 0x2222}
		c := interaction.Bind(interaction.SessionProvider(s.mgr, s.session), interaction.Config{
			Subscriptions: reg, Logger: slog.New(closeOnSubscribed{reg: reg, peer: peer}),
		})
		sub := subscribed(t, s, c, interaction.SubscribeRequest{Attributes: []im.ConcreteAttributePath{onOff}}, 0x0202)
		<-sub.Done()
		if interaction.PeerSubscription(reg, peer, 0x0202) != nil {
			t.Fatal("a closed subscription stays registered under (peer, id)")
		}
		for _, a := range reg.Active() {
			if a == sub {
				t.Fatal("a closed subscription stays in the active set")
			}
		}
	})
}
