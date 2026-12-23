// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package peer

import (
	"net"
	"slices"

	"thingfabric.dev/go-fabric/client/discovery"
	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/secure/sessionparams"
)

// Descriptor is what is known about a peer — a node on one of our fabrics —
// and what a [Store] keeps of it. matter.js keeps the same
// (packages/protocol/src/peer/PeerDescriptor.ts:39-75 at effbe2151) but for
// OperationalHost, and with CASE authenticated tags that it does not use.
type Descriptor struct {
	// Address says which node it is: our fabric index and its node id.
	Address exchange.PeerAddress
	// OperationalAddress is where the peer was last reached, nil when
	// unknown. It is an IP address and a port only: of a TCP session it has
	// the port discovery names, for the session's own may be a passing one,
	// and not that it was TCP.
	OperationalAddress *net.UDPAddr
	// OperationalHost is the discovered SRV target that owned the session's
	// address when the peer was last reached ([discovery.Address.Host]),
	// empty when unknown. It is this module's, ahead of matter.js, which
	// stores the address alone
	// (packages/protocol/src/peer/PeerDescriptor.ts:48 at effbe2151): while
	// discovery still advertises the host, its addresses are tried first on
	// reconnect (issue 478, a border router answering a node's instance with
	// an SRV to its own host).
	OperationalHost string
	// DiscoveryData is what the peer's operational TXT record announced, nil
	// when nothing is known.
	DiscoveryData *discovery.TXTData
	// ReportedSessionParameters are the session parameters of the last
	// session in which the peer sent any. They are not merged with those of a
	// session before: what the peer leaves out now is unknown.
	ReportedSessionParameters *sessionparams.Parameters
	// TCPUnsupported marks a peer that has said in a TCP session that it has
	// no TCP server, with a DNS-SD record that names none either
	// ([Peer.MarkTCPUnsupported]). No TCP is attempted until a session says
	// otherwise.
	TCPUnsupported bool
}

// clone deep-copies d.
func (d Descriptor) clone() Descriptor {
	if d.OperationalAddress != nil {
		a := *d.OperationalAddress
		a.IP = slices.Clone(a.IP)
		d.OperationalAddress = &a
	}
	if d.DiscoveryData != nil {
		d.DiscoveryData = cloneTXTData(d.DiscoveryData)
	}
	if d.ReportedSessionParameters != nil {
		p := *d.ReportedSessionParameters
		d.ReportedSessionParameters = &p
	}
	return d
}

// cloneTXTData deep-copies t: every field is a pointer, and a copy that
// shares one lets a write through it reach the original (review II,
// R2-C2-api-2157).
func cloneTXTData(t *discovery.TXTData) *discovery.TXTData {
	return &discovery.TXTData{
		VP:  clonePtr(t.VP),
		DT:  clonePtr(t.DT),
		DN:  clonePtr(t.DN),
		RI:  clonePtr(t.RI),
		PH:  clonePtr(t.PH),
		PI:  clonePtr(t.PI),
		SII: clonePtr(t.SII),
		SAI: clonePtr(t.SAI),
		SAT: clonePtr(t.SAT),
		T:   clonePtr(t.T),
		ICD: clonePtr(t.ICD),
	}
}

// clonePtr returns a pointer to a copy of *p, nil for nil.
func clonePtr[T any](p *T) *T {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}
