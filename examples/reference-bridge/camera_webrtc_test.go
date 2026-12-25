// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2025 Project CHIP Authors, Apache-2.0.

package main

import (
	"context"
	"fmt"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/cluster/camera"
	"thingfabric.dev/go-fabric/cluster/spec"
	csdef "thingfabric.dev/go-fabric/cluster/spec/cameraavstreammanagement"
	wpdef "thingfabric.dev/go-fabric/cluster/spec/webrtctransportprovider"
	wrdef "thingfabric.dev/go-fabric/cluster/spec/webrtctransportrequestor"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

// simTHOffer offers what the harness's requestor offers in
// TC-AVSM-2.16/2.17 (connectedhomeip WebRTCClient::CreateOffer,
// src/controller/webrtc/WebRTCClient.cpp:252-262 at 043d5633): a recvonly
// H264 video track, mid "video", payload type 96, and a recvonly opus
// audio track, mid "audio", payload type 111
// (WebRTCClient.cpp:184-250, WebRTCClient.h:28-38), bundled. Written by hand by the rules for an
// initial offer (RFC 8829 §5.2.1), not captured from a run.
const simTHOffer = "v=0\r\n" +
	"o=- 2890844526 1 IN IP4 0.0.0.0\r\n" +
	"s=-\r\n" +
	"t=0 0\r\n" +
	"a=ice-options:trickle ice2\r\n" +
	"a=group:BUNDLE video audio\r\n" +
	"m=video 54321 UDP/TLS/RTP/SAVPF 96\r\n" +
	"c=IN IP4 192.0.2.10\r\n" +
	"a=mid:video\r\n" +
	"a=recvonly\r\n" +
	"a=rtpmap:96 H264/90000\r\n" +
	"a=rtcp-fb:96 nack pli\r\n" +
	simTHTransport +
	"a=candidate:1 1 UDP 2122317823 192.0.2.10 54321 typ host\r\n" +
	"a=end-of-candidates\r\n" +
	"m=audio 54321 UDP/TLS/RTP/SAVPF 111\r\n" +
	"c=IN IP4 192.0.2.10\r\n" +
	"a=mid:audio\r\n" +
	"a=recvonly\r\n" +
	"a=rtpmap:111 opus/48000/2\r\n" +
	simTHTransport

// simTHTransport is the offerer's transport, the same in both sections.
const simTHTransport = "a=ice-ufrag:Xk3d\r\n" +
	"a=ice-pwd:Fq0t9cVb8aZr6Lw2Hn5Yp1Ue\r\n" +
	"a=fingerprint:sha-256 0F:4E:2B:7C:11:9A:5D:3E:88:21:C4:6B:7F:10:2E:93:A5:5C:61:0D:E2:38:9B:47:16:F0:AA:3C:72:85:D9:04\r\n" +
	"a=setup:actpass\r\n" +
	"a=rtcp-mux\r\n"

// simSDP is a session description read line by line.
type simSDP struct {
	session  []string
	sections []simSection
}

type simSection struct {
	kind, port, proto string
	formats           []string
	lines             []string // after the m= line
}

// attr is the value of the section's attribute called name.
func (s simSection) attr(name string) (string, bool) {
	for _, l := range s.lines {
		if key, value, _ := strings.Cut(l, ":"); key == "a="+name {
			return value, true
		}
	}
	return "", false
}

func (s simSection) mid() string { v, _ := s.attr("mid"); return v }

func (s simSection) direction() string {
	for _, d := range []string{"sendonly", "recvonly", "inactive"} {
		if _, ok := s.attr(d); ok {
			return d
		}
	}
	return "sendrecv"
}

// simReadSDP reads a description and holds it to the rules every one
// follows, whatever order its attributes stand in: lines of type=value
// that end in CRLF (RFC 8866 §5), the session part v, o, s, t, its
// attributes, then the sections, each with its c= line next (RFC 8829
// §5.2.1).
func simReadSDP(t *testing.T, sdp string) simSDP {
	t.Helper()
	var out simSDP
	body, ok := strings.CutSuffix(sdp, "\r\n")
	if !ok {
		t.Errorf("the description does not end in CRLF: %q", sdp)
	}
	for i, line := range strings.Split(body, "\r\n") {
		if len(line) < 2 || line[1] != '=' || strings.ContainsAny(line, "\r\n") {
			t.Errorf("line %d %q is not type=value", i+1, line)
			continue
		}
		if i < 4 && line[0] != "vost"[i] {
			t.Errorf("line %d %q, want %c=", i+1, line, "vost"[i])
		}
		if line[0] == 'm' {
			f := strings.Fields(line[2:])
			if len(f) < 4 {
				t.Fatalf("m-line %q: no protocol or format", line)
			}
			out.sections = append(out.sections, simSection{kind: f[0], port: f[1], proto: f[2], formats: f[3:]})
			continue
		}
		if n := len(out.sections); n > 0 {
			if len(out.sections[n-1].lines) == 0 && line[0] != 'c' {
				t.Errorf("%q follows the m= line, want c=", line)
			}
			out.sections[n-1].lines = append(out.sections[n-1].lines, line)
			continue
		}
		out.session = append(out.session, line)
	}
	return out
}

// bundled reports whether the section called mid shares the transport of
// the first section of its bundle.
func (s simSDP) bundled(mid string) bool {
	for _, l := range s.session {
		if mids, ok := strings.CutPrefix(l, "a=group:BUNDLE "); ok && slices.Index(strings.Fields(mids), mid) > 0 {
			return true
		}
	}
	return false
}

// simCheckTransport holds a section's transport to its RFCs: ICE
// credentials of 4 and 22 characters at least (RFC 8839 §5.4), a SHA-256
// fingerprint in pairs of upper-case hex digits (RFC 8122 §5) and the DTLS
// role (RFC 8842 §5.2, §5.3). A section bundled into another has none
// (RFC 9143 §7.1.3).
func simCheckTransport(t *testing.T, s simSection, bundled bool, role string) {
	t.Helper()
	ufrag, hasUfrag := s.attr("ice-ufrag")
	pwd, hasPwd := s.attr("ice-pwd")
	fingerprint, hasFingerprint := s.attr("fingerprint")
	setup, hasSetup := s.attr("setup")
	if bundled {
		if hasUfrag || hasPwd || hasFingerprint || hasSetup {
			t.Errorf("section %q is bundled into another and has a transport of its own: %q", s.mid(), s.lines)
		}
		return
	}
	iceChars := regexp.MustCompile(`^[A-Za-z0-9+/]+$`)
	if len(ufrag) < 4 || !iceChars.MatchString(ufrag) || len(pwd) < 22 || !iceChars.MatchString(pwd) {
		t.Errorf("section %q: ice-ufrag %q, ice-pwd %q", s.mid(), ufrag, pwd)
	}
	if !regexp.MustCompile(`^sha-256 [0-9A-F]{2}(:[0-9A-F]{2}){31}$`).MatchString(fingerprint) {
		t.Errorf("section %q: fingerprint %q", s.mid(), fingerprint)
	}
	if setup != role {
		t.Errorf("section %q: setup %q, want %q", s.mid(), setup, role)
	}
}

// simCheckAnswer holds an answer to the offer/answer rules (RFC 3264 §6,
// RFC 8829 §5.3.1), and to what the harness looks for before it hands the
// answer to its peer connection (ValidateSdpFields, WebRTCClient.cpp:72-82
// at 043d5633): an answer without one of these is dropped without an error.
func simCheckAnswer(t *testing.T, offer, answer string) {
	t.Helper()
	for _, s := range []string{"v=", "o=", "s=", "c=", "t=", "m=", "a=ice-ufrag:", "a=ice-pwd:", "a=fingerprint:"} {
		if !strings.Contains(answer, s) {
			t.Errorf("answer has no %q (chip ValidateSdpFields)", s)
		}
	}
	offered, answered := simReadSDP(t, offer), simReadSDP(t, answer)
	if len(answered.sections) != len(offered.sections) {
		t.Fatalf("answer has %d media sections, the offer %d", len(answered.sections), len(offered.sections))
	}
	opposite := map[string]string{"recvonly": "sendonly", "sendonly": "recvonly", "sendrecv": "sendrecv", "inactive": "inactive"}
	for i, a := range answered.sections {
		o := offered.sections[i]
		if a.kind != o.kind || a.proto != o.proto {
			t.Errorf("section %d: %s %s, offered %s %s", i, a.kind, a.proto, o.kind, o.proto)
		}
		_, named := a.attr("mid")
		if _, want := o.attr("mid"); named != want || a.mid() != o.mid() {
			t.Errorf("section %d: mid %q, offered %q", i, a.mid(), o.mid())
		}
		if a.port == "0" {
			t.Errorf("section %d is rejected", i)
		}
		if got, want := a.direction(), opposite[o.direction()]; got != want {
			t.Errorf("section %d direction %q, want %q", i, got, want)
		}
		for _, f := range a.formats {
			if !slices.Contains(o.formats, f) {
				t.Errorf("section %d: format %s, offered %v", i, f, o.formats)
			}
			// Every attribute of the format is as offered.
			for _, l := range a.lines {
				if (strings.HasPrefix(l, "a=rtpmap:") || strings.HasPrefix(l, "a=fmtp:"+f+" ")) && !slices.Contains(o.lines, l) {
					t.Errorf("section %d: %q is not offered", i, l)
				}
			}
		}
		simCheckTransport(t, a, offered.bundled(a.mid()), "active")
	}
	if answered.bundled("audio") != offered.bundled("audio") || strings.Contains(answer, "group:BUNDLE") != strings.Contains(offer, "group:BUNDLE") {
		t.Errorf("the answer's bundles are not the offer's:\n%s", answer)
	}
}

// simSignals is a PeerConnector that records the Answer and End commands
// the provider sends the requestor.
type simSignals struct {
	mu      sync.Mutex
	answers []wrdef.AnswerRequest
	offers  []wrdef.OfferRequest
	ends    []wrdef.EndRequest
}

func (s *simSignals) ConnectPeer(context.Context, datatype.FabricIndex, datatype.NodeID) (camera.PeerSession, error) {
	return s, nil
}

func (s *simSignals) Invoke(_ context.Context, _ datatype.EndpointNumber, _ datatype.ClusterID, command datatype.CommandID, fields spec.Encodable) (*spec.Node, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch req := fields.(type) {
	case wrdef.AnswerRequest:
		if command == wrdef.CmdAnswer {
			s.answers = append(s.answers, req)
		}
	case wrdef.OfferRequest:
		if command == wrdef.CmdOffer {
			s.offers = append(s.offers, req)
		}
	case wrdef.EndRequest:
		if command == wrdef.CmdEnd {
			s.ends = append(s.ends, req)
		}
	}
	return nil, nil
}

func (s *simSignals) sentOffers() []wrdef.OfferRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.offers)
}

