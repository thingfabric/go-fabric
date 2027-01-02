// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Command credentials issues the certificates and keys of the two fabrics the
// early programs store. The releases before v0.4.0 have no certificate
// authority, so this one is built on v0.4.0 and the early release's own store
// writes what it issued.
package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"

	"thingfabric.dev/go-fabric/controller/ca"
	"thingfabric.dev/go-fabric/controller/commissioner"
)

func main() {
	var out []issuedFabric
	for i, f := range []struct {
		fabric, controller, node uint64
		intermediate             bool
	}{{0xA1, 112233, 0x1001, false}, {0xB2, 0x445566, 0x2002, true}} {
		authority := must1(ca.New(ca.Config{IntermediateCA: f.intermediate}))
		ours := must1(commissioner.NewFabric(authority, commissioner.FabricConfig{FabricID: f.fabric, RootNodeID: f.controller, VendorID: 0xFFF1, FabricIndex: uint8(i + 1)}))
		key := must1(ecdsa.GenerateKey(elliptic.P256(), rand.Reader))
		out = append(out, issuedFabric{
			FabricID: f.fabric, NodeID: f.node, RootCert: authority.RootCert(), RootPublicKey: authority.RootPublicKey(),
			CompressedID: ours.Identity.CompressedFabricID[:], IPK: ours.IPK,
			NOC:  must1(authority.GenerateNOC(must1(key.PublicKey.Bytes()), f.fabric, f.node, nil)),
			ICAC: authority.ICACCert(), PrivateKey: must1(key.Bytes()),
			Controller: controllerIdentity{
				NodeID: f.controller, NOC: ours.Identity.NOC, ICAC: ours.Identity.ICAC,
				PrivateKey: must1(ours.Identity.PrivateKey.Bytes()), OperationalIPK: ours.Identity.IPK[:],
			},
			ResumptionID: random(16), SharedSecret: random(32),
		})
	}
	writeJSON("credentials.json", out)
}

func random(n int) []byte {
	b := make([]byte, n)
	must1(rand.Read(b))
	return b
}
