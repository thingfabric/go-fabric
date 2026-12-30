// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package interaction_test

// A port of matter.js packages/protocol/test/action/client/subscription/SustainedSubscriptionTest.ts
// at 2fc8945be: closing a sustained subscription, its active state, its
// maximum interval and keepalives, and the event number it resubscribes
// above. matter.js drives SustainedSubscription with injected subscribe and
// probe functions; the Go port drives the same loop through
// Interaction.Subscribe with Sustain against the scripted peer, a lost
// subscription being the registry's CloseForPeer and the peer subscription's
// close its leaving the registry.

import (
	"context"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/tlv"
)

// ssRig is a scripted peer with the registry registered for pushed
// reports and an interaction on the fake clock with a zero jitter draw
// (SustainedSubscriptionTest.ts:66-69).
type ssRig struct {
	s   *scripted
	reg *interaction.Subscriptions
	c   *interaction.Interaction
}

func ssNewRig(t *testing.T) *ssRig {
	t.Helper()
	s := newScripted(t)
	reg := interaction.NewSubscriptions(interaction.SubscriptionsConfig{Clock: s.clock})
	reg.Register(s.mgr)
	t.Cleanup(func() { s.mgr.SetProtocolHandler(im.InteractionModelProtocolID, nil) })
	c := interaction.Bind(interaction.SessionProvider(s.mgr, s.session), interaction.Config{Subscriptions: reg, Clock: s.clock, Rand: func() float64 { return 0 }})
	return &ssRig{s: s, reg: reg, c: c}
}

// ssEarlyLossWait advances past the retry schedule's first interval: a
// subscription lost before it lasted that interval is replaced after it,
// where matter.js replaces it at once. It polls for the armed timer
// rather than settling a synctest bubble, so it serves the cases that run
// outside one as well.
func ssEarlyLossWait(t *testing.T, r *ssRig) {
	t.Helper()
	const step = 15 * time.Second
	for i := 0; !slices.Contains(r.s.clock.pending(), step); i++ {
		if i > 10_000_000 {
			t.Fatalf("no retry timer of %v armed (pending %v)", step, r.s.clock.pending())
		}
		runtime.Gosched()
	}
	r.s.clock.Advance(step)
}

// ssStates records the ActiveChanged emissions.
type ssStates struct {
	mu     sync.Mutex
	values []bool
	ch     chan bool
}

func newSSStates() *ssStates { return &ssStates{ch: make(chan bool, 16)} }

func (a *ssStates) record(_ context.Context, v bool) {
	a.mu.Lock()
	a.values = append(a.values, v)
	a.mu.Unlock()
	a.ch <- v
}

func (a *ssStates) wait(t *testing.T, want bool) {
	t.Helper()
	if got := await(t, a.ch); got != want {
		t.Fatalf("active %v, want %v", got, want)
	}
}

func (a *ssStates) all() []bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.values)
}

// ssEventReport encodes a report of the events numbered numbers, each the
// Info event 1 of cluster 0x3b on endpoint 1 without data stamped with its
// number (SustainedSubscriptionTest.ts:1197-1207).
func ssEventReport(t *testing.T, id uint32, more, suppress bool, numbers ...uint64) []byte {
	t.Helper()
	rd := im.ReportData{SubscriptionID: id, HasSubscription: id != 0, MoreChunkedMessages: more, SuppressResponse: suppress}
	for _, n := range numbers {
		rd.EventReports = append(rd.EventReports, im.EventReport{
			Path:      im.ConcreteEventPath{Endpoint: 1, HasEndpoint: true, Cluster: 0x3b, HasCluster: true, Event: 1, HasEvent: true},
			Number:    datatype.EventNumber(n),
			Priority:  im.EventPriorityInfo,
			Timestamp: n,
		})
	}
	return encode(t, func(e *tlv.Encoder) {
		rd.MarshalTLV(e, versiontest.IM(), func(*tlv.Encoder, tlv.Tag, im.AttributeValue) error { return nil })
	})
}

