// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matterjs-server, Copyright 2025-2026 Open Home Foundation, Apache-2.0.

package camera

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	csdef "thingfabric.dev/go-fabric/cluster/spec/cameraavstreammanagement"
	wpdef "thingfabric.dev/go-fabric/cluster/spec/webrtctransportprovider"
	"thingfabric.dev/go-fabric/datatype"
)

// wantEveryField fails for a field of v left at its zero value: a request
// or an answer that gains a field must gain it in the cases below too.
func wantEveryField(t *testing.T, v any, but ...string) {
	t.Helper()
	r := reflect.ValueOf(v)
	for i := range r.NumField() {
		if name := r.Type().Field(i).Name; r.Field(i).IsZero() && !slices.Contains(but, name) {
			t.Errorf("%T.%s is not set by the case", v, name)
		}
	}
}

// TestRawOfferReachesTheCameraWhole: an offer sent through [Provider]
// arrives with every field the host stated; only the originating endpoint
// is the controller's own. The camera's answer comes back with every field
// it stated.
func TestRawOfferReachesTheCameraWhole(t *testing.T) {
	t.Parallel()
	servers := &[]wpdef.ICEServerStruct{{Urls: []string{"stun:stun.example.org"}, Username: ptr("u"), Credential: ptr("c"), Caid: ptr(uint16(4))}}
	origin := datatype.EndpointNumber(psRequestorEP)
	open := func(t *testing.T, answer any) (*psFixture, *Provider) {
		t.Helper()
		f := newPSFixture()
		f.respond = func(string) (any, error) { return answer, nil }
		return f, &Provider{s: f.svc, node: cmdErrNode(t), t: target{datatype.NodeID(psCamera), datatype.EndpointNumber(psEndpoint)}}
	}
	sent := func(t *testing.T, f *psFixture) spec.Encodable {
		t.Helper()
		if len(f.sent) != 1 {
			t.Fatalf("sent %+v, want one offer", f.sent)
		}
		return f.sent[0]
	}
	offers := map[string]wpdef.ProvideOfferRequest{
		"new session, stream lists": {
			WebRtcSessionId: spec.NullOf[uint16](), Sdp: psOffer, StreamUsage: ptr(wpdef.StreamUsageLiveView), OriginatingEndpointId: ptr(datatype.EndpointNumber(77)),
			VideoStreams: &[]uint16{1, 2}, AudioStreams: &[]uint16{3}, IceServers: servers, IceTransportPolicy: ptr("relay"), MetadataEnabled: ptr(true),
		},
		"new session, stream ids": {
			WebRtcSessionId: spec.NullOf[uint16](), Sdp: psOffer, StreamUsage: ptr(wpdef.StreamUsageLiveView), OriginatingEndpointId: ptr(datatype.EndpointNumber(77)),
			VideoStreamId: &spec.Nullable[uint16]{Value: 5}, AudioStreamId: &spec.Nullable[uint16]{Null: true}, IceServers: servers, IceTransportPolicy: ptr("all"), MetadataEnabled: ptr(false),
		},
		"re-offer": {WebRtcSessionId: spec.Nullable[uint16]{Value: 6}, Sdp: psOffer},
	}
	wantEveryField(t, offers["new session, stream lists"], "VideoStreamId", "AudioStreamId")
	wantEveryField(t, offers["new session, stream ids"], "VideoStreams", "AudioStreams")
	for name, req := range offers {
		t.Run("ProvideOffer, "+name, func(t *testing.T) {
			t.Parallel()
			answer := wpdef.ProvideOfferResponse{WebRtcSessionId: 6, VideoStreamId: &spec.Nullable[uint16]{Value: 5}, AudioStreamId: &spec.Nullable[uint16]{Null: true}}
			wantEveryField(t, answer)
			f, p := open(t, answer)
			got, _, err := p.ProvideOffer(t.Context(), req, OfferOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, answer) {
				t.Errorf("answer %+v, want %+v", got, answer)
			}
			want := req
			want.OriginatingEndpointId = &origin
			if s := sent(t, f); !reflect.DeepEqual(s, spec.Encodable(want)) {
				t.Errorf("sent %+v, want %+v", s, want)
			}
		})
	}
	t.Run("SolicitOffer", func(t *testing.T) {
		t.Parallel()
		answer := wpdef.SolicitOfferResponse{WebRtcSessionId: 6, DeferredOffer: true, VideoStreamId: &spec.Nullable[uint16]{Value: 5}, AudioStreamId: &spec.Nullable[uint16]{Null: true}}
		wantEveryField(t, answer)
		f, p := open(t, answer)
		req := wpdef.SolicitOfferRequest{
			StreamUsage: wpdef.StreamUsageLiveView, OriginatingEndpointId: 77, VideoStreams: &[]uint16{1, 2}, AudioStreams: &[]uint16{3},
			IceServers: servers, IceTransportPolicy: ptr("relay"), MetadataEnabled: ptr(true),
		}
		wantEveryField(t, req, "VideoStreamId", "AudioStreamId")
		got, err := p.SolicitOffer(t.Context(), req, OfferOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, answer) {
			t.Errorf("answer %+v, want %+v", got, answer)
		}
		want := req
		want.OriginatingEndpointId = origin
		if s := sent(t, f); !reflect.DeepEqual(s, spec.Encodable(want)) {
			t.Errorf("sent %+v, want %+v", s, want)
		}
	})
}

