// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package camera_test

import (
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/cluster/camera"
	"thingfabric.dev/go-fabric/cluster/spec"
	wpdef "thingfabric.dev/go-fabric/cluster/spec/webrtctransportprovider"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

// TestProviderPortStatusError (#356): a ProviderPort's contract.StatusError
// — the facade's way to carry a status, contract/status.go — is the
// command's answer, by value or by pointer, as an im.StatusCodeError is;
// any other error answers FAILURE. A relay that cannot produce an offer of
// its own refuses SolicitOffer with INVALID_IN_STATE.
func TestProviderPortStatusError(t *testing.T) {
	ctx := peer(1, 0x55)
	for _, tc := range []struct {
		name   string
		err    error
		status contract.Status
	}{
		{"host status by value", contract.StatusError{Status: contract.StatusInvalidInState, Message: "the relay takes the client's offer only"}, contract.StatusInvalidInState},
		{"host status by pointer", &contract.StatusError{Status: contract.StatusBusy}, contract.StatusBusy},
		{"IM status", spec.Errorf(contract.StatusResourceExhausted, "no slot"), contract.StatusResourceExhausted},
		{"plain error", errors.New("relay down"), contract.StatusFailure},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, m := newProvider(t, cameraStreams())
			m.err = tc.err
			_, err := p.MatterInvoke(ctx, wpdef.CmdSolicitOffer, solicit(wpdef.StreamUsageLiveView))
			if got := specserver.StatusOf(err); got != tc.status {
				t.Fatalf("SolicitOffer: %v, status %s, want %s", err, got, tc.status)
			}
			u, ep := wpdef.StreamUsageLiveView, datatype.EndpointNumber(1)
			offer := wpdef.ProvideOfferRequest{WebRtcSessionId: spec.NullOf[uint16](), Sdp: "v=0", StreamUsage: &u, OriginatingEndpointId: &ep, VideoStreamId: nnull()}
			_, err = p.MatterInvoke(ctx, wpdef.CmdProvideOffer, offer)
			if got := specserver.StatusOf(err); got != tc.status {
				t.Fatalf("ProvideOffer: %v, status %s, want %s", err, got, tc.status)
			}
			if n := len(p.Sessions()); n != 0 {
				t.Fatalf("%d sessions stored after the port refused", n)
			}
		})
	}
	// camera.ErrPayloadTooLarge is the one name of the value: the node's
	// PeerSession raises it, a camera host recognises it here.
	if camera.ErrPayloadTooLarge == nil || !errors.Is(camera.ErrPayloadTooLarge, camera.ErrPayloadTooLarge) {
		t.Fatal("camera.ErrPayloadTooLarge is not a sentinel")
	}
}
