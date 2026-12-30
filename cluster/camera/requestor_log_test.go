// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package camera_test

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/cluster/camera"
	"thingfabric.dev/go-fabric/cluster/spec"
	wrdef "thingfabric.dev/go-fabric/cluster/spec/webrtctransportrequestor"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// requestorLog is a requestor and what it logs, from debug on; the default
// logger's lines are not in it.
func requestorLog(t *testing.T) (*camera.Requestor, *bytes.Buffer) {
	t.Helper()
	log := &bytes.Buffer{}
	r, err := camera.NewRequestor(camera.RequestorConfig{
		Version: versiontest.Profile(),
		Logger:  slog.New(slog.NewTextHandler(log, &slog.HandlerOptions{Level: slog.LevelDebug})).With(slog.Int("endpoint", 3)),
	})
	if err != nil {
		t.Fatal(err)
	}
	return r, log
}

// sessionLines are the lines of log without their time.
func sessionLines(log *bytes.Buffer) (lines []string) {
	for l := range strings.Lines(log.String()) {
		_, after, _ := strings.Cut(strings.TrimSuffix(l, "\n"), " ")
		lines = append(lines, after)
	}
	return lines
}

// TestRequestorSessionIsLogged: a session leaves one line when CurrentSessions
// takes it and one when it goes, with the same id and endpoints; what happens
// between them, storing it again included, leaves none. No line has an SDP or
// an ICE candidate.
func TestRequestorSessionIsLogged(t *testing.T) {
	t.Parallel()
	const secret = "marker-sdp"
	r, log := requestorLog(t)
	session := wrdef.WebRTCSessionStruct{Id: 7, PeerNodeId: 0x55, PeerEndpointId: 4, FabricIndex: 2, VideoStreams: &[]uint16{1}}
	upsert(t, r, session, session)
	ctx := peer(2, 0x55)
	for _, c := range []struct {
		cmd    string
		invoke func() error
	}{
		{"offer", func() error {
			_, err := r.MatterInvoke(ctx, wrdef.CmdOffer, wrdef.OfferRequest{WebRtcSessionId: 7, Sdp: secret})
			return err
		}},
		{"answer", func() error {
			_, err := r.MatterInvoke(ctx, wrdef.CmdAnswer, wrdef.AnswerRequest{WebRtcSessionId: 7, Sdp: secret})
			return err
		}},
		{"candidates", func() error {
			_, err := r.MatterInvoke(ctx, wrdef.CmdIceCandidates, wrdef.IceCandidatesRequest{
				WebRtcSessionId: 7, IceCandidates: []wrdef.ICECandidateStruct{{Candidate: secret, SdpMid: spec.ValueOf("0"), SdpmLineIndex: spec.ValueOf[uint16](0)}},
			})
			return err
		}},
		{"end", func() error {
			_, err := r.MatterInvoke(ctx, wrdef.CmdEnd, wrdef.EndRequest{WebRtcSessionId: 7, Reason: userHangup})
			return err
		}},
	} {
		if err := c.invoke(); err != nil {
			t.Fatalf("%s: %v", c.cmd, err)
		}
	}
	const at = " endpoint=3 webrtc_session_id=7 fabric_index=2 node_id=85 peer_endpoint=4"
	want := []string{"level=DEBUG msg=camera.requestor.session_added" + at, "level=DEBUG msg=camera.requestor.session_removed" + at}
	if got := sessionLines(log); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("lines %q, want %q", got, want)
	}
	if strings.Contains(log.String(), secret) {
		t.Error("an SDP or an ICE candidate is in the log")
	}
}

// TestRequestorRemovalsAreLogged: a removal by the host and by the fabric's
// end are logged as a peer's End is; a change that holds nothing is not.
func TestRequestorRemovalsAreLogged(t *testing.T) {
	t.Parallel()
	r, log := requestorLog(t)
	one := wrdef.WebRTCSessionStruct{Id: 1, PeerNodeId: 0x55, FabricIndex: 1, VideoStreams: &[]uint16{1}}
	two := wrdef.WebRTCSessionStruct{Id: 2, PeerNodeId: 0x55, FabricIndex: 2, VideoStreams: &[]uint16{1}}
	upsert(t, r, one, two)
	log.Reset()
	r.RemoveSession(context.Background(), wrdef.KeyOf(one))
	r.RemoveSession(context.Background(), wrdef.KeyOf(one)) // it is gone
	if err := r.MatterDropFabric(context.Background(), 2); err != nil {
		t.Fatal(err)
	}
	if err := r.UpsertSession(context.Background(), wrdef.WebRTCSessionStruct{Id: 3, PeerNodeId: 0x55, FabricIndex: 1, VideoStreams: &[]uint16{}}); err == nil {
		t.Fatal("a session with an empty stream list was stored")
	}
	want := []string{
		"level=DEBUG msg=camera.requestor.session_removed endpoint=3 webrtc_session_id=1 fabric_index=1 node_id=85 peer_endpoint=0",
		"level=DEBUG msg=camera.requestor.session_removed endpoint=3 webrtc_session_id=2 fabric_index=2 node_id=85 peer_endpoint=0",
	}
	if got := sessionLines(log); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("lines %q, want %q", got, want)
	}
}
