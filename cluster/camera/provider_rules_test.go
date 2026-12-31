// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2025 Project CHIP Authors, Apache-2.0.

// WebRtcTransportProvider handler rules: chip's own handler tests
// cover the re-offer, the stored stream lists and a fabric's removal only, so
// each case here is the parity proof of the connectedhomeip line it cites
// (WebRTCTransportProviderCluster.cpp at 043d5633; the stream answers are
// the camera app's, camera-av-stream-manager.cpp).
package camera_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/cluster/camera"
	"thingfabric.dev/go-fabric/cluster/spec"
	csdef "thingfabric.dev/go-fabric/cluster/spec/cameraavstreammanagement"
	wpdef "thingfabric.dev/go-fabric/cluster/spec/webrtctransportprovider"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// fakeStreams is a StreamSource.
type fakeStreams struct {
	videos                  []csdef.VideoStreamStruct
	audios                  []csdef.AudioStreamStruct
	priorities, supported   []csdef.StreamUsageEnum
	hard, softRec, softLive bool
}

func (f *fakeStreams) VideoStreams() []csdef.VideoStreamStruct        { return f.videos }
func (f *fakeStreams) AudioStreams() []csdef.AudioStreamStruct        { return f.audios }
func (f *fakeStreams) StreamUsagePriorities() []csdef.StreamUsageEnum { return f.priorities }
func (f *fakeStreams) SupportedStreamUsages() []csdef.StreamUsageEnum { return f.supported }
func (f *fakeStreams) PrivacyModes() (hard, rec, live bool)           { return f.hard, f.softRec, f.softLive }

const (
	liveView  = csdef.StreamUsageLiveView
	recording = csdef.StreamUsageRecording
)

// cameraStreams: video 1 (LiveView) and 2 (Recording), audio 3 (LiveView).
func cameraStreams() *fakeStreams {
	return &fakeStreams{
		videos:     []csdef.VideoStreamStruct{{VideoStreamId: 1, StreamUsage: liveView, KeyFrameInterval: 1000}, {VideoStreamId: 2, StreamUsage: recording, KeyFrameInterval: 1000}},
		audios:     []csdef.AudioStreamStruct{{AudioStreamId: 3, StreamUsage: liveView}},
		priorities: []csdef.StreamUsageEnum{liveView, recording},
		supported:  []csdef.StreamUsageEnum{liveView, recording},
	}
}

func nv(v uint16) *spec.Nullable[uint16] { x := spec.ValueOf(v); return &x }
func nnull() *spec.Nullable[uint16]      { x := spec.NullOf[uint16](); return &x }

func solicit(usage wpdef.StreamUsageEnum, edit ...func(*wpdef.SolicitOfferRequest)) wpdef.SolicitOfferRequest {
	r := wpdef.SolicitOfferRequest{StreamUsage: usage, OriginatingEndpointId: 1, VideoStreamId: nnull()}
	for _, e := range edit {
		e(&r)
	}
	return r
}

func TestProviderConfig(t *testing.T) {
	if _, err := camera.NewProvider(camera.ProviderConfig{Version: versiontest.Profile()}); !errors.Is(err, camera.ErrNoProviderPort) {
		t.Fatal(err)
	}
	// A negative session bound is a construction error (issue #590); 0 is
	// no bound.
	for _, cfg := range []camera.ProviderConfig{{Version: versiontest.Profile(), Port: &mockProvider{}, MaxSessions: -1}, {Version: versiontest.Profile(), Port: &mockProvider{}, MaxSessionsPerFabric: -1}} {
		if _, err := camera.NewProvider(cfg); !errors.Is(err, camera.ErrNegativeMaxSessions) {
			t.Fatalf("%+v: %v, want ErrNegativeMaxSessions", cfg, err)
		}
	}
}

