// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package mattercert_test

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/secure/mattercert"
)

// TestVerifyBindsTheICACIssuerToTheRoot: an ICAC the root signed but whose
// issuer names another matter-rcac-id is refused once the root
// certificate is known, as matter.js Icac.ts:110-117 at effbe2151 refuses
// it. A verifier that holds the root's public key alone cannot compare.
func TestVerifyBindsTheICACIssuerToTheRoot(t *testing.T) {
	t.Parallel()
	chain := buildChainWithICA(t)
	icac := func(t *testing.T, issuer func(*verifyTestCertOpts)) (icacRaw, nocRaw []byte) {
		t.Helper()
		icacPriv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		opts := verifyTestCertOpts{
			notBefore: nowEpoch() - 100, issuerRCACID: 0x0001,
			subjectHasICACID: true, subjectICACID: 0x9999, subjectHasFabricID: true, subjectFabricID: 0xBBBB,
			pubKey: marshalPub(icacPriv),
		}
		issuer(&opts)
		return buildSignedCert(t, opts, chain.rootPriv), buildSignedCert(t, verifyTestCertOpts{
			notBefore: nowEpoch() - 100, issuerHasICACID: true, issuerICACID: 0x9999,
			subjectHasNodeID: true, subjectNodeID: 0xAAAA, subjectHasFabricID: true, subjectFabricID: 0xBBBB,
			pubKey: marshalPub(chain.nocPriv),
		}, icacPriv)
	}
	known, err := mattercert.NewVerifierFromRCAC(chain.rootRaw)
	if err != nil {
		t.Fatal(err)
	}
	root, err := mattercert.Decode(chain.rootRaw)
	if err != nil {
		t.Fatal(err)
	}
	keyOnly, err := mattercert.NewVerifier(root.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name   string
		issuer func(*verifyTestCertOpts)
		want   error
	}{
		{"the root's rcac-id", func(*verifyTestCertOpts) {}, nil},
		{"another rcac-id", func(o *verifyTestCertOpts) { o.issuerRCACID = 0x0002 }, mattercert.ErrChainBroken},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			icacRaw, nocRaw := icac(t, c.issuer)
			if _, err := known.Verify(nocRaw, icacRaw); !errors.Is(err, c.want) {
				t.Errorf("Verify with the root certificate: err = %v, want %v", err, c.want)
			}
			if _, err := keyOnly.Verify(nocRaw, icacRaw); err != nil {
				t.Errorf("Verify with the root's key: %v", err)
			}
		})
	}
}
