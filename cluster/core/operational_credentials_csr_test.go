// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package core_test

// CSRRequest binds the session's AttestationChallenge.
//
// Bug-pattern: the session's AttestationChallenge never reached the
// cluster, so CSRResponse.AttestationSignature was computed over
// (NOCSRElements || nil) instead of (NOCSRElements || AttestationChallenge)
// as required by Matter §11.18.4.9. A commissioner that verifies the
// signature against the correct challenge would always reject it. The
// challenge arrives with the request ([core.WithInvokeAttestationChallenge]);
// the cluster holds none of its own.

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"math/big"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/cluster/core"
	opcredsdef "thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// newOpcredsWithDAC builds an OperationalCredentials cluster wired with a
// freshly generated P-256 DAC key so the attestation signature is real.
func newOpcredsWithDAC(t *testing.T) (*core.OperationalCredentials, *ecdsa.PrivateKey) {
	t.Helper()
	dacKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey DAC: %v", err)
	}
	oc, err := core.NewOperationalCredentials(core.OpcredsConfig{
		Version:          versiontest.Profile(),
		Store:            newFakeStore(),
		FailSafe:         armedFailSafe(0),
		SupportedFabrics: 5,
		DACSigner:        dacKey,
	})
	if err != nil {
		t.Fatalf("NewOperationalCredentials: %v", err)
	}
	return oc, dacKey
}

// TestCSRRequest_AttestationChallengeBound holds that CSRResponse's
// signature covers the session's AttestationChallenge.
//
// The test:
//  1. Constructs an OperationalCredentials cluster with a known DAC key.
//  2. Stamps a known 16-byte AttestationChallenge on the request context.
//  3. Drives a CSRRequest through MatterInvoke (command 0x04).
//  4. Decodes the CSRResponse and verifies AttestationSignature against
//     SHA-256(NOCSRElements || AttestationChallenge) with the DAC public key.
//
// A zero/nil AttestationChallenge (the pre-fix bug) would cause verification
// to fail because the signed digest would be SHA-256(elements || nil) while
// we verify against SHA-256(elements || knownChallenge).
func TestCSRRequest_AttestationChallengeBound(t *testing.T) {
	t.Parallel()

	oc, dacKey := newOpcredsWithDAC(t)

	// A known 16-byte challenge — simulates what the PASE/CASE layer
	// derives during session establishment and the bridge stamps on the invoke.
	knownChallenge := []byte{
		0xAA, 0xBB, 0xCC, 0xDD, 0xEE, 0xFF, 0x11, 0x22,
		0x33, 0x44, 0x55, 0x66, 0x77, 0x88, 0x99, 0x00,
	}

	// 32-byte nonce (arbitrary).
	csrNonce := bytes.Repeat([]byte{0x42}, 32)

	resp, err := oc.MatterInvoke(
		core.WithInvokeAttestationChallenge(overPASE(context.Background()), knownChallenge),
		0x04, // opcredsCmdCSRRequest
		opcredsdef.CsrRequestRequest{CsrNonce: csrNonce},
	)
	if err != nil {
		t.Fatalf("CSRRequest MatterInvoke: %v", err)
	}

	csrResp, ok := resp.(opcredsdef.CsrResponse)
	if !ok {
		t.Fatalf("expected CSRResponse, got %T", resp)
	}

	if len(csrResp.NocsrElements) == 0 {
		t.Fatal("NOCSRElements is empty")
	}
	if len(csrResp.AttestationSignature) != 64 {
		t.Fatalf("AttestationSignature length = %d, want 64", len(csrResp.AttestationSignature))
	}

	// Verify: signature = ECDSA-SHA256( SHA-256(NOCSRElements || knownChallenge) )
	// This is Matter §11.18.4.9 — both sides hash the concatenation.
	h := sha256.New()
	h.Write(csrResp.NocsrElements)
	h.Write(knownChallenge)
	digest := h.Sum(nil)

	// The 64-byte raw signature is r (32 bytes) || s (32 bytes), big-endian.
	sig := csrResp.AttestationSignature
	r := new(big.Int).SetBytes(sig[:32])
	s := new(big.Int).SetBytes(sig[32:])

	// The signature must verify against
	// (NOCSRElements || knownChallenge). If the challenge was not bound
	// into the signed digest, ecdsa.Verify returns false.
	if !ecdsa.Verify(&dacKey.PublicKey, digest, r, s) {
		t.Error("AttestationSignature does not verify against " +
			"SHA-256(NOCSRElements || AttestationChallenge); " +
			"challenge was not bound into the CSR signature")
	}
}

