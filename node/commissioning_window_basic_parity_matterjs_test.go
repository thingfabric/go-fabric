// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package node_test

import (
	"context"
	"testing"
	"time"

	admdef "thingfabric.dev/go-fabric/cluster/spec/administratorcommissioning"

	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/tlv"
)

// openBasicWindowRequest is OpenBasicCommissioningWindow with a 180 s
// timeout (CommissioningWindowLifetimeTest.ts:157-176 at effbe2151).
type openBasicWindowRequest struct{ timeout uint16 }

func (r openBasicWindowRequest) EncodeTLV(enc *tlv.Encoder, tag tlv.Tag) {
	enc.StartStruct(tag)
	enc.PutUint(tlv.ContextTag(0), uint64(r.timeout))
	_ = enc.EndContainer()
}

// openBasicCommissioningWindowPath is AdministratorCommissioning
// OpenBasicCommissioningWindow on the root.
var openBasicCommissioningWindowPath = im.ConcreteCommandPath{Endpoint: 0, Cluster: 0x003C, Command: 0x01}

// TestCommissioningWindowLifetime_AdministratorBasicWindow ports
// CommissioningWindowLifetimeTest.ts "replaces a window the node opened
// itself with an administrator's basic window" (:157-176 at effbe2151): on a
// node with the Basic feature (BasicCapableRootEndpoint there,
// node.Commissioning.BasicCommissioning here) the administrator's
// OpenBasicCommissioningWindow replaces the node's own window, the window
// reads BasicWindowOpen both as DeviceCommissioner reports it and on the
// cluster, and closes 181 s later.
func TestCommissioningWindowLifetime_AdministratorBasicWindow(t *testing.T) {
	holdSite(t)
	site := quietSite(t)
	p := site.CommissionedPair(fabrictest.PairOptions{Device: fabrictest.Topology{Configure: func(cfg *node.Config) {
		cfg.Commissioning.BasicCommissioning = true
	}}})
	openOwnWindow(t, p.Device)

	if _, err := fabrictest.InvokeTimed(parityCtx(t), p, openBasicCommissioningWindowPath.Endpoint, spec.CustomRequest{Cluster: openBasicCommissioningWindowPath.Cluster, Command: openBasicCommissioningWindowPath.Command, Fields: openBasicWindowRequest{timeout: 180}}); err != nil {
		t.Fatalf("OpenBasicCommissioningWindow: %v", err)
	}
	if got := windowStatusOf(p.Device); got != admdef.CommissioningWindowStatusBasicWindowOpen {
		t.Errorf("window status %v, want BasicWindowOpen", got)
	}
	var cluster core.WindowStatusSnapshot
	if err := p.Device.Act(func(n *node.Node) error {
		cluster = n.Bridge().CommissioningWindow().CurrentWindow(context.Background())
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if cluster.Status != admdef.CommissioningWindowStatusBasicWindowOpen || cluster.AdminFabricIndex == 0 {
		t.Errorf("cluster window %+v, want BasicWindowOpen by the administrator's fabric", cluster)
	}
	// The facade names it so, not WindowEnhanced (issue 539).
	var kind node.WindowKind
	if err := p.Device.Act(func(n *node.Node) error {
		kind = n.Window().Kind
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if kind != node.WindowAdministratorBasic {
		t.Errorf("Window().Kind %v, want %v", kind, node.WindowAdministratorBasic)
	}

	site.Fake().Advance(181 * time.Second)
	if got := windowStatusOf(p.Device); got != admdef.CommissioningWindowStatusWindowNotOpen {
		t.Errorf("181 s later: %v, want WindowNotOpen", got)
	}
}