// TestOfferAnsweredWithoutSession: a camera that accepts an offer and
// names no session fails the call; nothing is registered and nothing is
// ended, since no id is known.
func TestOfferAnsweredWithoutSession(t *testing.T) {
	t.Parallel()
	for name, req := range map[string]wpdef.ProvideOfferRequest{
		"new session": psOfferRequest(nil),
		"re-offer":    psOfferRequest(func(r *wpdef.ProvideOfferRequest) { r.WebRtcSessionId = spec.Nullable[uint16]{Value: 9} }),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newPSFixture()
			f.respond = func(string) (any, error) { return nil, nil }
			_, err := f.establish(t, datatype.EndpointNumber(psEndpoint), req)
			var failure *StackError
			if !errors.As(err, &failure) || !strings.Contains(err.Error(), "without a WebRTCSessionID") {
				t.Errorf("err = %v", err)
			}
			if calls := f.callsNow(); len(calls) != 1 || len(f.sessions()) != 0 {
				t.Errorf("calls %q, requestor %+v", calls, f.sessions())
			}
			if _, ok := f.svc.ps.offerOf(f.svc.ps.key(target{datatype.NodeID(psCamera), datatype.EndpointNumber(psEndpoint)}, 9)); ok {
				t.Error("the offer stays recorded")
			}
		})
	}
}

// TestCommandAnsweredWithoutResponse: a camera that accepts an allocation
// and names no stream. Video and snapshots fail; an audio track is
// unavailable, so a session may still open without it; a capture is an
// incomplete answer.
func TestCommandAnsweredWithoutResponse(t *testing.T) {
	t.Parallel()
	silent := func(*recordedInvoke) (any, error) { return nil, nil }
	wantFailure := func(t *testing.T, err error, text string) {
		t.Helper()
		var failure *StackError
		if !errors.As(err, &failure) || !strings.Contains(err.Error(), text) {
			t.Errorf("err = %v, want %q", err, text)
		}
	}
	t.Run("video", func(t *testing.T) {
		t.Parallel()
		m, _, _ := managerWith(fixtureState(), silent)
		_, err := m.resolveVideoStream(t.Context(), sliceARequest(nil))
		wantFailure(t, err, "VideoStreamAllocate returned no VideoStreamID")
	})
	t.Run("audio", func(t *testing.T) {
		t.Parallel()
		m, _, _ := managerWith(fixtureState(), silent)
		req := audioRequest{t: tTarget, usage: liveView}
		_, err := m.resolveAudioStream(t.Context(), req, trackDemanded)
		wantFailure(t, err, "AudioStreamAllocate returned no AudioStreamID")
		if s, err := m.resolveAudioStream(t.Context(), req, trackDeferred); s != nil || err != nil {
			t.Errorf("a deferred track = %+v, %v, want none and no failure", s, err)
		}
	})
	t.Run("snapshot", func(t *testing.T) {
		t.Parallel()
		m, _, _ := managerWith(fixtureState(), silent)
		_, err := m.snapshot(t.Context(), snapshotArgs{t: tTarget})
		wantFailure(t, err, "SnapshotStreamAllocate returned no SnapshotStreamID")
	})
	t.Run("capture", func(t *testing.T) {
		t.Parallel()
		m, _, _ := managerWith(fixtureState(), func(r *recordedInvoke) (any, error) {
			if r.command == cmdSnapshotStreamAllocate {
				return csdef.SnapshotStreamAllocateResponse{SnapshotStreamId: 3}, nil
			}
			return nil, nil
		})
		_, err := m.snapshot(t.Context(), snapshotArgs{t: tTarget})
		wantFailure(t, err, "CaptureSnapshot returned an incomplete response")
	})
}

