// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/secure/operational"
)

// What the tests' lookups that are no structs, and so embed no
// [OperationalSessionLookup], leave unanswered.

func (pasePeersLookup) PeerMRPSchedule(datatype.SessionID) (operational.PeerSchedule, bool) {
	return operational.PeerSchedule{}, false
}

func (pasePeersLookup) TransportParametersFor(datatype.SessionID) (transports uint16, maxTCPMessageSize uint32, ok bool) {
	return 0, 0, false
}

func (pasePeersLookup) MarkActiveRx(datatype.SessionID) {}

func (pasePeersLookup) MarkActiveTx(datatype.SessionID) {}

func (sessionTable) PeerMRPSchedule(datatype.SessionID) (operational.PeerSchedule, bool) {
	return operational.PeerSchedule{}, false
}

func (sessionTable) TransportParametersFor(datatype.SessionID) (transports uint16, maxTCPMessageSize uint32, ok bool) {
	return 0, 0, false
}

func (sessionTable) MarkActiveRx(datatype.SessionID) {}

func (sessionTable) MarkActiveTx(datatype.SessionID) {}

func (authModeLookup) PeerMRPSchedule(datatype.SessionID) (operational.PeerSchedule, bool) {
	return operational.PeerSchedule{}, false
}

func (authModeLookup) TransportParametersFor(datatype.SessionID) (transports uint16, maxTCPMessageSize uint32, ok bool) {
	return 0, 0, false
}

func (authModeLookup) MarkActiveRx(datatype.SessionID) {}

func (authModeLookup) MarkActiveTx(datatype.SessionID) {}

func (scheduledPeer) DescriptorFor(datatype.SessionID) (SessionDescriptor, bool) {
	return SessionDescriptor{}, false
}

func (scheduledPeer) TransportParametersFor(datatype.SessionID) (transports uint16, maxTCPMessageSize uint32, ok bool) {
	return 0, 0, false
}

func (scheduledPeer) MarkActiveRx(datatype.SessionID) {}

func (scheduledPeer) MarkActiveTx(datatype.SessionID) {}

func (sessionLookupFunc) DescriptorFor(datatype.SessionID) (SessionDescriptor, bool) {
	return SessionDescriptor{}, false
}

func (sessionLookupFunc) PeerMRPSchedule(datatype.SessionID) (operational.PeerSchedule, bool) {
	return operational.PeerSchedule{}, false
}

func (sessionLookupFunc) TransportParametersFor(datatype.SessionID) (transports uint16, maxTCPMessageSize uint32, ok bool) {
	return 0, 0, false
}

func (sessionLookupFunc) MarkActiveRx(datatype.SessionID) {}

func (sessionLookupFunc) MarkActiveTx(datatype.SessionID) {}
