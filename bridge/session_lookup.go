// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/secure/channel"
	"thingfabric.dev/go-fabric/secure/operational"
)

// OperationalSessionLookup is the [SessionLookup] over the module's session
// table, with every capability the bridge asks a lookup for: the session's
// descriptor ([SessionDescriptorResolver]), the peer's MRP schedule
// ([SessionPeerScheduleResolver]) and transports ([SessionTransportResolver]),
// and the marks of its activity ([SessionActivityMarker]). The zero value
// knows no session, and [Bridge.Start] refuses it
// ([ErrSessionDescriptorResolverMissing]).
type OperationalSessionLookup struct{ sessions *operational.Manager }

var _ interface {
	SessionLookup
	SessionDescriptorResolver
	SessionPeerScheduleResolver
	SessionTransportResolver
	SessionActivityMarker
} = (*OperationalSessionLookup)(nil)

// NewOperationalSessionLookup looks sessions up in sessions.
func NewOperationalSessionLookup(sessions *operational.Manager) *OperationalSessionLookup {
	return &OperationalSessionLookup{sessions: sessions}
}

// entry is the open session sessionID, nil for none.
func (l *OperationalSessionLookup) entry(sessionID datatype.SessionID) *operational.Entry {
	if l == nil || l.sessions == nil {
		return nil
	}
	e, err := l.sessions.Get(sessionID)
	if err != nil || e.Session() == nil {
		return nil
	}
	return e
}

// Lookup implements [SessionLookup].
func (l *OperationalSessionLookup) Lookup(sessionID datatype.SessionID) (*channel.Session, bool) {
	e := l.entry(sessionID)
	if e == nil {
		return nil, false
	}
	return e.Session(), true
}

// DescriptorFor implements [SessionDescriptorResolver].
func (l *OperationalSessionLookup) DescriptorFor(sessionID datatype.SessionID) (SessionDescriptor, bool) {
	e := l.entry(sessionID)
	if e == nil {
		return SessionDescriptor{}, false
	}
	return entryDescriptor(e), true
}

// entryDescriptor is what e says about its peer, one state the session had: of
// its parts only the fabric changes while the session lives — AddNOC adopts a
// PASE session onto one ([operational.Manager.AdoptFabricIndex]) — and that is
// read once, under the entry's lock.
func entryDescriptor(e *operational.Entry) SessionDescriptor {
	mode := datatype.AuthModeCASE
	if e.IsPASE() {
		mode = datatype.AuthModePASE
	}
	return SessionDescriptor{
		AuthMode:    mode,
		Fabric:      e.FabricIndex(),
		PeerNodeID:  e.Session().PeerNodeID(),
		PeerCATs:    e.Session().PeerCATs(),
		LocalNodeID: e.Session().LocalNodeID(),
	}
}

// PeerMRPSchedule implements [SessionPeerScheduleResolver].
func (l *OperationalSessionLookup) PeerMRPSchedule(sessionID datatype.SessionID) (operational.PeerSchedule, bool) {
	e := l.entry(sessionID)
	if e == nil {
		return operational.PeerSchedule{}, false
	}
	return e.PeerMRPSchedule(), true
}

// TransportParametersFor implements [SessionTransportResolver].
func (l *OperationalSessionLookup) TransportParametersFor(sessionID datatype.SessionID) (transports uint16, maxTCPMessageSize uint32, ok bool) {
	e := l.entry(sessionID)
	if e == nil {
		return 0, 0, false
	}
	transports, maxTCPMessageSize = e.PeerTransportParameters()
	return transports, maxTCPMessageSize, transports != 0 || maxTCPMessageSize != 0
}

// MarkActiveRx implements [SessionActivityMarker].
func (l *OperationalSessionLookup) MarkActiveRx(sessionID datatype.SessionID) {
	if e := l.entry(sessionID); e != nil {
		e.MarkActiveRx()
	}
}

// MarkActiveTx implements [SessionActivityMarker].
func (l *OperationalSessionLookup) MarkActiveTx(sessionID datatype.SessionID) {
	if e := l.entry(sessionID); e != nil {
		e.MarkActiveTx()
	}
}

// SessionActivityMarker is an optional capability a [SessionLookup] can
// implement so the wire paths can refresh a session's activity
// timestamps: MarkActiveRx after every successfully decrypted and
// authenticated inbound message, MarkActiveTx after every outbound
// secure send. The operational manager's idle reaper reads the
// timestamp to evict dead sessions; the Rx half additionally feeds the
// MRP peer-active determination. Mirrors matter.js
// packages/protocol/src/session/Session.ts:142-148
// notifyActivity(messageReceived) — `timestamp` refreshes in both
// directions, `activeTimestamp` (peer activity) only on receive —
// invoked from ExchangeManager.ts:363 (receive, duplicates included) and
// MessageExchange.ts:430 (sends) at effbe2151.
type SessionActivityMarker interface {
	MarkActiveRx(sessionID datatype.SessionID)
	MarkActiveTx(sessionID datatype.SessionID)
}

// SessionPeerScheduleResolver is an optional capability a [SessionLookup] can
// implement: the peer's MRP schedule of a session as it is now, ok false for a
// session it does not know. The bridge retransmits on its base interval
// ([operational.PeerSchedule.BaseInterval]), and bounds the wait for a chunk's
// StatusResponse by the whole of it, as matter.js's maxResponseTimeOf does
// (review II, F-db021da0-13). Without it both take the specification's
// defaults.
type SessionPeerScheduleResolver interface {
	PeerMRPSchedule(sessionID datatype.SessionID) (operational.PeerSchedule, bool)
}
