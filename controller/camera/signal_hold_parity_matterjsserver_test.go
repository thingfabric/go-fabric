// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from matterjs-server, Copyright 2025-2026 Open Home Foundation, Apache-2.0.

package camera

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/cluster/spec"
	wpdef "thingfabric.dev/go-fabric/cluster/spec/webrtctransportprovider"
	wrdef "thingfabric.dev/go-fabric/cluster/spec/webrtctransportrequestor"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

// holdRecorder is the fixture's requestor that notes the hold, the upsert and
// the release, and the camera's commands between them.
type holdRecorder struct {
	*psFixture
	steps  []string
	peers  []string
	refuse error // the upsert's answer
}

func (h *holdRecorder) holdUnknown(fabric datatype.FabricIndex, node datatype.NodeID) (release func()) {
	h.steps = append(h.steps, "hold")
	h.peers = append(h.peers, fmt.Sprintf("%d/%d", fabric, node))
	return sync.OnceFunc(func() { h.steps = append(h.steps, "release") }) // idempotent, as the requestor's
}

func (h *holdRecorder) upsert(ctx context.Context, s wrdef.WebRTCSessionStruct) error {
	h.steps = append(h.steps, "upsert")
	if h.refuse != nil {
		return h.refuse
	}
	return h.psFixture.upsert(ctx, s)
}

// newHoldRecorder has the camera answer every offer with session 9, or with
// refusal if there is one.
func newHoldRecorder(refusal error) *holdRecorder {
	h := &holdRecorder{psFixture: newPSFixture()}
	h.svc.ps.requestor = h
	h.respond = func(command string) (any, error) {
		h.steps = append(h.steps, command)
		switch {
		case command == callEndSession:
			return nil, nil //nolint:nilnil // EndSession is answered by a status alone
		case refusal != nil:
			return nil, refusal
		case command == callSolicitOffer:
			return wpdef.SolicitOfferResponse{WebRtcSessionId: 9}, nil
		}
		return wpdef.ProvideOfferResponse{WebRtcSessionId: 9}, nil
	}
	return h
}

func (h *holdRecorder) offer(o offer) error {
	_, err := h.svc.ps.establish(context.Background(), target{datatype.NodeID(psCamera), datatype.EndpointNumber(psEndpoint)}, o, nil)
	return err
}

func (h *holdRecorder) want(t *testing.T, steps ...string) {
	t.Helper()
	if !slices.Equal(h.steps, steps) {
		t.Errorf("steps %v, want %v", h.steps, steps)
	}
}

// reOffer9 is an offer for session 9.
func reOffer9() offer {
	return provideOffer(psOfferRequest(func(r *wpdef.ProvideOfferRequest) { r.WebRtcSessionId = spec.ValueOf[uint16](9) }))
}

// TestSignalHoldParityMatterjsServer is describe("signal hold")
// (WebRtcSessionStreamsTest.ts:903-1029, matterjs-server at 9df552b) and the
// hold's case of describe("establish") (WebRtcProviderSessionsTest.ts:318-329).
func TestSignalHoldParityMatterjsServer(t *testing.T) {
	refused := &interaction.StatusError{Status: contract.StatusInvalidInState}
	t.Run("holds the camera's signals from before a new session's request until the requestor took the session", func(t *testing.T) {
		h := newHoldRecorder(nil)
		if err := h.offer(provideOffer(psOfferRequest(nil))); err != nil {
			t.Fatal(err)
		}
		h.want(t, "hold", callProvideOffer, "upsert", "release")
	})
	t.Run("holds the camera's signals the same way for a SolicitOffer", func(t *testing.T) {
		h := newHoldRecorder(nil)
		if err := h.offer(solicitOffer(wpdef.SolicitOfferRequest{StreamUsage: wpdef.StreamUsageLiveView, VideoStreams: &[]uint16{1}})); err != nil {
			t.Fatal(err)
		}
		h.want(t, "hold", callSolicitOffer, "upsert", "release")
	})
	t.Run("holds the camera's signals for this server's fabric and the camera node while it sends the offer", func(t *testing.T) {
		h := newHoldRecorder(nil)
		if err := h.offer(provideOffer(psOfferRequest(nil))); err != nil {
			t.Fatal(err)
		}
		if want := []string{fmt.Sprintf("%d/%d", psFabric, psCamera)}; !slices.Equal(h.peers, want) {
			t.Errorf("held for %v, want %v", h.peers, want)
		}
	})
	t.Run("releases the hold before ending a session it cannot track", func(t *testing.T) {
		h := newHoldRecorder(nil)
		if err := h.offer(provideOffer(psOfferRequest(func(r *wpdef.ProvideOfferRequest) { r.StreamUsage = nil }))); err == nil {
			t.Fatal("the untrackable session was established")
		}
		h.want(t, "hold", callProvideOffer, "release", callEndSession)
	})
	t.Run("releases the hold before ending a session the requestor did not take", func(t *testing.T) {
		h := newHoldRecorder(nil)
		h.refuse = errors.New("requestor refused")
		if err := h.offer(provideOffer(psOfferRequest(nil))); !errors.Is(err, h.refuse) {
			t.Fatalf("err %v", err)
		}
		h.want(t, "hold", callProvideOffer, "upsert", "release", callEndSession)
	})
	t.Run("releases the hold when the camera refuses the request", func(t *testing.T) {
		h := newHoldRecorder(refused)
		if err := h.offer(provideOffer(psOfferRequest(nil))); !errors.Is(err, refused) {
			t.Fatalf("err %v", err)
		}
		h.want(t, "hold", callProvideOffer, "release")
	})
	t.Run("holds the camera's signals for a re-offer of a session the requestor does not track", func(t *testing.T) {
		h := newHoldRecorder(nil)
		if err := h.offer(reOffer9()); err != nil {
			t.Fatal(err)
		}
		h.want(t, "hold", callProvideOffer, "upsert", "release")
	})
	t.Run("releases the hold when the camera refuses a re-offer of a session the requestor does not track", func(t *testing.T) {
		h := newHoldRecorder(refused)
		if err := h.offer(reOffer9()); !errors.Is(err, refused) {
			t.Fatalf("err %v", err)
		}
		h.want(t, "hold", callProvideOffer, "release")
	})
	t.Run("takes no hold for a re-offer of a session the requestor tracks", func(t *testing.T) {
		h := newHoldRecorder(nil)
		if err := h.offer(provideOffer(psOfferRequest(nil))); err != nil {
			t.Fatal(err)
		}
		h.steps = nil
		if err := h.offer(reOffer9()); err != nil {
			t.Fatal(err)
		}
		// The entry is there already; the reference asks for it to be
		// added if absent.
		h.want(t, callProvideOffer)
	})
	t.Run("an invoke that fails after the arrival releases the hold before the session is ended", func(t *testing.T) {
		h := newHoldRecorder(nil)
		cut := errors.New("the exchange closed")
		h.held = func(any) error { return cut }
		if err := h.offer(provideOffer(psOfferRequest(nil))); !errors.Is(err, cut) {
			t.Fatalf("err %v", err)
		}
		h.want(t, "hold", callProvideOffer, "upsert", "release", callEndSession)
	})
	t.Run("a panic below the request releases the hold", func(t *testing.T) {
		h := newHoldRecorder(nil)
		h.held = func(any) error { panic("test") }
		func() {
			defer func() { _ = recover() }()
			_ = h.offer(provideOffer(psOfferRequest(nil)))
			t.Error("the offer returned")
		}()
		h.want(t, "hold", callProvideOffer, "upsert", "release")
	})
}
