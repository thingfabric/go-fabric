// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from matterjs-server, Copyright 2025-2026 Open Home Foundation, Apache-2.0.

package camera

import (
	"context"
	"fmt"
	"reflect"
	"slices"

	"thingfabric.dev/go-fabric/cluster/spec"
	csdef "thingfabric.dev/go-fabric/cluster/spec/cameraavstreammanagement"
	wpdef "thingfabric.dev/go-fabric/cluster/spec/webrtctransportprovider"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/tlv"
)

// The commands, spelled as matterjs-server's manager names them, so a case
// reads like its source. A fake camera is scripted by these names and
// answers with the generated response; the adapters below turn that into
// the calls the package makes.
const (
	cmdVideoStreamAllocate      = "videoStreamAllocate"
	cmdVideoStreamDeallocate    = "videoStreamDeallocate"
	cmdAudioStreamAllocate      = "audioStreamAllocate"
	cmdAudioStreamDeallocate    = "audioStreamDeallocate"
	cmdSnapshotStreamAllocate   = "snapshotStreamAllocate"
	cmdSnapshotStreamDeallocate = "snapshotStreamDeallocate"
	cmdCaptureSnapshot          = "captureSnapshot"
	callProvideOffer            = "provideOffer"
	callSolicitOffer            = "solicitOffer"
	callEndSession              = "endSession"
)

// offerCommand is the command an offer is sent as.
func offerCommand(o offer) string {
	if o.sdp == nil {
		return callSolicitOffer
	}
	return callProvideOffer
}

// offerOf is the offer of a generated request.
func offerOf(req spec.Encodable) offer {
	switch r := req.(type) {
	case wpdef.ProvideOfferRequest:
		return provideOffer(r)
	case wpdef.SolicitOfferRequest:
		return solicitOffer(r)
	default:
		panic(fmt.Sprintf("%T is no offer", req))
	}
}

// answerOf is the answer a scripted response is, nil for none.
func answerOf(resp any) *offerAnswer {
	switch r := resp.(type) {
	case nil:
		return nil
	case wpdef.ProvideOfferResponse:
		return &offerAnswer{sessionID: r.WebRtcSessionId, videoID: r.VideoStreamId, audioID: r.AudioStreamId}
	case wpdef.SolicitOfferResponse:
		return &offerAnswer{sessionID: r.WebRtcSessionId, videoID: r.VideoStreamId, audioID: r.AudioStreamId, deferred: r.DeferredOffer}
	default:
		panic(fmt.Sprintf("%T is no answer to an offer", resp))
	}
}

// unregistered is a registered callback for a session no registration
// names.
func unregistered(hear func(uint16)) func(uint16) *lifecycle {
	return func(id uint16) *lifecycle {
		if hear != nil {
			hear(id)
		}
		return nil
	}
}

func (f *fakeIO) allocateVideo(ctx context.Context, t target, req csdef.VideoStreamAllocateRequest) (uint16, error) {
	r, err := scripted[csdef.VideoStreamAllocateResponse](f.invoke(ctx, recordedInvoke{t: t, command: cmdVideoStreamAllocate, fields: req}))("VideoStream")
	return r.VideoStreamId, err
}

func (f *fakeIO) allocateAudio(ctx context.Context, t target, req csdef.AudioStreamAllocateRequest) (uint16, error) {
	r, err := scripted[csdef.AudioStreamAllocateResponse](f.invoke(ctx, recordedInvoke{t: t, command: cmdAudioStreamAllocate, fields: req}))("AudioStream")
	return r.AudioStreamId, err
}

func (f *fakeIO) allocateSnapshot(ctx context.Context, t target, req csdef.SnapshotStreamAllocateRequest) (uint16, error) {
	r, err := scripted[csdef.SnapshotStreamAllocateResponse](f.invoke(ctx, recordedInvoke{t: t, command: cmdSnapshotStreamAllocate, fields: req}))("SnapshotStream")
	return r.SnapshotStreamId, err
}

// scripted is a scripted answer to an allocation as clientIO returns it.
func scripted[R any](resp any, err error) func(stream string) (R, error) {
	return func(stream string) (R, error) {
		r, ok := resp.(R)
		if err == nil && !ok {
			err = unanswered("%sAllocate returned no %sID", stream, stream)
		}
		return r, err
	}
}

