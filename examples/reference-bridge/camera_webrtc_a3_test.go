// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2025 Project CHIP Authors, Apache-2.0.

package main

import (
	"bytes"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/cluster/camera"
	"thingfabric.dev/go-fabric/cluster/spec"
	csdef "thingfabric.dev/go-fabric/cluster/spec/cameraavstreammanagement"
	wpdef "thingfabric.dev/go-fabric/cluster/spec/webrtctransportprovider"
	"thingfabric.dev/go-fabric/contract"
)

// TestCameraSimSolicitOfferCountsStreamsA3: a session SolicitOffer opened
// counts the streams it names, as ProvideOffer's does — a stream the
// solicited session names is refused deallocation (INVALID_IN_STATE)
// while the session lives, and EndSession releases it (issue #596 C;
// chip's HandleSolicitOffer, webrtc-provider-manager.cpp:194 at 043d5633,
// acquires the session's streams at :330).
func TestCameraSimSolicitOfferCountsStreamsA3(t *testing.T) {
	t.Parallel()
	c, _, _ := simCamera(t, cameraOptions{})
	provider := c.camera.WebRtcTransportProvider().Underlying()
	provider.(*camera.Provider).AttachPeerConnector(&simSignals{})
	video, audio := simStreams(t, c)
	v0, a0 := simRefCounts(t, c)

	nv, na := spec.Nullable[uint16]{Value: video}, spec.Nullable[uint16]{Value: audio}
	resp, status := simInvoke(provider, wpdef.CmdSolicitOffer, wpdef.SolicitOfferRequest{
		StreamUsage: wpdef.StreamUsageLiveView, OriginatingEndpointId: 1, VideoStreamId: &nv, AudioStreamId: &na,
	})
	if status != contract.StatusSuccess {
		t.Fatalf("SolicitOffer: %v", status)
	}
	id := resp.(wpdef.SolicitOfferResponse).WebRtcSessionId
	if v, a := simRefCounts(t, c); v != v0+1 || a != a0+1 {
		t.Fatalf("reference counts after SolicitOffer %d/%d, want %d/%d", v, a, v0+1, a0+1)
	}
	avsm := c.camera.CameraAvStreamManagement().Underlying()
	if _, status := simInvoke(avsm, csdef.CmdVideoStreamDeallocate, csdef.VideoStreamDeallocateRequest{VideoStreamId: video}); status != contract.StatusInvalidInState {
		t.Fatalf("VideoStreamDeallocate of a stream a solicited session names: %v, want INVALID_IN_STATE", status)
	}
	if _, status := simInvoke(provider, wpdef.CmdEndSession, wpdef.EndSessionRequest{WebRtcSessionId: id, Reason: uint8(wpdef.WebRTCEndReasonUserHangup)}); status != contract.StatusSuccess {
		t.Fatalf("EndSession: %v", status)
	}
	if v, a := simRefCounts(t, c); v != v0 || a != a0 {
		t.Fatalf("reference counts after EndSession %d/%d, want %d/%d", v, a, v0, a0)
	}
	if _, status := simInvoke(avsm, csdef.CmdVideoStreamDeallocate, csdef.VideoStreamDeallocateRequest{VideoStreamId: video}); status != contract.StatusSuccess {
		t.Fatalf("VideoStreamDeallocate after EndSession: %v", status)
	}
}

// lockedBufferA3 is a log sink the Answer goroutine and the test share.
type lockedBufferA3 struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBufferA3) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBufferA3) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// TestCameraSimAnswerLogsEachStepA3: at Debug the Answer path logs the
// session seen, the attempt and its outcome, in that order, so a run in
// which no Answer reached the requestor says where it stopped (issue
// #596 B step 1).
func TestCameraSimAnswerLogsEachStepA3(t *testing.T) {
	t.Parallel()
	logs := &lockedBufferA3{}
	c, _, _ := simCamera(t, cameraOptions{}, func(c *demoCamera) {
		c.logger = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	})
	c.camera.WebRtcTransportProvider().Underlying().(*camera.Provider).AttachPeerConnector(&simSignals{})
	video, audio := simStreams(t, c)
	simProvideOffer(t, c, video, audio)
	waitFor(t, "the sent line", func() bool { return strings.Contains(logs.String(), "camerasim.answer.sent") })
	out := logs.String()
	at := -1
	for _, msg := range []string{"camerasim.answer.session_seen", "camerasim.answer.attempt", "camerasim.answer.sent"} {
		i := strings.Index(out, msg)
		if i <= at {
			t.Fatalf("%s missing or out of order in\n%s", msg, out)
		}
		at = i
	}
}

// TestCameraSimSolicitOfferSendsOffer: a session SolicitOffer opened gets
// the camera's offer as the Offer command, deferred or not, as the
// camera-app's HandleSolicitOffer creates one (AddAudioTrack to CreateOffer,
// webrtc-provider-manager.cpp:325-339 at 043d5633), with the audio and video
// sections its tracks
// describe (webrtc-transport.h:116-119). TC-WEBRTCP-2.11 waits for it
// (TC_WEBRTCP_2_11.py:149-163).
func TestCameraSimSolicitOfferSendsOffer(t *testing.T) {
	t.Parallel()
	for _, deferred := range []bool{false, true} {
		c, _, _ := simCamera(t, cameraOptions{deferredOffer: deferred})
		provider := c.camera.WebRtcTransportProvider().Underlying()
		sig := &simSignals{}
		provider.(*camera.Provider).AttachPeerConnector(sig)
		video, audio := simStreams(t, c)
		nv, na := spec.Nullable[uint16]{Value: video}, spec.Nullable[uint16]{Value: audio}
		resp, status := simInvoke(provider, wpdef.CmdSolicitOffer, wpdef.SolicitOfferRequest{
			StreamUsage: wpdef.StreamUsageLiveView, OriginatingEndpointId: 1, VideoStreamId: &nv, AudioStreamId: &na,
		})
		if status != contract.StatusSuccess {
			t.Fatalf("deferred %v: SolicitOffer: %v", deferred, status)
		}
		r := resp.(wpdef.SolicitOfferResponse)
		if r.DeferredOffer != deferred {
			t.Fatalf("DeferredOffer %v, want %v", r.DeferredOffer, deferred)
		}
		waitFor(t, "the Offer", func() bool { return len(sig.sentOffers()) == 1 })
		o := sig.sentOffers()[0]
		if o.WebRtcSessionId != r.WebRtcSessionId {
			t.Fatalf("Offer for session %d, want %d", o.WebRtcSessionId, r.WebRtcSessionId)
		}
		for _, line := range []string{"m=audio 9 UDP/TLS/RTP/SAVPF 111", "m=video 9 UDP/TLS/RTP/SAVPF 96", "a=setup:actpass", "a=fingerprint:sha-256 ", "a=ice-ufrag:"} {
			if !strings.Contains(o.Sdp, line) {
				t.Fatalf("offer lacks %q:\n%s", line, o.Sdp)
			}
		}
	}
}