// TestSolicitOfferRules holds chip's HandleSolicitOffer
// (WebRTCTransportProviderCluster.cpp:660-905 at 043d5633) with
// ICEServersFollowsSpecConstraints (:132-208), CheckPrivacyModes (:464-509),
// ValidateStreamID and ValidateStreams (:561-656).
func TestSolicitOfferRules(t *testing.T) {
	ctx := peer(1, 0x55)
	usage := wpdef.StreamUsageLiveView
	urls := func(n int) []string { return make([]string, n) }
	str := func(n int) *string { s := strings.Repeat("x", n); return &s }
	cases := []struct {
		name    string
		streams func(*fakeStreams)
		req     wpdef.SolicitOfferRequest
		utc     bool
		want    contract.Status
	}{
		{"unknown usage", nil, solicit(4), true, contract.StatusConstraintError},
		{"no stream field", nil, solicit(usage, func(r *wpdef.SolicitOfferRequest) { r.VideoStreamId = nil }), true, contract.StatusInvalidCommand},
		{"eleven ICE servers", nil, solicit(usage, func(r *wpdef.SolicitOfferRequest) { s := make([]wpdef.ICEServerStruct, 11); r.IceServers = &s }), true, contract.StatusConstraintError},
		{"eleven URLs", nil, solicit(usage, func(r *wpdef.SolicitOfferRequest) { r.IceServers = &[]wpdef.ICEServerStruct{{Urls: urls(11)}} }), true, contract.StatusConstraintError},
		{"long URL", nil, solicit(usage, func(r *wpdef.SolicitOfferRequest) {
			r.IceServers = &[]wpdef.ICEServerStruct{{Urls: []string{strings.Repeat("u", 2001)}}}
		}), true, contract.StatusConstraintError},
		{"long username", nil, solicit(usage, func(r *wpdef.SolicitOfferRequest) { r.IceServers = &[]wpdef.ICEServerStruct{{Username: str(509)}} }), true, contract.StatusConstraintError},
		{"long credential", nil, solicit(usage, func(r *wpdef.SolicitOfferRequest) { r.IceServers = &[]wpdef.ICEServerStruct{{Credential: str(513)}} }), true, contract.StatusConstraintError},
		{"CAID 65535", nil, solicit(usage, func(r *wpdef.SolicitOfferRequest) {
			c := uint16(65535)
			r.IceServers = &[]wpdef.ICEServerStruct{{Caid: &c}}
		}), true, contract.StatusConstraintError},
		{"long policy", nil, solicit(usage, func(r *wpdef.SolicitOfferRequest) { r.IceTransportPolicy = str(17) }), true, contract.StatusConstraintError},
		{"hard privacy", func(f *fakeStreams) { f.hard = true }, solicit(usage), true, contract.StatusInvalidInState},
		{"soft livestream privacy", func(f *fakeStreams) { f.softLive = true }, solicit(usage), true, contract.StatusInvalidInState},
		{"soft recording privacy", func(f *fakeStreams) { f.softRec = true }, solicit(wpdef.StreamUsageRecording), true, contract.StatusInvalidInState},
		{"usage not prioritised", nil, solicit(wpdef.StreamUsageAnalysis), true, contract.StatusDynamicConstraintError},
		{"lists and ids", nil, solicit(usage, func(r *wpdef.SolicitOfferRequest) { r.VideoStreams = &[]uint16{1} }), true, contract.StatusInvalidCommand},
		{"null id without streams", func(f *fakeStreams) { f.videos = nil }, solicit(usage), true, contract.StatusInvalidInState},
		{"unknown video id", nil, solicit(usage, func(r *wpdef.SolicitOfferRequest) { r.VideoStreamId = nv(9) }), true, contract.StatusDynamicConstraintError},
		{"unknown audio id", nil, solicit(usage, func(r *wpdef.SolicitOfferRequest) { r.AudioStreamId = nv(9) }), true, contract.StatusDynamicConstraintError},
		{"list without streams", func(f *fakeStreams) { f.audios = nil }, solicit(usage, func(r *wpdef.SolicitOfferRequest) {
			r.VideoStreamId, r.AudioStreams = nil, &[]uint16{3}
		}), true, contract.StatusInvalidInState},
		{"duplicate in list", nil, solicit(usage, func(r *wpdef.SolicitOfferRequest) { r.VideoStreamId, r.VideoStreams = nil, &[]uint16{1, 1} }), true, contract.StatusAlreadyExists},
		{"unknown in list", nil, solicit(usage, func(r *wpdef.SolicitOfferRequest) { r.VideoStreamId, r.VideoStreams = nil, &[]uint16{1, 7} }), true, contract.StatusDynamicConstraintError},
		{"turns without UTCTime", nil, solicit(usage, func(r *wpdef.SolicitOfferRequest) {
			r.IceServers = &[]wpdef.ICEServerStruct{{Urls: []string{"turns:relay.example:5349"}}}
		}), false, contract.StatusInvalidInState},
		{"usage not supported", func(f *fakeStreams) { f.supported = []csdef.StreamUsageEnum{recording} }, solicit(usage), true, contract.StatusDynamicConstraintError},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := cameraStreams()
			if tc.streams != nil {
				tc.streams(f)
			}
			p, _ := newProvider(t, f, func(c *camera.ProviderConfig) {
				known := tc.utc
				c.UTCTimeKnown = func() bool { return known }
			})
			_, err := p.MatterInvoke(ctx, wpdef.CmdSolicitOffer, tc.req)
			wantCode(t, tc.name, statusOf(err), tc.want)
		})
	}
}