// ssEstablish answers the next SubscribeRequest with a priming report of
// the events numbered numbers and subscription id, granting maxInterval;
// it returns the request's event filters.
func ssEstablish(t *testing.T, s *scripted, id uint32, maxInterval uint16, numbers ...uint64) []im.EventMinimumNumber {
	t.Helper()
	r := s.next(t)
	if r.proto.Opcode != im.OpcodeSubscribeRequest {
		t.Fatalf("opcode 0x%02X, want a SubscribeRequest", r.proto.Opcode)
	}
	req, err := im.UnmarshalSubscribeRequestTLV(tlv.NewDecoder(r.payload))
	if err != nil {
		t.Fatal(err)
	}
	s.reply(t, r, im.InteractionModelProtocolID, im.OpcodeReportData, ssEventReport(t, 0, false, true, numbers...))
	s.reply(t, r, im.InteractionModelProtocolID, im.OpcodeSubscribeResponse, subscribeResponse(t, id, maxInterval))
	return req.EventFilters
}

var ssAllEvents = []im.ConcreteEventPath{{}}

// TestSustainedSubscriptionClose: "close() resolves done() even when peer
// never fires request.closed" (SustainedSubscriptionTest.ts:115-130) —
// Close ends the loop although the peer never reports a closure, the
// subscription not active and its peer subscription closed.
func TestSustainedSubscriptionClose(t *testing.T) {
	t.Parallel()
	t.Run("close() resolves done() even when peer never fires request.closed", func(t *testing.T) {
		t.Parallel()
		r := ssNewRig(t)
		states := newSSStates()
		sub, err := r.c.Subscribe(context.Background(), interaction.SubscribeRequest{Attributes: []im.ConcreteAttributePath{onOff}, Sustain: &interaction.SustainOptions{ActiveChanged: states.record}})
		if err != nil {
			t.Fatal(err)
		}
		ssEstablish(t, r.s, 11, 60)
		states.wait(t, true)
		if !sub.Active() {
			t.Fatal("not active once established")
		}
		sub.Close()
		await(t, sub.Done())
		if sub.Active() {
			t.Fatal("active after Close")
		}
		if interaction.PeerSubscription(r.reg, sub.Peer(), 11) != nil || len(r.reg.Active()) != 0 {
			t.Fatal("the peer subscription was not closed")
		}
	})
}

