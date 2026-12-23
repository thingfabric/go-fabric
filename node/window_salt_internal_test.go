// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package node

import (
	"bytes"
	"context"
	"testing"

	"thingfabric.dev/go-fabric/bridge"
	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/mdns"
	"thingfabric.dev/go-fabric/secure/spake2"
)

// TestBasicWindowsUseFreshSalts: the acceptor of a window with the configured
// passcode — the node's own, a restart of it, an administrator's basic one —
// answers every PBKDFParamRequest of the window with one 32-byte salt, and the
// next window with another, as matter.js
// (packages/protocol/src/protocol/DeviceCommissioner.ts:129-136 at effbe2151).
// An administrator's verifier comes with its own salt.
func TestBasicWindowsUseFreshSalts(t *testing.T) {
	t.Parallel()
	n, _, _ := commissionedKeeperNode(t, mdns.NewNoop())
	ctx, w := t.Context(), n.br.CommissioningWindow()
	src := &recordingSource{PaseAcceptorSource: n.window}
	w.SetPaseAcceptorSource(src)
	saltOf := func() []byte {
		t.Helper()
		reply, err := src.last.(*windowPASE).Resolve(bridge.HandshakeKey{}).ProcessPBKDFParamRequest(pbkdfParamRequest())
		if err != nil {
			t.Fatal(err)
		}
		r, err := spake2.DecodePBKDFParamResponse(reply.Payload)
		if err != nil || r.Parameters == nil {
			t.Fatalf("PBKDFParamResponse %+v, err %v", r, err)
		}
		src.last.(*windowPASE).Reset()
		return r.Parameters.Salt
	}
	seen := map[string]string{}
	for _, step := range []struct {
		name string
		open func() error
	}{
		{"own", func() error { return n.OpenOwnWindow(ctx, 0) }},
		{"its restart", func() error { return n.OpenOwnWindow(ctx, 0) }},
		{"administrator's basic", func() error {
			return w.OpenWindow(ctx, core.OpenWindowParams{CommissioningTimeoutSeconds: 180, Kind: core.WindowKindBasic})
		}},
		{"own again", func() error { w.CloseFor(bridge.WindowClosedByHost); return n.OpenOwnWindow(ctx, 0) }},
	} {
		if err := step.open(); err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		a, b := saltOf(), saltOf()
		if len(a) != 32 || !bytes.Equal(a, b) {
			t.Fatalf("%s: salts %x and %x; want one 32-byte salt", step.name, a, b)
		}
		if other, dup := seen[string(a)]; dup {
			t.Fatalf("%s answers the salt of %s", step.name, other)
		}
		seen[string(a)] = step.name
	}
	if err := w.OpenWindow(ctx, enhanced(testVerifier(t))); err != nil {
		t.Fatal(err)
	}
	if got := saltOf(); !bytes.Equal(got, stopTestSalt) {
		t.Errorf("the administrator's window answers salt %x, want its own %x", got, stopTestSalt)
	}
}

// recordingSource keeps the last acceptor its source made.
type recordingSource struct {
	bridge.PaseAcceptorSource
	last bridge.PaseAcceptor
}

func (r *recordingSource) PaseAcceptor(opening bridge.WindowOpening) (bridge.PaseAcceptor, error) {
	a, err := r.PaseAcceptorSource.PaseAcceptor(opening)
	r.last = a
	return a, err
}

// TestClosedBasicWindowLeavesNoCredentials: what a basic window had of its own
// goes with it, however it ends.
func TestClosedBasicWindowLeavesNoCredentials(t *testing.T) {
	t.Parallel()
	for name, end := range map[string]func(n *Node) error{
		"closed":    func(n *Node) error { return n.CloseWindow(context.Background()) },
		"restarted": func(n *Node) error { return n.OpenOwnWindow(context.Background(), 0) },
		"replaced": func(n *Node) error {
			return n.br.CommissioningWindow().OpenWindow(context.Background(), core.OpenWindowParams{CommissioningTimeoutSeconds: 180, Kind: core.WindowKindBasic})
		},
		"stopped": func(n *Node) error { return n.Stop(context.Background()) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			n, _, _ := commissionedKeeperNode(t, mdns.NewNoop())
			if err := n.OpenBasicWindow(t.Context(), windowCreds(t)); err != nil {
				t.Fatal(err)
			}
			if n.window.basic.Load() == nil {
				t.Fatal("the open basic window is not known")
			}
			if err := end(n); err != nil {
				t.Fatal(err)
			}
			if n.window.basic.Load() != nil {
				t.Error("the ended window's credentials are kept")
			}
		})
	}
}