// TestSolicitOfferSession holds the session of chip's HandleSolicitOffer
// (WebRTCTransportProviderCluster.cpp:660-905 at 043d5633).
func TestSolicitOfferSession(t *testing.T) {
	p, m := newProvider(t, cameraStreams())
	ctx := peer(1, 0x55)
	m.deferred = true
	resp, err := p.MatterInvoke(ctx, wpdef.CmdSolicitOffer, solicit(wpdef.StreamUsageLiveView))
	wantCode(t, "solicit", statusOf(err), contract.StatusSuccess)
	r := resp.(wpdef.SolicitOfferResponse)
	// The first id is 0 (GenerateSessionId,
	// WebRTCTransportProviderCluster.cpp:435-462); the null VideoStreamID
	// auto-selects the LiveView stream (camera-av-stream-manager.cpp:88-103)
	// and the response carries it
	// (WebRTCTransportProviderCluster.cpp:889-893).
	if r.WebRtcSessionId != 0 || !r.DeferredOffer || r.VideoStreamId == nil || r.VideoStreamId.Value != 1 || r.AudioStreamId != nil {
		t.Fatalf("response %+v", r)
	}
	if a := m.offers[0]; a.PeerNodeID != 0x55 || a.FabricIndex != 1 || a.OriginatingEndpointID != 1 || a.AudioStreams != nil {
		t.Fatalf("offer %+v", a)
	}
	// A Recording request without an exact stream takes the loose match.
	resp, err = p.MatterInvoke(ctx, wpdef.CmdSolicitOffer, solicit(wpdef.StreamUsageRecording, func(r *wpdef.SolicitOfferRequest) { r.VideoStreamId, r.AudioStreamId = nil, nnull() }))
	wantCode(t, "loose", statusOf(err), contract.StatusSuccess)
	if a := m.offers[1]; a.AudioStreams == nil || len(*a.AudioStreams) != 1 || (*a.AudioStreams)[0] != 3 {
		t.Fatalf("loose audio %+v", a.AudioStreams)
	}
	if resp.(wpdef.SolicitOfferResponse).WebRtcSessionId != 1 || len(p.Sessions()) != 2 {
		t.Fatalf("sessions %+v", p.Sessions())
	}
	// Another fabric reads none of them.
	if v, _ := p.MatterRead(peer(2, 0x55), wpdef.AttrCurrentSessions); len(v.(spec.List[wpdef.WebRTCSessionStruct])) != 0 {
		t.Fatal("another fabric reads the sessions")
	}
	m.err = spec.Errorf(contract.StatusBusy, "standby")
	_, err = p.MatterInvoke(ctx, wpdef.CmdSolicitOffer, solicit(wpdef.StreamUsageLiveView))
	wantCode(t, "port status", statusOf(err), contract.StatusBusy)
}

