// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package attestation_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"math/big"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/controller/attestation"
	"thingfabric.dev/go-fabric/controller/dcl/snapshot"
)

// The CSA CD root's subject key identifier and public key (matter.js
// CdSigners.ts:11-17 at effbe2151).
const (
	cdRootSKID = "97e469d0c50414c26fc701f77e947739098df6a5"
	cdRootKey  = "04384a3ac3aa5dbecb720fe6211d3cad48626ff711a0a4929fadd860f8e277ffc0de1f3eb6337a34847b5a3a056ea8710e9377eeedee251703fdd9350125cb8e48"
)

// cdRootCertificate is a CA certificate over the CSA CD root's key, issued
// by a key of its own: another certificate of that key than the CSA's.
func cdRootCertificate(t *testing.T) (der, skid []byte) {
	t.Helper()
	point, err := hex.DecodeString(cdRootKey)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), point)
	if err != nil {
		t.Fatal(err)
	}
	if skid, err = hex.DecodeString(cdRootSKID); err != nil {
		t.Fatal(err)
	}
	signer, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	s := defaultSpec()
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: name("Matter Certification and Testing CA", 0, false, 0, false),
		NotBefore: s.paiNotBefore, NotAfter: notAfterOr(s.paiNotAfter),
		KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageCRLSign, BasicConstraintsValid: true, IsCA: true, MaxPathLen: 1,
		SubjectKeyId: skid, SignatureAlgorithm: x509.ECDSAWithSHA256,
	}
	parent := *tmpl
	parent.PublicKey = signer.Public()
	if der, err = x509.CreateCertificate(rand.Reader, tmpl, &parent, key, signer); err != nil {
		t.Fatal(err)
	}
	return der, skid
}

// TestCSACDRootIsNoPAA: a trust store that holds the CSA CD root as a PAA
// does not make it one: a PAI that names it is refused as if the store had
// no root for it, whatever the store says about it, and before anything
// else about it is judged. The production ledger lists the CSA's
// certificate among its PAAs, so the embedded snapshot holds it.
func TestCSACDRootIsNoPAA(t *testing.T) {
	t.Parallel()
	der, skid := cdRootCertificate(t)
	ledger, err := snapshot.Embedded()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := ledger.PAA(t.Context(), skid); !ok {
		t.Error("the snapshot no longer lists the CD root as a PAA: the entry BD-chip-Attestation-CDRootIsNoPAA says it does")
	}
	for name, store := range map[string]attestation.PAAStore{
		"the ledger's certificate":        ledger,
		"another of its key":              roots(false, attestation.PAA{DER: der, Production: true}),
		"another of its key, a test root": roots(false, attestation.PAA{DER: der}),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := defaultSpec()
			s.paiAKID = skid
			f := newFixture(t, s, defaultCD())
			f.ctx.Store = store
			davReject(t, f, attestation.PaaNotTrusted, "root of the CD signers.*"+cdRootSKID)
		})
	}
}

// TestSnapshotPAAsButTheCDRoot: the refusal of the CD root meets no other
// PAA of the production ledger. A PAI that names one, and that it did not
// sign, fails on that signature. The test store's roots pass in every test
// of this package.
func TestSnapshotPAAsButTheCDRoot(t *testing.T) {
	t.Parallel()
	roots, err := snapshot.Embedded()
	if err != nil {
		t.Fatal(err)
	}
	entries := roots.Source().PAA.Entries
	if len(entries) == 0 {
		t.Fatal("no PAA in the snapshot")
	}
	f := newFixture(t, defaultSpec(), defaultCD())
	signer, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		skid, err := hex.DecodeString(entry.SubjectKeyID)
		if err != nil {
			t.Fatal(err)
		}
		if strings.EqualFold(entry.SubjectKeyID, cdRootSKID) {
			continue
		}
		s := defaultSpec()
		s.paiAKID, s.paiSigner = skid, signer
		dac, pai, key := buildChain(t, s)
		f.data.DAC, f.data.PAI = dac, pai
		f.data.Signature = sign(t, key, f.data.Elements, f.ctx.Challenge)
		f.ctx.Store = roots
		var refused *attestation.Error
		if _, err := attestation.Validate(context.Background(), f.ctx, f.data); !errors.As(err, &refused) || refused.Check != attestation.CertificateChainInvalid {
			t.Errorf("PAA %s: %v, want the PAI's signature refused", entry.SubjectKeyID, err)
		}
	}
}
