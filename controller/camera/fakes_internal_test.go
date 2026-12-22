// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package camera

import (
	"context"
	"fmt"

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

func (f *fakeIO) endSession(ctx context.Context, t target, id uint16, reason uint8) error {
	_, err := f.invoke(ctx, recordedInvoke{t: t, command: callEndSession, fields: wpdef.EndSessionRequest{WebRtcSessionId: id, Reason: reason}})
	return err
}

func (f *fakeIO) abandon(_ target, id uint16) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.abandoned = append(f.abandoned, id)
}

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
	onVanished func(managedSession)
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

func (h *heardEvents) sessionVanished(s managedSession) {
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