// TestReOfferIsCheckedAsAnOffer: a re-offer of a running session passes the
// checks of a first one — the privacy modes for the usage it names or the
// session has, StreamUsagePriorities, the deprecated stream ids, a turns
// server without UTCTime — and a refused one reaches neither the port nor the
// session (BD-chip-WebRtcTransportProvider-RulesInServer).
func TestReOfferIsCheckedAsAnOffer(t *testing.T) {
	ctx := peer(1, 0x55)
	streams, utc := cameraStreams(), true
	p, m := newProvider(t, streams, func(c *camera.ProviderConfig) { c.UTCTimeKnown = func() bool { return utc } })
	offer := func(session spec.Nullable[uint16], usage *wpdef.StreamUsageEnum, edit func(*wpdef.ProvideOfferRequest)) (any, error) {
		ep := datatype.EndpointNumber(1)
		r := wpdef.ProvideOfferRequest{WebRtcSessionId: session, Sdp: "v=0", StreamUsage: usage, OriginatingEndpointId: &ep, VideoStreamId: nv(2)}
		if edit != nil {
			edit(&r)
		}
		return p.MatterInvoke(ctx, wpdef.CmdProvideOffer, r)
	}
	resp, err := offer(spec.NullOf[uint16](), new(wpdef.StreamUsageRecording), nil)
	wantCode(t, "offer", statusOf(err), contract.StatusSuccess)
	id := spec.ValueOf(resp.(wpdef.ProvideOfferResponse).WebRtcSessionId)
	before := p.Sessions()[0].Clone()

	for _, c := range []struct {
		name  string
		usage *wpdef.StreamUsageEnum
		setup func()
		edit  func(*wpdef.ProvideOfferRequest)
		want  contract.Status
	}{
		{"LiveView under soft livestream privacy", new(wpdef.StreamUsageLiveView), func() { streams.softLive = true }, nil, contract.StatusInvalidInState},
		{"the session's usage under soft recording privacy", nil, func() { streams.softRec = true }, nil, contract.StatusInvalidInState},
		{"any usage under hard privacy", nil, func() { streams.hard = true }, nil, contract.StatusInvalidInState},
		{"a usage not prioritised", new(wpdef.StreamUsageAnalysis), nil, nil, contract.StatusDynamicConstraintError},
		{"a usage the camera cannot provide", nil, func() { streams.supported = nil }, nil, contract.StatusResourceExhausted},
		{"an unallocated video stream id", nil, nil, func(r *wpdef.ProvideOfferRequest) { r.VideoStreamId = nv(99) }, contract.StatusDynamicConstraintError},
		{"an unallocated audio stream id", nil, nil, func(r *wpdef.ProvideOfferRequest) { r.AudioStreamId = nv(99) }, contract.StatusDynamicConstraintError},
		{"a list beside an id", nil, nil, func(r *wpdef.ProvideOfferRequest) { r.VideoStreams = &[]uint16{2} }, contract.StatusInvalidCommand},
		{"a turns server without UTCTime", nil, func() { utc = false }, func(r *wpdef.ProvideOfferRequest) {
			r.IceServers = &[]wpdef.ICEServerStruct{{Urls: []string{"turns:relay.example"}}}
		}, contract.StatusInvalidInState},
	} {
		*streams, utc = *cameraStreams(), true
		if c.setup != nil {
			c.setup()
		}
		_, err := offer(id, c.usage, c.edit)
		wantCode(t, c.name, statusOf(err), c.want)
	}
	if len(m.offers) != 1 {
		t.Errorf("the port got %d offers, want the first alone", len(m.offers))
	}
	if now := p.Sessions(); len(now) != 1 || now[0].StreamUsage != before.StreamUsage || !slices.Equal(*now[0].VideoStreams, *before.VideoStreams) {
		t.Errorf("the session is %+v, was %+v", now, before)
	}
	*streams, utc = *cameraStreams(), true
	_, err = offer(id, nil, nil)
	wantCode(t, "re-offer", statusOf(err), contract.StatusSuccess)
}

