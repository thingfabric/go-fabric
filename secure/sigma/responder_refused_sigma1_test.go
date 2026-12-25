// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package sigma

import (
	"bytes"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/datatype"
)

// oneDestination resolves the one destination id it holds to ours and
// misses every other.
type oneDestination struct {
	dest [32]byte
	ours *Identity
}

func (o oneDestination) ResolveSigma1Destination(dest [32]byte, _ [RandomSize]byte) (*Identity, PeerVerifier, bool) {
	if dest != o.dest {
		return nil, nil, false
	}
	return o.ours, testVerifier{}, true
}

func (o oneDestination) ResolveFabricIndex(index datatype.FabricIndex) (*Identity, PeerVerifier, bool) {
	return o.ours, testVerifier{}, index == o.ours.FabricIndex
}

func (oneDestination) CommitResolution() {}

// refusedSigma1s are Sigma1s that decode and begin no handshake on a
// responder that resolves only the destination of the handshake under
// test, whose destination id is dest: one addressing no fabric of the
// node, and one addressing dest whose ephemeral key is no point.
func refusedSigma1s(t *testing.T, ipk [16]byte, dest [32]byte) map[string]struct {
	payload []byte
	want    error
} {
	t.Helper()
	other := newFixtureInitiator(t, newTestIdentity(t, 0xCCCC, 0x77, ipk), testVerifier{}, 0x1003)
	foreign, err := other.GenerateSigma1()
	if err != nil {
		t.Fatal(err)
	}
	badEph := make([]byte, EphPubKeySize)
	badEph[0] = 0x05
	offCurve := Sigma1{InitiatorSessionID: 7, DestinationID: dest, InitiatorEphPubKey: badEph}.Marshal()
	return map[string]struct {
		payload []byte
		want    error
	}{
		"addressing no fabric of the node":    {foreign, ErrNoSharedTrustRoots},
		"with an ephemeral key off the curve": {offCurve, ErrInvalidPoint},
	}
}

// TestRefusedSigma1LeavesTheResponderAsItWas: a Sigma1 that decodes and
// is refused — no fabric for its destination id, an ephemeral key that is
// no point — changes nothing of the responder it reaches (ProcessSigma1,
// its result read both ways): the handshake in progress keeps its Sigma2, its keys and
// its session id, takes no id from the renewer, and its initiator's Sigma3
// completes it; a finished handshake keeps its session keys and its state,
// and its Sigma3 retransmission is still accepted. In matter.js the message
// changes nothing about a handshake whose Sigma2 is unacknowledged: it
// never reaches the CASE server on the live exchange
// (packages/protocol/src/protocol/MessageExchange.ts:534-547 at effbe2151);
// once the Sigma2 was acknowledged matter.js ends the handshake for it
// (packages/protocol/src/securechannel/SecureChannelMessenger.ts:95-98),
// where this responder keeps it.
func TestRefusedSigma1LeavesTheResponderAsItWas(t *testing.T) {
	t.Parallel()
	ipk := fabricIPK()
	const fabricID = uint64(0x2A)
	for _, withResume := range []bool{false, true} {
		process := func(r *Responder, payload []byte) error {
			if withResume {
				_, err := r.ProcessSigma1(payload)
				return err
			}
			_, err := sigma2Of(r.ProcessSigma1(payload))
			return err
		}
		begin := func(t *testing.T) (*Responder, *Initiator, Sigma2, []byte, *int, [32]byte) {
			t.Helper()
			ours := newTestIdentity(t, 0xBBBB, datatype.FabricID(fabricID), ipk)
			initiator := newFixtureInitiator(t, newTestIdentity(t, 0xAAAA, datatype.FabricID(fabricID), ipk), testVerifier{}, 0x1001)
			s1, err := initiator.GenerateSigma1()
			if err != nil {
				t.Fatal(err)
			}
			decoded, err := UnmarshalSigma1(s1)
			if err != nil {
				t.Fatal(err)
			}
			renewed := new(int)
			responder := NewResponder(ResponderConfig{
				Identity: ours, Verifier: testVerifier{}, SessionID: 0x2001,
				Resolver: oneDestination{dest: decoded.DestinationID, ours: ours},
				RenewSessionID: func(previous datatype.SessionID) (datatype.SessionID, bool) {
					*renewed++
					return previous + 0x10, true
				},
			})
			s2, err := sigma2Of(responder.ProcessSigma1(s1))
			if err != nil {
				t.Fatalf("ProcessSigma1: %v", err)
			}
			return responder, initiator, s2, s1, renewed, decoded.DestinationID
		}
		for name := range refusedSigma1s(t, ipk, [32]byte{}) {
			t.Run(name+map[bool]string{false: "", true: ", with resumption"}[withResume]+", handshake in progress", func(t *testing.T) {
				t.Parallel()
				responder, initiator, s2, s1, renewed, dest := begin(t)
				refused := refusedSigma1s(t, ipk, dest)[name]
				calls, sessionID := *renewed, responder.sessionIDForTest()
				if err := process(responder, refused.payload); !errors.Is(err, refused.want) {
					t.Fatalf("the refused Sigma1: %v, want %v", err, refused.want)
				}
				if *renewed != calls || responder.sessionIDForTest() != sessionID {
					t.Fatalf("the refused Sigma1 moved the session id %#x → %#x (renewer calls %d → %d)", sessionID, responder.sessionIDForTest(), calls, *renewed)
				}
				again, err := sigma2Of(responder.ProcessSigma1(s1))
				if err != nil || !bytes.Equal(again.Marshal(), s2.Marshal()) {
					t.Fatalf("the handshake's Sigma1 again after the refused one: %v, want the cached Sigma2", err)
				}
				s3, err := initiator.ProcessSigma2Bytes(s2.Marshal())
				if err != nil {
					t.Fatal(err)
				}
				if _, err := responder.ProcessSigma3(s3); err != nil {
					t.Fatalf("the handshake's Sigma3 after the refused Sigma1: %v, want it completed", err)
				}
				ik, _ := initiator.SessionKeys()
				rk, ok := responder.sessionKeysForTest()
				if !ok || !constantTimeKeysEqual(ik, rk) {
					t.Fatal("the keys of the completed handshake do not match the initiator's")
				}
			})
			t.Run(name+map[bool]string{false: "", true: ", with resumption"}[withResume]+", handshake finished", func(t *testing.T) {
				t.Parallel()
				responder, initiator, s2, _, renewed, dest := begin(t)
				refused := refusedSigma1s(t, ipk, dest)[name]
				s3, err := initiator.ProcessSigma2Bytes(s2.Marshal())
				if err != nil {
					t.Fatal(err)
				}
				if _, err := responder.ProcessSigma3(s3); err != nil {
					t.Fatal(err)
				}
				keys, _ := responder.sessionKeysForTest()
				calls, sessionID, peer := *renewed, responder.sessionIDForTest(), responder.peerNodeIDForTest()
				if err := process(responder, refused.payload); !errors.Is(err, refused.want) {
					t.Fatalf("the refused Sigma1: %v, want %v", err, refused.want)
				}
				got, ok := responder.sessionKeysForTest()
				if !ok || !constantTimeKeysEqual(got, keys) {
					t.Fatal("the refused Sigma1 took the finished handshake's session keys")
				}
				if *renewed != calls || responder.sessionIDForTest() != sessionID || responder.peerNodeIDForTest() != peer {
					t.Fatalf("the refused Sigma1 changed the finished handshake: session id %#x → %#x, peer %#x → %#x, renewer calls %d → %d",
						sessionID, responder.sessionIDForTest(), peer, responder.peerNodeIDForTest(), calls, *renewed)
				}
				if _, err := responder.ProcessSigma3(s3); !errors.Is(err, ErrSigma3Retransmitted) {
					t.Fatalf("the finished handshake's Sigma3 again after the refused Sigma1: %v, want accepted (ErrSigma3Retransmitted)", err)
				}
			})
		}
	}
}

