// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridge

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/secure/sessionparams"
	"thingfabric.dev/go-fabric/secure/sigma"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// TestParity_CaseServer_KeepsDefaultTimingForARejectedSigma1 ports
// matter.js packages/protocol/test/session/secure/CaseServerTest.ts
// "keeps the default timing for a Sigma1 it rejects" (at 2fc8945be): a
// Sigma1 stating idle/active 0xffffffff whose destination names no fabric
// of this node is refused with a StatusReport, and the StatusReport
// refusing it is paced by the default MRP timing, not by the intervals the
// refused Sigma1 stated.
func TestParity_CaseServer_KeepsDefaultTimingForARejectedSigma1(t *testing.T) {
	t.Parallel()
	ourRoot, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	otherRoot, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ourRootPub := elliptic.Marshal(elliptic.P256(), ourRoot.X, ourRoot.Y)       //nolint:staticcheck // the tests' encoding of the root key
	otherRootPub := elliptic.Marshal(elliptic.P256(), otherRoot.X, otherRoot.Y) //nolint:staticcheck // the tests' encoding of the root key
	ipk := newCaseTestIPK(t)
	ours := newCaseTestIdentity(t, 0xBBBB, 1, ipk)
	responder := sigma.ResponderConfig{
		SessionParameters: ownParameters(),
		Identity:          ours, Verifier: caseTestVerifier{}, SessionID: 0x2001,
		Resolver: oneFabricResolver{ours: ours, rootPub: ourRootPub},
	}
	a := NewCaseAdapter(CaseConfig{Responder: responder})
	a.setOnEstablished(func(sigma.Established) error { return nil })

	stated := sessionparams.Parameters{SessionIdleInterval: 0xffffffff, SessionActiveInterval: 0xffffffff}
	// The initiator addresses a fabric under another root: no fabric of
	// this node matches the destination ID.
	ini, err := sigma.NewPeerInitiator(sigma.InitiatorConfig{
		Identity: newCaseTestIdentity(t, 0xAAAA, 1, ipk), Verifier: caseTestVerifier{},
		SessionID: 0x1002, PeerNodeID: 0xBBBB, RootPublicKey: otherRootPub, SessionParams: &stated,
	})
	if err != nil {
		t.Fatal(err)
	}
	s1, err := ini.GenerateSigma1()
	if err != nil {
		t.Fatal(err)
	}
	taken, err := a.processSigma1(s1)
	if err != nil {
		t.Fatalf("processSigma1: %v", err)
	}
	if taken.reply.Opcode != mrp.SCOpcodeStatusReport {
		t.Fatalf("reply opcode %#x; want a StatusReport refusing the Sigma1", uint8(taken.reply.Opcode))
	}
	if taken.peer != nil {
		t.Fatalf("a refused Sigma1 handed over its stated timing %+v; want none, so the defaults pace the StatusReport", *taken.peer)
	}
	rxAt := time.Now()
	got := handshakePeerTimingOf(taken.peer, rxAt)
	want := newHandshakePeerTiming(nil, rxAt)
	if *got != *want {
		t.Fatalf("the StatusReport is paced by %+v; want the defaults %+v", *got, *want)
	}
	if want.idle != mrp.SessionIdleIntervalDefault {
		t.Fatalf("default idle interval %v; want %v", want.idle, mrp.SessionIdleIntervalDefault)
	}
}

// TestParity_PasePairingTimeout_FreesThePairingWhenNeverAcknowledged ports
// matter.js packages/node/test/node/PasePairingTimeoutTest.ts "frees the
// pairing after the timeout when the initiator never acknowledges the
// response" (at 2fc8945be), whose first PBKDFParamRequest states
// idle/active 0xffffffff; the request here states no intervals. A
// pairing whose initiator goes silent holds the PASE slot no
// longer than the pairing timeout (60 s), and the lifetime of an
// unacknowledged handshake reply is that timeout. The
// bridge reaches matter.js's outcome without its timer: the claim expires
// by comparison ([pasePairingTimeout]) and the unsecured reply's lifetime
// is the same bound ([unsecuredEntryLifetime]).
func TestParity_PasePairingTimeout_FreesThePairingWhenNeverAcknowledged(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		r := newUnsecuredRig(t)
		if !r.b.claimPaseInFlight(scKey(0x5104)) {
			t.Fatal("the first PBKDFParamRequest did not get the slot")
		}
		hdr, proto := r.request(mrp.SCOpcodePBKDFParamRequest, 0x5104)
		respond := func([]byte) (mrp.HandshakeReply, error) {
			return mrp.HandshakeReply{Opcode: mrp.SCOpcodePBKDFParamResponse, Payload: []byte{0x15, 0x18}}, nil
		}
		if err := r.b.handlePase(routeOf(r.peer.LocalAddr()), hdr, proto, nil, paseAwaitRequest, stepOf(respond, parkedPeer)); err != nil {
			t.Fatalf("handlePase: %v", err)
		}
		if r.b.claimPaseInFlight(scKey(0x5105)) {
			t.Fatal("a second pairing took the slot while the first was within its timeout")
		}
		r.b.mu.Lock()
		r.b.sc.agePaseClaim(-pasePairingTimeout - time.Second)
		r.b.mu.Unlock()
		if !r.b.claimPaseInFlight(scKey(0x5105)) {
			t.Fatal("the pairing was not freed after the timeout")
		}
		if unsecuredEntryLifetime != pasePairingTimeout {
			t.Fatalf("unsecuredEntryLifetime = %v, want the pairing timeout %v", unsecuredEntryLifetime, pasePairingTimeout)
		}
	})
}