func (s *simSignals) sent() ([]wrdef.AnswerRequest, []wrdef.EndRequest) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.answers), slices.Clone(s.ends)
}

// simStreams allocates one video and one audio stream, as TC-AVSM-2.16/
// 2.17's preconditions do (precondition_one_allocated_video_stream,
// precondition_one_allocated_audio_stream).
func simStreams(t *testing.T, c *demoCamera) (video, audio uint16) {
	t.Helper()
	avsm := c.camera.CameraAvStreamManagement().Underlying()
	resp, status := simInvoke(avsm, csdef.CmdVideoStreamAllocate, simVideoRequest())
	if status != contract.StatusSuccess {
		t.Fatalf("VideoStreamAllocate: %v", status)
	}
	video = resp.(csdef.VideoStreamAllocateResponse).VideoStreamId
	mono := csdef.AudioStreamAllocateRequest{StreamUsage: csdef.StreamUsageLiveView, AudioCodec: csdef.AudioCodecOpus, ChannelCount: 1, SampleRate: 48000, BitRate: 20000, BitDepth: 24}
	resp, status = simInvoke(avsm, csdef.CmdAudioStreamAllocate, mono)
	if status != contract.StatusSuccess {
		t.Fatalf("AudioStreamAllocate: %v", status)
	}
	return video, resp.(csdef.AudioStreamAllocateResponse).AudioStreamId
}