// TestProvideOfferRules holds chip's HandleProvideOffer
// (WebRTCTransportProviderCluster.cpp:908-1226 at 043d5633).
func TestProvideOfferRules(t *testing.T) {
	ctx := peer(1, 0x55)
	usage := wpdef.StreamUsageLiveView
	newOffer := func(edit ...func(*wpdef.ProvideOfferRequest)) wpdef.ProvideOfferRequest {
		u, ep := usage, datatype.EndpointNumber(1)
		r := wpdef.ProvideOfferRequest{WebRtcSessionId: spec.NullOf[uint16](), Sdp: "v=0", StreamUsage: &u, OriginatingEndpointId: &ep, VideoStreamId: nnull()}
		for _, e := range edit {
			e(&r)
		}
		return r
	}
	p, m := newProvider(t, cameraStreams())
	_, err := p.MatterInvoke(ctx, wpdef.CmdProvideOffer, newOffer(func(r *wpdef.ProvideOfferRequest) { u := wpdef.StreamUsageEnum(9); r.StreamUsage = &u }))
	wantCode(t, "unknown usage", statusOf(err), contract.StatusConstraintError)
	_, err = p.MatterInvoke(ctx, wpdef.CmdProvideOffer, newOffer(func(r *wpdef.ProvideOfferRequest) { r.VideoStreamId = nil }))
	wantCode(t, "no stream field", statusOf(err), contract.StatusInvalidCommand)
	_, err = p.MatterInvoke(ctx, wpdef.CmdProvideOffer, newOffer(func(r *wpdef.ProvideOfferRequest) { r.StreamUsage = nil }))
	wantCode(t, "new session without usage", statusOf(err), contract.StatusInvalidCommand)
	_, err = p.MatterInvoke(ctx, wpdef.CmdProvideOffer, newOffer(func(r *wpdef.ProvideOfferRequest) { r.WebRtcSessionId = spec.ValueOf[uint16](7) }))
	wantCode(t, "unknown session", statusOf(err), contract.StatusNotFound)
	_, err = p.MatterInvoke(ctx, wpdef.CmdProvideOffer, newOffer(func(r *wpdef.ProvideOfferRequest) { u := wpdef.StreamUsageAnalysis; r.StreamUsage = &u }))
	wantCode(t, "not prioritised", statusOf(err), contract.StatusDynamicConstraintError)
	_, err = p.MatterInvoke(ctx, wpdef.CmdProvideOffer, newOffer(func(r *wpdef.ProvideOfferRequest) { r.VideoStreams = &[]uint16{1} }))
	wantCode(t, "lists and ids", statusOf(err), contract.StatusInvalidCommand)
	f := cameraStreams()
	f.supported = nil
	q, _ := newProvider(t, f)
	_, err = q.MatterInvoke(ctx, wpdef.CmdProvideOffer, newOffer())
	wantCode(t, "cannot provide", statusOf(err), contract.StatusResourceExhausted)
	f = cameraStreams()
	f.hard = true
	q, _ = newProvider(t, f)
	_, err = q.MatterInvoke(ctx, wpdef.CmdProvideOffer, newOffer())
	wantCode(t, "privacy", statusOf(err), contract.StatusInvalidInState)

	resp, err := p.MatterInvoke(ctx, wpdef.CmdProvideOffer, newOffer())
	wantCode(t, "offer", statusOf(err), contract.StatusSuccess)
	id := resp.(wpdef.ProvideOfferResponse).WebRtcSessionId
	if a := m.offers[0]; a.Sdp != "v=0" || a.SessionID != id || a.VideoStreams == nil || (*a.VideoStreams)[0] != 1 {
		t.Fatalf("offer %+v", a)
	}
	// A re-offer keeps the id and takes the deprecated id as named
	// (existingSession, WebRTCTransportProviderCluster.cpp:990-1015).
	_, err = p.MatterInvoke(ctx, wpdef.CmdProvideOffer, newOffer(func(r *wpdef.ProvideOfferRequest) {
		r.WebRtcSessionId, r.StreamUsage, r.OriginatingEndpointId, r.VideoStreamId = spec.ValueOf(id), nil, nil, nv(2)
	}))
	wantCode(t, "re-offer", statusOf(err), contract.StatusSuccess)
	if a := m.offers[1]; a.SessionID != id || a.StreamUsage != usage || a.OriginatingEndpointID != 1 || (*a.VideoStreams)[0] != 2 {
		t.Fatalf("re-offer %+v", a)
	}
	// It takes a list as named, and the session's streams of a kind it
	// does not name (WebRTCTransportProviderCluster.cpp:1017-1044 at 043d5633).
	reoffer := func(videos *[]uint16) error {
		_, err := p.MatterInvoke(ctx, wpdef.CmdProvideOffer, newOffer(func(r *wpdef.ProvideOfferRequest) {
			r.WebRtcSessionId, r.VideoStreamId, r.VideoStreams = spec.ValueOf(id), nil, videos
		}))
		return err
	}
	if err := reoffer(&[]uint16{1}); err != nil {
		t.Fatalf("re-offer of a list: %v", err)
	}
	if a := m.offers[2]; a.VideoStreams == nil || !slices.Equal(*a.VideoStreams, []uint16{1}) {
		t.Fatalf("re-offer of a list %+v", a)
	}
	wantCode(t, "re-offer of an unknown stream", statusOf(reoffer(&[]uint16{99})), contract.StatusDynamicConstraintError)
	_, err = p.MatterInvoke(ctx, wpdef.CmdProvideOffer, newOffer(func(r *wpdef.ProvideOfferRequest) {
		r.WebRtcSessionId, r.VideoStreamId, r.AudioStreams = spec.ValueOf(id), nil, &[]uint16{3}
	}))
	wantCode(t, "re-offer of audio", statusOf(err), contract.StatusSuccess)
	if a := m.offers[3]; a.VideoStreams == nil || !slices.Equal(*a.VideoStreams, []uint16{1}) || a.AudioStreams == nil || !slices.Equal(*a.AudioStreams, []uint16{3}) {
		t.Fatalf("re-offer of audio %+v, want the session's video too", a)
	}
	// Another peer's re-offer of the session is NOT_FOUND
	// (WebRTCTransportProviderCluster.cpp:414-433).
	_, err = p.MatterInvoke(peer(1, 0x66), wpdef.CmdProvideOffer, newOffer(func(r *wpdef.ProvideOfferRequest) { r.WebRtcSessionId = spec.ValueOf(id) }))
	wantCode(t, "other peer", statusOf(err), contract.StatusNotFound)
	if len(p.Sessions()) != 1 {
		t.Fatalf("sessions %+v", p.Sessions())
	}
}

