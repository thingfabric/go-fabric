// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// The order of a signal's delivery against its session's End, and a held
// signal whose session is registered and removed again before it looks
// (phase 9 P1-G repair, Fable findings F1 and F2).
package camera_test

import (
	"context"
	"slices"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/cluster/camera"
	wrdef "thingfabric.dev/go-fabric/cluster/spec/webrtctransportrequestor"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

// gatedPort is a RequestorPort whose Offer signals entered and waits for
// gate, then runs inOffer; it records the order of its calls.
type gatedPort struct {
	entered chan struct{}
	gate    chan struct{}
	inOffer func()

	mu  sync.Mutex
	seq []string
}

func newGatedPort() *gatedPort {
	return &gatedPort{entered: make(chan struct{}), gate: make(chan struct{})}
}

func (p *gatedPort) add(s string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.seq = append(p.seq, s)
}

func (p *gatedPort) order() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.seq)
}

func (p *gatedPort) Offer(context.Context, wrdef.WebRTCSessionStruct, wrdef.OfferRequest) {
	close(p.entered)
	<-p.gate
	if p.inOffer != nil {
		p.inOffer()
	}
	p.add("offer")
}
func (*gatedPort) Answer(context.Context, wrdef.WebRTCSessionStruct, string) {}
func (*gatedPort) IceCandidates(context.Context, wrdef.WebRTCSessionStruct, []wrdef.ICECandidateStruct) {
}

func (p *gatedPort) End(context.Context, wrdef.WebRTCSessionStruct, wrdef.WebRTCEndReasonEnum) {
	p.add("end")
}

func TestRequestorEndWaitsForSignalAtPort(t *testing.T) {
	session := func(id uint16) wrdef.WebRTCSessionStruct {
		return makeSession(withID(id), withPeer(datatype.NodeID(peerNode)), withFabric(fabric1))
	}
	t.Run("an end leaves the table unchanged while an offer for its session is at the port", func(t *testing.T) {
		port := newGatedPort()
		r := newRequestor(t, port)
		upsert(t, r, session(7))
		offered := make(chan error, 1)
		go func() {
			offered <- commandCases[0].invoke(peer(datatype.FabricIndex(fabric1), datatype.NodeID(peerNode)), r, 7)
		}()
		wait(t, port.entered)
		ended := goEnd(r, 7)
		pending(t, ended)
		if got := ids(r.Sessions()); !slices.Equal(got, []uint16{7}) {
			t.Fatalf("sessions %v while the offer is at the port", got)
		}

		close(port.gate)
		if err := settled(t, offered); err != nil {
			t.Fatal(err)
		}
		if err := settled(t, ended); err != nil {
			t.Fatal(err)
		}
		if got := port.order(); !slices.Equal(got, []string{"offer", "end"}) {
			t.Fatalf("port order %v", got)
		}
		if got := r.Sessions(); len(got) != 0 {
			t.Fatalf("sessions %+v", got)
		}
	})
	t.Run("a port changes the table from inside an offer while an end waits", func(t *testing.T) {
		port := newGatedPort()
		r := newRequestor(t, port)
		port.inOffer = func() {
			if err := r.UpsertSession(context.Background(), session(9)); err != nil {
				t.Error(err)
			}
			r.RemoveSession(context.Background(), wrdef.KeyOf(session(9)))
			if err := r.UpsertSession(context.Background(), session(8)); err != nil {
				t.Error(err)
			}
		}
		upsert(t, r, session(7))
		offered := make(chan error, 1)
		go func() {
			offered <- commandCases[0].invoke(peer(datatype.FabricIndex(fabric1), datatype.NodeID(peerNode)), r, 7)
		}()
		wait(t, port.entered)
		ended := goEnd(r, 7)
		pending(t, ended)

		close(port.gate)
		if err := settled(t, offered); err != nil {
			t.Fatal(err)
		}
		if err := settled(t, ended); err != nil {
			t.Fatal(err)
		}
		if got := ids(r.Sessions()); !slices.Equal(got, []uint16{8}) {
			t.Fatalf("sessions %v", got)
		}
	})
}

