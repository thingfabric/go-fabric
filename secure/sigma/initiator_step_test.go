// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package sigma

import (
	"errors"
	"testing"
	"time"
)

// askingVerifier asks the initiator it verifies for while it runs, and panics
// when told to.
type askingVerifier struct {
	testVerifier
	initiator *Initiator
	panics    bool
	second    error
}

func (v *askingVerifier) Verify(noc, icac []byte) (PeerIdentity, error) {
	if v.panics {
		panic("verifier")
	}
	if v.initiator.PeerSessionParameters() != nil {
		return PeerIdentity{}, errors.New("the peer's parameters are known before its Sigma2 is accepted")
	}
	if _, ok := v.initiator.Result(); ok {
		return PeerIdentity{}, errors.New("the handshake has a result before its Sigma2 is accepted")
	}
	_, v.second = v.initiator.ProcessSigma2Bytes([]byte{0x15, 0x18})
	return v.testVerifier.Verify(noc, icac)
}

// TestInitiatorAnswersWhileItVerifies: the host's verifier and signer run
// without the initiator's lock, so whoever asks the initiator meanwhile gets an
// answer: a handshake without a result, and a second Sigma2 refused without
// ending the first one's step.
func TestInitiatorAnswersWhileItVerifies(t *testing.T) {
	t.Parallel()
	for name, panics := range map[string]bool{"a verifier that asks": false, "a verifier that panics": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ipk := fabricIPK()
			initID, respID := newTestIdentity(t, 0xAAAA, 1, ipk), newTestIdentity(t, 0xBBBB, 1, ipk)
			v := &askingVerifier{panics: panics}
			v.initiator = newFixtureInitiator(t, initID, v, 0x1001)
			responder := NewResponder(ResponderConfig{Identity: respID, Verifier: testVerifier{}, SessionID: 0x2001})
			s1, err := v.initiator.GenerateSigma1()
			if err != nil {
				t.Fatal(err)
			}
			sigma2, err := sigma2Of(responder.ProcessSigma1(s1))
			if err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() {
				defer func() {
					if r := recover(); r != nil {
						done <- errors.New("panicked")
					}
				}()
				_, err := v.initiator.ProcessSigma2Bytes(sigma2.Marshal())
				done <- err
			}()
			select {
			case err = <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("the initiator waits for itself")
			}
			if panics {
				if err == nil {
					t.Error("the panic is swallowed")
				}
				if _, err := v.initiator.ProcessSigma2Bytes(sigma2.Marshal()); !errors.Is(err, ErrSessionState) {
					t.Errorf("a Sigma2 after the panic: %v, want ErrSessionState", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !errors.Is(v.second, ErrSessionState) {
				t.Errorf("a second Sigma2 during the first one's step: %v, want ErrSessionState", v.second)
			}
			if _, ok := v.initiator.Result(); !ok {
				t.Error("the handshake did not finish")
			}
		})
	}
}
