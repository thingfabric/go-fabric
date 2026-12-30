// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/secure/sessionparams"
	"thingfabric.dev/go-fabric/secure/sigma"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// TestCaseStepTakesTheStatedSessionParams: the Sigma1 step takes the
// SessionParameters its own Sigma1 states, and the Sigma3 step the ones
// of the handshake it completes — the values the bridge paces each reply
// by.
func TestCaseStepTakesTheStatedSessionParams(t *testing.T) {
	t.Parallel()
	root, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	rootPub := elliptic.Marshal(elliptic.P256(), root.X, root.Y) //nolint:staticcheck // the tests' encoding of the root key
	ipk := newCaseTestIPK(t)
	ours := newCaseTestIdentity(t, 0xBBBB, 1, ipk)
	responder := sigma.ResponderConfig{
		SessionParameters: ownParameters(),
		Identity:          ours, Verifier: caseTestVerifier{}, SessionID: 0x2001,
		Resolver: oneFabricResolver{ours: ours, rootPub: rootPub},
	}
	a := NewCaseAdapter(CaseConfig{Responder: responder})
	a.setOnEstablished(func(sigma.Established) error { return nil })

	stated := sessionparams.Parameters{SessionIdleInterval: 4321, SessionActiveInterval: 321, SessionActiveThreshold: 4000}
	ini, err := sigma.NewPeerInitiator(sigma.InitiatorConfig{
		Identity: newCaseTestIdentity(t, 0xAAAA, 1, ipk), Verifier: caseTestVerifier{},
		SessionID: 0x1002, PeerNodeID: 0xBBBB, RootPublicKey: rootPub, SessionParams: &stated,
	})
	if err != nil {
		t.Fatal(err)
	}
	s1, err := ini.GenerateSigma1()
	if err != nil {
		t.Fatal(err)
	}
	taken1, err := a.processSigma1(s1)
	op, s2 := uint8(taken1.reply.Opcode), taken1.reply.Payload
	if err != nil || mrp.SCOpcode(op) != mrp.SCOpcodeSigma2 {
		t.Fatalf("Sigma1: opcode %#x, err %v; want a Sigma2", op, err)
	}
	if taken1.peer == nil || *taken1.peer != stated {
		t.Fatalf("the Sigma1 step took %+v; want the parameters its Sigma1 states, %+v", taken1.peer, stated)
	}
	s3, err := ini.ProcessSigma2Bytes(s2)
	if err != nil {
		t.Fatal(err)
	}
	taken3, err := a.processSigma3(s3)
	if err != nil || taken3.outcome != stepEstablished {
		t.Fatalf("Sigma3: outcome %d, err %v; want established", taken3.outcome, err)
	}
	if taken3.peer == nil || *taken3.peer != stated {
		t.Fatalf("the Sigma3 step took %+v; want the parameters of the handshake it completes, %+v", taken3.peer, stated)
	}
}

// TestUninstalledResumeClearsItsSecret: a resume that installs no session
// — the replay of one that did, or one on an adapter without an
// established-callback — drops the step's session value with its shared
// secret zeroed, as an installed one hands it to the record
// (BD-chip-HandshakeSecretsOverwritten).
func TestUninstalledResumeClearsItsSecret(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		callback bool
		dropped  int // the call whose value is dropped, 1-based
	}{
		{"replayed resume", true, 2},
		{"no established-callback", false, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ipk := newCaseTestIPK(t)
			s1, secret, rid := buildResumeSigma1(t)
			responder := sigma.ResponderConfig{
				SessionParameters: ownParameters(),
				Identity:          newCaseTestIdentity(t, 0xBBBB, 1, ipk), Verifier: caseTestVerifier{}, SessionID: 0x2001,
				Resumption: resumeRecords{string(rid): secret},
			}
			a := NewCaseAdapter(CaseConfig{Responder: responder})
			if tc.callback {
				a.setOnEstablished(func(sigma.Established) error { return nil })
			}
			w := watchResponder(a)
			for call := 1; call <= tc.dropped; call++ {
				if op, _, err := replyParts(a.ProcessSigma1(s1)); err != nil || op != mrp.SCOpcodeSigma2Resume {
					t.Fatalf("resume %d: opcode %#x, err %v; want a Sigma2_Resume", call, op, err)
				}
				if got := w.built[call-1].SharedSecret; call < tc.dropped && bytes.Equal(got, make([]byte, len(got))) {
					t.Fatalf("resume %d installed its session, whose shared secret is %x", call, got)
				}
			}
			if len(w.built) != tc.dropped {
				t.Fatalf("%d session values; want %d", len(w.built), tc.dropped)
			}
			zeroedA7(t, w.built[tc.dropped-1:])
		})
	}
}

