// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package client_test

import (
	"context"
	"errors"
	"net"
	"testing"

	"thingfabric.dev/go-fabric/client/discovery"
	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/controller/commissioner"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/secure/sessionparams"
)

// handoff is what the initiating commissioner's FinalizeCommissioning
// hands over.
type handoff struct {
	addr   exchange.PeerAddress
	dd     *discovery.Device
	params *sessionparams.Parameters
}

// initiate runs the commissioner up to its operational hand-off — PASE,
// attestation, the NOC — and returns what FinalizeCommissioning was
// handed; neither CASE nor CommissioningComplete follows.
func initiate(t *testing.T, site *fabrictest.Site, u *fabrictest.Pair, nodeID datatype.NodeID) handoff {
	t.Helper()
	var h handoff
	err := site.Run(parityCtx(t), func(ctx context.Context) error {
		_, err := u.Controller.Commissioner().Commission(ctx, commissioner.Options{
			Fabric: u.Controller.Fabric(), Passcode: u.Device.Passcode(), NodeID: nodeID, Addresses: []*net.UDPAddr{u.Device.Addr()},
			OnAttestationFailure: unjudged,
			FinalizeCommissioning: func(_ context.Context, addr exchange.PeerAddress, dd *discovery.Device, params *sessionparams.Parameters) error {
				h = handoff{addr, dd, params}
				return nil
			},
		})
		return err
	})
	if err != nil {
		t.Fatalf("commissioning up to the hand-off: %v", err)
	}
	return h
}