// simRefCounts reads the reference counts of the camera's one allocated
// video and audio stream.
func simRefCounts(t *testing.T, c *demoCamera) (video, audio uint8) {
	t.Helper()
	st := c.camera.CameraAvStreamManagement().Get(t.Context())
	if len(st.AllocatedVideoStreams) != 1 || len(st.AllocatedAudioStreams) != 1 {
		t.Fatalf("allocated streams %d video, %d audio; want 1 and 1", len(st.AllocatedVideoStreams), len(st.AllocatedAudioStreams))
	}
	return st.AllocatedVideoStreams[0].ReferenceCount, st.AllocatedAudioStreams[0].ReferenceCount
}

// simProvideOffer sends TC-AVSM-2.17 step 6's ProvideOffer
// (TC_AVSM_2_17.py:269-283 at 043d5633) and returns the session id.
func simProvideOffer(t *testing.T, c *demoCamera, video, audio uint16) uint16 {
	t.Helper()
	usage, origin := wpdef.StreamUsageLiveView, datatype.EndpointNumber(1)
	nv, na := spec.Nullable[uint16]{Value: video}, spec.Nullable[uint16]{Value: audio}
	resp, status := simInvoke(c.camera.WebRtcTransportProvider().Underlying(), wpdef.CmdProvideOffer, wpdef.ProvideOfferRequest{
		WebRtcSessionId: spec.NullOf[uint16](), Sdp: simTHOffer, StreamUsage: &usage, OriginatingEndpointId: &origin,
		VideoStreamId: &nv, AudioStreamId: &na,
	})
	if status != contract.StatusSuccess {
		t.Fatalf("ProvideOffer: %v", status)
	}
	return resp.(wpdef.ProvideOfferResponse).WebRtcSessionId
}