// TestCSRRequest_AttestationChallenge_NilDACKey verifies that a nil DAC key
// (test-stub path) answers CSRRequest with a 64-byte signature
// (signAttestationPayload's zero stub).
func TestCSRRequest_AttestationChallenge_NilDACKey(t *testing.T) {
	t.Parallel()

	// Construct without DAC key — production stub mode.
	oc, err := core.NewOperationalCredentials(core.OpcredsConfig{Version: versiontest.Profile(), Store: newFakeStore(), SupportedFabrics: 5, FailSafe: armedFailSafe(0)})
	if err != nil {
		t.Fatalf("NewOperationalCredentials: %v", err)
	}

	csrNonce := bytes.Repeat([]byte{0x11}, 32)
	resp, err := oc.MatterInvoke(
		core.WithInvokeAttestationChallenge(overPASE(context.Background()), bytes.Repeat([]byte{0x55}, 16)),
		0x04,
		opcredsdef.CsrRequestRequest{CsrNonce: csrNonce},
	)
	if err != nil {
		t.Fatalf("CSRRequest (nil DAC): %v", err)
	}

	csrResp, ok := resp.(opcredsdef.CsrResponse)
	if !ok {
		t.Fatalf("expected CSRResponse, got %T", resp)
	}

	// The nil-key path returns a 64-byte zero stub (signAttestationPayload).
	if len(csrResp.AttestationSignature) != 64 {
		t.Fatalf("stub signature length = %d, want 64", len(csrResp.AttestationSignature))
	}
}

// TestCSRRequest_AttestationChallenge_DefensiveCopy verifies that mutating
// the slice passed to WithInvokeAttestationChallenge after the call does not
// affect the challenge used by a subsequent CSRRequest.
func TestCSRRequest_AttestationChallenge_DefensiveCopy(t *testing.T) {
	t.Parallel()

	oc, dacKey := newOpcredsWithDAC(t)

	challenge := []byte{
		0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07, 0x08,
		0x09, 0x0A, 0x0B, 0x0C, 0x0D, 0x0E, 0x0F, 0x10,
	}
	snapshot := append([]byte(nil), challenge...)
	ctx := core.WithInvokeAttestationChallenge(overPASE(context.Background()), challenge)

	// Mutate the original slice — must not affect the stamped challenge.
	for i := range challenge {
		challenge[i] = 0xFF
	}

	csrNonce := bytes.Repeat([]byte{0x77}, 32)
	resp, err := oc.MatterInvoke(
		ctx,
		0x04,
		opcredsdef.CsrRequestRequest{CsrNonce: csrNonce},
	)
	if err != nil {
		t.Fatalf("CSRRequest: %v", err)
	}
	csrResp := resp.(opcredsdef.CsrResponse)

	// Verify against the snapshot (original un-mutated challenge).
	h := sha256.New()
	h.Write(csrResp.NocsrElements)
	h.Write(snapshot)
	digest := h.Sum(nil)

	sig := csrResp.AttestationSignature
	r := new(big.Int).SetBytes(sig[:32])
	s := new(big.Int).SetBytes(sig[32:])

	if !ecdsa.Verify(&dacKey.PublicKey, digest, r, s) {
		t.Error("defensive-copy: signature does not verify against snapshot challenge; " +
			"WithInvokeAttestationChallenge did not copy the slice")
	}
}

