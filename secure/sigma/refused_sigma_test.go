// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package sigma

import (
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/tlv"
)

// TestSigma1OnAResponderWithoutIdentity: a responder with no baseline
// identity and no resolver, or whose resolver answers ok without an
// identity, refuses a Sigma1 with an error instead of panicking on it.
func TestSigma1OnAResponderWithoutIdentity(t *testing.T) {
	t.Parallel()
	for name, resolver := range map[string]IdentityResolver{
		"no resolver":                    nil,
		"a resolver without an identity": oneIdentityResolver{identity: nil, verifier: testVerifier{}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ini := newFixtureInitiator(t, newTestIdentity(t, 0xAAAA, 1, fabricIPK()), testVerifier{}, 0x1001)
			s1, err := ini.GenerateSigma1()
			if err != nil {
				t.Fatal(err)
			}
			responder := NewResponder(ResponderConfig{Verifier: testVerifier{}, SessionID: 0x2001, Resolver: resolver})
			if res, err := responder.ProcessSigma1(s1); !errors.Is(err, ErrSessionState) || res.Sigma2 != nil {
				t.Fatalf("ProcessSigma1 = %+v, %v; want ErrSessionState and no Sigma2", res, err)
			}
		})
	}
}

// TestEncryptedMembersMustBeOctetStrings: the encrypted member of a Sigma2
// and of a Sigma3 (TlvByteString in matter.js CaseMessages.ts at effbe2151)
// refuses an element of another type. Read leniently, a structure there
// would be an empty value and its members would be members of the message.
func TestEncryptedMembersMustBeOctetStrings(t *testing.T) {
	t.Parallel()
	message := func(t *testing.T, build func(e *tlv.Encoder)) []byte {
		t.Helper()
		e := tlv.NewEncoder()
		e.StartStruct(tlv.AnonymousTag())
		build(e)
		if err := e.EndContainer(); err != nil {
			t.Fatal(err)
		}
		raw, err := e.Bytes()
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	t.Run("Sigma2", func(t *testing.T) {
		t.Parallel()
		raw := message(t, func(e *tlv.Encoder) {
			e.PutOctets(tlv.ContextTag(1), make([]byte, RandomSize))
			e.PutUint(tlv.ContextTag(2), 7)
			e.PutOctets(tlv.ContextTag(3), make([]byte, EphPubKeySize))
			e.PutUint(tlv.ContextTag(4), 9)
		})
		if s, err := UnmarshalSigma2(raw); !errors.Is(err, ErrSessionState) {
			t.Fatalf("UnmarshalSigma2 = %+v, %v; want ErrSessionState", s, err)
		}
	})
	t.Run("Sigma3", func(t *testing.T) {
		t.Parallel()
		// A structure whose member 1 is an octet string: the nested member
		// was taken for the message's.
		raw := message(t, func(e *tlv.Encoder) {
			e.StartStruct(tlv.ContextTag(1))
			e.PutOctets(tlv.ContextTag(1), []byte{1, 2, 3})
			if err := e.EndContainer(); err != nil {
				t.Fatal(err)
			}
		})
		if s, err := UnmarshalSigma3(raw); !errors.Is(err, ErrSessionState) {
			t.Fatalf("UnmarshalSigma3 = %+v, %v; want ErrSessionState", s, err)
		}
	})
}

// TestUndecodableSigma2EndsTheHandshake: a Sigma2 that does not decode ends
// the handshake like every other refused Sigma2 and like an undecodable
// Sigma2_Resume: the genuine Sigma2 after it is refused.
func TestUndecodableSigma2EndsTheHandshake(t *testing.T) {
	t.Parallel()
	ipk := fabricIPK()
	ini := newFixtureInitiator(t, newTestIdentity(t, 0xAAAA, 1, ipk), testVerifier{}, 0x1001)
	responder := NewResponder(ResponderConfig{Identity: newTestIdentity(t, 0xBBBB, 1, ipk), Verifier: testVerifier{}, SessionID: 0x2001})
	s1, err := ini.GenerateSigma1()
	if err != nil {
		t.Fatal(err)
	}
	sigma2, err := sigma2Of(responder.ProcessSigma1(s1))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ini.ProcessSigma2Bytes([]byte{0x15, 0x18}); !errors.Is(err, ErrSessionState) {
		t.Fatalf("empty Sigma2: err = %v, want ErrSessionState", err)
	}
	if _, err := ini.ProcessSigma2Bytes(sigma2.Marshal()); !errors.Is(err, ErrSessionState) {
		t.Fatalf("Sigma2 after an undecodable one: err = %v, want ErrSessionState", err)
	}
}