// TestCapabilitiesOfTheReportedState: what the camera reported is what
// Capabilities states, value by value, and an attribute it did not report
// is absent.
func TestCapabilitiesOfTheReportedState(t *testing.T) {
	t.Parallel()
	size := func(w, h uint16) csdef.VideoResolutionStruct { return csdef.VideoResolutionStruct{Width: w, Height: h} }
	video := csdef.VideoStreamStruct{
		VideoStreamId: 4, StreamUsage: liveView, VideoCodec: h265, MinFrameRate: 1, MaxFrameRate: 60, MinResolution: size(640, 360), MaxResolution: size(65535, 65534),
		MinBitRate: 10000, MaxBitRate: 4294967295, KeyFrameInterval: 65500, WatermarkEnabled: ptr(true), OsdEnabled: ptr(false), ReferenceCount: 255,
	}
	audio := csdef.AudioStreamStruct{AudioStreamId: 5, StreamUsage: liveView, AudioCodec: csdef.AudioCodecAacLc, ChannelCount: 8, SampleRate: 48000, BitRate: 4294967295, BitDepth: 24, ReferenceCount: 2}
	snapshot := csdef.SnapshotStreamStruct{
		SnapshotStreamId: 6, ImageCodec: csdef.ImageCodecHeic, FrameRate: 30, MinResolution: size(1, 2), MaxResolution: size(3, 4), Quality: 100, ReferenceCount: 1,
		EncodedPixels: true, HardwareEncoder: true, WatermarkEnabled: ptr(false), OsdEnabled: ptr(true),
	}
	wantEveryField(t, video)
	wantEveryField(t, audio)
	wantEveryField(t, snapshot)
	st, absent := dioState(func(s *csdef.State) {
		s.MaxConcurrentEncoders, s.MaxEncodedPixelRate = 255, 4294967295
		s.VideoSensorParams = csdef.VideoSensorParamsStruct{SensorWidth: 65535, SensorHeight: 1440, MaxFps: 120, MaxHdrfps: ptr(uint16(60))}
		s.MinViewportResolution = size(64, 48)
		s.RateDistortionTradeOffPoints = []csdef.RateDistortionTradeOffPointsStruct{{Codec: h265, Resolution: size(1, 2), MinBitRate: 4294967295}, {Codec: csdef.VideoCodecH264, Resolution: size(3, 4), MinBitRate: 1}, {Codec: h265, Resolution: size(5, 6), MinBitRate: 2}}
		s.MicrophoneCapabilities = csdef.AudioCapabilitiesStruct{MaxNumberOfChannels: 8, SupportedCodecs: []csdef.AudioCodecEnum{csdef.AudioCodecAacLc}, SupportedSampleRates: []uint32{4294967295}, SupportedBitDepths: []uint8{24}}
		s.TwoWayTalkSupport = csdef.TwoWayTalkSupportTypeFullDuplex
		s.SnapshotCapabilities = []csdef.SnapshotCapabilitiesStruct{
			{Resolution: size(9, 8), MaxFrameRate: 65535, ImageCodec: csdef.ImageCodecHeic, RequiresEncodedPixels: true, RequiresHardwareEncoder: ptr(true)},
			{Resolution: size(7, 6), MaxFrameRate: 1},
		}
		s.AllocatedVideoStreams, s.AllocatedAudioStreams, s.AllocatedSnapshotStreams = []csdef.VideoStreamStruct{video, {VideoStreamId: 7}}, []csdef.AudioStreamStruct{audio}, []csdef.SnapshotStreamStruct{snapshot}
		s.SoftLivestreamPrivacyModeEnabled = true
	}, dioAttrs...)
	m, io, _ := managerWith(toCameraState(st, absent, csdef.FeatureVideo|csdef.FeatureHighDynamicRange), nil)
	got, err := m.capabilities(t.Context(), tTarget)
	if err != nil {
		t.Fatal(err)
	}
	want := &Capabilities{
		Features: []string{"Video", "HighDynamicRange"},
		Privacy:  Privacy{SoftRecording: ptr(false), SoftLivestream: ptr(true), Hard: ptr(false)},
		Video: VideoCapabilities{
			Sensor: ptr(size(65535, 1440)), MaxFPS: ptr(uint16(120)), MaxHDRFPS: ptr(uint16(60)), HDRCapable: ptr(true), MinViewport: ptr(size(64, 48)),
			RateDistortionPoints: st.RateDistortionTradeOffPoints, Codecs: []csdef.VideoCodecEnum{h265, csdef.VideoCodecH264},
		},
		Audio: AudioCapabilities{
			Codecs: []csdef.AudioCodecEnum{csdef.AudioCodecAacLc}, Channels: ptr(uint8(8)), SampleRates: []uint32{4294967295}, BitDepths: []uint8{24},
			TwoWayTalkSupport: ptr(csdef.TwoWayTalkSupportTypeFullDuplex),
		},
		// The camera leaves RequiresHardwareEncoder out where it is false.
		Snapshot: []csdef.SnapshotCapabilitiesStruct{st.SnapshotCapabilities[0], {Resolution: size(7, 6), MaxFrameRate: 1, RequiresHardwareEncoder: ptr(false)}},
		Limits: Limits{
			MaxEncodedPixelRate: ptr(uint32(4294967295)), MaxConcurrentEncoders: ptr(uint8(255)), MaxNetworkBandwidth: ptr(uint32(8000000)),
			SupportedStreamUsages: []csdef.StreamUsageEnum{3}, StreamUsagePriorities: []csdef.StreamUsageEnum{3},
		},
		Allocated: Allocated{
			Video: []AllocatedVideo{{VideoStreamStruct: video}, {VideoStreamStruct: csdef.VideoStreamStruct{VideoStreamId: 7}}}, Audio: []AllocatedAudio{{AudioStreamStruct: audio}},
			Snapshot: []AllocatedSnapshot{{SnapshotStreamStruct: snapshot}},
		},
		Sessions: []DeviceSession{},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}

	bare, absent := dioState(nil)
	io.setState(toCameraState(bare, absent, 0))
	if got, err = m.capabilities(t.Context(), tTarget); err != nil {
		t.Fatal(err)
	}
	want = &Capabilities{
		Video:     VideoCapabilities{RateDistortionPoints: []csdef.RateDistortionTradeOffPointsStruct{}, Codecs: []csdef.VideoCodecEnum{}},
		Audio:     AudioCapabilities{Codecs: []csdef.AudioCodecEnum{}, SampleRates: []uint32{}, BitDepths: []uint8{}},
		Snapshot:  []csdef.SnapshotCapabilitiesStruct{},
		Limits:    Limits{MaxNetworkBandwidth: ptr(uint32(8000000)), SupportedStreamUsages: []csdef.StreamUsageEnum{3}, StreamUsagePriorities: []csdef.StreamUsageEnum{3}},
		Allocated: Allocated{Video: []AllocatedVideo{}, Audio: []AllocatedAudio{}, Snapshot: []AllocatedSnapshot{}},
		Sessions:  []DeviceSession{},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("a camera that states little: got  %+v\nwant %+v", got, want)
	}
}

