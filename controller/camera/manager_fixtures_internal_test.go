// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from matterjs-server, Copyright 2025-2026 Open Home Foundation, Apache-2.0.

package camera

import (
	"context"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/cluster/spec"
	csdef "thingfabric.dev/go-fabric/cluster/spec/cameraavstreammanagement"
	wpdef "thingfabric.dev/go-fabric/cluster/spec/webrtctransportprovider"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

// The fixtures of matterjs-server's CameraStreamManagerTest.ts:54-339 and
// cameraFixtures.ts:1-43 at 9df552b, ported by meaning: the manager runs
// over a fake deviceIO that records every invoke, a mutable state holder,
// and a fake clock for the lease grace window.

const (
	tNode     = uint64(5)
	tEndpoint = uint16(1)
	h265      = csdef.VideoCodecHevc
	liveView  = csdef.StreamUsageLiveView
)

var tTarget = target{datatype.NodeID(tNode), datatype.EndpointNumber(tEndpoint)}

func boolp(b bool) *bool { return &b }

func intp(v int) *int { return &v }

// fixtureState is the fixture's STATE (CameraStreamManagerTest.ts:59-95,
// matterjs-server at 9df552b).
func fixtureState() *cameraState {
	hdr := 15
	talk := csdef.TwoWayTalkSupportTypeNotSupported
	return &cameraState{
		features:              csdef.FeatureAudio | csdef.FeatureVideo | csdef.FeatureSnapshot | csdef.FeatureHighDynamicRange,
		maxConcurrentEncoders: stated(1),
		maxEncodedPixelRate:   stated(248832000),
		sensor:                &sensorParams{width: 2560, height: 1440, maxFPS: 30, maxHDRFPS: &hdr, hdrCapable: true},
		minViewport:           &resolution{640, 360},
		rateDistortionPoints:  []rateDistortionPoint{{codec: h265, resolution: resolution{1920, 1080}, minBitRate: 800000}},
		snapshotCapabilities: []snapshotCapability{
			{resolution: resolution{640, 480}, maxFrameRate: 1, imageCodec: csdef.ImageCodecJpeg},
			{resolution: resolution{1920, 1080}, maxFrameRate: 1, imageCodec: csdef.ImageCodecJpeg, requiresEncodedPixels: true, requiresHardwareEncoder: true},
		},
		supportedStreamUsages: []csdef.StreamUsageEnum{liveView, csdef.StreamUsageRecording, csdef.StreamUsageAnalysis},
		streamUsagePriorities: []csdef.StreamUsageEnum{liveView, csdef.StreamUsageRecording, csdef.StreamUsageAnalysis},
		microphone:            &audioCapabilities{supportedCodecs: []csdef.AudioCodecEnum{csdef.AudioCodecOpus}, maxNumberOfChannels: 1, supportedSampleRates: []int{48000}, supportedBitDepths: []int{16}},
		twoWayTalkSupport:     &talk,
	}
}

// with is a copy of s changed by edit.
func (s *cameraState) with(edit func(*cameraState)) *cameraState {
	c := *s
	edit(&c)
	return &c
}

// withTwoEncoders is s with a second encoder, for the cases in which one
// stream in use does not take them all.
func (s *cameraState) withTwoEncoders() *cameraState {
	return s.with(func(s *cameraState) { s.maxConcurrentEncoders = stated(2) })
}

// The offers of CameraStreamManagerTest.ts:104-192, matterjs-server at
// 9df552b.
var (
	videoOffer         = "v=0\r\no=- 0 0 IN IP4 127.0.0.1\r\ns=-\r\nt=0 0\r\nm=video 9 UDP/TLS/RTP/SAVPF 96\r\na=recvonly"
	videoAndAudioOffer = videoOffer + "\r\nm=audio 9 UDP/TLS/RTP/SAVPF 111\r\na=recvonly"
	talkbackOffer      = "v=0\r\no=- 0 0 IN IP4 127.0.0.1\r\ns=-\r\nt=0 0\r\nm=video 9 UDP/TLS/RTP/SAVPF 96\r\na=recvonly\r\nm=audio 9 UDP/TLS/RTP/SAVPF 111\r\na=rtpmap:111 opus/48000/2\r\na=sendrecv"
	audioOnlyOffer     = "v=0\r\no=- 0 0 IN IP4 127.0.0.1\r\ns=-\r\nt=0 0\r\nm=audio 9 UDP/TLS/RTP/SAVPF 111\r\na=recvonly"
	videoRefusedOffer  = "v=0\r\no=- 0 0 IN IP4 127.0.0.1\r\ns=-\r\nt=0 0\r\nm=video 0 UDP/TLS/RTP/SAVPF 96\r\na=rtpmap:96 H265/90000\r\nm=audio 9 UDP/TLS/RTP/SAVPF 111\r\na=rtpmap:111 opus/48000/2\r\na=recvonly"
	audioRefusedOffer  = "v=0\r\no=- 0 0 IN IP4 127.0.0.1\r\ns=-\r\nt=0 0\r\nm=video 9 UDP/TLS/RTP/SAVPF 96\r\na=rtpmap:96 H265/90000\r\na=recvonly\r\nm=audio 0 UDP/TLS/RTP/SAVPF 111\r\na=rtpmap:111 opus/48000/2"
	videoInactiveOffer = "v=0\r\no=- 0 0 IN IP4 127.0.0.1\r\ns=-\r\nt=0 0\r\nm=video 9 UDP/TLS/RTP/SAVPF 96\r\na=rtpmap:96 H265/90000\r\na=inactive\r\nm=audio 9 UDP/TLS/RTP/SAVPF 111\r\na=rtpmap:111 opus/48000/2\r\na=recvonly"
	audioSendonlyOffer = "v=0\r\no=- 0 0 IN IP4 127.0.0.1\r\ns=-\r\nt=0 0\r\nm=video 9 UDP/TLS/RTP/SAVPF 96\r\na=rtpmap:96 H265/90000\r\na=recvonly\r\nm=audio 9 UDP/TLS/RTP/SAVPF 111\r\na=rtpmap:111 opus/48000/2\r\na=sendonly"
	_                  = []string{videoAndAudioOffer, talkbackOffer, audioOnlyOffer, videoRefusedOffer, audioRefusedOffer, videoInactiveOffer, audioSendonlyOffer}
)

// statusErr is the error for a camera's refusal with a status
// (CameraStreamManagerTest.ts:97-102, matterjs-server at 9df552b).
func statusErr(s contract.Status) error { return &interaction.StatusError{Status: s} }

// recordedInvoke is one invoke the fake camera saw.
type recordedInvoke struct {
	command      string
	fields       spec.Encodable
	t            target
	establishing func(uint16) *lifecycle
}

// fakeIO is the managerWith camera (CameraStreamManagerTest.ts:194-271,
// matterjs-server at 9df552b): readCameraState answers the holder's state,
// invoke records and asks respond, and an establishing command's id goes
// to the manager after the response, as the real provider path does.
type fakeIO struct {
	mu        sync.Mutex
	state     *cameraState
	sessions  []DeviceSession
	abandoned []uint16
	invokes   []recordedInvoke
	missing   []datatype.ClusterID
	hasMiss   bool
	respond   func(*recordedInvoke) (any, error)
	cutting   bool
}

func (f *fakeIO) setState(s *cameraState) {
	f.mu.Lock()
	f.state = s
	f.mu.Unlock()
}

func (f *fakeIO) recorded() []recordedInvoke {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]recordedInvoke(nil), f.invokes...)
}

