// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package bridgetest

import (
	"errors"

	"thingfabric.dev/go-fabric/bridge"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/secure/channel"
	"thingfabric.dev/go-fabric/secure/operational"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// RequiredPorts is what [AttachRequiredPortsUnenforcedACL] attached, for a test that
// drives a port it did not build.
type RequiredPorts struct {
	// Sessions is the session table: the bridge's session lookup and its
	// session registry.
	Sessions *operational.Manager
	// Subscriptions is the subscription manager. It is not started; a test
	// that needs its reports runs Start on it.
	Subscriptions *subscription.Manager
	// CASE is the CASE provider. Its factory is nil, so it refuses every
	// handshake until a test attaches a provider of its own.
	CASE *bridge.PerExchangeCaseProvider
}

// AttachRequiredPortsUnenforcedACL attaches to b every port
// [bridge.Bridge.Start] requires (bridge.ErrPortMissing), with access
// control off: the ACL lister is [endpoint.UnenforcedACL], which grants
// every operational request on every fabric. It is test wiring, never a
// production one — a host copying it runs without ACL enforcement; a host
// attaches its stored ACL (the node facade attaches its store). The other
// ports are wired as a host without the node facade wires them: an
// operational.Manager as the session lookup — resolving each session's
// fabric, peer subject and PASE mode — and the session registry, an
// ACK tracker, a subscription manager whose subscriptions end with their
// session (registered before the registry, so its close observer runs
// before the bridge's), and a CASE provider that refuses every handshake.
// Group messaging, required only with a Groups server assembled, is the
// test's. A test attaches its own port over any of these afterwards,
// before Start; after it every attach is refused
// (bridge.ErrRequiredPortFixed), and so is this call.
func AttachRequiredPortsUnenforcedACL(b *bridge.Bridge) (RequiredPorts, error) {
	if b == nil {
		return RequiredPorts{}, ErrNoBridge
	}
	errs := []error{b.AttachACLLister(endpoint.UnenforcedACL{})}
	sessions := operational.NewManager(nil)
	sessions.SetClock(b.Clock())
	errs = append(errs, b.AttachSessionLookup(bridge.NewOperationalSessionLookup(func(id datatype.SessionID) (*channel.Session, bool) {
		e, err := sessions.Get(id)
		if err != nil || e == nil {
			return nil, false
		}
		return e.Session, true
	}).WithFabricResolver(func(id datatype.SessionID) (datatype.FabricIndex, bool) {
		e, err := sessions.Get(id)
		if err != nil || e == nil {
			return 0, false
		}
		return e.FabricIndex(), true
	}).WithSubjectResolver(func(id datatype.SessionID) (datatype.NodeID, []uint32, bool) {
		e, err := sessions.Get(id)
		if err != nil || e == nil || e.Session == nil {
			return 0, nil, false
		}
		return e.Session.PeerNodeID(), e.Session.PeerCATs(), true
	}).WithPASEResolver(func(id datatype.SessionID) (bool, bool) {
		e, err := sessions.Get(id)
		if err != nil || e == nil {
			return false, false
		}
		return e.IsPASE(), true
	})), b.AttachAckTracker(mrp.NewAckTracker(mrp.DefaultStandaloneAckDelay)))
	subs := subscription.NewManager(subscription.Config{Clock: b.Clock()}, nil)
	errs = append(errs, b.AttachSubscriptionManager(subs))
	sessions.OnSessionClose(subs.CloseSession)
	errs = append(errs, b.AttachSessionRegistry(sessions))
	caseProvider := bridge.NewPerExchangeCaseProvider(nil)
	errs = append(errs, b.AttachCaseHandlerProvider(caseProvider))
	if err := errors.Join(errs...); err != nil {
		return RequiredPorts{}, err
	}
	return RequiredPorts{Sessions: sessions, Subscriptions: subs, CASE: caseProvider}, nil
}
