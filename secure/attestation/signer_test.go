// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package attestation

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/asn1"
	"errors"
	"io"
	"math/big"
	"testing"
)

// opaqueSigner keeps its key to itself: only Public and Sign, as a key
// file, HSM or secure element signer.
type opaqueSigner struct{ key *ecdsa.PrivateKey }

func (s opaqueSigner) Public() crypto.PublicKey { return &s.key.PublicKey }

func (s opaqueSigner) Sign(r io.Reader, digest []byte, opts crypto.SignerOpts) ([]byte, error) {
	return s.key.Sign(r, digest, opts)
}

// fixedSigner returns sig whatever it is asked to sign.
type fixedSigner struct {
	pub crypto.PublicKey
	sig []byte
}

func (s fixedSigner) Public() crypto.PublicKey { return s.pub }

func (s fixedSigner) Sign(io.Reader, []byte, crypto.SignerOpts) ([]byte, error) { return s.sig, nil }

// TestSign_OpaqueSignerVerifies: a signer without a readable scalar
// produces the 64-byte r || s signature, which verifies under its public
// key over SHA-256 of the message (E13).
func TestSign_OpaqueSignerVerifies(t *testing.T) {
	t.Parallel()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	msg := []byte("attestation elements || challenge")
	sig, err := Sign(opaqueSigner{key}, msg)
	if err != nil {
		t.Fatal(err)
	}
	if len(sig) != 64 {
		t.Fatalf("signature is %d bytes, want 64", len(sig))
	}
	digest := sha256.Sum256(msg)
	r, s := new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])
	if !ecdsa.Verify(&key.PublicKey, digest[:], r, s) {
		t.Fatal("signature does not verify under the signer's public key")
	}
}

// TestSign_RefusesWrongCurveAndMalformedSignatures: a non-P-256 signer is
// refused before it signs, and a signature that is not ASN.1, carries
// trailing bytes or has a component outside (0, n) never reaches the
// wire.
func TestSign_RefusesWrongCurveAndMalformedSignatures(t *testing.T) {
	t.Parallel()
	p384, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	if err := CheckSigner(p384); !errors.Is(err, ErrSignerNotP256) {
		t.Errorf("CheckSigner(P-384) = %v, want ErrSignerNotP256", err)
	}
	if _, err := Sign(p384, nil); !errors.Is(err, ErrSignerNotP256) {
		t.Errorf("Sign(P-384) = %v, want ErrSignerNotP256", err)
	}
	if err := CheckSigner(nil); err == nil {
		t.Error("CheckSigner(nil) accepted")
	}
	p256, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der := func(r, s *big.Int) []byte {
		b, err := asn1.Marshal(struct{ R, S *big.Int }{r, s})
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	for name, sig := range map[string][]byte{
		"not ASN.1":       {0x01, 0x02},
		"trailing bytes":  append(der(big.NewInt(1), big.NewInt(1)), 0),
		"r zero":          der(big.NewInt(0), big.NewInt(1)),
		"s negative":      der(big.NewInt(1), big.NewInt(-1)),
		"r over 256 bits": der(new(big.Int).Lsh(big.NewInt(1), 256), big.NewInt(1)),
		"r equal to n":    der(elliptic.P256().Params().N, big.NewInt(1)),
		"s above n":       der(big.NewInt(1), new(big.Int).Add(elliptic.P256().Params().N, big.NewInt(1))),
	} {
		if _, err := Sign(fixedSigner{pub: &p256.PublicKey, sig: sig}, nil); err == nil {
			t.Errorf("%s: signature accepted", name)
		}
	}
}

// TestCheckSigner_TypedNilAndNilPublicAreErrors: a crypto.Signer that
// holds a nil *ecdsa.PrivateKey is not a nil interface, and its Public
// dereferences the nil key; it, and a signer whose Public is nil or a nil
// *ecdsa.PublicKey, is refused with an error instead of a panic, by
// CheckSigner and by Sign (L1).
func TestCheckSigner_TypedNilAndNilPublicAreErrors(t *testing.T) {
	t.Parallel()
	var typedNil *ecdsa.PrivateKey
	for name, s := range map[string]crypto.Signer{
		"typed nil *ecdsa.PrivateKey":         typedNil,
		"Public returns nil":                  fixedSigner{},
		"Public returns nil *ecdsa.PublicKey": fixedSigner{pub: (*ecdsa.PublicKey)(nil)},
	} {
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Errorf("%s: panicked: %v", name, r)
				}
			}()
			if err := CheckSigner(s); err == nil {
				t.Errorf("%s: CheckSigner accepted", name)
			}
			if _, err := Sign(s, []byte("m")); err == nil {
				t.Errorf("%s: Sign accepted", name)
			}
		}()
	}
}
