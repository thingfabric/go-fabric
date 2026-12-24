// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package sigma

import (
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/datatype"
)

// catsVerifier wraps the round-trip testVerifier and sets the peer
// identity's CATs from a settable tag list, so one Responder can serve
// two consecutive handshakes whose peers carry different CASE
// Authenticated Tags.
type catsVerifier struct {
	testVerifier
	cats []uint32
}

func (c *catsVerifier) Verify(noc, icac []byte) (PeerIdentity, error) {
	id, err := c.testVerifier.Verify(noc, icac)
	id.CATs = c.cats
	return id, err
}

// runHandshakeAgainst drives one honest Sigma1/2/3 round-trip from a
// freshly-minted initiator against responder and returns the Sigma2 the
// responder produced. Every step failure is fatal.
func runHandshakeAgainst(t *testing.T, responder *Responder, ipk [16]byte, fabricID datatype.FabricID, initNodeID datatype.NodeID) Sigma2 {
	t.Helper()
	initID := newTestIdentity(t, initNodeID, fabricID, ipk)
	initiator := newFixtureInitiator(t, initID, testVerifier{}, 0x1001)
	s1, err := initiator.GenerateSigma1()
	if err != nil {
		t.Fatalf("GenerateSigma1: %v", err)
	}
	s2, err := sigma2Of(responder.ProcessSigma1(s1))
	if err != nil {
		t.Fatalf("ProcessSigma1: %v", err)
	}
	s3, err := initiator.ProcessSigma2Bytes(s2.Marshal())
	if err != nil {
		t.Fatalf("ProcessSigma2: %v", err)
	}
	if _, err := responder.ProcessSigma3(s3); err != nil {
		t.Fatalf("ProcessSigma3: %v", err)
	}
	return s2
}

// TestResponderResetForNewSigma1_ClearsPeerCATs pins that the peer's
// authenticated-subject state does not survive into the next
// handshake: a peer with no CAT in its certificate must not be matched
// by the CAT-scoped ACEs written for the previous peer. The reset is
// what keeps the accessors honest for the whole span of the new
// handshake; ProcessSigma3 replaces the tag set again once the new
// peer authenticates.
func TestResponderResetForNewSigma1_ClearsPeerCATs(t *testing.T) {
	t.Parallel()
	ipk := fabricIPK()
	const fabricID = uint64(0x2A)
	ver := &catsVerifier{cats: []uint32{0xABCD0001}}
	responder := NewResponder(ResponderConfig{Identity: newTestIdentity(t, 0xBBBB, datatype.FabricID(fabricID), ipk), Verifier: ver, SessionID: 0x2001})

	runHandshakeAgainst(t, responder, ipk, datatype.FabricID(fabricID), 0xAAAA)
	if got := responder.peerCATsForTest(); len(got) != 1 || got[0] != 0xABCD0001 {
		t.Fatalf("PeerCATs after first handshake = %v, want [ABCD0001]", got)
	}

	// Second peer on the same responder slot, its NOC carrying no CATs.
	ver.cats = nil
	runHandshakeAgainst(t, responder, ipk, datatype.FabricID(fabricID), 0xCCCC)
	if got := responder.peerCATsForTest(); got != nil {
		t.Fatalf("PeerCATs after second handshake = %v, want nil — the previous peer's tags leaked", got)
	}
}

// TestResponderResetForNewSigma1_RenewsSessionID pins that a NEW Sigma1
// on an already-served responder takes a fresh local session id from
// the wired renewer. Reusing the id would make the second handshake
// register its session in the slot the first peer's session already
// occupies. Mirrors matter.js
// packages/protocol/src/session/case/CaseServer.ts:274, which calls
// getNextAvailableSessionId inside each Sigma1 handling rather than
// once per exchange.
func TestResponderResetForNewSigma1_RenewsSessionID(t *testing.T) {
	t.Parallel()
	ipk := fabricIPK()
	const fabricID = uint64(0x2A)
	var renewCalls int
	responder := NewResponder(ResponderConfig{
		Identity: newTestIdentity(t, 0xBBBB, datatype.FabricID(fabricID), ipk), Verifier: testVerifier{}, SessionID: 0x2001,
		RenewSessionID: func(previous datatype.SessionID) (datatype.SessionID, bool) {
			renewCalls++
			return previous + 0x10, true
		},
	})

	first := runHandshakeAgainst(t, responder, ipk, datatype.FabricID(fabricID), 0xAAAA)
	if first.ResponderSessionID != 0x2001 {
		t.Fatalf("first Sigma2.ResponderSessionID = %#x, want 0x2001", first.ResponderSessionID)
	}
	if renewCalls != 0 {
		t.Fatalf("renewer called %d times on the first Sigma1, want 0", renewCalls)
	}

	second := runHandshakeAgainst(t, responder, ipk, datatype.FabricID(fabricID), 0xCCCC)
	if second.ResponderSessionID != 0x2011 {
		t.Fatalf("second Sigma2.ResponderSessionID = %#x, want 0x2011 — the id was not renewed", second.ResponderSessionID)
	}
	if got := responder.sessionIDForTest(); got != 0x2011 {
		t.Fatalf("SessionID() = %#x, want 0x2011", got)
	}
	if renewCalls != 1 {
		t.Fatalf("renewer called %d times, want 1", renewCalls)
	}
}