// TestAttestationProvider_IncompleteMaterialIsRetried: material from the
// AttestationProvider without a DAC key, DAC, PAI or Certification
// Declaration fails the request and is asked for again on the next, instead
// of being kept for the node's lifetime and answered with the zero
// signature stub.
func TestAttestationProvider_IncompleteMaterialIsRetried(t *testing.T) {
	t.Parallel()
	dacKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	full := core.OpcredsAttestation{DACSigner: dacKey, DAC: []byte{1}, PAI: []byte{2}, CertificationDeclaration: []byte{3}}
	calls := 0
	oc, err := core.NewOperationalCredentials(core.OpcredsConfig{
		Version:  versiontest.Profile(),
		Store:    newFakeStore(),
		FailSafe: armedFailSafe(0), SupportedFabrics: 5,
		AttestationProvider: func(context.Context) (core.OpcredsAttestation, error) {
			calls++
			if calls == 1 {
				return core.OpcredsAttestation{}, nil // not ready yet
			}
			return full, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx := sessionChallengeCtx(context.Background())
	req := opcredsdef.AttestationRequestRequest{AttestationNonce: make([]byte, 32)}
	// resolveAttestation's plain error: the IM layer's Failure.
	if _, err := oc.MatterInvoke(ctx, 0x00, req); specserver.StatusOf(err) != contract.StatusFailure {
		t.Fatalf("an AttestationRequest over empty attestation material: status %v (%v), want %v", specserver.StatusOf(err), err, contract.StatusFailure)
	}
	resp, err := oc.MatterInvoke(ctx, 0x00, req)
	if err != nil {
		t.Fatalf("AttestationRequest after the provider is ready: %v", err)
	}
	if calls != 2 {
		t.Fatalf("the provider was called %d times, want 2", calls)
	}
	if sig := resp.(opcredsdef.AttestationResponse).AttestationSignature; bytes.Equal(sig, make([]byte, 64)) {
		t.Fatal("the AttestationResponse carries the zero signature stub")
	}
}

// TestCSRRequest_AttestationProviderRunsOutsideTheNOCLock: CSRRequest asks
// the host's attestation provider before it takes the lock the NOC
// commands, the fail-safe's commit and its rollback share — while the
// provider runs, PrepareFreshFailSafe (one of them) completes.
func TestCSRRequest_AttestationProviderRunsOutsideTheNOCLock(t *testing.T) {
	t.Parallel()
	dacKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	full := core.OpcredsAttestation{DACSigner: dacKey, DAC: []byte{1}, PAI: []byte{2}, CertificationDeclaration: []byte{3}}
	entered, release := make(chan struct{}), make(chan struct{})
	oc, err := core.NewOperationalCredentials(core.OpcredsConfig{
		Version:  versiontest.Profile(),
		Store:    newFakeStore(),
		FailSafe: armedFailSafe(0), SupportedFabrics: 5,
		AttestationProvider: func(context.Context) (core.OpcredsAttestation, error) {
			close(entered)
			<-release
			return full, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	wait, cancel := context.WithTimeout(t.Context(), 5*time.Second) // a bound on a lock that is never released, not a wait for time
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := oc.MatterInvoke(sessionChallengeCtx(context.Background()), 0x04, opcredsdef.CsrRequestRequest{CsrNonce: make([]byte, 32)})
		done <- err
	}()
	select {
	case <-entered:
	case <-wait.Done():
		t.Fatal("CSRRequest did not ask the attestation provider")
	}
	freed := make(chan struct{})
	go func() {
		oc.PrepareFreshFailSafe(context.Background())
		close(freed)
	}()
	select {
	case <-freed:
		close(release)
	case <-wait.Done():
		close(release)
		t.Fatal("PrepareFreshFailSafe waited for the attestation provider of a CSRRequest")
	}
	if err := <-done; err != nil {
		t.Fatalf("CSRRequest: %v", err)
	}
}

// TestCSRRequest_FailsafeRequiredBeforeAttestationError: the attestation
// material is asked for before the fail-safe is checked, but a disarmed
// fail-safe still answers FAILSAFE_REQUIRED, as matter.js checks the
// fail-safe context (OperationalCredentialsServer.ts:133) before it asks
// for the certification (:141 at 2fc8945be).
func TestCSRRequest_FailsafeRequiredBeforeAttestationError(t *testing.T) {
	t.Parallel()
	oc, err := core.NewOperationalCredentials(core.OpcredsConfig{
		Version:          versiontest.Profile(),
		Store:            newFakeStore(),
		FailSafe:         core.FixedFailSafe(0, false),
		SupportedFabrics: 5,
		AttestationProvider: func(context.Context) (core.OpcredsAttestation, error) {
			return core.OpcredsAttestation{}, errors.New("attestation material is not ready")
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = oc.MatterInvoke(sessionChallengeCtx(context.Background()), 0x04, opcredsdef.CsrRequestRequest{CsrNonce: make([]byte, 32)})
	if got := specserver.StatusOf(err); got != contract.StatusFailsafeRequired {
		t.Fatalf("CSRRequest on a disarmed fail-safe with failing attestation material: status %v (%v), want %v", got, err, contract.StatusFailsafeRequired)
	}
}
