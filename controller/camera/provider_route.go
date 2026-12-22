// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matterjs-server, Copyright 2025-2026 Open Home Foundation, Apache-2.0.

package camera

import (
	"context"
	"fmt"

	wpdef "thingfabric.dev/go-fabric/cluster/spec/webrtctransportprovider"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/datatype"
)

// Provider is the raw route to one camera's WebRtcTransportProvider: the
// cluster's own commands, one typed method each, for a host that
// allocates its streams itself or re-offers a live session. A session it opens is registered with the
// controller's requestor, so the camera's signals arrive, on
// [Observer].Signal, since no [Session] holds it; the service's Close
// ends it.
type Provider struct {
	s *Service
	t target
}

// Provider is the raw route to the camera endpoint.
func (s *Service) Provider(node *client.Node, endpoint datatype.EndpointNumber) (*Provider, error) {
	t, err := targetOf(node, endpoint)
	if err != nil {
		return nil, err
	}
	return &Provider{s: s, t: t}, nil
}

// ProvideOffer sends the host's ProvideOffer: a new session's offer
// (WebRtcSessionId null) or a re-offer of a live one. The request is held
// to the cluster's model first — a refusal matches [ErrInvalidArgument]
// and sends nothing — and then gets the controller's requestor endpoint as
// its originating endpoint, its stream fields reconciled with the
// camera's cluster revision, and a new session registered with the
// requestor. notices are what the request states that the camera may
// ignore — a field the cluster describes for a new session only, on a
// re-offer — forwarded unchanged, for the host to log. After the
// service's Close it is [ErrClosed] and sends nothing: a session it opened
// then is one nothing would end (review II, R2-P1-cam-b-04). It follows
// the session rule of matterjs-server's send_webrtc_provider_command for
// ProvideOffer (docs/websockets_api.md:1895 of matterjs-server at
// 0bd06f2: the server fills in the originating endpoint).
func (p *Provider) ProvideOffer(ctx context.Context, req wpdef.ProvideOfferRequest) (resp wpdef.ProvideOfferResponse, notices []string, err error) {
	notices, err = providerSend(p, req, func() error {
		a, err := p.establish(ctx, provideOffer(req))
		if err == nil {
			resp = wpdef.ProvideOfferResponse{WebRtcSessionId: a.sessionID, VideoStreamId: a.videoID, AudioStreamId: a.audioID}
		}
		return err
	})
	return resp, notices, err
}

// SolicitOffer sends the host's SolicitOffer, as [Provider.ProvideOffer]
// sends an offer: held to the model, its originating endpoint the
// controller's requestor endpoint, its stream fields reconciled and its
// session registered with the requestor. The model gives SolicitOffer no
// field gated on another, so there are no notices. After the service's
// Close it is [ErrClosed].
func (p *Provider) SolicitOffer(ctx context.Context, req wpdef.SolicitOfferRequest) (resp wpdef.SolicitOfferResponse, err error) {
	_, err = providerSend(p, req, func() error {
		a, err := p.establish(ctx, solicitOffer(req))
		if err == nil {
			resp = wpdef.SolicitOfferResponse{WebRtcSessionId: a.sessionID, DeferredOffer: a.deferred, VideoStreamId: a.videoID, AudioStreamId: a.audioID}
		}
		return err
	})
	return resp, err
}

// ProvideAnswer sends the host's ProvideAnswer for a session of the
// camera, held to the model first; the session need not be one this
// controller opened. After the service's Close it is [ErrClosed].
func (p *Provider) ProvideAnswer(ctx context.Context, req wpdef.ProvideAnswerRequest) error {
	_, err := providerSend(p, req, func() error { return p.s.io.command(ctx, p.t, req) })
	return err
}

// ProvideICECandidates sends the host's ProvideIceCandidates for a session
// of the camera as one command, held to the model first (at least one
// candidate; a non-null sdpMid of at least one character). After the
// service's Close it is [ErrClosed].
func (p *Provider) ProvideICECandidates(ctx context.Context, req wpdef.ProvideIceCandidatesRequest) error {
	_, err := providerSend(p, req, func() error { return p.s.io.command(ctx, p.t, req) })
	return err
}

// providerSend holds req to its command's model (checkProviderRequest,
// the check [CheckProviderRequest] makes) and then sends it.
func providerSend[R ProviderRequest](p *Provider, req R, send func() error) (notices []string, err error) {
	// Close waits for a command that passed this check: an offer it
	// answers after Close began ends its session (review II,
	// R2-P2-stop-03).
	if !p.s.enter() {
		return nil, ErrClosed
	}
	defer p.s.ending.Done()
	if _, notices, err = checkProviderRequest(req, fmt.Sprintf("node 0x%016X endpoint %d", p.t.nodeID, p.t.endpointID)); err != nil {
		return nil, err
	}
	return notices, send()
}

// establish sends a host's offer through the session layer, which registers
// its session. The registry does not hold it, and hears its id only: a
// session still recorded under the id is one the camera lost.
func (p *Provider) establish(ctx context.Context, o offer) (offerAnswer, error) {
	return p.s.ps.establish(ctx, p.t, o, func(id uint16) *lifecycle {
		p.s.m.sessions.issued(sessionKey{p.t, id})
		return nil
	})
}

// EndSession is a host's own EndSession for a session of the camera (a
// generic device command): it is sent as given, its error passed on, and
// the controller's records for the session go with it, the end announced
// as [Service.StopSession] announces one. requestedBy is the owner
// asking (the zero Owner for none). After the service's Close it is [ErrClosed], as
// [Service.StopSession] is. Mirrors matterjs-server
// packages/ws-controller/src/camera/CameraStreamManager.ts:2302-2316 at
// 0bd06f2.
func (p *Provider) EndSession(ctx context.Context, req wpdef.EndSessionRequest, requestedBy Owner) error {
	if p.s.isClosed() {
		return ErrClosed
	}
	return p.s.m.endSessionForClient(ctx, p.t, req.WebRtcSessionId, requestedBy.name, func(ctx context.Context) error {
		return p.s.ps.endSession(ctx, sessionKey{p.t, req.WebRtcSessionId}, req.Reason)
	})
}
