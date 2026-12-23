// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package mattercert_test

import (
	"testing"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/secure/sigma"
)

// fixturePeerNodeID is the node a fixture initiator sets out to reach.
const fixturePeerNodeID datatype.NodeID = 0xF1C7_0001

// fixtureRootPublicKey is the root key a fixture initiator derives its
// Sigma1 destination id from. A responder without an identity resolver
// does not read the destination id; one with a resolver is handed a
// rewritten Sigma1 by the test that needs it.
var fixtureRootPublicKey = append([]byte{0x04}, make([]byte, 64)...)

// fixtureBoundVerifier reports the subject of a NOC its inner verifier
// accepted as the node and fabric the fixture initiator set out to reach.
// A handshake test that does not exercise the initiator's binding of the
// responder's NOC (its node id and fabric id, checked by
// sigma.NewPeerInitiator's initiator after the signature) uses it to keep
// that binding out of the way; the inner verifier's verdict on the
// chain and the signature stands.
type fixtureBoundVerifier struct {
	inner  sigma.PeerVerifier
	node   datatype.NodeID
	fabric datatype.FabricID
}

func (v fixtureBoundVerifier) Verify(noc, icac []byte) (sigma.PeerIdentity, error) {
	peer, err := v.inner.Verify(noc, icac)
	if err != nil {
		return peer, err
	}
	peer.NodeID, peer.FabricID = v.node, v.fabric
	return peer, nil
}

// newFixtureInitiator returns a CASE initiator for a handshake test that
// does not exercise the initiator's binding of the responder's NOC (see
// [fixtureBoundVerifier]). It is the one initiator there is
// (sigma.NewPeerInitiator), reaching [fixturePeerNodeID] on id's fabric.
func newFixtureInitiator(tb testing.TB, id *sigma.Identity, verifier sigma.PeerVerifier, sessionID datatype.SessionID) *sigma.Initiator {
	tb.Helper()
	i, err := sigma.NewPeerInitiator(sigma.InitiatorConfig{
		Identity:      id,
		Verifier:      fixtureBoundVerifier{inner: verifier, node: fixturePeerNodeID, fabric: id.FabricID},
		SessionID:     sessionID,
		PeerNodeID:    fixturePeerNodeID,
		RootPublicKey: fixtureRootPublicKey,
	})
	if err != nil {
		tb.Fatalf("NewPeerInitiator: %v", err)
	}
	return i
}
