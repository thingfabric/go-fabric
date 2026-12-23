// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/secure/channel"
	"thingfabric.dev/go-fabric/secure/operational"
)

// OperationalSessionLookup is the [SessionLookup] over the module's session
// table. The zero value knows no session, and [Bridge.AttachSessionLookup]
// refuses it.
type OperationalSessionLookup struct{ sessions *operational.Manager }

var _ SessionLookup = (*OperationalSessionLookup)(nil)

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

// DescriptorFor implements [SessionLookup].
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

// PeerMRPSchedule implements [SessionLookup].
func (l *OperationalSessionLookup) PeerMRPSchedule(sessionID datatype.SessionID) (operational.PeerSchedule, bool) {
	e := l.entry(sessionID)
	if e == nil {
		return operational.PeerSchedule{}, false
	}
	return e.PeerMRPSchedule(), true
}

// TransportParametersFor implements [SessionLookup].
func (l *OperationalSessionLookup) TransportParametersFor(sessionID datatype.SessionID) (transports uint16, maxTCPMessageSize uint32, ok bool) {
	e := l.entry(sessionID)
	if e == nil {
		return 0, 0, false
	}
	transports, maxTCPMessageSize = e.PeerTransportParameters()
	return transports, maxTCPMessageSize, transports != 0 || maxTCPMessageSize != 0
}

// MarkActiveRx implements [SessionLookup].
func (l *OperationalSessionLookup) MarkActiveRx(sessionID datatype.SessionID) {
	if e := l.entry(sessionID); e != nil {
		e.MarkActiveRx()
	}
}

// MarkActiveTx implements [SessionLookup].
func (l *OperationalSessionLookup) MarkActiveTx(sessionID datatype.SessionID) {
	if e := l.entry(sessionID); e != nil {
		e.MarkActiveTx()
	}
}