func (f *fakeIO) deallocate(ctx context.Context, t target, kind StreamKind, id uint16) error {
	call := recordedInvoke{t: t}
	switch kind {
	case StreamVideo:
		call.command, call.fields = cmdVideoStreamDeallocate, csdef.VideoStreamDeallocateRequest{VideoStreamId: id}
	case StreamAudio:
		call.command, call.fields = cmdAudioStreamDeallocate, csdef.AudioStreamDeallocateRequest{AudioStreamId: id}
	default:
		call.command, call.fields = cmdSnapshotStreamDeallocate, csdef.SnapshotStreamDeallocateRequest{SnapshotStreamId: id}
	}
	_, err := f.invoke(ctx, call)
	return err
}

func (f *fakeIO) captureSnapshot(ctx context.Context, t target, req csdef.CaptureSnapshotRequest) (csdef.CaptureSnapshotResponse, error) {
	resp, err := f.invoke(ctx, recordedInvoke{t: t, command: cmdCaptureSnapshot, fields: req})
	r, _ := resp.(csdef.CaptureSnapshotResponse)
	return r, err
}

func (f *fakeIO) establish(ctx context.Context, t target, o offer, registered func(uint16) *lifecycle) (offerAnswer, error) {
	resp, err := f.invoke(ctx, recordedInvoke{t: t, command: offerCommand(o), fields: o.request(), establishing: registered})
	if err != nil {
		return offerAnswer{}, err
	}
	a := answerOf(resp)
	if a == nil {
		return offerAnswer{}, stackError("the camera named no session")
	}
	if registered != nil {
		registered(a.sessionID)
	}
	return *a, nil
}

func (f *fakeIO) endSession(ctx context.Context, k sessionKey, reason uint8) error {
	_, err := f.invoke(ctx, recordedInvoke{t: k.target, command: callEndSession, fields: wpdef.EndSessionRequest{WebRtcSessionId: k.id, Reason: reason}})
	return err
}

func (f *fakeIO) abandon(k sessionKey) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.abandoned = append(f.abandoned, k.id)
}

func (*fakeIO) sweepAgain(target) {}

// scriptedLink is a node reached by script: send answers a command with
// its generated response, nil for a status, and reread stands for the read
// of a stream list. The answer passes through the encoder, so clientIO
// decodes it as it decodes a camera's.
type scriptedLink struct {
	send   func(ctx context.Context, t target, cluster datatype.ClusterID, command datatype.CommandID, fields spec.Encodable) (any, error)
	reread func(ctx context.Context, t target, attr datatype.AttributeID) error
}

func (l *scriptedLink) invoke(ctx context.Context, t target, req spec.RequestPayload, _ client.InvokeOptions) (client.Result, error) {
	cluster, command := req.RequestCommand()
	resp, err := l.send(ctx, t, cluster, command, req)
	if err != nil || resp == nil {
		return client.Result{}, err
	}
	res := client.Result{HasFields: true}
	switch resp.(type) {
	case csdef.VideoStreamAllocateResponse:
		res.Command = csdef.CmdVideoStreamAllocateResponse
	case csdef.AudioStreamAllocateResponse:
		res.Command = csdef.CmdAudioStreamAllocateResponse
	case csdef.SnapshotStreamAllocateResponse:
		res.Command = csdef.CmdSnapshotStreamAllocateResponse
	case wpdef.ProvideOfferResponse:
		res.Command = wpdef.CmdProvideOfferResponse
	case wpdef.SolicitOfferResponse:
		res.Command = wpdef.CmdSolicitOfferResponse
	default:
		panic(fmt.Sprintf("no response command for %T", resp))
	}
	enc := tlv.NewEncoder()
	resp.(spec.Encodable).EncodeTLV(enc, tlv.AnonymousTag())
	wire, err := enc.Bytes()
	if err != nil {
		return client.Result{}, err
	}
	res.Fields, err = spec.ReadElement(tlv.NewDecoder(wire))
	return res, err
}

func (l *scriptedLink) readAVSM(ctx context.Context, t target, attr datatype.AttributeID) error {
	if l.reread == nil {
		return nil
	}
	return l.reread(ctx, t, attr)
}

// heardEvents are a manager's events, each heard by a function a case
// sets; nil hears nothing.
type heardEvents struct {
	onEnded    func(cameraSessionEnded)
	onEvicted  func(StreamEvicted)
	onVanished func(*lifecycle)
}

func (h *heardEvents) sessionEnded(e cameraSessionEnded) {
	if h.onEnded != nil {
		h.onEnded(e)
	}
}

func (h *heardEvents) streamEvicted(e StreamEvicted) {
	if h.onEvicted != nil {
		h.onEvicted(e)
	}
}

func (h *heardEvents) sessionVanished(s *lifecycle) {
	if h.onVanished != nil {
		h.onVanished(s)
	}
}

// heard are the events of a manager built over heardEvents.
func heard(m *manager) *heardEvents { return m.events.(*heardEvents) }