// TestSignallingRules holds chip's HandleProvideAnswer,
// HandleProvideICECandidates and HandleEndSession
// (WebRTCTransportProviderCluster.cpp:1229-1314 at 043d5633).
func TestSignallingRules(t *testing.T) {
	ctx := peer(1, 0x55)
	p, m := newProvider(t, cameraStreams())
	resp, err := p.MatterInvoke(ctx, wpdef.CmdSolicitOffer, solicit(wpdef.StreamUsageLiveView))
	wantCode(t, "solicit", statusOf(err), contract.StatusSuccess)
	id := resp.(wpdef.SolicitOfferResponse).WebRtcSessionId

	_, err = p.MatterInvoke(peer(2, 0x55), wpdef.CmdProvideAnswer, wpdef.ProvideAnswerRequest{WebRtcSessionId: id, Sdp: "a"})
	wantCode(t, "answer other fabric", statusOf(err), contract.StatusNotFound)
	_, err = p.MatterInvoke(ctx, wpdef.CmdProvideAnswer, wpdef.ProvideAnswerRequest{WebRtcSessionId: id, Sdp: "a"})
	wantCode(t, "answer", statusOf(err), contract.StatusSuccess)
	if len(m.answers) != 1 {
		t.Fatal("the answer did not reach the port")
	}
	cand := wpdef.ICECandidateStruct{Candidate: "c", SdpMid: spec.ValueOf(""), SdpmLineIndex: spec.NullOf[uint16]()}
	_, err = p.MatterInvoke(ctx, wpdef.CmdProvideIceCandidates, wpdef.ProvideIceCandidatesRequest{WebRtcSessionId: 99, IceCandidates: []wpdef.ICECandidateStruct{cand}})
	wantCode(t, "empty SDPMid", statusOf(err), contract.StatusConstraintError) // the candidates are checked before the session
	cand.SdpMid = spec.NullOf[string]()
	_, err = p.MatterInvoke(ctx, wpdef.CmdProvideIceCandidates, wpdef.ProvideIceCandidatesRequest{WebRtcSessionId: 99, IceCandidates: []wpdef.ICECandidateStruct{cand}})
	wantCode(t, "ICE unknown session", statusOf(err), contract.StatusNotFound)
	_, err = p.MatterInvoke(ctx, wpdef.CmdProvideIceCandidates, wpdef.ProvideIceCandidatesRequest{WebRtcSessionId: id, IceCandidates: []wpdef.ICECandidateStruct{cand}})
	wantCode(t, "ICE", statusOf(err), contract.StatusSuccess)

	_, err = p.MatterInvoke(ctx, wpdef.CmdEndSession, wpdef.EndSessionRequest{WebRtcSessionId: id, Reason: 13})
	wantCode(t, "unknown reason", statusOf(err), contract.StatusConstraintError)
	_, err = p.MatterInvoke(ctx, wpdef.CmdEndSession, wpdef.EndSessionRequest{WebRtcSessionId: 99, Reason: 2})
	wantCode(t, "end unknown", statusOf(err), contract.StatusNotFound)
	m.err = errors.New("teardown failed")
	_, err = p.MatterInvoke(ctx, wpdef.CmdEndSession, wpdef.EndSessionRequest{WebRtcSessionId: id, Reason: 2})
	wantCode(t, "end with port error", statusOf(err), contract.StatusFailure)
	if len(p.Sessions()) != 0 {
		t.Fatal("the session survived EndSession")
	}
}

func TestProviderHostSessions(t *testing.T) {
	p, _ := newProvider(t, nil)
	// A session names a stream: CurrentSessions' "O.a+".
	s := wpdef.WebRTCSessionStruct{Id: 4, PeerNodeId: 1, FabricIndex: 1, StreamUsage: wpdef.StreamUsageLiveView, VideoStreams: &[]uint16{1}}
	if err := p.UpsertSession(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	s.PeerEndpointId = 3
	if err := p.UpsertSession(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	if got := p.Sessions(); len(got) != 1 || got[0].PeerEndpointId != 3 {
		t.Fatalf("sessions %+v", got)
	}
	p.RemoveSession(context.Background(), 4)
	if len(p.Sessions()) != 0 {
		t.Fatal("RemoveSession")
	}
	var _ wpdef.Host = p
	_ = context.Background()
}
