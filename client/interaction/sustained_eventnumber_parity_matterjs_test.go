// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package interaction_test

// A port of matter.js packages/protocol/test/action/client/subscription/SustainedSubscriptionTest.ts
// at effbe2151: the maxEventNumberChanged cases of its "event numbers" group
// and the first case of "in maxEventNumberChanged" under its "when a report
// fails" (SustainedSubscriptionTest.ts:1296-1477, :1613-1640), on the rig of
// sustained_parity_matterjs_test.go.

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/interactionseam"
	"thingfabric.dev/go-fabric/transport/message"
)

// ssChanges records the MaxEventNumberChanged calls.
type ssChanges struct {
	mu      sync.Mutex
	numbers []uint64
}

func (c *ssChanges) record(_ context.Context, n datatype.EventNumber) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.numbers = append(c.numbers, uint64(n))
	return nil
}

// told is a context whose subscription tells c its highest event number.
func (c *ssChanges) told() context.Context { return onMaxEventNumber(c.record) }

func onMaxEventNumber(fn func(context.Context, datatype.EventNumber) error) context.Context {
	return interactionseam.WithNode(context.Background(), interactionseam.SustainNode{MaxEventNumberChanged: fn})
}

func (c *ssChanges) get() []uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.numbers)
}

// ssLevels is a slog handler counting the records of one message by level.
type ssLevels struct {
	mu     sync.Mutex
	msg    string
	levels []slog.Level
}

func (h *ssLevels) Enabled(context.Context, slog.Level) bool { return true }
func (h *ssLevels) WithAttrs([]slog.Attr) slog.Handler       { return h }
func (h *ssLevels) WithGroup(string) slog.Handler            { return h }
func (h *ssLevels) Handle(_ context.Context, r slog.Record) error {
	if r.Message == h.msg {
		h.mu.Lock()
		h.levels = append(h.levels, r.Level)
		h.mu.Unlock()
	}
	return nil
}

func (h *ssLevels) warnings() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	n := 0
	for _, l := range h.levels {
		if l == slog.LevelWarn {
			n++
		}
	}
	return n
}

// ssPushEvents pushes a single-chunk live report of the events numbered
// numbers on subscription id and answers our StatusResponse's ack.
func ssPushEvents(t *testing.T, r *ssRig, xid datatype.ExchangeID, id uint32, numbers ...uint64) {
	t.Helper()
	r.s.push(t, xid, im.OpcodeReportData, ssEventReport(t, id, false, false, numbers...))
	r.s.ackPushed(t, expectStatus(t, r.s, contract.StatusSuccess))
}

