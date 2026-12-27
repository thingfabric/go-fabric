// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package fabrictest

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"fmt"
	"math/big"
	"time"

	"thingfabric.dev/go-fabric/controller/attestation"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/attestseam"
	"thingfabric.dev/go-fabric/node"
	secattestation "thingfabric.dev/go-fabric/secure/attestation"
)

// AttestationAuthority attests devices as a vendor's authority does, with keys
// of its own: a Product Attestation Authority that is none of the CSA's and a
// signer of Certification Declarations that is not the test signer. A test of a
// controller with a root of its own needs both: with the CSA's test material a
// store in attestation.Production refuses the device for the declaration's
// signer, whatever root it has.
//
//	authority := site.NewAttestationAuthority()
//	device := site.AddDevice(fabrictest.Topology{Configure: func(cfg *node.Config) {
//		cfg.Attestation = authority.Material(cfg.ProductDescription.VendorID, cfg.ProductDescription.ProductID)
//	}})
//	trust.AddPAA(ctx, authority.PAA(), true) // what the test is about
//	c := site.AddController(fabrictest.ControllerOptions{Attestation: authority.TrustSigner(trust)})
//
// [Controller.Commission] accepts what a check finds unless it is told not to:
// a test that wants a refusal sets the zero attestation.Policy in
// [CommissionOptions].Edit, which is what controller.Controller.Pair does.
//
// It is safe for concurrent use.
type AttestationAuthority struct {
	tb  TB
	now func() time.Time

	paa       *x509.Certificate
	paaKey    *ecdsa.PrivateKey
	signerKey *ecdsa.PrivateKey
	signerID  []byte
}

// NewAttestationAuthority makes an authority with fresh keys, valid at the
// site's time.
func (s *Site) NewAttestationAuthority() *AttestationAuthority {
	s.tb.Helper()
	a, err := newAttestationAuthority(s.clk.Now())
	if err != nil {
		s.tb.Fatalf("fabrictest: attestation authority: %v", err)
		return nil
	}
	a.tb, a.now = s.tb, s.clk.Now
	return a
}

func newAttestationAuthority(now time.Time) (*AttestationAuthority, error) {
	paaKey, paaID, err := newKey()
	if err != nil {
		return nil, err
	}
	signerKey, signerID, err := newKey()
	if err != nil {
		return nil, err
	}
	serial, err := rand.Int(rand.Reader, big.NewInt(1<<62))
	if err != nil {
		return nil, err
	}
	now = now.UTC().Truncate(time.Second)
	// Without a vendor id it attests any vendor's device.
	tmpl := &x509.Certificate{
		SerialNumber: serial, Subject: pkix.Name{CommonName: "fabrictest PAA"},
		NotBefore: now.Add(-24 * time.Hour), NotAfter: now.Add(30 * 365 * 24 * time.Hour),
		KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageCRLSign, BasicConstraintsValid: true, IsCA: true, MaxPathLen: 1,
		SubjectKeyId: paaID, AuthorityKeyId: paaID, SignatureAlgorithm: x509.ECDSAWithSHA256,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &paaKey.PublicKey, paaKey)
	if err != nil {
		return nil, err
	}
	paa, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, err
	}
	return &AttestationAuthority{paa: paa, paaKey: paaKey, signerKey: signerKey, signerID: signerID}, nil
}

// newKey is a P-256 key and a key identifier of 20 bytes for it.
func newKey() (*ecdsa.PrivateKey, []byte, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	point, err := key.PublicKey.Bytes()
	if err != nil {
		return nil, nil, err
	}
	sum := sha256.Sum256(point)
	return key, sum[:20], nil
}

// PAA is the authority's certificate in DER, for attestation.TrustStore.AddPAA
// or a directory a program reads its roots from.
func (a *AttestationAuthority) PAA() []byte { return bytes.Clone(a.paa.Raw) }

// Material is the attestation of a device of the product, for
// node.Config.Attestation: a fresh chain under the authority and an official
// Certification Declaration (certification_type 2) by its signer.
func (a *AttestationAuthority) Material(vid datatype.VendorID, pid uint16) node.AttestationMaterial {
	a.tb.Helper()
	m, err := a.material(vid, pid)
	if err != nil {
		a.tb.Fatalf("fabrictest: attestation material: %v", err)
	}
	return m
}

func (a *AttestationAuthority) material(vid datatype.VendorID, pid uint16) (node.AttestationMaterial, error) {
	chain, err := attestseam.BuildChain(a.paa, a.paaKey, vid, pid, a.now())
	if err != nil {
		return node.AttestationMaterial{}, fmt.Errorf("chain: %w", err)
	}
	cd, err := attestseam.BuildDeclaration(vid, pid, uint8(attestation.CertificationOfficial), a.signerKey, a.signerID)
	if err != nil {
		return node.AttestationMaterial{}, fmt.Errorf("certification declaration: %w", err)
	}
	return node.AttestationMaterial{
		Chain:                    &secattestation.Chain{DACSigner: chain.DACKey, DAC: chain.DAC, PAI: chain.PAI},
		CertificationDeclaration: cd,
	}, nil
}

// TrustSigner is store with the authority's signer of Certification
// Declarations among the known ones, for controller.Config.Attestation. Nothing
// else changes: the authority itself is trusted when store has its [PAA], and
// what is added to store later counts. A production store has no such addition;
// the CSA alone names the signers it takes.
//
// [PAA]: AttestationAuthority.PAA
func (a *AttestationAuthority) TrustSigner(store attestation.PAAStore) attestation.PAAStore {
	a.tb.Helper()
	// A wrapped nil would pass for a store where the controller refuses nil.
	if store == nil || store == attestation.PAAStore((*attestation.TrustStore)(nil)) {
		a.tb.Fatal("fabrictest: TrustSigner: the store is nil")
	}
	return signerStore{PAAStore: store, id: bytes.Clone(a.signerID), key: &a.signerKey.PublicKey}
}

type signerStore struct {
	attestation.PAAStore
	id  []byte
	key *ecdsa.PublicKey
}

// CDSigner implements [attestation.PAAStore].
func (s signerStore) CDSigner(ctx context.Context, skid []byte) (*ecdsa.PublicKey, bool) {
	if bytes.Equal(skid, s.id) {
		return s.key, true
	}
	return s.PAAStore.CDSigner(ctx, skid)
}