// TestNodeRemovedDuringAnOffer: a node removed while an offer to it runs is
// forgotten but for that offer: the sweep still waits for it, and runs at
// the next batch end after it.
func TestNodeRemovedDuringAnOffer(t *testing.T) {
	t.Parallel()
	f, w, _, _ := newWatchFixture()
	at := target{datatype.NodeID(wCamera), datatype.EndpointNumber(wEndpoint)}
	f.set(at.endpointID, ours(7))
	if _, err := establishingDo(w, at, func() (struct{}, error) {
		w.nodeRemoved(at.nodeID)
		w.reportCompleted(at.nodeID)
		w.wait()
		return struct{}{}, nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, ended, _ := f.snapshot(); len(ended) != 0 {
		t.Errorf("ended %v while the offer ran", ended)
	}
	w.reportCompleted(at.nodeID)
	w.wait()
	if _, ended, _ := f.snapshot(); !slices.Equal(ended, []uint16{7}) {
		t.Errorf("ended %v after the offer, want [7]", ended)
	}
}

// TestRestartMarkIsUsedOncePerEndpoint: a StartUp marks the next change of
// each endpoint, once; a second StartUp marks them again, and a removed
// node has no mark.
func TestRestartMarkIsUsedOncePerEndpoint(t *testing.T) {
	t.Parallel()
	f, w, _, _ := newWatchFixture()
	node := datatype.NodeID(wCamera)
	f.set(2, nil)
	w.reportCompleted(node)
	change := func(eps ...datatype.EndpointNumber) []string {
		before, _, _ := f.snapshot()
		for _, ep := range eps {
			w.currentSessionsChanged(target{node, ep})
		}
		w.reportCompleted(node)
		w.wait()
		after, _, _ := f.snapshot()
		return after[len(before):]
	}
	want := func(got []string, want ...string) {
		t.Helper()
		if !slices.Equal(got, want) {
			t.Errorf("reports %q, want %q", got, want)
		}
	}
	w.startedUp(node)
	want(change(1), "5/1 [] restarted=true")
	want(change(1, 2), "5/1 [] restarted=false", "5/2 [] restarted=true")
	w.startedUp(node)
	want(change(1), "5/1 [] restarted=true")
	w.nodeRemoved(node)
	want(change(2), "5/2 [] restarted=false", "5/1 [] restarted=false")
}

// TestRegistryKeepsTheOrderOfItsSessions: a release claims the sessions in
// the order they were tracked and the starts in the order they began, and
// a removed node's sessions end in that order; an id tracked again counts
// from then on.
func TestRegistryKeepsTheOrderOfItsSessions(t *testing.T) {
	t.Parallel()
	var ended []uint16
	r := newSessionRegistry(func(e cameraSessionEnded) { ended = append(ended, e.id) }, func(*lifecycle, sessionEndCause) {})
	open := func(id uint16) {
		t.Helper()
		p := beginAt(r, datatype.NodeID(regNode), datatype.EndpointNumber(regEndpoint), "conn-1", "")
		r.established(p, id)
		if got := r.track(p); got != trackAccepted {
			t.Fatalf("track %d = %v", id, got)
		}
		r.finish(p)
	}
	for _, id := range []uint16{30, 10, 20} {
		open(id)
	}
	r.peerEnded(sessionKey{target{datatype.NodeID(regNode), datatype.EndpointNumber(regEndpoint)}, 30}, 0, false)
	open(30)
	first := beginAt(r, datatype.NodeID(regNode), datatype.EndpointNumber(regEndpoint), "conn-1", "a")
	second := beginAt(r, datatype.NodeID(regNode), datatype.EndpointNumber(regEndpoint), "conn-1", "b")
	claimed := r.claim(func(sessionScope) bool { return true })
	ids := make([]uint16, 0, len(claimed.tracked))
	for _, s := range claimed.tracked {
		ids = append(ids, s.id)
	}
	if !slices.Equal(ids, []uint16{10, 20, 30}) || len(claimed.starting) != 2 {
		t.Errorf("claimed %v and %d starts, want [10 20 30] and 2", ids, len(claimed.starting))
	}
	r.finish(second)
	select {
	case <-claimed.starting[0]:
		t.Error("the first start claimed is not the first one begun")
	case <-claimed.starting[1]:
	}
	r.finish(first)
	<-claimed.starting[0]
	r.forgetNode(datatype.NodeID(regNode))
	if !slices.Equal(ended, []uint16{30, 10, 20, 30}) {
		t.Errorf("ended %v, want [30 10 20 30]", ended)
	}
}

// TestUnreportedStreamsKeepTheOrderOfTheirLeases: the streams a camera has
// not reported yet are candidates in the order they were leased; one
// leased again goes last.
func TestUnreportedStreamsKeepTheOrderOfTheirLeases(t *testing.T) {
	t.Parallel()
	var next uint16
	order := []uint16{5, 3, 4}
	m, _, _ := managerWith(fixtureState(), func(r *recordedInvoke) (any, error) {
		if r.command != cmdVideoStreamAllocate {
			return nil, nil
		}
		next++
		return csdef.VideoStreamAllocateResponse{VideoStreamId: order[next-1]}, nil
	})
	sizes := []resolution{{1920, 1080}, {1280, 720}, {640, 360}}
	resolve := func(r resolution) uint16 {
		t.Helper()
		got, err := m.resolveVideoStream(t.Context(), sliceARequest(sliceAHints(videoRangeBounds{minResolution: r, maxResolution: r})))
		if err != nil {
			t.Fatal(err)
		}
		return got.streamID
	}
	for i, r := range sizes {
		if id := resolve(r); id != order[i] {
			t.Fatalf("stream %d, want %d", id, order[i])
		}
	}
	if id := resolve(sizes[0]); id != 5 {
		t.Fatalf("reused %d, want 5", id)
	}
	ids := make([]uint16, 0, 3)
	for _, s := range unreported(&m.leases, tTarget, []allocatedVideoStream{liveStream(4, 0)}) {
		ids = append(ids, s.videoStreamID)
	}
	if !slices.Equal(ids, []uint16{3, 5}) {
		t.Errorf("unreported %v, want [3 5]", ids)
	}
}