// commands is the command names invoked, in order.
func (f *fakeIO) commands() []string {
	rs := f.recorded()
	out := make([]string, 0, len(rs))
	for _, r := range rs {
		out = append(out, r.command)
	}
	return out
}

func (f *fakeIO) readCameraState(context.Context, target) (*cameraState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return withReported(f.state), nil
}

func (f *fakeIO) missingCameraClusters(context.Context, target) []datatype.ClusterID {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.hasMiss {
		return f.missing
	}
	if f.state == nil {
		return []datatype.ClusterID{csdef.ClusterID, wpdef.ClusterID}
	}
	return nil
}

func (f *fakeIO) readWebRTCSessions(context.Context, target) ([]DeviceSession, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]DeviceSession{}, f.sessions...), true
}

// invoke records one command and asks respond. A cutting camera honours the
// call's context, as the real client does: a cleanup budget that runs out
// ends the wait.
func (f *fakeIO) invoke(ctx context.Context, call recordedInvoke) (any, error) {
	if !f.cutting {
		return f.answer(call)
	}
	type answer struct {
		resp any
		err  error
	}
	done := make(chan answer, 1)
	go func() {
		resp, err := f.answer(call)
		done <- answer{resp, err}
	}()
	select {
	case a := <-done:
		return a.resp, a.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (f *fakeIO) answer(call recordedInvoke) (any, error) {
	f.mu.Lock()
	f.invokes = append(f.invokes, call)
	respond := f.respond
	f.mu.Unlock()
	if respond == nil {
		return nil, nil
	}
	return respond(&call)
}

// managerWith is the fixture's managerWith: a manager over the state with
// respond answering every invoke, and its fake clock.
func managerWith(state *cameraState, respond func(*recordedInvoke) (any, error)) (*manager, *fakeIO, *clocktest.Fake) {
	io := &fakeIO{state: state, respond: respond}
	clk := clocktest.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	return newManager(io, io, &heardEvents{}, clk, nil), io, clk
}

// endingsOf records every session end the manager announces
// (CameraStreamManagerTest.ts:273-280, matterjs-server at 9df552b).
func endingsOf(m *manager) func() []cameraSessionEnded {
	var mu sync.Mutex
	var seen []cameraSessionEnded
	heard(m).onEnded = func(e cameraSessionEnded) {
		e.life = nil // the identity is compared by the cases that name it
		mu.Lock()
		seen = append(seen, e)
		mu.Unlock()
	}
	return func() []cameraSessionEnded {
		mu.Lock()
		defer mu.Unlock()
		return append([]cameraSessionEnded(nil), seen...)
	}
}

// vanishedOf records the ids reported vanished
// (CameraStreamManagerTest.ts:282-289, matterjs-server at 9df552b).
func vanishedOf(m *manager) func() []uint16 {
	var mu sync.Mutex
	var seen []uint16
	heard(m).onVanished = func(s *lifecycle) {
		mu.Lock()
		seen = append(seen, s.id)
		mu.Unlock()
	}
	return func() []uint16 {
		mu.Lock()
		defer mu.Unlock()
		return append([]uint16(nil), seen...)
	}
}

// allocateVideo answers a VideoStreamAllocate with id.
func allocateVideo(id uint16) func(*recordedInvoke) (any, error) {
	return func(r *recordedInvoke) (any, error) {
		if r.command == cmdVideoStreamAllocate {
			return csdef.VideoStreamAllocateResponse{VideoStreamId: id}, nil
		}
		return nil, nil
	}
}

// liveStream is a reported H.265 live-view stream, 640x360 to 1920x1080,
// 1 to 30 fps, 800 kbit/s to 4 Mbit/s.
func liveStream(id uint16, refs int) allocatedVideoStream {
	return allocatedVideoStream{
		videoStreamID: id, overlays: noOverlays, streamUsage: liveView, videoCodec: h265,
		minResolution: resolution{640, 360}, maxResolution: resolution{1920, 1080},
		minFrameRate: 1, maxFrameRate: 30, minBitRate: 800000, maxBitRate: 4000000,
		keyFrameInterval: 4000, referenceCount: refs,
	}
}

// startDefaults is a ProvideOffer start of a live-view session.
func startDefaults(sdp string) startArgs {
	return startArgs{t: tTarget, connectionID: "conn-1", usage: liveView, sdp: &sdp, allowEviction: true}
}

var _ = intp