// TestCameraSimAnswersOfferAndEndsOnPrivacy: TC-AVSM-2.17 against the
// simulation. After ProvideOffer the camera sends the requestor an Answer
// for the session (step 7) whose SDP set_remote_answer accepts, the
// session counts its streams (steps 9-10), and SoftLivestreamPrivacyMode
// turned on ends it with End reason PrivacyMode, 11 (steps 11-12,
// TC_AVSM_2_17.py:322-332), out of CurrentSessions and its streams
// released (steps 13-15). Mirrors chip's camera-app
// (webrtc-provider-manager.cpp:598-608, :1176-1205, :1267-1299 at
// 043d5633).
func TestCameraSimAnswersOfferAndEndsOnPrivacy(t *testing.T) {
	t.Parallel()
	c, _, _ := simCamera(t, cameraOptions{})
	provider := c.camera.WebRtcTransportProvider().Underlying().(*camera.Provider)
	signals := &simSignals{}
	provider.AttachPeerConnector(signals)
	video, audio := simStreams(t, c)
	v0, a0 := simRefCounts(t, c)

	id := simProvideOffer(t, c, video, audio)
	waitFor(t, "the Answer", func() bool { a, _ := signals.sent(); return len(a) > 0 })
	answers, _ := signals.sent()
	if len(answers) != 1 || answers[0].WebRtcSessionId != id {
		t.Fatalf("Answer commands %+v, want one for session %d", answers, id)
	}
	simCheckAnswer(t, simTHOffer, answers[0].Sdp)
	if v, a := simRefCounts(t, c); v != v0+1 || a != a0+1 {
		t.Fatalf("reference counts after ProvideOffer %d/%d, want %d/%d", v, a, v0+1, a0+1)
	}

	avsm := c.camera.CameraAvStreamManagement().Underlying()
	ctx := contract.WithOrigin(simPeer(), contract.OriginControllerWrite)
	if _, err := avsm.MatterWrite(ctx, csdef.AttrSoftLivestreamPrivacyModeEnabled, true); err != nil {
		t.Fatalf("write SoftLivestreamPrivacyModeEnabled: %v", err)
	}
	waitFor(t, "the End", func() bool { _, e := signals.sent(); return len(e) > 0 })
	_, ends := signals.sent()
	if len(ends) != 1 || ends[0].WebRtcSessionId != id || ends[0].Reason != uint8(wrdef.WebRTCEndReasonPrivacyMode) {
		t.Fatalf("End commands %+v, want one for session %d with PrivacyMode", ends, id)
	}
	waitFor(t, "CurrentSessions empty", func() bool { return len(provider.Sessions()) == 0 })
	if v, a := simRefCounts(t, c); v != v0 || a != a0 {
		t.Fatalf("reference counts after End %d/%d, want %d/%d", v, a, v0, a0)
	}
}

