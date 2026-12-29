// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/x509"
	"testing"

	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/surface"
)

// TestCASEIdentityRefusesAKeyTheNOCDoesNotCertify: when the keystore's
// active key for a fabric is not the key the fabric's NOC certifies — a
// crash between the store's commit and the keystore's, or a host keystore
// out of step — the identity does not load, and the node answers no CASE
// for the fabric rather than sign every Sigma2 with a key the peer refuses.
func TestCASEIdentityRefusesAKeyTheNOCDoesNotCertify(t *testing.T) {
	t.Parallel()
	ctx := parityCtx(t)
	site := tcpSite(t)
	light, err := device.NewOnOffLight(context.Background(), device.Options{Surface: surface.Policies{Version: surface.Matter16}, StableKey: endpoint.StringKey("l:1"), Name: "l"})
	if err != nil {
		t.Fatal(err)
	}
	p := site.CommissionedPair(fabrictest.PairOptions{Device: fabrictest.Topology{Bridged: []node.Endpoint{light}}})
	n := p.Device.Node()
	fabric := oneFabric(t, p.Device)
	if !node.HasCASEIdentity(n, fabric.FabricIndex) {
		t.Fatal("no CASE identity for the commissioned fabric")
	}
	// The keystore's active key moves to one the NOC does not certify.
	ks := n.Root().OperationalCredentials.Keystore()
	csr, err := ks.New(ctx, fabric.FabricIndex)
	if err != nil {
		t.Fatal(err)
	}
	req, err := x509.ParseCertificateRequest(csr)
	if err != nil {
		t.Fatal(err)
	}
	pub, err := req.PublicKey.(*ecdsa.PublicKey).Bytes()
	if err != nil {
		t.Fatal(err)
	}
	if err := ks.Activate(ctx, fabric.FabricIndex, pub); err != nil {
		t.Fatal(err)
	}
	node.FabricUpdated(ctx, n, fabric.FabricIndex)
	if node.HasCASEIdentity(n, fabric.FabricIndex) {
		t.Fatal("the node answers CASE for the fabric with a key its NOC does not certify")
	}
	// The keystore back in step: the identity loads again.
	ks.RevertPending(ctx)
	node.FabricUpdated(ctx, n, fabric.FabricIndex)
	if !node.HasCASEIdentity(n, fabric.FabricIndex) {
		t.Fatal("the identity did not load again once the keystore's key is the NOC's")
	}
}
