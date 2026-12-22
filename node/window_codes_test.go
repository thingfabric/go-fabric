// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node_test

import (
	"context"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/mdns"
	"thingfabric.dev/go-fabric/node"
)

// TestWindowCodesFollowTheOpenWindow (go-fabric#665): the node's own
// window answers the configured codes; after OpenBasicWindow the codes are
// PairingCodesFor(creds) under that window's generation; once the basic
// window times out the reopened own window answers the configured codes
// again, under a newer generation.
func TestWindowCodesFollowTheOpenWindow(t *testing.T) {
	t.Parallel()
	adv := mdns.NewNoop()
	n := startedNode(t, adv)
	setup, err := n.SetupPayload()
	if err != nil {
		t.Fatal(err)
	}
	own, ok := n.WindowCodes()
	if !ok || own.Kind != node.WindowOwn || own.QR != setup.QR || own.Manual != setup.Manual || own.Discriminator != setup.Discriminator {
		t.Fatalf("own window: %+v, %v; want the configured codes %q %q", own, ok, setup.QR, setup.Manual)
	}
	if own.Generation != n.Window().Generation {
		t.Fatalf("own window generation %d, want the snapshot's %d", own.Generation, n.Window().Generation)
	}

	creds := randomCredentials(t, 300*time.Millisecond)
	if err := n.OpenBasicWindow(context.Background(), creds); err != nil {
		t.Fatalf("OpenBasicWindow: %v", err)
	}
	qr, manual, err := n.PairingCodesFor(creds)
	if err != nil {
		t.Fatal(err)
	}
	basic, ok := n.WindowCodes()
	if !ok || basic.Kind != node.WindowBasic || basic.QR != qr || basic.Manual != manual || basic.Discriminator != creds.Discriminator {
		t.Fatalf("basic window: %+v, %v; want PairingCodesFor(creds) %q %q", basic, ok, qr, manual)
	}
	if basic.Generation <= own.Generation || basic.Generation != n.Window().Generation {
		t.Fatalf("basic window generation %d (own %d, snapshot %d)", basic.Generation, own.Generation, n.Window().Generation)
	}

	waitLive(t, "the own window back after the basic window's timeout", func() bool {
		c, ok := n.WindowCodes()
		return ok && c.Kind == node.WindowOwn
	})
	back, _ := n.WindowCodes()
	if back.QR != setup.QR || back.Manual != setup.Manual || back.Generation <= basic.Generation {
		t.Fatalf("reopened own window: %+v; want the configured codes under a generation after %d", back, basic.Generation)
	}
}

// TestWindowCodesAdministratorWindows (go-fabric#665): a commissioned node
// with no window open has no codes; an administrator's basic window, opened
// over the node's own passcode, answers the configured codes; an
// administrator's enhanced window answers none — the node never holds its
// passcode.
func TestWindowCodesAdministratorWindows(t *testing.T) {
	holdSite(t)
	site := quietSite(t)
	p := site.CommissionedPair(fabrictest.PairOptions{Device: fabrictest.Topology{Configure: func(cfg *node.Config) {
		cfg.Commissioning.BasicCommissioning = true
	}}})
	codes := func() (node.WindowCodes, bool, node.SetupPayload) {
		var (
			c     node.WindowCodes
			ok    bool
			setup node.SetupPayload
		)
		if err := p.Device.Act(func(n *node.Node) error {
			c, ok = n.WindowCodes()
			var err error
			setup, err = n.SetupPayload()
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return c, ok, setup
	}
	if c, ok, _ := codes(); ok {
		t.Fatalf("no window open: %+v, want none", c)
	}

	if _, err := fabrictest.InvokeTimed(parityCtx(t), p, openBasicCommissioningWindowPath.Endpoint, spec.CustomRequest{Cluster: openBasicCommissioningWindowPath.Cluster, Command: openBasicCommissioningWindowPath.Command, Fields: openBasicWindowRequest{timeout: 180}}); err != nil {
		t.Fatalf("OpenBasicCommissioningWindow: %v", err)
	}
	c, ok, setup := codes()
	if !ok || c.Kind != node.WindowAdministratorBasic || c.QR != setup.QR || c.Manual != setup.Manual {
		t.Fatalf("administrator's basic window: %+v, %v; want the configured codes", c, ok)
	}
	site.Fake().Advance(181 * time.Second)

	if err := openCommissioningWindow(t, p); err != nil {
		t.Fatalf("OpenCommissioningWindow: %v", err)
	}
	if c, ok, _ := codes(); ok {
		t.Fatalf("administrator's enhanced window: %+v, want none", c)
	}
}
