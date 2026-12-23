// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package sigma

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"errors"
	"testing"
)

// keyOverrideVerifier wraps the round-trip testVerifier and replaces the
// public key of the identity it returns, without an error — a foreign
// PeerVerifier that hands Sigma a key it cannot verify with.
type keyOverrideVerifier struct {
	testVerifier
	key *ecdsa.PublicKey
}

func (v keyOverrideVerifier) Verify(noc, icac []byte) (PeerIdentity, error) {
	id, err := v.testVerifier.Verify(noc, icac)
	id.PublicKey = v.key
	return id, err
}

// badPeerKeys are the public keys a foreign verifier may hand back that
// no transcript signature can be checked against.
func badPeerKeys(t *testing.T) map[string]*ecdsa.PublicKey {
	t.Helper()
	p384, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return map[string]*ecdsa.PublicKey{
		"nil key":   nil,
		"P-384 key": &p384.PublicKey,
	}
}

// TestProcessSigma3_VerifierWithoutUsableKey_Rejected: a PeerVerifier
// that returns no P-256 public key and no error fails the responder's
// Sigma3 with ErrSignatureInvalid instead of panicking in ecdsa.Verify
// on network input, and the responder takes no peer identity (L4).
func TestProcessSigma3_VerifierWithoutUsableKey_Rejected(t *testing.T) {
	for name, key := range badPeerKeys(t) {
		t.Run(name, func(t *testing.T) {
			var err error
			func() {
				defer func() {
					if r := recover(); r != nil {
						t.Fatalf("ProcessSigma3 panicked: %v", r)
					}
				}()
				err = runSigma3WithResponderVerifier(t, 0x2A, keyOverrideVerifier{key: key})
			}()
			if !errors.Is(err, ErrSignatureInvalid) {
				t.Fatalf("ProcessSigma3 = %v, want ErrSignatureInvalid", err)
			}
		})
	}
}

// TestProcessSigma2_VerifierWithoutUsableKey_Rejected: the same on the
// initiator — Sigma2 fails with ErrSignatureInvalid before the transcript
// signature is checked, and no Sigma3 is produced (L4).
func TestProcessSigma2_VerifierWithoutUsableKey_Rejected(t *testing.T) {
	for name, key := range badPeerKeys(t) {
		t.Run(name, func(t *testing.T) {
			ipk := fabricIPK()
			initID := newTestIdentity(t, 0xAAAA, 0x2A, ipk)
			respID := newTestIdentity(t, 0xBBBB, 0x2A, ipk)
			initiator := newFixtureInitiator(t, initID, keyOverrideVerifier{key: key}, 0x1001)
			responder := NewResponder(ResponderConfig{Identity: respID, Verifier: testVerifier{}, SessionID: 0x2001})
			sigma1, err := initiator.GenerateSigma1()
			if err != nil {
				t.Fatal(err)
			}
			sigma2, err := sigma2Of(responder.ProcessSigma1(sigma1))
			if err != nil {
				t.Fatal(err)
			}
			var sigma3 []byte
			func() {
				defer func() {
					if r := recover(); r != nil {
						t.Fatalf("ProcessSigma2 panicked: %v", r)
					}
				}()
				sigma3, err = initiator.ProcessSigma2Bytes(sigma2.Marshal())
			}()
			if !errors.Is(err, ErrSignatureInvalid) || sigma3 != nil {
				t.Fatalf("ProcessSigma2 = %x, %v; want nil, ErrSignatureInvalid", sigma3, err)
			}
		})
	}
}