// pending is the number of endpoints with work held or waiting: the
// pendingLockCount hook of the ported cases.
func (l *endpointLocks) pending() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.m)
}

// leasedEndpoints is the number of endpoints with leases: the
// leasedEndpointCount hook of the ported cases.
func (m *manager) leasedEndpoints() int {
	m.leases.mu.Lock()
	defer m.leases.mu.Unlock()
	return len(m.leases.held)
}

// ownsStream reports whether the manager allocated the stream.
func (m *manager) ownsStream(t target, kind StreamKind, id uint16) bool {
	return m.leases.owns(t, streamRef{kind, id})
}

// beginAt registers a start; the case names no key in use.
func beginAt(r *sessionRegistry, node datatype.NodeID, ep datatype.EndpointNumber, connectionID, key string) *lifecycle {
	s, err := r.begin(sessionScope{target{node, ep}, sessionOwner{connectionID, key}})
	if err != nil {
		panic(err)
	}
	return s
}

// get is the tracked session of the id.
func (r *sessionRegistry) get(k sessionKey) (*lifecycle, bool) {
	r.mu.Lock()
	defer r.unlock()
	return r.tracked.Get(k)
}

// trackedSessions are the tracked sessions, in their order.
func (r *sessionRegistry) trackedSessions() []*lifecycle {
	r.mu.Lock()
	defer r.unlock()
	return slices.Collect(r.tracked.Values())
}

// clientSessionKeyInUse reports whether a session of the connection has
// the key.
func (r *sessionRegistry) clientSessionKeyInUse(connectionID, key string) bool {
	r.mu.Lock()
	defer r.unlock()
	return r.keyInUse(sessionOwner{connectionID, key})
}

// clientSessionID is the id of the tracked session the owner named key;
// false while it is still being established.
func (m *manager) clientSessionID(t target, owner, key string) (uint16, bool) {
	s, tracked := m.sessions.find(sessionScope{t, sessionOwner{owner, key}})
	if !tracked {
		return 0, false
	}
	return s.id, true
}

// keyedSession is a session found by its owner's key: tracked, or still
// being established.
type keyedSession struct{ session, pending *lifecycle }

func byClientKey(r *sessionRegistry, node datatype.NodeID, ep datatype.EndpointNumber, connectionID, key string) (keyedSession, bool) {
	switch s, tracked := r.find(sessionScope{target{node, ep}, sessionOwner{connectionID, key}}); {
	case s == nil:
		return keyedSession{}, false
	case tracked:
		return keyedSession{session: s}, true
	default:
		return keyedSession{pending: s}, true
	}
}

// cancelled cancels a start and returns the wait for its end.
func cancelled(r *sessionRegistry, s *lifecycle) func(context.Context) (bool, error) {
	if !r.cancel(s) {
		return func(context.Context) (bool, error) { return false, nil }
	}
	return s.givenUp
}

// key names a session of the endpoint.
func (*providerSessions) key(t target, id uint16) sessionKey { return sessionKey{t, id} }