// TestCameraSimEndSessionReleasesStreams: TC-AVSM-2.16 steps 5-13 — the
// session's streams are counted and cannot be deallocated (INVALID_IN_STATE)
// until EndSession releases them (chip HandleEndSession → CleanupSession →
// ReleaseAudioVideoStreams, webrtc-provider-manager.cpp:725-735, :1142).
func TestCameraSimEndSessionReleasesStreams(t *testing.T) {
	t.Parallel()
	c, _, _ := simCamera(t, cameraOptions{})
	c.camera.WebRtcTransportProvider().Underlying().(*camera.Provider).AttachPeerConnector(&simSignals{})
	video, audio := simStreams(t, c)
	v0, a0 := simRefCounts(t, c)
	id := simProvideOffer(t, c, video, audio)
	if v, a := simRefCounts(t, c); v != v0+1 || a != a0+1 {
		t.Fatalf("reference counts after ProvideOffer %d/%d, want %d/%d", v, a, v0+1, a0+1)
	}
	avsm := c.camera.CameraAvStreamManagement().Underlying()
	if _, status := simInvoke(avsm, csdef.CmdVideoStreamDeallocate, csdef.VideoStreamDeallocateRequest{VideoStreamId: video}); status != contract.StatusInvalidInState {
		t.Fatalf("VideoStreamDeallocate of a stream in use: %v, want INVALID_IN_STATE", status)
	}
	provider := c.camera.WebRtcTransportProvider().Underlying()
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

// simLocal is the camera of the description tests.
func simLocal(t *testing.T, c *demoCamera) camLocal {
	t.Helper()
	fp, err := c.dtlsFingerprint()
	if err != nil {
		t.Fatal(err)
	}
	if again, _ := c.dtlsFingerprint(); again != fp {
		t.Fatalf("the camera's fingerprint changed: %s, then %s", fp, again)
	}
	return c.sessionSignal(1).local(fp)
}

// TestCameraSimAnswerSDP: the answer against the rules of an answer
// (simCheckAnswer) for the harness's offer, for one that names neither a
// mid nor a bundle and lists another codec before the camera's, and for a
// data channel; an offer without a media section, or with an m= line short
// of a format, is not answered.
func TestCameraSimAnswerSDP(t *testing.T) {
	t.Parallel()
	c, _, _ := simCamera(t, cameraOptions{})
	local := simLocal(t, c)
	answer, err := camAnswerSDP(simTHOffer, local)
	if err != nil {
		t.Fatal(err)
	}
	simCheckAnswer(t, simTHOffer, answer)
	for i, want := range []struct{ kind, format, rtpmap string }{{"video", "96", "96 H264/90000"}, {"audio", "111", "111 opus/48000/2"}} {
		s := simReadSDP(t, answer).sections[i]
		if rtpmap, _ := s.attr("rtpmap"); s.kind != want.kind || !slices.Equal(s.formats, []string{want.format}) || rtpmap != want.rtpmap {
			t.Errorf("section %d is %s %v, rtpmap %q; want %+v", i, s.kind, s.formats, rtpmap, want)
		}
	}

	const session = "v=0\r\no=- 1 0 IN IP4 127.0.0.1\r\ns=-\r\nt=0 0\r\n"
	other := session + "m=video 9 UDP/TLS/RTP/SAVPF 97 102\r\nc=IN IP4 0.0.0.0\r\na=sendrecv\r\n" +
		"a=rtpmap:97 VP8/90000\r\na=rtpmap:102 h264/90000\r\na=fmtp:97 max-fr=30\r\na=fmtp:102 packetization-mode=1\r\n"
	answer, err = camAnswerSDP(other, local)
	if err != nil {
		t.Fatal(err)
	}
	simCheckAnswer(t, other, answer)
	s := simReadSDP(t, answer).sections[0]
	if fmtp, _ := s.attr("fmtp"); !slices.Equal(s.formats, []string{"102"}) || fmtp != "102 packetization-mode=1" {
		t.Errorf("H264 offered second is not the answered format:\n%s", answer)
	}

	data := session + "m=application 9 UDP/DTLS/SCTP webrtc-datachannel\r\nc=IN IP4 0.0.0.0\r\na=mid:data\r\na=sctp-port:5000\r\n"
	answer, err = camAnswerSDP(data, local)
	if err != nil {
		t.Fatal(err)
	}
	simCheckAnswer(t, data, answer)
	if port, _ := simReadSDP(t, answer).sections[0].attr("sctp-port"); port == "" {
		t.Errorf("the data channel's answer names no SCTP port:\n%s", answer)
	}

	for _, offer := range []string{"v=0", session + "m=video 9 UDP/TLS/RTP/SAVPF\r\n"} {
		if _, err := camAnswerSDP(offer, local); err == nil {
			t.Errorf("%q was answered", offer)
		}
	}
}

// TestCameraSimOfferSDP: the camera's own offer describes opus audio in
// both directions and H264 video to the requestor, bundled, each with the
// whole transport and the offerer's role.
func TestCameraSimOfferSDP(t *testing.T) {
	t.Parallel()
	c, _, _ := simCamera(t, cameraOptions{})
	offer := simReadSDP(t, camOfferSDP(simLocal(t, c)))
	if len(offer.sections) != 2 || !offer.bundled("video") || offer.bundled("audio") {
		t.Fatalf("offer %+v, want audio and video in one bundle", offer)
	}
	for i, want := range []struct{ kind, direction, codec string }{{"audio", "sendrecv", "opus/48000/2"}, {"video", "sendonly", "H264/90000"}} {
		s := offer.sections[i]
		if rtpmap, _ := s.attr("rtpmap"); s.kind != want.kind || s.mid() != want.kind || s.direction() != want.direction || rtpmap != s.formats[0]+" "+want.codec {
			t.Errorf("section %d is %+v, want %+v", i, s, want)
		}
		simCheckTransport(t, s, false, "actpass")
	}
}

// simNotFound is a requestor that answers every Answer NOT_FOUND, as
// connectedhomeip's requestor does for a session it does not know
// (WebRTCTransportRequestorCluster.cpp:214-215 at 043d5633), and counts
// them.
type simNotFound struct {
	mu      sync.Mutex
	answers int
}

func (s *simNotFound) ConnectPeer(context.Context, datatype.FabricIndex, datatype.NodeID) (camera.PeerSession, error) {
	return s, nil
}

func (s *simNotFound) Invoke(_ context.Context, _ datatype.EndpointNumber, _ datatype.ClusterID, command datatype.CommandID, _ spec.Encodable) (*spec.Node, error) {
	if command != wrdef.CmdAnswer {
		return nil, nil
	}
	s.mu.Lock()
	s.answers++
	s.mu.Unlock()
	return nil, spec.Errorf(contract.StatusNotFound, "no such session")
}

func (s *simNotFound) sent() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.answers
}