// TestResponderSigma1Replay_KeepsSessionID pins the idempotent-replay
// branch: an initiator retransmits the SAME Sigma1 over MRP, and the
// cached Sigma2 must be replayed byte-for-byte — renewing the session
// id there would hand the initiator a Sigma2 it never accepts.
func TestResponderSigma1Replay_KeepsSessionID(t *testing.T) {
	t.Parallel()
	ipk := fabricIPK()
	const fabricID = uint64(0x2A)
	var renewCalls int
	responder := NewResponder(ResponderConfig{
		Identity: newTestIdentity(t, 0xBBBB, datatype.FabricID(fabricID), ipk), Verifier: testVerifier{}, SessionID: 0x2001,
		RenewSessionID: func(previous datatype.SessionID) (datatype.SessionID, bool) {
			renewCalls++
			return previous + 0x10, true
		},
	})

	initiator := newFixtureInitiator(t, newTestIdentity(t, 0xAAAA, datatype.FabricID(fabricID), ipk), testVerifier{}, 0x1001)
	s1, err := initiator.GenerateSigma1()
	if err != nil {
		t.Fatalf("GenerateSigma1: %v", err)
	}
	if _, err := sigma2Of(responder.ProcessSigma1(s1)); err != nil {
		t.Fatalf("ProcessSigma1: %v", err)
	}
	replay, err := sigma2Of(responder.ProcessSigma1(s1))
	if err != nil {
		t.Fatalf("ProcessSigma1 replay: %v", err)
	}
	if replay.ResponderSessionID != 0x2001 {
		t.Fatalf("replayed Sigma2.ResponderSessionID = %#x, want 0x2001", replay.ResponderSessionID)
	}
	if renewCalls != 0 {
		t.Fatalf("renewer called %d times on a Sigma1 replay, want 0", renewCalls)
	}
}

// missingFabric is an identity resolver for which no Sigma1 addresses a
// fabric the node holds.
type missingFabric struct{}

func (missingFabric) ResolveSigma1Destination([32]byte, [RandomSize]byte) (*Identity, PeerVerifier, bool) {
	return nil, nil, false
}

func (missingFabric) ResolveFabricIndex(datatype.FabricIndex) (*Identity, PeerVerifier, bool) {
	return nil, nil, false
}

func (missingFabric) CommitResolution() {}

// TestResponderTakesItsSessionIDForAnAcceptedSigma1Only: a responder built
// without a session id takes one from its renewer once a Sigma1 is
// accepted, and a Sigma1 that is not — it does not parse, or addresses no
// fabric the node holds — takes none, on a fresh responder and on one
// that completed a handshake.
func TestResponderTakesItsSessionIDForAnAcceptedSigma1Only(t *testing.T) {
	t.Parallel()
	ipk := fabricIPK()
	const fabricID = uint64(0x2A)
	var renewed []uint16
	renewer := func(previous datatype.SessionID) (datatype.SessionID, bool) {
		renewed = append(renewed, uint16(previous))
		return datatype.SessionID(0x3000 + uint16(len(renewed))), true
	}

	refusing := NewResponder(ResponderConfig{
		Identity: newTestIdentity(t, 0xBBBB, datatype.FabricID(fabricID), ipk), Verifier: testVerifier{},
		RenewSessionID: renewer,
		Resolver:       missingFabric{},
	})
	initiator := newFixtureInitiator(t, newTestIdentity(t, 0xAAAA, datatype.FabricID(fabricID), ipk), testVerifier{}, 0x1001)
	sigma1, err := initiator.GenerateSigma1()
	if err != nil {
		t.Fatalf("GenerateSigma1: %v", err)
	}
	if _, err := sigma2Of(refusing.ProcessSigma1(sigma1)); !errors.Is(err, ErrNoSharedTrustRoots) {
		t.Fatalf("a Sigma1 addressing no fabric of the node: %v, want ErrNoSharedTrustRoots", err)
	}

	responder := NewResponder(ResponderConfig{
		Identity: newTestIdentity(t, 0xBBBB, datatype.FabricID(fabricID), ipk), Verifier: testVerifier{},
		RenewSessionID: renewer,
	})
	if _, err := sigma2Of(responder.ProcessSigma1([]byte{0x15, 0x18})); err == nil {
		t.Fatal("a Sigma1 that does not parse was accepted")
	}
	if len(renewed) != 0 || responder.sessionIDForTest() != 0 {
		t.Fatalf("after Sigma1s that start no handshake: renewer called with %v, SessionID %#x; want no call and no id", renewed, responder.sessionIDForTest())
	}

	if s2 := runHandshakeAgainst(t, responder, ipk, datatype.FabricID(fabricID), 0xAAAA); s2.ResponderSessionID != 0x3001 {
		t.Fatalf("Sigma2.ResponderSessionID = %#x, want the renewer's 0x3001", s2.ResponderSessionID)
	}
	if _, err := sigma2Of(responder.ProcessSigma1([]byte{0x15, 0x18})); err == nil {
		t.Fatal("a Sigma1 that does not parse was accepted")
	}
	if len(renewed) != 1 {
		t.Fatalf("a Sigma1 that does not parse, after a completed handshake, called the renewer: %v", renewed)
	}
	if s2 := runHandshakeAgainst(t, responder, ipk, datatype.FabricID(fabricID), 0xCCCC); s2.ResponderSessionID != 0x3002 {
		t.Fatalf("the next handshake's Sigma2.ResponderSessionID = %#x, want 0x3002", s2.ResponderSessionID)
	}
	if len(renewed) != 2 || renewed[1] != 0x3001 {
		t.Fatalf("renewer called with %v, want [0 0x3001]", renewed)
	}
}
