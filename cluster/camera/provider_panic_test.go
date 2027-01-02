// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package camera_test

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/cluster/camera"
	wpdef "thingfabric.dev/go-fabric/cluster/spec/webrtctransportprovider"
	hostpanic "thingfabric.dev/go-fabric/internal/observe"
)

// panickingProvider is a mockProvider that panics in the named call.
type panickingProvider struct {
	*mockProvider
	in string
}

func (p *panickingProvider) SolicitOffer(ctx context.Context, args wpdef.OfferArgs) (session wpdef.WebRTCSessionStruct, deferred bool, err error) {
	if p.in == "offer" {
		panic("the media stack is broken")
	}
	return p.mockProvider.SolicitOffer(ctx, args)
}

func (p *panickingProvider) EndSession(ctx context.Context, id uint16, reason wpdef.WebRTCEndReasonEnum) error {
	if p.in == "end" {
		panic("the media stack is broken")
	}
	return p.mockProvider.EndSession(ctx, id, reason)
}

// TestAProviderWhosePortPanicsKeepsItsSlots: an offer the port panics over takes no slot
// of the sessions, and a session whose end panics is gone, so the peer opens the next.
func TestAProviderWhosePortPanicsKeepsItsSlots(t *testing.T) {
	t.Parallel()
	port := &panickingProvider{mockProvider: &mockProvider{}}
	p, _ := newProvider(t, cameraStreams(), func(c *camera.ProviderConfig) { c.Port, c.MaxSessions = port, 1 })
	a := peer(1, 0x55)
	port.in = "offer"
	if _, err := solicitNew(a, t, p, 1); !hostpanic.Panicked(err) {
		t.Errorf("the offer answered %v, want the port's panic", err)
	}
	port.in = ""
	opened, err := solicitNew(a, t, p, 1)
	if err != nil {
		t.Fatalf("the next offer: %v, want the slot free", err)
	}
	port.in = "end"
	if _, err := p.MatterInvoke(a, wpdef.CmdEndSession, wpdef.EndSessionRequest{WebRtcSessionId: opened.WebRtcSessionId, Reason: uint8(wpdef.WebRTCEndReasonUserHangup)}); !hostpanic.Panicked(err) {
		t.Errorf("the end answered %v, want the port's panic", err)
	}
	if got := p.Sessions(); len(got) != 0 {
		t.Errorf("sessions %v after the end, want none", got)
	}
	port.in = ""
	if _, err := solicitNew(a, t, p, 1); err != nil {
		t.Errorf("an offer after the end: %v", err)
	}
}