// TestCameraSimAnswerReusesICECredentials: a re-offer's answer carries
// the session's first ice-ufrag, ice-pwd and fingerprint — another pair
// asks for an ICE restart (RFC 8839 §4.4.1.1.1), which the harness's peer
// connection refuses — and its session id with a higher version (RFC 8866
// §5.2).
func TestCameraSimAnswerReusesICECredentials(t *testing.T) {
	t.Parallel()
	c, _, _ := simCamera(t, cameraOptions{})
	signals := &simSignals{}
	c.camera.WebRtcTransportProvider().Underlying().(*camera.Provider).AttachPeerConnector(signals)
	video, audio := simStreams(t, c)
	id := simProvideOffer(t, c, video, audio)
	waitFor(t, "the first Answer", func() bool { a, _ := signals.sent(); return len(a) == 1 })

	usage, origin := wpdef.StreamUsageLiveView, datatype.EndpointNumber(1)
	nv, na := spec.Nullable[uint16]{Value: video}, spec.Nullable[uint16]{Value: audio}
	if _, status := simInvoke(c.camera.WebRtcTransportProvider().Underlying(), wpdef.CmdProvideOffer, wpdef.ProvideOfferRequest{
		WebRtcSessionId: spec.Nullable[uint16]{Value: id}, Sdp: simTHOffer, StreamUsage: &usage, OriginatingEndpointId: &origin,
		VideoStreamId: &nv, AudioStreamId: &na,
	}); status != contract.StatusSuccess {
		t.Fatalf("the re-offer: %v", status)
	}
	waitFor(t, "the second Answer", func() bool { a, _ := signals.sent(); return len(a) == 2 })
	answers, _ := signals.sent()
	attrs := func(sdp string) []string {
		var out []string
		for line := range strings.SplitSeq(sdp, "\r\n") {
			if strings.HasPrefix(line, "a=ice-ufrag:") || strings.HasPrefix(line, "a=ice-pwd:") || strings.HasPrefix(line, "a=fingerprint:") {
				out = append(out, line)
			}
		}
		return out
	}
	if first, second := attrs(answers[0].Sdp), attrs(answers[1].Sdp); !slices.Equal(first, second) {
		t.Fatalf("the re-offer's answer changed the ICE credentials:\n%v\n%v", first, second)
	}
	sdpOrigin := func(sdp string) (id, version uint64) {
		if _, err := fmt.Sscanf(simReadSDP(t, sdp).session[1], "o=- %d %d IN IP4 0.0.0.0", &id, &version); err != nil {
			t.Fatal(err)
		}
		return id, version
	}
	id1, version1 := sdpOrigin(answers[0].Sdp)
	if id2, version2 := sdpOrigin(answers[1].Sdp); id2 != id1 || version2 <= version1 {
		t.Fatalf("the re-offer's answer has session %d version %d after %d version %d", id2, version2, id1, version1)
	}
}