// TestSustainedSubscriptionNonICD: four cases of the describe "non-ICD
// behavior" (SustainedSubscriptionTest.ts:132-456): the two closes, the
// maxInterval and the keepalive forwarding. Its two wakefulness cases are in
// TestSustainedSubscriptionICD; the retry, the probe and the close during the
// backoff are TestSustainedSubscription and TestSustainedCloseWhileRetrying.
// Its cases of an inactive observer that closes or throws and of an active
// observer that throws are not ported: ActiveChanged is one callback.
func TestSustainedSubscriptionNonICD(t *testing.T) {
	t.Parallel()
	t.Run("never reports active when closed while the subscribe is in flight and then succeeds", func(t *testing.T) {
		t.Parallel()
		r := ssNewRig(t)
		states := newSSStates()
		sub, err := r.c.Subscribe(context.Background(), interaction.SubscribeRequest{Attributes: []im.ConcreteAttributePath{onOff}, Sustain: &interaction.SustainOptions{ActiveChanged: states.record}})
		if err != nil {
			t.Fatal(err)
		}
		m := r.s.next(t)
		if m.proto.Opcode != im.OpcodeSubscribeRequest {
			t.Fatalf("opcode 0x%02X", m.proto.Opcode)
		}
		sub.Close()
		r.s.reply(t, m, im.InteractionModelProtocolID, im.OpcodeReportData, reportChunk(t, false, true))
		r.s.reply(t, m, im.InteractionModelProtocolID, im.OpcodeSubscribeResponse, subscribeResponse(t, 11, 60))
		await(t, sub.Done())
		if got := states.all(); len(got) != 0 || sub.Active() {
			t.Fatalf("active emissions %v, active %v", got, sub.Active())
		}
		if len(r.reg.Active()) != 0 || interaction.PeerSubscription(r.reg, sub.Peer(), 11) != nil {
			t.Fatal("a peer subscription stayed open")
		}
	})

	t.Run("reports not live when closed while the active observers run", func(t *testing.T) {
		t.Parallel()
		r := ssNewRig(t)
		states := newSSStates()
		var self atomic.Pointer[interaction.Subscription]
		sub, err := r.c.Subscribe(context.Background(), interaction.SubscribeRequest{
			Attributes: []im.ConcreteAttributePath{onOff}, Sustain: &interaction.SustainOptions{
				ActiveChanged: func(_ context.Context, a bool) {
					states.record(context.Background(), a)
					if a {
						self.Load().Close()
					}
				},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		self.Store(sub)
		ssEstablish(t, r.s, 11, 60)
		await(t, sub.Done())
		if got := states.all(); !slices.Equal(got, []bool{true, false}) || sub.Active() {
			t.Fatalf("active emissions %v, active %v", got, sub.Active())
		}
	})

	t.Run("reports maxInterval in seconds, using a seconds fallback before a subscription is established", func(t *testing.T) {
		t.Parallel()
		r := ssNewRig(t)
		states := newSSStates()
		sub, err := r.c.Subscribe(context.Background(), interaction.SubscribeRequest{Attributes: []im.ConcreteAttributePath{onOff}, Sustain: &interaction.SustainOptions{ActiveChanged: states.record}})
		if err != nil {
			t.Fatal(err)
		}
		// MaxInterval is a time.Duration in Go: the fallback is one hour.
		if got := sub.MaxInterval(); got != time.Hour {
			t.Fatalf("max interval %v before a subscription, want 1h", got)
		}
		ssEstablish(t, r.s, 11, 60)
		states.wait(t, true)
		if got := sub.MaxInterval(); got != 60*time.Second {
			t.Fatalf("max interval %v, want 60s", got)
		}
		sub.Close()
		await(t, sub.Done())
	})

	t.Run("forwards a caller-provided keepaliveReceived", func(t *testing.T) {
		t.Parallel()
		r := ssNewRig(t)
		states := newSSStates()
		keepalives := make(chan struct{}, 4)
		sub, err := r.c.Subscribe(context.Background(), interaction.SubscribeRequest{
			Attributes: []im.ConcreteAttributePath{onOff}, Sustain: &interaction.SustainOptions{ActiveChanged: states.record},
			Updated:           func(context.Context, *interaction.Report) error { return nil },
			KeepaliveReceived: func(_ context.Context) { keepalives <- struct{}{} },
		})
		if err != nil {
			t.Fatal(err)
		}
		ssEstablish(t, r.s, 5, 60)
		states.wait(t, true)
		// The peer's empty report is the keepalive the subscription forwards.
		r.s.push(t, 0x7201, im.OpcodeReportData, pushedReport(t, 5, false, false, true, false))
		await(t, keepalives)
		if len(keepalives) != 0 {
			t.Fatal("the keepalive was forwarded more than once")
		}
		sub.Close()
		await(t, sub.Done())
	})
}

// TestSustainedSubscriptionEventNumbers: four cases of the describe "event
// numbers"; TestSustainedSubscriptionMaxEventNumberChanged holds five more.
// Not ported are "requests events above the bootstrap read's highest event"
// (SustainedSubscriptionTest.ts:1352-1374) and the cases of a report whose
// processing fails, but for a failing MaxEventNumberChanged.
func TestSustainedSubscriptionEventNumbers(t *testing.T) {
	t.Parallel()
	consume := func(context.Context, *interaction.Report) error { return nil }

	t.Run("keeps the caller's event filters until it delivered an event", func(t *testing.T) {
		t.Parallel()
		r := ssNewRig(t)
		states := newSSStates()
		sub, err := r.c.Subscribe(context.Background(), interaction.SubscribeRequest{
			Events: ssAllEvents, EventFilters: []im.EventMinimumNumber{{EventMin: 7}},
			Sustain: &interaction.SustainOptions{ActiveChanged: states.record}, Updated: consume,
		})
		if err != nil {
			t.Fatal(err)
		}
		first := ssEstablish(t, r.s, 1, 60)
		states.wait(t, true)
		r.reg.CloseForPeer(sub.Peer())
		states.wait(t, false)
		ssEarlyLossWait(t, r)
		second := ssEstablish(t, r.s, 2, 60)
		states.wait(t, true)
		want := []im.EventMinimumNumber{{EventMin: 7}}
		if !slices.Equal(first, want) || !slices.Equal(second, want) {
			t.Fatalf("event filters %+v, %+v; want %+v twice", first, second, want)
		}
		if n, ok := sub.MaxEventNumber(); ok {
			t.Fatalf("max event number %d, want none", n)
		}
		sub.Close()
		await(t, sub.Done())
	})

	t.Run("counts a result only once its consumer resolved", func(t *testing.T) {
		t.Parallel()
		r := ssNewRig(t)
		states := newSSStates()
		var self atomic.Pointer[interaction.Subscription]
		var seenOK atomic.Bool
		seen := make(chan struct{}, 1)
		sub, err := r.c.Subscribe(context.Background(), interaction.SubscribeRequest{
			Events: ssAllEvents, Sustain: &interaction.SustainOptions{ActiveChanged: states.record},
			Updated: func(context.Context, *interaction.Report) error {
				_, ok := self.Load().MaxEventNumber()
				seenOK.Store(ok)
				seen <- struct{}{}
				return nil
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		self.Store(sub)
		ssEstablish(t, r.s, 1, 60, 4)
		states.wait(t, true)
		await(t, seen)
		if seenOK.Load() {
			t.Fatal("the result counted while its consumer ran")
		}
		if n, ok := sub.MaxEventNumber(); !ok || n != 4 {
			t.Fatalf("max event number %d (%v), want 4", n, ok)
		}
		sub.Close()
		await(t, sub.Done())
	})

	// matter.js yields the events of one report from an asynchronous
	// chunk; the Go counterpart of a report delivered piecewise is one in
	// two chunks, merged before Updated.
	t.Run("counts events of reports with asynchronous chunks", func(t *testing.T) {
		t.Parallel()
		r := ssNewRig(t)
		states := newSSStates()
		sub, err := r.c.Subscribe(context.Background(), interaction.SubscribeRequest{
			Events: ssAllEvents, Sustain: &interaction.SustainOptions{ActiveChanged: states.record}, Updated: consume,
		})
		if err != nil {
			t.Fatal(err)
		}
		ssEstablish(t, r.s, 5, 60)
		states.wait(t, true)
		r.s.push(t, 0x7301, im.OpcodeReportData, ssEventReport(t, 5, true, false, 3))
		first := expectStatus(t, r.s, contract.StatusSuccess)
		r.s.continueOn(t, first, im.OpcodeReportData, ssEventReport(t, 5, false, false, 6))
		// The final status follows the delivery (readDataReports).
		r.s.ackPushed(t, expectStatus(t, r.s, contract.StatusSuccess))
		if n, ok := sub.MaxEventNumber(); !ok || n != 6 {
			t.Fatalf("max event number %d (%v), want 6", n, ok)
		}
		sub.Close()
		await(t, sub.Done())
	})

	t.Run("replaces the event filters a refreshRequest returns with its own once it delivered an event", func(t *testing.T) {
		t.Parallel()
		r := ssNewRig(t)
		states := newSSStates()
		sub, err := r.c.Subscribe(context.Background(), interaction.SubscribeRequest{
			Events: ssAllEvents, Sustain: &interaction.SustainOptions{
				ActiveChanged: states.record,
				RefreshRequest: func(req interaction.SubscribeRequest) interaction.SubscribeRequest {
					req.EventFilters = []im.EventMinimumNumber{{EventMin: 1}}
					return req
				},
			}, Updated: consume,
		})
		if err != nil {
			t.Fatal(err)
		}
		first := ssEstablish(t, r.s, 1, 60, 5)
		states.wait(t, true)
		r.reg.CloseForPeer(sub.Peer())
		states.wait(t, false)
		ssEarlyLossWait(t, r)
		second := ssEstablish(t, r.s, 2, 60)
		states.wait(t, true)
		if len(first) != 0 || !slices.Equal(second, []im.EventMinimumNumber{{EventMin: 6}}) {
			t.Fatalf("event filters %+v, %+v; want none, then eventMin 6", first, second)
		}
		sub.Close()
		await(t, sub.Done())
	})
}