func TestSustainedSubscriptionMaxEventNumberChanged(t *testing.T) {
	t.Parallel()
	consume := func(context.Context, *interaction.Report) error { return nil }

	t.Run("resubscribes for events above the highest one it delivered", func(t *testing.T) {
		t.Parallel()
		r := ssNewRig(t)
		states := newSSStates()
		changes := &ssChanges{}
		sub, err := r.c.Subscribe(changes.told(), interaction.SubscribeRequest{
			Events: ssAllEvents, EventFilters: []im.EventMinimumNumber{{EventMin: 3}},
			Sustain: &interaction.SustainOptions{ActiveChanged: states.record}, Updated: consume,
		})
		if err != nil {
			t.Fatal(err)
		}
		first := ssEstablish(t, r.s, 1, 60, 5, 9, 7) // SustainedSubscriptionTest.ts:1296
		states.wait(t, true)
		r.reg.CloseForPeer(sub.Peer())
		states.wait(t, false)
		ssEarlyLossWait(t, r)
		second := ssEstablish(t, r.s, 2, 60)
		states.wait(t, true)
		if n, ok := sub.MaxEventNumber(); !ok || n != 9 {
			t.Fatalf("max event number %d (%v), want 9", n, ok)
		}
		if got := changes.get(); !slices.Equal(got, []uint64{9}) {
			t.Fatalf("changes %v, want [9]", got)
		}
		if !slices.Equal(first, []im.EventMinimumNumber{{EventMin: 3}}) || !slices.Equal(second, []im.EventMinimumNumber{{EventMin: 10}}) {
			t.Fatalf("event filters %+v, %+v; want eventMin 3, then 10", first, second)
		}
		sub.Close()
		await(t, sub.Done())
	})

	t.Run("does not lower its number when a later result carries lower event numbers", func(t *testing.T) {
		t.Parallel()
		r := ssNewRig(t)
		states := newSSStates()
		changes := &ssChanges{}
		sub, err := r.c.Subscribe(changes.told(), interaction.SubscribeRequest{
			Events: ssAllEvents, Sustain: &interaction.SustainOptions{ActiveChanged: states.record}, Updated: consume,
		})
		if err != nil {
			t.Fatal(err)
		}
		first := ssEstablish(t, r.s, 1, 60, 9) // SustainedSubscriptionTest.ts:1376-1402
		states.wait(t, true)
		r.reg.CloseForPeer(sub.Peer())
		states.wait(t, false)
		ssEarlyLossWait(t, r)
		second := ssEstablish(t, r.s, 2, 60, 5)
		states.wait(t, true)
		if n, ok := sub.MaxEventNumber(); !ok || n != 9 {
			t.Fatalf("max event number %d (%v), want 9", n, ok)
		}
		if got := changes.get(); !slices.Equal(got, []uint64{9}) {
			t.Fatalf("changes %v, want [9]", got)
		}
		if len(first) != 0 || !slices.Equal(second, []im.EventMinimumNumber{{EventMin: 10}}) {
			t.Fatalf("event filters %+v, %+v; want none, then eventMin 10", first, second)
		}
		sub.Close()
		await(t, sub.Done())
	})

	t.Run("keeps its number when a report without events follows", func(t *testing.T) {
		t.Parallel()
		r := ssNewRig(t)
		states := newSSStates()
		changes := &ssChanges{}
		sub, err := r.c.Subscribe(changes.told(), interaction.SubscribeRequest{
			Events: ssAllEvents, Sustain: &interaction.SustainOptions{ActiveChanged: states.record}, Updated: consume,
		})
		if err != nil {
			t.Fatal(err)
		}
		first := ssEstablish(t, r.s, 1, 60, 5) // SustainedSubscriptionTest.ts:1420-1446
		states.wait(t, true)
		ssPushEvents(t, r, 0x7302, 1)
		r.reg.CloseForPeer(sub.Peer())
		states.wait(t, false)
		ssEarlyLossWait(t, r)
		second := ssEstablish(t, r.s, 2, 60)
		states.wait(t, true)
		if n, ok := sub.MaxEventNumber(); !ok || n != 5 {
			t.Fatalf("max event number %d (%v), want 5", n, ok)
		}
		if got := changes.get(); !slices.Equal(got, []uint64{5}) {
			t.Fatalf("changes %v, want [5]", got)
		}
		if len(first) != 0 || !slices.Equal(second, []im.EventMinimumNumber{{EventMin: 6}}) {
			t.Fatalf("event filters %+v, %+v; want none, then eventMin 6", first, second)
		}
		sub.Close()
		await(t, sub.Done())
	})

	// matter.js holds the delivery's promise until the hook's settled; in
	// Go the report's StatusResponse, which follows the delivery, is not
	// sent while the hook runs.
	t.Run("settles the delivery of a report only after maxEventNumberChanged settled", func(t *testing.T) {
		t.Parallel()
		r := ssNewRig(t)
		states := newSSStates()
		entered := make(chan uint64, 1)
		release := make(chan struct{})
		sub, err := r.c.Subscribe(onMaxEventNumber(func(_ context.Context, n datatype.EventNumber) error {
			entered <- uint64(n)
			<-release
			return nil
		}), interaction.SubscribeRequest{
			Events: ssAllEvents, Sustain: &interaction.SustainOptions{
				ActiveChanged: states.record,
			}, Updated: consume,
		})
		if err != nil {
			t.Fatal(err)
		}
		ssEstablish(t, r.s, 1, 60)
		states.wait(t, true)
		r.s.push(t, 0x7303, im.OpcodeReportData, ssEventReport(t, 1, false, false, 4)) // SustainedSubscriptionTest.ts:1448-1470
		if n := await(t, entered); n != 4 {
			t.Fatalf("hook called with %d, want 4", n)
		}
		if n, ok := sub.MaxEventNumber(); !ok || n != 4 {
			t.Fatalf("max event number %d (%v), want 4", n, ok)
		}
		ssNoAnswerYet(t, r.s)
		close(release)
		r.s.ackPushed(t, expectStatus(t, r.s, contract.StatusSuccess))
		sub.Close()
		await(t, sub.Done())
	})

	t.Run("logs it and delivers the report", func(t *testing.T) {
		t.Parallel()
		s := newScripted(t)
		reg := interaction.NewSubscriptions(interaction.SubscriptionsConfig{Clock: s.clock})
		reg.Register(s.mgr)
		t.Cleanup(func() { s.mgr.SetProtocolHandler(im.InteractionModelProtocolID, nil) })
		logs := &ssLevels{msg: "matter.controller.interaction.sustain_local_failure"}
		c := interaction.Bind(interaction.SessionProvider(s.mgr, s.session), interaction.Config{
			Subscriptions: reg, Clock: s.clock, Rand: func() float64 { return 0 }, Logger: slog.New(logs),
		})
		r := &ssRig{s: s, reg: reg, c: c}
		states := newSSStates()
		sub, err := r.c.Subscribe(onMaxEventNumber(func(context.Context, datatype.EventNumber) error { return errors.New("storing the number failed") }), interaction.SubscribeRequest{
			Events: ssAllEvents, Sustain: &interaction.SustainOptions{
				ActiveChanged: states.record,
			}, Updated: consume,
		})
		if err != nil {
			t.Fatal(err)
		}
		ssEstablish(t, r.s, 1, 60)
		states.wait(t, true)
		ssPushEvents(t, r, 0x7304, 1, 4) // SustainedSubscriptionTest.ts:1628-1640
		if n, ok := sub.MaxEventNumber(); !ok || n != 4 {
			t.Fatalf("max event number %d (%v), want 4", n, ok)
		}
		if w := logs.warnings(); w != 1 {
			t.Fatalf("%d warnings, want 1", w)
		}
		ssPushEvents(t, r, 0x7305, 1, 5)
		if w := logs.warnings(); w != 1 {
			t.Fatalf("%d warnings after a second failure, want still 1 (the rest at debug)", w)
		}
		sub.Close()
		await(t, sub.Done())
	})
}

// ssNoAnswerYet fails when the manager has sent anything but a standalone
// acknowledgement so far, draining what it sent without waiting.
func ssNoAnswerYet(t *testing.T, s *scripted) {
	t.Helper()
	for {
		select {
		case b := <-s.conn.ch:
			hdr, hl, err := message.UnmarshalHeader(b)
			if err != nil {
				t.Fatal(err)
			}
			plain, _, err := s.peer.Decrypt(&hdr, b[hl:])
			if err != nil {
				t.Fatal(err)
			}
			proto, _, err := message.UnmarshalProtocolHeader(plain)
			if err != nil {
				t.Fatal(err)
			}
			if proto.ProtocolID != 0 || proto.Opcode != 0x10 {
				t.Fatalf("opcode 0x%02X sent while the hook runs, want the delivery unsettled", proto.Opcode)
			}
		default:
			return
		}
	}
}