// zeroedA7 fails unless every dropped value carries a shared secret, all
// of it zero.
func zeroedA7(t *testing.T, dropped []*sigma.Established) {
	t.Helper()
	if len(dropped) == 0 {
		t.Fatal("no session value dropped")
	}
	for i, est := range dropped {
		if len(est.SharedSecret) == 0 {
			t.Fatalf("dropped value %d carries no shared secret", i)
		}
		for _, b := range est.SharedSecret {
			if b != 0 {
				t.Fatalf("dropped value %d's shared secret is %x; want it zeroed", i, est.SharedSecret)
			}
		}
	}
}

// sigma3AdapterA7 runs a full handshake up to its Sigma3 on a fresh
// adapter and returns the adapter, the Sigma3 and its watched responder.
func sigma3AdapterA7(t *testing.T) (*CaseAdapter, []byte, *watchedResponder) {
	t.Helper()
	ipk := newCaseTestIPK(t)
	initiator := newFixtureInitiator(t, newCaseTestIdentity(t, 0xAAAA, 1, ipk), caseTestVerifier{}, 0x1001)
	a := NewCaseAdapter(CaseConfig{Responder: sigma.ResponderConfig{SessionParameters: ownParameters(), Identity: newCaseTestIdentity(t, 0xBBBB, 1, ipk), Verifier: caseTestVerifier{}, SessionID: 0x2001}})
	w := watchResponder(a)
	s1, err := initiator.GenerateSigma1()
	if err != nil {
		t.Fatal(err)
	}
	_, s2, err := replyParts(a.ProcessSigma1(s1))
	if err != nil {
		t.Fatal(err)
	}
	s3, err := initiator.ProcessSigma2Bytes(s2)
	if err != nil {
		t.Fatal(err)
	}
	return a, s3, w
}

// TestDroppedSessionValuesClearTheirSecret: every step's session value
// this module drops — a resume or a Sigma3 whose callback refused it, a
// Sigma3 without a callback, a session installed through the deprecated
// callback, which is handed the keys alone — is dropped with its shared
// secret zeroed.
func TestDroppedSessionValuesClearTheirSecret(t *testing.T) {
	t.Parallel()
	refuse := func(sigma.Established) error { return errors.New("refused") }
	t.Run("resume refused by the callback", func(t *testing.T) {
		t.Parallel()
		ipk := newCaseTestIPK(t)
		s1, secret, rid := buildResumeSigma1(t)
		responder := sigma.ResponderConfig{
			SessionParameters: ownParameters(),
			Identity:          newCaseTestIdentity(t, 0xBBBB, 1, ipk), Verifier: caseTestVerifier{}, SessionID: 0x2001,
			Resumption: resumeRecords{string(rid): secret},
		}
		a := NewCaseAdapter(CaseConfig{Responder: responder})
		a.setOnEstablished(refuse)
		w := watchResponder(a)
		if _, err := a.ProcessSigma1(s1); err == nil {
			t.Fatal("a resume the callback refused: want an error")
		}
		zeroedA7(t, w.built)
	})
	t.Run("Sigma3 refused by the callback", func(t *testing.T) {
		t.Parallel()
		a, s3, w := sigma3AdapterA7(t)
		a.setOnEstablished(refuse)
		if _, err := a.ProcessSigma3(s3); err == nil {
			t.Fatal("a Sigma3 the callback refused: want an error")
		}
		zeroedA7(t, w.built)
	})
	t.Run("Sigma3 without a callback", func(t *testing.T) {
		t.Parallel()
		a, s3, w := sigma3AdapterA7(t)
		if _, err := a.ProcessSigma3(s3); err != nil {
			t.Fatal(err)
		}
		zeroedA7(t, w.built)
	})
}
