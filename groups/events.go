// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Copyright 2022-2023 Project CHIP Authors, Apache-2.0.

package groups

import (
	"net"
	"slices"

	"thingfabric.dev/go-fabric/datatype"
)

// GroupcastTestResultEnum values (groupcast.element.ts), the outcome a
// received group message is reported with.
const (
	TestResultSuccess        uint8 = 0
	TestResultGeneralError   uint8 = 1
	TestResultMessageReplay  uint8 = 2
	TestResultFailedAuth     uint8 = 3
	TestResultNoAvailableKey uint8 = 4
	TestResultSendFailure    uint8 = 5
)

// GroupMessageEvent is the outcome of one received group message. Mirrors
// matter.js GroupMessageEventInfo (packages/protocol/src/session/
// SessionManager.ts), which SessionManager.onGroupMessage carries to the
// Groupcast server's GroupcastTesting.
type GroupMessageEvent struct {
	// Result is a GroupcastTestResultEnum value.
	Result uint8
	// FabricIndex names the fabric whose key set authenticated the
	// message, 0 when none did: then the event is the rejection of a
	// message no candidate key passed ([DecodeError.Event]), and its
	// listener reports it on its own fabric with [GroupMessageEvent
	// .ResultFor].
	FabricIndex datatype.FabricIndex
	// GroupID is the authenticated destination group (HasGroupID).
	GroupID    datatype.GroupID
	HasGroupID bool
	// HeaderGroupID is the group id a rejected message names
	// (HasHeaderGroupID) — fit to derive the arrival address, never to
	// report as the group: the destination a candidate key authenticated,
	// else the id of an unobfuscated wire header.
	HeaderGroupID    datatype.GroupID
	HasHeaderGroupID bool
	// HeaderGroupFabricIndex is the fabric whose candidate key
	// authenticated HeaderGroupID, so it owns the id; 0 for an id from a
	// plain header. Mirrors matter.js GroupMessageRejection.Group
	// .fabricIndex (packages/protocol/src/session/GroupSession.ts:58-65 at
	// effbe2151).
	HeaderGroupFabricIndex datatype.FabricIndex
	// CandidateFabrics are, for a rejected message, the fabrics with at
	// least one candidate key — a key with the message's session id whose
	// key set GroupKeyMap maps to a group. Mirrors matter.js
	// GroupMessageRejection.candidateFabrics (GroupSession.ts:43-47 at
	// effbe2151).
	CandidateFabrics []datatype.FabricIndex
	// SourceIP is the sender's address, when known.
	SourceIP net.IP
	// HasPath reports that EndpointID, ClusterID and ElementID name the
	// command the message dispatched; HasEndpoint whether EndpointID is
	// set (a wildcard command path carries none).
	HasPath     bool
	HasEndpoint bool
	EndpointID  datatype.EndpointNumber
	ClusterID   datatype.ClusterID
	ElementID   datatype.CommandID
	// AccessAllowed is the access-control outcome of a Success, nil when
	// no access evaluation took place.
	AccessAllowed *bool
}

// ResultFor is the GroupcastTestResultEnum value the event is reported
// with on fabricIndex. For a rejected message (FabricIndex 0) it is
// FailedAuth when a key of fabricIndex was a candidate, NoAvailableKey
// otherwise; for any other event it is Result. Mirrors matter.js
// GroupMessageRejection.resultFor (packages/protocol/src/session/
// GroupSession.ts:74-81 at effbe2151).
func (ev GroupMessageEvent) ResultFor(fabricIndex datatype.FabricIndex) uint8 {
	if ev.FabricIndex != 0 {
		return ev.Result
	}
	if slices.Contains(ev.CandidateFabrics, fabricIndex) {
		return TestResultFailedAuth
	}
	return TestResultNoAvailableKey
}

// OnGroupMessage registers fn for the outcome of every received group
// message and returns the function that removes it again. fn runs
// synchronously on the receive path, outside the manager's locks, and must
// not block. Mirrors matter.js SessionManager.onGroupMessage, which the
// Groupcast server listens on only while a fabric is under test.
func (m *Manager) OnGroupMessage(fn func(GroupMessageEvent)) (unsubscribe func()) {
	if fn == nil {
		return func() {}
	}
	m.listenersMu.Lock()
	if m.messageListeners == nil {
		m.messageListeners = make(map[uint64]func(GroupMessageEvent))
	}
	m.nextListener++
	id := m.nextListener
	m.messageListeners[id] = fn
	m.listenersMu.Unlock()
	return func() {
		m.listenersMu.Lock()
		delete(m.messageListeners, id)
		m.listenersMu.Unlock()
	}
}

// ReportGroupMessage hands a group message's outcome to every listener
// registered with OnGroupMessage; without one it costs nothing. The receive
// path calls it. Mirrors matter.js SessionManager.emitGroupMessage.
func (m *Manager) ReportGroupMessage(ev GroupMessageEvent) {
	m.listenersMu.Lock()
	if len(m.messageListeners) == 0 {
		m.listenersMu.Unlock()
		return
	}
	ids := make([]uint64, 0, len(m.messageListeners))
	for id := range m.messageListeners {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	fns := make([]func(GroupMessageEvent), 0, len(ids))
	for _, id := range ids {
		fns = append(fns, m.messageListeners[id])
	}
	m.listenersMu.Unlock()
	ev.SourceIP = slices.Clone(ev.SourceIP)
	ev.CandidateFabrics = slices.Clone(ev.CandidateFabrics)
	for _, fn := range fns {
		fn(ev)
	}
}