// withReported completes a state a case wrote as the policies read it with
// the report a camera would have sent for it; a state read from a report
// has its own.
func withReported(st *cameraState) *cameraState {
	if st == nil || !reflect.DeepEqual(st.reported, avsmState{}) {
		return st
	}
	var r avsmState
	state := func(stated bool, id datatype.AttributeID, set func()) {
		if !stated {
			r.absent = append(r.absent, id)
			return
		}
		set()
	}
	flag := func(id datatype.AttributeID, v, to *bool) { state(v != nil, id, func() { *to = *v }) }
	flag(csdef.AttrSoftRecordingPrivacyModeEnabled, st.privacy.softRecording, &r.SoftRecordingPrivacyModeEnabled)
	flag(csdef.AttrSoftLivestreamPrivacyModeEnabled, st.privacy.softLivestream, &r.SoftLivestreamPrivacyModeEnabled)
	flag(csdef.AttrHardPrivacyModeOn, st.privacy.hard, &r.HardPrivacyModeOn)
	state(st.maxConcurrentEncoders.set, csdef.AttrMaxConcurrentEncoders, func() { r.MaxConcurrentEncoders = uint8(st.maxConcurrentEncoders.value) })
	state(st.maxEncodedPixelRate.set, csdef.AttrMaxEncodedPixelRate, func() { r.MaxEncodedPixelRate = uint32(st.maxEncodedPixelRate.value) })
	state(st.maxNetworkBandwidth.set, csdef.AttrMaxNetworkBandwidth, func() { r.MaxNetworkBandwidth = uint32(st.maxNetworkBandwidth.value) })
	state(st.twoWayTalkSupport != nil, csdef.AttrTwoWayTalkSupport, func() { r.TwoWayTalkSupport = *st.twoWayTalkSupport })
	state(st.minViewport != nil, csdef.AttrMinViewportResolution, func() { r.MinViewportResolution = wireResolution(*st.minViewport) })
	state(st.sensor != nil, csdef.AttrVideoSensorParams, func() {
		r.VideoSensorParams = csdef.VideoSensorParamsStruct{SensorWidth: uint16(st.sensor.width), SensorHeight: uint16(st.sensor.height), MaxFps: uint16(st.sensor.maxFPS)}
		if st.sensor.maxHDRFPS != nil {
			r.VideoSensorParams.MaxHdrfps = ptr(uint16(*st.sensor.maxHDRFPS))
		}
	})
	state(st.microphone != nil, csdef.AttrMicrophoneCapabilities, func() {
		r.MicrophoneCapabilities = csdef.AudioCapabilitiesStruct{MaxNumberOfChannels: uint8(st.microphone.maxNumberOfChannels), SupportedCodecs: st.microphone.supportedCodecs}
		for _, v := range st.microphone.supportedSampleRates {
			r.MicrophoneCapabilities.SupportedSampleRates = append(r.MicrophoneCapabilities.SupportedSampleRates, uint32(v))
		}
		for _, v := range st.microphone.supportedBitDepths {
			r.MicrophoneCapabilities.SupportedBitDepths = append(r.MicrophoneCapabilities.SupportedBitDepths, uint8(v))
		}
	})
	r.SupportedStreamUsages, r.StreamUsagePriorities = st.supportedStreamUsages, st.streamUsagePriorities
	for _, p := range st.rateDistortionPoints {
		r.RateDistortionTradeOffPoints = append(r.RateDistortionTradeOffPoints, csdef.RateDistortionTradeOffPointsStruct{Codec: p.codec, Resolution: wireResolution(p.resolution), MinBitRate: uint32(p.minBitRate)})
	}
	for _, s := range st.snapshotCapabilities {
		r.SnapshotCapabilities = append(r.SnapshotCapabilities, csdef.SnapshotCapabilitiesStruct{
			Resolution: wireResolution(s.resolution), MaxFrameRate: uint16(s.maxFrameRate), ImageCodec: s.imageCodec,
			RequiresEncodedPixels: s.requiresEncodedPixels, RequiresHardwareEncoder: ptr(s.requiresHardwareEncoder),
		})
	}
	for _, s := range st.video {
		r.AllocatedVideoStreams = append(r.AllocatedVideoStreams, csdef.VideoStreamStruct{
			VideoStreamId: s.videoStreamID, StreamUsage: s.streamUsage, VideoCodec: s.videoCodec, MinFrameRate: uint16(s.minFrameRate), MaxFrameRate: uint16(s.maxFrameRate),
			MinResolution: wireResolution(s.minResolution), MaxResolution: wireResolution(s.maxResolution), MinBitRate: uint32(s.minBitRate), MaxBitRate: uint32(s.maxBitRate),
			KeyFrameInterval: uint16(s.keyFrameInterval), ReferenceCount: uint8(s.referenceCount), WatermarkEnabled: wireFlag(s.overlays.watermark), OsdEnabled: wireFlag(s.overlays.osd),
		})
	}
	for _, s := range st.audio {
		r.AllocatedAudioStreams = append(r.AllocatedAudioStreams, csdef.AudioStreamStruct{
			AudioStreamId: s.audioStreamID, StreamUsage: s.streamUsage, AudioCodec: s.audioCodec, ChannelCount: uint8(s.channelCount),
			SampleRate: uint32(s.sampleRate), BitRate: uint32(s.bitRate), BitDepth: uint8(s.bitDepth), ReferenceCount: uint8(s.referenceCount),
		})
	}
	for _, s := range st.snapshot {
		r.AllocatedSnapshotStreams = append(r.AllocatedSnapshotStreams, csdef.SnapshotStreamStruct{
			SnapshotStreamId: s.snapshotStreamID, ImageCodec: s.imageCodec, FrameRate: uint16(s.frameRate), MinResolution: wireResolution(s.minResolution), MaxResolution: wireResolution(s.maxResolution),
			Quality: uint8(s.quality), ReferenceCount: uint8(s.referenceCount), EncodedPixels: s.encodedPixels, HardwareEncoder: s.hardwareEncoder,
			WatermarkEnabled: wireFlag(s.overlays.watermark), OsdEnabled: wireFlag(s.overlays.osd),
		})
	}
	out := *st
	out.reported = r
	return &out
}