// TestFinishedResponderAcceptsOnlyItsOwnSigma3: once a handshake finished,
// ProcessSigma3 accepts the bytes of the Sigma3 that finished it — its
// retransmission — and refuses any other with [ErrSessionState], changing
// nothing: the state, the session keys and the peer stay. A handshake
// finished by resumption had no Sigma3, so every Sigma3 is refused
// (ProcessSigma3's digest check); that case is not run here.
func TestFinishedResponderAcceptsOnlyItsOwnSigma3(t *testing.T) {
	t.Parallel()
	ipk := fabricIPK()
	responder := NewResponder(ResponderConfig{Identity: newTestIdentity(t, 0xBBBB, 0x2A, ipk), Verifier: testVerifier{}, SessionID: 0x2001})
	initiator := newFixtureInitiator(t, newTestIdentity(t, 0xAAAA, 0x2A, ipk), testVerifier{}, 0x1001)
	s1, err := initiator.GenerateSigma1()
	if err != nil {
		t.Fatal(err)
	}
	s2, err := sigma2Of(responder.ProcessSigma1(s1))
	if err != nil {
		t.Fatal(err)
	}
	s3, err := initiator.ProcessSigma2Bytes(s2.Marshal())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := responder.ProcessSigma3(s3); err != nil {
		t.Fatal(err)
	}
	keys, _ := responder.sessionKeysForTest()
	peer := responder.peerNodeIDForTest()
	other := append([]byte(nil), s3...)
	other[len(other)-1] ^= 0xFF
	for _, payload := range [][]byte{other, {0x15, 0x18}, nil} {
		if _, err := responder.ProcessSigma3(payload); !errors.Is(err, ErrSessionState) {
			t.Fatalf("a Sigma3 of other bytes on the finished responder: %v, want ErrSessionState", err)
		}
	}
	if got, ok := responder.sessionKeysForTest(); !ok || !constantTimeKeysEqual(got, keys) || responder.peerNodeIDForTest() != peer {
		t.Fatal("a refused Sigma3 changed the finished handshake")
	}
	if _, err := responder.ProcessSigma3(s3); !errors.Is(err, ErrSigma3Retransmitted) {
		t.Fatalf("the finishing Sigma3 again: %v, want accepted (ErrSigma3Retransmitted)", err)
	}
}