// TestCameraSimAnswerRetryIsBounded: a requestor that keeps answering
// NOT_FOUND gets camAnswerAttempts Answer commands, one per retry interval
// of the camera's clock, and no more.
func TestCameraSimAnswerRetryIsBounded(t *testing.T) {
	t.Parallel()
	c, fake, _ := simCamera(t, cameraOptions{})
	rec := &simNotFound{}
	c.camera.WebRtcTransportProvider().Underlying().(*camera.Provider).AttachPeerConnector(rec)
	video, audio := simStreams(t, c)
	base := fake.Pending()
	simProvideOffer(t, c, video, audio)
	for n := 1; n <= camAnswerAttempts; n++ {
		waitFor(t, "Answer "+strconv.Itoa(n), func() bool { return rec.sent() >= n })
		if n < camAnswerAttempts {
			waitFor(t, "the retry timer", func() bool { return fake.Pending() > base })
			fake.Advance(camAnswerRetry)
		}
	}
	waitFor(t, "the retry loop's end", func() bool { return fake.Pending() == base })
	fake.Advance(time.Hour)
	for range 64 {
		runtime.Gosched()
	}
	if got := rec.sent(); got != camAnswerAttempts {
		t.Fatalf("Answer commands %d, want %d", got, camAnswerAttempts)
	}
}

// TestCameraSimAnswerStopsAtEnd: the session's end stops the Answer's
// retries — no Answer for an ended session.
func TestCameraSimAnswerStopsAtEnd(t *testing.T) {
	t.Parallel()
	c, fake, _ := simCamera(t, cameraOptions{})
	rec := &simNotFound{}
	c.camera.WebRtcTransportProvider().Underlying().(*camera.Provider).AttachPeerConnector(rec)
	video, audio := simStreams(t, c)
	base := fake.Pending()
	id := simProvideOffer(t, c, video, audio)
	waitFor(t, "the first Answer", func() bool { return rec.sent() >= 1 })
	waitFor(t, "the retry timer", func() bool { return fake.Pending() > base })
	if _, status := simInvoke(c.camera.WebRtcTransportProvider().Underlying(), wpdef.CmdEndSession,
		wpdef.EndSessionRequest{WebRtcSessionId: id, Reason: uint8(wpdef.WebRTCEndReasonUserHangup)}); status != contract.StatusSuccess {
		t.Fatalf("EndSession: %v", status)
	}
	waitFor(t, "the retry loop's end", func() bool { return fake.Pending() == base })
	fake.Advance(time.Hour)
	for range 64 {
		runtime.Gosched()
	}
	if got := rec.sent(); got != 1 {
		t.Fatalf("Answer commands after the session ended: %d, want 1", got)
	}
}
