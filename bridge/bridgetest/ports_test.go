// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridgetest_test

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/bridge"
	"thingfabric.dev/go-fabric/bridge/bridgetest"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/secure/sigma"
)

// TestAttachRequiredPortsUnenforcedACL pins the helper's two refusals: a
// nil bridge (ErrNoBridge) and a started one, whose required ports are
// fixed (bridge.ErrRequiredPortFixed) — the helper returns the attach
// errors rather than ports it did not attach.
func TestAttachRequiredPortsUnenforcedACL(t *testing.T) {
	t.Parallel()
	if _, err := bridgetest.AttachRequiredPortsUnenforcedACL(nil); !errors.Is(err, bridgetest.ErrNoBridge) {
		t.Errorf("nil bridge: err = %v, want ErrNoBridge", err)
	}
	b := newBridge(t)
	ports, err := bridgetest.AttachRequiredPortsUnenforcedACL(b)
	if !errors.Is(err, bridge.ErrRequiredPortFixed) {
		t.Errorf("started bridge: err = %v, want ErrRequiredPortFixed", err)
	}
	if ports != (bridgetest.RequiredPorts{}) {
		t.Errorf("started bridge: ports = %+v, want none", ports)
	}
}

// TestAttachRequiredPortsUnenforcedACLResolvesItsSessions pins the
// helper's session lookup: it resolves a session of its table by fabric,
// peer subject and PASE mode, which the bridge reads when a subscription's
// session is superseded. A subscription moves onto a newer CASE session of
// its own peer and stays on its session for a PASE session and a session
// of another peer.
func TestAttachRequiredPortsUnenforcedACLResolvesItsSessions(t *testing.T) {
	t.Parallel()
	b := newUnstartedBridge(t)
	ports, err := bridgetest.AttachRequiredPortsUnenforcedACL(b)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Start(t.Context()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { _ = b.Stop(context.Background()) })
	const fabric, local, peer, other = datatype.FabricIndex(1), datatype.NodeID(0x10), datatype.NodeID(0x20), datatype.NodeID(0x30)
	open := func(peerNode datatype.NodeID) datatype.SessionID {
		t.Helper()
		e, err := openSigmaFresh(ports.Sessions, fabric, local, peerNode, sigma.SessionKeys{})
		if err != nil {
			t.Fatal(err)
		}
		return e.SessionID()
	}
	older, newer, otherPeer := open(peer), open(peer), open(other)
	pase, err := openPaseFresh(ports.Sessions, 0, 0, 0x4000, make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	path := im.ConcreteAttributePath{Endpoint: 0, Cluster: 0x0028, Attribute: 0, HasEndpoint: true, HasCluster: true, HasAttribute: true}
	if _, err := ports.Subscriptions.Subscribe(subscription.SubscribeArgs{FabricIndex: fabric, PeerNodeID: peer, SessionID: older, MaxIntervalCeiling: 60, AttributePaths: []im.ConcreteAttributePath{path}}); err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	on := func(id datatype.SessionID) int { return ports.Subscriptions.CountBySession()[id] }
	for _, c := range []struct {
		name string
		to   datatype.SessionID
	}{
		{"a PASE session", pase.SessionID()},
		{"another peer's session", otherPeer},
	} {
		b.SessionSuperseded(older, c.to)
		if on(older) != 1 {
			t.Fatalf("superseded by %s, the subscription left its session: %v", c.name, ports.Subscriptions.CountBySession())
		}
	}
	b.SessionSuperseded(older, newer)
	if on(newer) != 1 || on(older) != 0 {
		t.Fatalf("superseded by a newer session of its peer, the subscription did not move: %v", ports.Subscriptions.CountBySession())
	}
}
