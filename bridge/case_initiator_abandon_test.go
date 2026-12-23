// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"net"
	"testing"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/secure/sigma"
)

// twoAddresses resolves every node to the same address twice.
type twoAddresses struct{ addr *net.UDPAddr }

func (r twoAddresses) ResolveOperational(context.Context, [8]byte, datatype.NodeID) (OperationalInstance, error) {
	return OperationalInstance{Addresses: []*net.UDPAddr{r.addr, r.addr}}, nil
}

// TestInitiationWithoutInitiatorIsAbandoned: a provider's initiation
// without an Initiator releases what it reserved, for the first address and
// for a further one after a failed handshake.
func TestInitiationWithoutInitiatorIsAbandoned(t *testing.T) {
	for name, usable := range map[string]int{"the first": 0, "a further one": 1} {
		t.Run(name, func(t *testing.T) {
			inBubble(t, func(t *testing.T) {
				r := newUnsecuredRig(t)
				root, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
				if err != nil {
					t.Fatal(err)
				}
				ipk := newCaseTestIPK(t)
				asked, abandoned := 0, 0
				provider := func(context.Context, datatype.FabricIndex, datatype.NodeID) (*CaseInitiation, error) {
					asked++
					init := &CaseInitiation{OnAbandoned: func() { abandoned++ }}
					if asked > usable {
						return init, nil
					}
					init.Initiator, err = sigma.NewPeerInitiator(sigma.InitiatorConfig{
						Identity: newCaseTestIdentity(t, 0xBBBB, 1, ipk), Verifier: caseTestVerifier{}, SessionID: 0x3001, PeerNodeID: 0xAAAA,
						RootPublicKey: elliptic.Marshal(elliptic.P256(), root.X, root.Y), //nolint:staticcheck // the tests' encoding of the root key
					})
					if err != nil {
						return nil, err
					}
					_, err = init.Initiator.GenerateSigma1() // spent: the bridge's own handshake with it fails at once
					return init, err
				}
				addr, _ := r.peer.LocalAddr().(*net.UDPAddr)
				if _, err := r.b.initiateCASE(t.Context(), provider, twoAddresses{addr}, 1, 0xAAAA); err == nil {
					t.Fatal("connected without an initiator")
				}
				if asked != usable+1 || abandoned != asked {
					t.Errorf("%d initiations, %d abandoned; want %d of both", asked, abandoned, usable+1)
				}
			})
		})
	}
}
