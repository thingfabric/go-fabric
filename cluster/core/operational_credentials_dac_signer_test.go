// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core_test

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"io"
	"math/big"
	"testing"

	"thingfabric.dev/go-fabric/cluster/core"
	opcredsdef "thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// opaqueDACSigner keeps the DAC key to itself — only Public and Sign, as
// a signer over an HSM or a secure element does.
type opaqueDACSigner struct{ key *ecdsa.PrivateKey }

func (s opaqueDACSigner) Public() crypto.PublicKey { return &s.key.PublicKey }

func (s opaqueDACSigner) Sign(r io.Reader, digest []byte, opts crypto.SignerOpts) ([]byte, error) {
	return s.key.Sign(r, digest, opts)
}

// TestOpcredsDACSigner_OpaqueSignerAttests: a DAC signer without a
// readable scalar signs the AttestationResponse and the CSRResponse, and
// both signatures verify over elements || the session's challenge under
// the DAC public key.
func TestOpcredsDACSigner_OpaqueSignerAttests(t *testing.T) {
	t.Parallel()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	oc, err := core.NewOperationalCredentials(core.OpcredsConfig{
		Version:  versiontest.Profile(),
		Store:    newFakeStore(),
		FailSafe: armedFailSafe(0), SupportedFabrics: 5, DACSigner: opaqueDACSigner{key},
	})
	if err != nil {
		t.Fatalf("NewOperationalCredentials: %v", err)
	}
	challenge := bytes.Repeat([]byte{0xA7}, 16)
	ctx := core.WithInvokeAttestationChallenge(overPASE(context.Background()), challenge)
	verify := func(t *testing.T, elements, sig []byte) {
		t.Helper()
		if len(sig) != 64 {
			t.Fatalf("signature length = %d, want 64", len(sig))
		}
		digest := sha256.Sum256(append(append([]byte(nil), elements...), challenge...))
		r, s := new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])
		if !ecdsa.Verify(&key.PublicKey, digest[:], r, s) {
			t.Fatal("the signature does not verify under the DAC public key")
		}
	}
	resp, err := oc.MatterInvoke(ctx, 0x00, opcredsdef.AttestationRequestRequest{AttestationNonce: bytes.Repeat([]byte{0x42}, 32)})
	if err != nil {
		t.Fatalf("AttestationRequest: %v", err)
	}
	ar := resp.(opcredsdef.AttestationResponse)
	verify(t, ar.AttestationElements, ar.AttestationSignature)
	resp, err = oc.MatterInvoke(ctx, 0x04, opcredsdef.CsrRequestRequest{CsrNonce: bytes.Repeat([]byte{0x42}, 32)})
	if err != nil {
		t.Fatalf("CSRRequest: %v", err)
	}
	cr := resp.(opcredsdef.CsrResponse)
	verify(t, cr.NocsrElements, cr.AttestationSignature)
}

// TestOpcredsDACSigner_RefusesANonP256Signer: a DAC signer whose public
// key is not P-256 fails construction, and one an attestation provider
// returns fails the request instead of signing.
func TestOpcredsDACSigner_RefusesANonP256Signer(t *testing.T) {
	t.Parallel()
	p384, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := core.NewOperationalCredentials(core.OpcredsConfig{Version: versiontest.Profile(), Store: newFakeStore(), FailSafe: armedFailSafe(0), DACSigner: p384}); err == nil {
		t.Fatal("NewOperationalCredentials accepted a P-384 DAC signer")
	}
	oc, err := core.NewOperationalCredentials(core.OpcredsConfig{
		Version:  versiontest.Profile(),
		Store:    newFakeStore(),
		FailSafe: armedFailSafe(0),
		AttestationProvider: func(context.Context) (core.OpcredsAttestation, error) {
			return core.OpcredsAttestation{DACSigner: p384, DAC: []byte{1}, PAI: []byte{2}, CertificationDeclaration: []byte{3}}, nil
		},
	})
	if err != nil {
		t.Fatalf("NewOperationalCredentials: %v", err)
	}
	ctx := core.WithInvokeAttestationChallenge(overPASE(context.Background()), bytes.Repeat([]byte{0xA7}, 16))
	if resp, err := oc.MatterInvoke(ctx, 0x00, opcredsdef.AttestationRequestRequest{AttestationNonce: bytes.Repeat([]byte{0x42}, 32)}); specserver.StatusOf(err) != contract.StatusFailure {
		t.Fatalf("AttestationRequest with a P-384 provider signer answered %T, %v; want FAILURE", resp, err)
	}
}
