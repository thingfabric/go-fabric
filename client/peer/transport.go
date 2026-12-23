// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package peer

import (
	"context"
	"errors"
	"fmt"
	"net"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/secure/sessionparams"
	"thingfabric.dev/go-fabric/transport/route"
)

// The TCP side of connecting to a peer: whether TCP is attempted, and what is
// learned about a peer that turns out not to serve it. The decision is
// matter.js's (packages/protocol/src/peer/Peer.ts:374-418 at effbe2151).

// ErrTCPUnsupported is a TCP session whose peer says in it that it has no TCP
// server. The attempt that got it closes the session, and [Peer.Connect] goes
// on over UDP where the caller allows that.
var ErrTCPUnsupported = errors.New("peer: the peer says in a TCP session that it has no TCP server")

// ErrNoTCP is a TCP attempt without a TCP dialer. It is a network error.
var ErrNoTCP = fmt.Errorf("%w: no TCP interface available", exchange.ErrNetwork)

// DialTCP opens a TCP connection to a peer's operational address; the
// channel it returns delivers its messages to the set's exchange manager
// ([exchange.Manager.HandleChannelMessage]).
type DialTCP func(ctx context.Context, addr *net.UDPAddr) (exchange.Channel, error)

// SetTransportPreference sets the peer's preferred transport for outgoing
// connections: [route.TransportTCP] is a soft hint — the connection
// falls back to UDP when the peer does not serve TCP — and anything else
// clears it.
func (p *Peer) SetTransportPreference(t route.Transport) {
	p.mu.Lock()
	p.preferTCP = t == route.TransportTCP
	p.mu.Unlock()
}

// TransportPreference is the preferred transport: TCP when set, else UDP.
func (p *Peer) TransportPreference() route.Transport {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.preferTCP {
		return route.TransportTCP
	}
	return route.TransportUDP
}

// MarkTCPUnsupported stops TCP attempts at the peer
// ([Peer.ResolveTransports]), also after a restart, because the mark is
// saved. A session in which the peer says that it serves TCP lifts it.
func (p *Peer) MarkTCPUnsupported() {
	p.mu.Lock()
	if !p.desc.TCPUnsupported {
		p.desc.TCPUnsupported = true
		p.changedLocked()
	}
	p.mu.Unlock()
}

// ResolveTransports is what to attempt a connection over, in this order; nil
// is UDP alone. A required transport leaves no choice. Otherwise TCP needs a
// preference, the call's or the peer's, and a peer that serves it. What the
// peer said in a session decides that, also against its DNS-SD record; the T
// key of the record counts only when no session said anything. UDP always
// follows TCP.
//
// matter.js tells an absent bit (tag 8 left out) from a cleared one; the
// module's session parameters are a bitmap and cannot, so a peer of Matter
// 1.5 or later whose bitmap names no TCP role counts as absent and its T
// record decides, while an older one counts as denying, as in matter.js
// (packages/protocol/src/session/SessionParameters.ts:56-63 at effbe2151).
func (p *Peer) ResolveTransports(required, preferred *route.Transport) []route.Transport {
	if required != nil && (*required == route.TransportTCP || *required == route.TransportUDP) {
		return []route.Transport{*required}
	}
	pref := p.TransportPreference()
	if preferred != nil {
		pref = *preferred
	}
	if pref != route.TransportTCP {
		return nil
	}
	tcp := []route.Transport{route.TransportTCP, route.TransportUDP}
	params := p.SessionParameters()
	p.mu.Lock()
	unsupported := p.desc.TCPUnsupported
	p.mu.Unlock()
	mdnsTCP := p.advertisesTCPServer()
	switch {
	case unsupported:
		return nil
	case params.SupportedTransports&sessionparams.TransportTCPServer != 0:
		return tcp
	case params.SupportedTransports&(sessionparams.TransportTCPClient|sessionparams.TransportTCPServer) != 0:
		return nil // reported, without the server role
	case params.SpecificationVersion != 0 && params.SpecificationVersion < sessionparams.MinTCPSpecificationVersion:
		return nil // pre-1.5: TCP cleared, a denial
	case mdnsTCP:
		return tcp
	}
	return nil
}

// tcpDenied reports whether the parameters of a TCP session say that the peer
// serves no TCP. Parameters that say nothing about it deny nothing, and a
// denial does not count while the peer's T key names a server
// (packages/protocol/src/peer/PeerConnection.ts:651-672 at effbe2151).
func (p *Peer) tcpDenied(reported *sessionparams.Parameters) bool {
	if reported == nil {
		return false
	}
	r := exchange.PeerParameters(reported)
	if r.SupportedTransports&sessionparams.TransportTCPServer != 0 {
		return false
	}
	if r.SupportedTransports == 0 && r.SpecificationVersion >= sessionparams.MinTCPSpecificationVersion {
		return false // absent (see ResolveTransports)
	}
	return !p.advertisesTCPServer()
}

// advertisesTCPServer reads the T key's TCP server bit: the live TXT record's
// while the service has one, for the descriptor follows it later; else the
// descriptor's.
func (p *Peer) advertisesTCPServer() bool {
	if p.service.HasTXTRecord() {
		t := p.service.TXTData().T
		return t != nil && t.TCPServer
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	dd := p.desc.DiscoveryData
	return dd != nil && dd.T != nil && dd.T.TCPServer
}
