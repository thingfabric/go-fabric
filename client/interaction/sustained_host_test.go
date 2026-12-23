// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package interaction_test

import (
	"context"
	"slices"
	"sync/atomic"
	"testing"

	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/tlv"
)

// TestHostChangesThePathsOfASustainedSubscription: a host that learned of a
// further endpoint has its subscription ask for that one too, from the next
// attempt on, without closing it.
func TestHostChangesThePathsOfASustainedSubscription(t *testing.T) {
	t.Parallel()
	r := ssNewRig(t)
	states := newSSStates()
	second := onOff
	second.Endpoint = 2
	var paths atomic.Pointer[[]im.ConcreteAttributePath]
	paths.Store(&[]im.ConcreteAttributePath{onOff})
	sub, err := r.c.Subscribe(t.Context(), interaction.SubscribeRequest{
		Attributes: *paths.Load(),
		Sustain: &interaction.SustainOptions{
			ActiveChanged: states.record,
			RefreshRequest: func(req interaction.SubscribeRequest) interaction.SubscribeRequest {
				req.Attributes = *paths.Load()
				return req
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	// attempt answers one SubscribeRequest and returns the paths it asks for.
	attempt := func(id uint32) []im.ConcreteAttributePath {
		t.Helper()
		m := r.s.next(t)
		req, err := im.UnmarshalSubscribeRequestTLV(tlv.NewDecoder(m.payload))
		if err != nil {
			t.Fatal(err)
		}
		r.s.reply(t, m, im.InteractionModelProtocolID, im.OpcodeReportData, ssEventReport(t, 0, false, true))
		r.s.reply(t, m, im.InteractionModelProtocolID, im.OpcodeSubscribeResponse, subscribeResponse(t, id, 60))
		states.wait(t, true)
		return req.AttributeRequests
	}
	if got := attempt(1); !slices.Equal(got, []im.ConcreteAttributePath{onOff}) {
		t.Fatalf("the first attempt asks for %+v, want the one endpoint", got)
	}
	paths.Store(&[]im.ConcreteAttributePath{onOff, second})
	r.reg.CloseForPeer(sub.Peer())
	states.wait(t, false)
	ssEarlyLossWait(t, r)
	if got := attempt(2); !slices.Equal(got, []im.ConcreteAttributePath{onOff, second}) {
		t.Fatalf("the next attempt asks for %+v, want both endpoints", got)
	}
	sub.Close()
	await(t, sub.Done())
}

// TestHostResumesTheEventsAfterARestart: a host that stores the highest event
// number subscribes after a restart for the events above it.
func TestHostResumesTheEventsAfterARestart(t *testing.T) {
	t.Parallel()
	var stored atomic.Uint64
	// run is one life of the host: it subscribes from what is stored, gets the
	// events numbered numbers, and ends. It returns the filters it sent.
	run := func(numbers ...uint64) []im.EventMinimumNumber {
		t.Helper()
		r := ssNewRig(t)
		states := newSSStates()
		req := interaction.SubscribeRequest{Events: ssAllEvents, Sustain: &interaction.SustainOptions{
			ActiveChanged: states.record,
			MaxEventNumberChanged: func(_ context.Context, number datatype.EventNumber) error {
				stored.Store(uint64(number))
				return nil
			},
		}, Updated: func(context.Context, *interaction.Report) error { return nil }}
		if n := stored.Load(); n > 0 {
			req.EventFilters = []im.EventMinimumNumber{{EventMin: datatype.EventNumber(n + 1)}}
		}
		sub, err := r.c.Subscribe(t.Context(), req)
		if err != nil {
			t.Fatal(err)
		}
		sent := ssEstablish(t, r.s, 1, 60, numbers...)
		states.wait(t, true)
		sub.Close()
		await(t, sub.Done())
		return sent
	}
	if sent := run(5, 9, 7); len(sent) != 0 || stored.Load() != 9 {
		t.Fatalf("the first run sent %+v and stored %d, want no filter and 9", sent, stored.Load())
	}
	if sent := run(); !slices.Equal(sent, []im.EventMinimumNumber{{EventMin: 10}}) || stored.Load() != 9 {
		t.Fatalf("after the restart it sent %+v with %d stored, want the events from 10", sent, stored.Load())
	}
}
