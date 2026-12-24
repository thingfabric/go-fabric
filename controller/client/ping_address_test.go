// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package client_test

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/client/peer"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/datatype"
)

// ping runs n.PingAddress(addr) on the pair's site, its clock moved
// through the MRP retransmissions.
func (cp *clientPair) ping(t *testing.T, n *client.Node, addr netip.AddrPort) (time.Duration, error) {
	t.Helper()
	var (
		rtt  time.Duration
		perr error
	)
	if err := cp.site.Run(parityCtx(t), func(ctx context.Context) error {
		rtt, perr = n.PingAddress(ctx, addr)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return rtt, perr
}

// TestPingAddress pings by address on a commissioned pair (issue #398): the
// device's address answers, an address on the in-memory network nobody
// listens on fails with an error naming it, and an address outside the
// record is refused. After the failed ping the record's addresses are
// unchanged, the default subscription is active and the device's address
// answers again (matter.js ClientInteraction.probe with addressOverride,
// packages/protocol/src/action/client/ClientInteraction.ts:370-430 at
// effbe2151).
func TestPingAddress(t *testing.T) {
	t.Parallel()
	cp := newClientPair(t, clientPairOptions{rootOnly: true})
	n := cp.node
	device := cp.pair.Device.Addr().AddrPort()
	// The device's host, a port nobody listens on — in the record, as a
	// stale address would be.
	silent := netip.AddrPortFrom(device.Addr(), device.Port()+1)
	client.AddRecordAddress(n, silent)
	before := slices.Clone(n.Record().Addresses)
	// An address not in the record is refused before anything is sent.
	stranger := netip.AddrPortFrom(device.Addr(), device.Port()+2)
	if _, err := cp.ping(t, n, stranger); !errors.Is(err, client.ErrConfig) {
		t.Fatalf("ping of an address outside the record: %v, want ErrConfig", err)
	}

	if _, err := cp.ping(t, n, device); err != nil {
		t.Fatalf("ping of the device's address: %v", err)
	}
	_, err := cp.ping(t, n, silent)
	if !errors.Is(err, client.ErrUnreachable) || !containsAddr(err, silent) {
		t.Fatalf("ping of a silent address: %v, want ErrUnreachable naming %s", err, silent)
	}
	if !slices.Equal(n.Record().Addresses, before) {
		t.Fatalf("record addresses %v after the pings, want %v", n.Record().Addresses, before)
	}
	// The failed ping suppressed the peer loss: the node keeps its
	// session and its subscription, and the next ping on the device's
	// address answers.
	if !n.SubscriptionActive() {
		t.Fatal("the failed ping ended the default subscription")
	}
	if _, err := cp.ping(t, n, device); err != nil {
		t.Fatalf("ping of the device's address after a failed one: %v", err)
	}
	ctx, cancel := context.WithCancel(parityCtx(t))
	cancel()
	if _, err := n.PingAddress(ctx, device); !errors.Is(err, context.Canceled) {
		t.Fatalf("ping with an ended ctx: %v, want context.Canceled", err)
	}
}

// TestPingAddressRefusals: a node without a session and a closed node
// ping nothing.
func TestPingAddressRefusals(t *testing.T) {
	t.Parallel()
	addr := netip.MustParseAddrPort("[fd00::1]:5540")
	s := newScripted(t)
	bare, err := client.NewNode(context.Background(), client.NodeConfig{ID: "peer1", Interaction: interaction.Bind(interaction.SessionProvider(s.mgr, nil), interaction.Config{})})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bare.PingAddress(t.Context(), addr); !errors.Is(err, client.ErrNoSession) || !errors.Is(err, peer.ErrNoSession) {
		t.Fatalf("ping without a session: %v, want ErrNoSession", err)
	}
	n := newScriptedNode(t, client.NodeConfig{ID: "peer2"}).node
	if err := n.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := n.PingAddress(t.Context(), addr); !errors.Is(err, client.ErrClosed) {
		t.Fatalf("ping of a closed node: %v, want ErrClosed", err)
	}
}

// TestDecommissionProbeParity ports DecommissionTest "probe resolves false
// on a destroyed node instead of throwing"
// (packages/node/test/node/DecommissionTest.ts:309-328 at effbe2151): the
// decommission completes with RemoveFabric's answer missing, and a late
// ping of the removed node fails instead of panicking — matter.js's false
// is the Go error.
func TestDecommissionProbeParity(t *testing.T) {
	t.Parallel()
	cp := newClientPair(t, clientPairOptions{})
	device := cp.pair.Device.Addr().AddrPort()
	restore := client.PatchRemoveFabric(cp.pair.Controller.Registry(), func(datatype.FabricIndex, func(fabricIndex datatype.FabricIndex) (client.Result, error)) (client.Result, error) {
		return client.Result{}, &exchange.PeerMessageMissingError{Timeout: 11 * time.Second}
	})
	err := cp.decommission(t)
	restore()
	if err != nil {
		t.Fatalf("decommission: %v", err)
	}
	if _, err := cp.ping(t, cp.node, device); !errors.Is(err, client.ErrClosed) {
		t.Fatalf("ping of a decommissioned node: %v, want ErrClosed", err)
	}
}

func containsAddr(err error, addr netip.AddrPort) bool {
	return err != nil && strings.Contains(err.Error(), addr.String())
}
