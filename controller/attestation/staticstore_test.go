// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package attestation_test

import (
	"bytes"
	"crypto/ecdsa"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/controller/attestation"
	secattestation "thingfabric.dev/go-fabric/secure/attestation"
)

// TestKeyID: a key identifier is the same however it was written.
func TestKeyID(t *testing.T) {
	t.Parallel()
	want := attestation.KeyIDOf([]byte{0x0A, 0xBC, 0xDE})
	for _, s := range []string{"0ABCDE", "0abcde", "0a:Bc:DE"} {
		if id, err := attestation.ParseKeyID(s); err != nil || id != want {
			t.Errorf("ParseKeyID(%q) = %s, %v", s, id, err)
		}
	}
	for _, s := range []string{"", ":", "ABC", "0ABCDG"} {
		if id, err := attestation.ParseKeyID(s); err == nil || id != "" {
			t.Errorf("ParseKeyID(%q) = %s, want an error", s, id)
		}
	}
	if want.String() != "0ABCDE" {
		t.Errorf("String() = %s", want)
	}
}

// TestNewStaticStore: a root is found by its certificate's key identifier, a
// signer by the one it was given under, and what no lookup could find is
// refused.
func TestNewStaticStore(t *testing.T) {
	t.Parallel()
	first := attestation.PAA{DER: secattestation.TestPAAFFF1Cert, Production: true}
	signers := map[attestation.KeyID]*ecdsa.PublicKey{attestation.KeyIDOf(storeKeySKID): &storeKey.PublicKey}
	s, err := attestation.NewStaticStore([]attestation.PAA{first, {DER: secattestation.TestPAAFFF1Cert}}, signers, false)
	if err != nil {
		t.Fatal(err)
	}
	clear(signers) // the store has a map of its own
	if p, ok := s.PAA(t.Context(), secattestation.TestPAAFFF1SKID); !ok || !p.Production || !bytes.Equal(p.DER, first.DER) {
		t.Errorf("the root: %v, production %v; want the first of the two", ok, p.Production)
	}
	if _, ok := s.PAA(t.Context(), secattestation.TestPAANoVIDSKID); ok || s.AcceptsTestCertificates() {
		t.Error("the store has a root, or a trust, nobody gave it")
	}
	if k, ok := s.CDSigner(t.Context(), storeKeySKID); !ok || !k.Equal(&storeKey.PublicKey) {
		t.Error("the signer is not found")
	}

	for want, make := range map[string]func() (*attestation.StaticStore, error){
		"root 1": func() (*attestation.StaticStore, error) {
			return attestation.NewStaticStore([]attestation.PAA{first, {DER: []byte{0x30}}}, nil, false)
		},
		"a CD signer has no key identifier": func() (*attestation.StaticStore, error) {
			return attestation.NewStaticStore(nil, map[attestation.KeyID]*ecdsa.PublicKey{"": &storeKey.PublicKey}, false)
		},
		"CD signer 0A has no key": func() (*attestation.StaticStore, error) {
			return attestation.NewStaticStore(nil, map[attestation.KeyID]*ecdsa.PublicKey{"\n": nil}, false)
		},
	} {
		if s, err := make(); err == nil || s != nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%v, %v; want the error %q", s, err, want)
		}
	}

	// The zero value is an empty store.
	var empty attestation.StaticStore
	if _, ok := empty.PAA(t.Context(), secattestation.TestPAAFFF1SKID); ok || empty.AcceptsTestCertificates() {
		t.Error("the zero store trusts something")
	}
}
