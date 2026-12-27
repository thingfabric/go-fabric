// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package attestation_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/rand"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/controller/attestation"
	"thingfabric.dev/go-fabric/datatype"
	secattestation "thingfabric.dev/go-fabric/secure/attestation"
)

// TestTrustParityUnsetTrustsNoTestRoots: matter.js's
// acceptsTestCertificates is `acceptTestCertificates ??
// fetchTestCertificates ?? false`
// (packages/protocol/src/dcl/DclCertificateService.ts:510-512 at
// 2fc8945be), and DclBehavior leaves fetchTestCertificates false
// (packages/node/src/behavior/system/dcl/DclBehavior.ts:172): left unset,
// nothing trusts the test roots. Here an unset TrustMode yields no store
// at all, and the one mode that accepts test certificates is the named
// Development.
func TestTrustParityUnsetTrustsNoTestRoots(t *testing.T) {
	t.Parallel()
	var unset attestation.TrustMode
	if store, err := attestation.Trust(unset, nil, nil, attestation.TrustOptions{}); err == nil || store != nil {
		t.Fatalf("Trust(unset) = %v, %v; want an error and no store", store, err)
	}
	for _, c := range []struct {
		mode attestation.TrustMode
		test bool
	}{
		{attestation.Development, true},
		{attestation.Production, false},
		{attestation.None, false},
	} {
		store, err := attestation.Trust(c.mode, nil, nil, attestation.TrustOptions{})
		if err != nil {
			t.Fatalf("Trust(%v): %v", c.mode, err)
		}
		if got := store.AcceptsTestCertificates(); got != c.test {
			t.Fatalf("Trust(%v).AcceptsTestCertificates() = %v, want %v", c.mode, got, c.test)
		}
	}
}

// TestTrustParityNoneIsTheValidatorWithoutDCL: the store of None is
// matter.js's validator without a DclCertificateService — the PAA, chain
// and revocation checks are skipped with the DclServiceUnavailable warning
// (packages/protocol/src/certificate/DeviceAttestationValidator.ts
// :359-366 at 2fc8945be), and the reference node's chain then carries that
// warning before the test CD's finding.
func TestTrustParityNoneIsTheValidatorWithoutDCL(t *testing.T) {
	t.Parallel()
	store, err := attestation.Trust(attestation.None, nil, nil, attestation.TrustOptions{})
	if err != nil {
		t.Fatal(err)
	}
	chain, err := secattestation.BuildTestChain(0xFFF1, 0x8000)
	if err != nil {
		t.Fatal(err)
	}
	cd, err := secattestation.BuildTestCertificationDeclaration(0xFFF1, 0x8000)
	if err != nil {
		t.Fatal(err)
	}
	challenge, nonce := make([]byte, 16), make([]byte, 32)
	_, _ = rand.Read(challenge)
	_, _ = rand.Read(nonce)
	el := elements(t, cd, nonce)
	res, err := attestation.Validate(context.Background(),
		attestation.Context{Challenge: challenge, Store: store},
		attestation.Data{DAC: chain.DAC, PAI: chain.PAI, Elements: el, Signature: sign(t, chain.DACSigner.(*ecdsa.PrivateKey), el, challenge), Nonce: nonce, VendorID: new(datatype.VendorID(0xFFF1)), ProductID: new(uint16(0x8000))},
	)
	if err != nil {
		t.Fatalf("Validate: %v", err)
	}
	if got, want := checks(res.Findings), []string{"warning:DclServiceUnavailable", "info:CertificationTypeTest"}; !slices.Equal(got, want) {
		t.Fatalf("findings %v, want %v", got, want)
	}
}
