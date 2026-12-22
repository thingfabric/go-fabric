// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matterjs-server, Copyright 2025-2026 Open Home Foundation, Apache-2.0.

package camera

import (
	"thingfabric.dev/go-fabric/cluster/spec"
	wpdef "thingfabric.dev/go-fabric/cluster/spec/webrtctransportprovider"
	"thingfabric.dev/go-fabric/datatype"
)

// offer is a command that establishes a WebRTC session, or offers a live
// one again: a ProvideOffer when sdp is set, a SolicitOffer, which asks the
// camera for the offer, when it is nil. The session layer works on it and
// makes the cluster's request when it sends (request).
type offer struct {
	sdp *string
	// live is the session a ProvideOffer offers again; nil asks for a new
	// one.
	live         *uint16
	usage        *wpdef.StreamUsageEnum
	video, audio offeredStreams
	iceServers   *[]wpdef.ICEServerStruct
	icePolicy    *string
	metadata     *bool
	// origin is the endpoint of the controller's requestor; the session
	// layer states it, whatever a host stated.
	origin datatype.EndpointNumber
}

// offeredStreams is what an offer states of one media kind: the list of
// cluster revision 2, or the id it deprecates (null: the camera chooses).
type offeredStreams struct {
	list *[]uint16
	id   *spec.Nullable[uint16]
}

// provideOffer is a host's ProvideOffer.
func provideOffer(r wpdef.ProvideOfferRequest) offer {
	o := offer{
		sdp: &r.Sdp, usage: r.StreamUsage, iceServers: r.IceServers, icePolicy: r.IceTransportPolicy, metadata: r.MetadataEnabled,
		video: offeredStreams{r.VideoStreams, r.VideoStreamId}, audio: offeredStreams{r.AudioStreams, r.AudioStreamId},
	}
	if !r.WebRtcSessionId.Null {
		o.live = &r.WebRtcSessionId.Value
	}
	return o
}

// solicitOffer is a host's SolicitOffer.
func solicitOffer(r wpdef.SolicitOfferRequest) offer {
	return offer{
		usage: &r.StreamUsage, iceServers: r.IceServers, icePolicy: r.IceTransportPolicy, metadata: r.MetadataEnabled,
		video: offeredStreams{r.VideoStreams, r.VideoStreamId}, audio: offeredStreams{r.AudioStreams, r.AudioStreamId},
	}
}

// request is the command the camera gets.
func (o offer) request() spec.RequestPayload {
	if o.sdp == nil {
		r := wpdef.SolicitOfferRequest{
			OriginatingEndpointId: o.origin, IceServers: o.iceServers, IceTransportPolicy: o.icePolicy, MetadataEnabled: o.metadata,
			VideoStreams: o.video.list, VideoStreamId: o.video.id, AudioStreams: o.audio.list, AudioStreamId: o.audio.id,
		}
		if o.usage != nil {
			r.StreamUsage = *o.usage
		}
		return r
	}
	r := wpdef.ProvideOfferRequest{
		// Mandatory and nullable (§11.5.6.3.1): null asks for a new session.
		WebRtcSessionId: spec.Nullable[uint16]{Null: true}, Sdp: *o.sdp, StreamUsage: o.usage, OriginatingEndpointId: &o.origin,
		IceServers: o.iceServers, IceTransportPolicy: o.icePolicy, MetadataEnabled: o.metadata,
		VideoStreams: o.video.list, VideoStreamId: o.video.id, AudioStreams: o.audio.list, AudioStreamId: o.audio.id,
	}
	if o.live != nil {
		r.WebRtcSessionId = spec.Nullable[uint16]{Value: *o.live}
	}
	return r
}

// offerAnswer is the camera's answer to an offer: the session's id, the
// streams the camera names, and, for a SolicitOffer, whether its offer
// comes later.
type offerAnswer struct {
	sessionID        uint16
	videoID, audioID *spec.Nullable[uint16]
	deferred         bool
}