// TestRequestorDropFabricWaitsForSignalAtPort: a fabric's removal while
// an Offer of that fabric's session is at the port tells the port its End
// after the Offer, as a peer's End does (review II, P10-conc-6601).
func TestRequestorDropFabricWaitsForSignalAtPort(t *testing.T) {
	port := newGatedPort()
	r := newRequestor(t, port)
	upsert(t, r, makeSession(withID(7), withPeer(datatype.NodeID(peerNode)), withFabric(fabric1)))
	offered := make(chan error, 1)
	go func() {
		offered <- commandCases[0].invoke(peer(datatype.FabricIndex(fabric1), datatype.NodeID(peerNode)), r, 7)
	}()
	wait(t, port.entered)
	dropped := make(chan error, 1)
	go func() { dropped <- r.MatterDropFabric(context.Background(), datatype.FabricIndex(fabric1)) }()
	pending(t, dropped)
	if got := ids(r.Sessions()); !slices.Equal(got, []uint16{7}) {
		t.Fatalf("sessions %v while the offer is at the port", got)
	}

	close(port.gate)
	if err := settled(t, offered); err != nil {
		t.Fatal(err)
	}
	if err := settled(t, dropped); err != nil {
		t.Fatal(err)
	}
	if got := port.order(); !slices.Equal(got, []string{"offer", "end"}) {
		t.Fatalf("port order %v", got)
	}
	if got := r.Sessions(); len(got) != 0 {
		t.Fatalf("sessions %+v", got)
	}
}

// TestRequestorHeldSignalAfterRegisterAndRemove: a held signal whose
// session is registered and removed again before it looks leaves its
// wait — the registration committed — and is refused NOT_FOUND at once,
// without waiting for the release or the hold time (driven clock, never
// advanced).
func TestRequestorHeldSignalAfterRegisterAndRemove(t *testing.T) {
	f := newHoldFixture(t)
	release := f.r.HoldUnknownSignals(datatype.FabricIndex(fabric1), datatype.NodeID(peerNode))
	defer release()
	out := f.held(t, 7)

	// The removal happens while delivery is locked, as an End's does, so
	// the signal cannot be delivered between the registration and the
	// removal.
	unlock := camera.LockDeliver(f.r)
	f.register(t, 7)
	f.r.RemoveSession(context.Background(), wrdef.KeyOf(makeSession(withID(7), withPeer(datatype.NodeID(peerNode)), withFabric(fabric1))))
	unlock()

	wantStatus(t, settled(t, out), contract.StatusNotFound)
	if got := f.rec.delivered("offer"); len(got) != 0 {
		t.Fatalf("offers %v", got)
	}
	if got := f.rec.refused(); len(got) != 1 || got[0].sessionID != 7 {
		t.Fatalf("refusals %+v", got)
	}
}

// TestRequestorDropFabricWithoutStateDoesNotWait (review II, P10S-conc-7401):
// a fabric's removal — the node calls it at every fabric's addition too
// (node/node.go:1046) — waits for the signals at the port only when the
// fabric holds a session or a HoldUnknownSignals hold; a fabric with
// neither returns while another fabric's Offer is at the port.
func TestRequestorDropFabricWithoutStateDoesNotWait(t *testing.T) {
	const fabric9, fabric5 = uint8(9), uint8(5)
	port := newGatedPort()
	r := newRequestor(t, port)
	upsert(t, r, makeSession(withID(7), withPeer(datatype.NodeID(peerNode)), withFabric(fabric1)))
	release := r.HoldUnknownSignals(datatype.FabricIndex(fabric5), datatype.NodeID(peerNode))
	defer release()
	offered := make(chan error, 1)
	go func() {
		offered <- commandCases[0].invoke(peer(datatype.FabricIndex(fabric1), datatype.NodeID(peerNode)), r, 7)
	}()
	wait(t, port.entered)

	if err := settled(t, goDrop(r, datatype.FabricIndex(fabric9))); err != nil {
		t.Fatalf("drop of a fabric without session or hold: %v", err)
	}
	held := goDrop(r, datatype.FabricIndex(fabric5))
	pending(t, held)

	close(port.gate)
	if err := settled(t, offered); err != nil {
		t.Fatal(err)
	}
	if err := settled(t, held); err != nil {
		t.Fatal(err)
	}
	if got := port.order(); !slices.Equal(got, []string{"offer"}) {
		t.Fatalf("port order %v", got)
	}
	if got := ids(r.Sessions()); !slices.Equal(got, []uint16{7}) {
		t.Fatalf("sessions %v", got)
	}
}

func goDrop(r *camera.Requestor, fabric datatype.FabricIndex) <-chan error {
	out := make(chan error, 1)
	go func() { out <- r.MatterDropFabric(context.Background(), fabric) }()
	return out
}