// TestSplitCommissioningParity ports three of the six cases of matter.js's
// SplitCommissioningTest
// (packages/node/test/node/SplitCommissioningTest.ts at 862ad75f) onto
// Registry.CompleteCommissioning (Peers.ts:242-365 at 2fc8945be). matter.js
// runs the two halves on two controllers that share a fabric; fabrictest
// gives each controller its own CA and fabric, so the port runs both
// halves on one controller — the commissioner's FinalizeCommissioning
// hands off, the registry completes — which exercises the same completion.
// Not ported are the completion the device answers with an error code or a
// failure status and the fabric that cannot be persisted; the unreachable
// node is one under a context that has already expired.
func TestSplitCommissioningParity(t *testing.T) {
	t.Parallel()

	t.Run("completes a PASE-only commissioning another commissioner started", func(t *testing.T) {
		t.Parallel()
		site := quietSite(t)
		u := site.UncommissionedPair(fabrictest.PairOptions{})
		h := initiate(t, site, u, 0x4242)
		reg := u.Controller.Registry()
		var n *client.Node
		err := site.Run(parityCtx(t), func(ctx context.Context) (err error) {
			n, err = reg.CompleteCommissioning(ctx, h.addr.NodeID, client.CompleteOptions{DiscoveryData: h.dd, SessionParameters: h.params})
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		if !n.IsCommissioned() || n.Record().CommissionedAt.IsZero() || n.CommissioningUnfinished() {
			t.Fatal("the completed node is not commissioned")
		}
		if err := site.Eventually(parityCtx(t), "the default subscription", n.SubscriptionActive); err != nil {
			t.Fatal(err)
		}
		if u.Device.Node().Root().GeneralCommissioning.FailSafeArmed() {
			t.Fatal("the device's fail-safe is still armed")
		}
		// A second completion for the committed peer is refused and leaves it.
		err = site.Run(parityCtx(t), func(ctx context.Context) error {
			_, err := reg.CompleteCommissioning(ctx, h.addr.NodeID, client.CompleteOptions{})
			return err
		})
		if !errors.Is(err, client.ErrAlreadyCommissioned) || reg.Get(n.ID()) != n {
			t.Fatalf("second completion: %v", err)
		}
		// A second call that passed that check before the first's
		// ForAddress, and reaches the fabric operation after the first
		// succeeded, is refused there and leaves the node. Were it let
		// through, it would send CommissioningComplete again and commission
		// the node a second time.
		err = site.Run(parityCtx(t), func(ctx context.Context) error {
			return client.CompleteOperation(ctx, reg, n, client.CompleteOptions{})
		})
		if !errors.Is(err, client.ErrAlreadyCommissioned) || reg.Get(n.ID()) != n || !n.IsCommissioned() {
			t.Fatalf("a completion that passed the check before the first: %v; node kept %v", err, reg.Get(n.ID()) == n)
		}
	})

	t.Run("leaves no phantom peer when the node cannot be reached", func(t *testing.T) {
		t.Parallel()
		site := quietSite(t)
		u := site.UncommissionedPair(fabrictest.PairOptions{})
		reg := u.Controller.Registry()
		before := reg.Size()
		ctx, cancel := context.WithTimeout(parityCtx(t), 0)
		defer cancel()
		_, err := reg.CompleteCommissioning(ctx, 0xDEAD, client.CompleteOptions{})
		if err == nil {
			t.Fatal("an unreachable node completed")
		}
		if reg.Size() != before {
			t.Fatalf("%d nodes after the failure, want %d", reg.Size(), before)
		}
	})

	// This module's: the note before CommissioningComplete.
	t.Run("does not begin when the store takes no note of it", func(t *testing.T) {
		t.Parallel()
		site := quietSite(t)
		st := &failingStore{Store: &client.MemoryStore{}}
		u := site.UncommissionedPair(fabrictest.PairOptions{Controller: fabrictest.ControllerOptions{
			Registry: func(c *client.RegistryConfig) { c.Store = st },
		}})
		h := initiate(t, site, u, 0x4242)
		reg := u.Controller.Registry()
		before := reg.Size()
		st.failing.Store(true)
		err := site.Run(parityCtx(t), func(ctx context.Context) error {
			_, err := reg.CompleteCommissioning(ctx, h.addr.NodeID, client.CompleteOptions{DiscoveryData: h.dd, SessionParameters: h.params})
			return err
		})
		if !errors.Is(err, client.ErrStoreRefused) || errors.Is(err, client.ErrNotPersisted) || reg.Size() != before {
			t.Fatalf("CompleteCommissioning = %v, %d nodes, want ErrStoreRefused and %d", err, reg.Size(), before)
		}
		if !u.Device.Node().Root().GeneralCommissioning.FailSafeArmed() {
			t.Fatal("the device was told that its commissioning is complete")
		}
	})

	t.Run("keeps the node when the device's answer is lost", func(t *testing.T) {
		t.Parallel()
		site := quietSite(t)
		u := site.UncommissionedPair(fabrictest.PairOptions{})
		h := initiate(t, site, u, 0x4242)
		reg := u.Controller.Registry()
		u.Device.Node().Root().GeneralCommissioning.OnCommissioningComplete(func(context.Context, datatype.FabricIndex) {
			from := u.Device.Addr()
			site.Net().Filter(func(d fabrictest.Datagram) bool { return !d.From.IP.Equal(from.IP) || d.From.Port != from.Port })
		})
		var n *client.Node
		err := site.Run(parityCtx(t), func(ctx context.Context) (err error) {
			n, err = reg.CompleteCommissioning(ctx, h.addr.NodeID, client.CompleteOptions{DiscoveryData: h.dd, SessionParameters: h.params})
			return err
		})
		site.Net().Filter(nil)
		var ue *commissioner.UnconfirmedError
		if !errors.As(err, &ue) || ue.Address != h.addr {
			t.Fatalf("CompleteCommissioning = %v, want an UnconfirmedError of %v", err, h.addr)
		}
		if n == nil || reg.Get(n.ID()) != n || !n.CommissioningUnfinished() || len(reg.UnfinishedCommissionings()) != 1 {
			t.Fatalf("the node %v is not kept as unfinished", n)
		}
		if err := site.Run(parityCtx(t), func(ctx context.Context) error { return reg.ResumeCommissioning(ctx, n, client.ResumeOptions{}) }); err != nil {
			t.Fatal(err)
		}
		if n.CommissioningUnfinished() || n.Record().CommissionedAt.IsZero() {
			t.Fatal("the resumed node is not commissioned")
		}
		if err := site.Eventually(parityCtx(t), "the default subscription", n.SubscriptionActive); err != nil {
			t.Fatal(err)
		}
	})

	// This module's: matter.js deletes the node on every error code
	// (by_design BD-Matter-CommissioningNote).
	t.Run("completes a node whose device was told before", func(t *testing.T) {
		t.Parallel()
		site := quietSite(t)
		u := site.UncommissionedPair(fabrictest.PairOptions{})
		h := initiate(t, site, u, 0x4242)
		reg := u.Controller.Registry()
		complete := func() (n *client.Node) {
			t.Helper()
			err := site.Run(parityCtx(t), func(ctx context.Context) (err error) {
				n, err = reg.CompleteCommissioning(ctx, h.addr.NodeID, client.CompleteOptions{DiscoveryData: h.dd, SessionParameters: h.params})
				return err
			})
			if err != nil {
				t.Fatal(err)
			}
			return n
		}
		first := complete()
		if err := site.Run(parityCtx(t), func(ctx context.Context) error { return reg.Forget(ctx, first) }); err != nil {
			t.Fatal(err)
		}
		if u.Device.Node().Root().GeneralCommissioning.FailSafeArmed() {
			t.Fatal("the device's fail-safe is still armed")
		}
		if n := complete(); n == first || n.CommissioningUnfinished() || n.Record().CommissionedAt.IsZero() {
			t.Fatal("the node is not commissioned")
		}
	})

	t.Run("rejects a fabric the registry does not hold", func(t *testing.T) {
		t.Parallel()
		site := quietSite(t)
		u := site.UncommissionedPair(fabrictest.PairOptions{})
		other := site.UncommissionedPair(fabrictest.PairOptions{})
		_, err := u.Controller.Registry().CompleteCommissioning(parityCtx(t), 0xDEAD, client.CompleteOptions{Fabric: other.Controller.Fabric()})
		if !errors.Is(err, client.ErrForeignFabric) {
			t.Fatalf("a foreign fabric: %v", err)
		}
	})
}
