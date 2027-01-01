// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package attestation_test

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/controller/attestation"
	"thingfabric.dev/go-fabric/datatype"
	secattestation "thingfabric.dev/go-fabric/secure/attestation"
)

func checks(fs []attestation.Finding) []string {
	out := make([]string, len(fs))
	for i, f := range fs {
		out[i] = string(f.Level) + ":" + string(f.Check)
	}
	return out
}

// TestReferenceNodeChain: the chain and CD the reference node presents
// (secure/attestation.BuildTestChain, BuildTestCertificationDeclaration)
// validate against TestStore with the one finding DAV produces for them:
// a test CD (DAV:568-573).
func TestReferenceNodeChain(t *testing.T) {
	t.Parallel()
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
		attestation.Context{Challenge: challenge, Store: attestation.TestStore()},
		attestation.Data{DAC: chain.DAC, PAI: chain.PAI, Elements: el, Signature: sign(t, chain.DACSigner.(*ecdsa.PrivateKey), el, challenge), Nonce: nonce, VendorID: new(datatype.VendorID(0xFFF1)), ProductID: new(uint16(0x8000))},
	)
	if err != nil {
		t.Fatalf("Validate: %v", err)
	}
	if got, want := checks(res.Findings), []string{"info:CertificationTypeTest"}; !slices.Equal(got, want) {
		t.Fatalf("findings %v, want %v", got, want)
	}
	if !res.DACPublicKey.Equal(chain.DACSigner.Public()) {
		t.Fatal("DAC public key differs")
	}
}

// TestNoStore: with the Unchecked store the checks on the response run, the
// CD's signer is one of the built-in ones or unknown, and the warning of
// DeviceAttestationValidator.ts:359-366 at 2fc8945be precedes the CD content's
// finding. A nil store is refused before any check.
func TestNoStore(t *testing.T) {
	t.Parallel()
	f := newFixture(t, defaultSpec(), defaultCD())
	f.ctx.Store = nil
	if _, err := attestation.Validate(context.Background(), f.ctx, f.data); !errors.Is(err, attestation.ErrNoTrustStore) {
		t.Fatalf("Validate without a store: %v, want ErrNoTrustStore", err)
	}
	f.ctx.Store = attestation.Unchecked()
	res, err := attestation.Validate(context.Background(), f.ctx, f.data)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"warning:DclServiceUnavailable", "info:CertificationTypeTest"}
	if got := checks(res.Findings); !slices.Equal(got, want) {
		t.Fatalf("findings %v, want %v", got, want)
	}
	// A chain the store would refuse passes without one.
	s := defaultSpec()
	s.paiAKID = make([]byte, 20)
	f = newFixture(t, s, defaultCD())
	f.ctx.Store = attestation.Unchecked()
	if _, err := attestation.Validate(context.Background(), f.ctx, f.data); err != nil {
		t.Fatalf("untrusted PAA without a store: %v", err)
	}
	// authorized_paa_list cannot be checked without the PAA (DAV:676-682).
	cd := defaultCD()
	cd.authorizedPAAs = [][]byte{make([]byte, 20)}
	f = newFixture(t, defaultSpec(), cd)
	f.ctx.Store = attestation.Unchecked()
	res, err = attestation.Validate(context.Background(), f.ctx, f.data)
	if err != nil {
		t.Fatal(err)
	}
	if got := checks(res.Findings); got[len(got)-1] != "warning:DclServiceUnavailable" {
		t.Fatalf("findings %v", got)
	}
}

// TestFindings: the non-fatal findings of the store branch and the CD.
func TestFindings(t *testing.T) {
	t.Parallel()
	paa := secattestation.TestPAAFFF1Cert
	cases := []struct {
		name  string
		store func() *attestation.StaticStore
		cd    func(*cdSpec)
		want  []string
	}{
		{"test root and test CD signer under production policy", func() *attestation.StaticStore { return roots(false, attestation.PAA{DER: paa}) }, nil, []string{"error:TrustedAsTestCertificate", "error:TrustedAsTestCertificate", "info:CertificationTypeTest"}},
		{"production root, test CD signer under production policy", func() *attestation.StaticStore {
			return roots(false, attestation.PAA{DER: paa, Production: true})
		}, nil, []string{"error:TrustedAsTestCertificate", "info:CertificationTypeTest"}},
		{"production root, store CD signer under production policy", func() *attestation.StaticStore {
			return vouched(false, attestation.PAA{DER: paa, Production: true})
		}, storeSigned, []string{"info:CertificationTypeTest"}},
		{"root fetched after the DAC's notBefore", func() *attestation.StaticStore {
			return roots(true, attestation.PAA{DER: paa, FetchedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)})
		}, nil, []string{"info:PaaTrustStoreTimeMismatch", "info:CertificationTypeTest"}},
		{"root fetched before", func() *attestation.StaticStore {
			return roots(true, attestation.PAA{DER: paa, FetchedAt: time.Date(2024, 6, 1, 0, 0, 0, 0, time.UTC)})
		}, nil, []string{"info:CertificationTypeTest"}},
		{"provisional CD", attestation.TestStore, func(c *cdSpec) { c.certType = 1 }, []string{"warning:CertificationTypeProvisional"}},
		{"official CD", storeWithSigner, func(c *cdSpec) { storeSigned(c); c.certType = 2 }, []string{}},
		{"authorized PAA listed", attestation.TestStore, func(c *cdSpec) {
			c.authorizedPAAs = [][]byte{make([]byte, 20), secattestation.TestPAAFFF1SKID}
		}, []string{"info:CertificationTypeTest"}},
		{"dac origin matches", attestation.TestStore, func(c *cdSpec) {
			v, p := uint16(0xFFF1), uint16(0x8000)
			c.vid, c.originVID, c.originPID = 0xFFF1, &v, &p
		}, []string{"info:CertificationTypeTest"}},
	}
	for _, c := range cases {
		cd := defaultCD()
		if c.cd != nil {
			c.cd(&cd)
		}
		f := newFixture(t, defaultSpec(), cd)
		f.ctx.Store = c.store()
		res, err := attestation.Validate(context.Background(), f.ctx, f.data)
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if got := checks(res.Findings); !slices.Equal(got, c.want) {
			t.Errorf("%s: findings %v, want %v", c.name, got, c.want)
		}
	}
}

// revokingStore revokes one certificate serial.
type revokingStore struct {
	*attestation.StaticStore
	serial []byte
	err    error
}

func (r revokingStore) IsRevoked(_ context.Context, _, serial, issuer []byte) (bool, error) {
	if len(issuer) == 0 {
		return false, errors.New("no issuer")
	}
	return bytes.Equal(serial, r.serial), r.err
}

// TestHardFailures: hard failures of DAV, each on a tampered input.
func TestHardFailures(t *testing.T) {
	t.Parallel()
	otherKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	cases := []struct {
		name  string
		spec  func(*chainSpec)
		cd    func(*cdSpec)
		tweak func(*fixture)
		want  attestation.Check
	}{
		{"empty DAC", nil, nil, func(f *fixture) { f.data.DAC = nil }, attestation.CertificateUnparseable},
		{"undecodable PAI", nil, nil, func(f *fixture) { f.data.PAI = []byte{0x30, 0x03, 1, 2, 3} }, attestation.CertificateUnparseable},
		{"oversized DAC", nil, nil, func(f *fixture) { f.data.DAC = make([]byte, 601) }, attestation.CertificateUnparseable},
		{"vendor id mismatch", func(s *chainSpec) { s.dacVID = 0xFFF2 }, nil, nil, attestation.VendorIDMismatch},
		{"undecodable elements", nil, nil, func(f *fixture) { f.data.Elements = []byte{0x15} }, attestation.AttestationElementsUnparseable},
		{"wrong nonce", nil, nil, func(f *fixture) { f.data.Nonce = make([]byte, 32) }, attestation.AttestationNonceMismatch},
		{"wrong signature", nil, nil, func(f *fixture) { f.data.Signature[5] ^= 1 }, attestation.AttestationSignatureInvalid},
		{"short signature", nil, nil, func(f *fixture) { f.data.Signature = f.data.Signature[:63] }, attestation.AttestationSignatureInvalid},
		{"PAI from an unknown PAA", func(s *chainSpec) { s.paiAKID = make([]byte, 20) }, nil, nil, attestation.PaaNotTrusted},
		{"PAI not signed by the PAA", func(s *chainSpec) { s.paiSigner = otherKey }, nil, nil, attestation.CertificateChainInvalid},
		{"DAC not signed by the PAI", func(s *chainSpec) { s.dacSigner = otherKey }, nil, nil, attestation.CertificateChainInvalid},
		{"DAC notBefore before the PAI's", func(s *chainSpec) { s.dacNotBefore = s.paiNotBefore.Add(-time.Hour) }, nil, nil, attestation.CertificateExpired},
		{"DAC notBefore before the PAA's", func(s *chainSpec) {
			s.paiNotBefore = time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
			s.dacNotBefore = time.Date(2020, 6, 1, 0, 0, 0, 0, time.UTC)
		}, nil, nil, attestation.CertificateExpired},
		{"PAA vendor id mismatch", func(s *chainSpec) { s.paiVID, s.dacVID = 0xFFF2, 0xFFF2 }, nil, nil, attestation.VendorIDMismatch},
		{"undecodable CD", nil, func(c *cdSpec) { c.corruptCMS = true }, nil, attestation.CertificationDeclarationUnparseable},
		{"undecodable CD content", nil, func(c *cdSpec) { c.corruptTLV = true }, nil, attestation.CertificationDeclarationUnparseable},
		{"CD signature invalid", nil, func(c *cdSpec) { c.signer = otherKey }, nil, attestation.CertificationDeclarationSignatureInvalid},
		// Where BasicInformation is not what the CD says, the result has an
		// error finding and no failure (matter.js #4939):
		// TestDeviceAttestationValidatorCDFields.
		{"only a dac origin vendor id", nil, func(c *cdSpec) { v := uint16(0xFFF1); c.originVID = &v }, nil, attestation.CertificationDeclarationFieldMismatch},
		{"dac origin vendor mismatch", nil, func(c *cdSpec) {
			v, p := uint16(0xFFF3), uint16(0x8000)
			c.originVID, c.originPID = &v, &p
		}, nil, attestation.CertificationDeclarationFieldMismatch},
		{"dac origin product mismatch", nil, func(c *cdSpec) {
			v, p := uint16(0xFFF1), uint16(0x8001)
			c.originVID, c.originPID = &v, &p
		}, nil, attestation.CertificationDeclarationFieldMismatch},
		{"DAC product not in the CD", func(s *chainSpec) { s.dacPID = 0x8002 }, nil, nil, attestation.CertificationDeclarationFieldMismatch},
		{"PAA not authorized", nil, func(c *cdSpec) { c.authorizedPAAs = [][]byte{make([]byte, 20)} }, nil, attestation.CertificationDeclarationFieldMismatch},
		{"DAC revoked", nil, nil, func(f *fixture) {
			f.ctx.Store = revokingStore{StaticStore: attestation.TestStore(), serial: []byte{0x56, 0x78}}
		}, attestation.CertificateRevoked},
		{"PAI revoked", nil, nil, func(f *fixture) {
			f.ctx.Store = revokingStore{StaticStore: attestation.TestStore(), serial: []byte{0x12, 0x34}}
		}, attestation.CertificateRevoked},
	}
	for _, c := range cases {
		s, cd := defaultSpec(), defaultCD()
		if c.spec != nil {
			c.spec(&s)
		}
		if c.cd != nil {
			c.cd(&cd)
		}
		f := newFixture(t, s, cd)
		if c.tweak != nil {
			c.tweak(&f)
		}
		_, err := attestation.Validate(context.Background(), f.ctx, f.data)
		var ae *attestation.Error
		if !errors.As(err, &ae) || ae.Check != c.want {
			t.Errorf("%s: %v, want %s", c.name, err, c.want)
		}
	}
}

// ctxBlindStore answers every revocation question with "not revoked",
// whatever its context — a host store that does not heed ctx.
type ctxBlindStore struct{ *attestation.StaticStore }

func (ctxBlindStore) IsRevoked(context.Context, []byte, []byte, []byte) (bool, error) {
	return false, nil
}

// TestEndedContextIsNeverNotRevoked: a validation whose context ended
// fails with the context's error — with a store that heeds it
// (NoRevocationCheck) and with one that answers "not revoked" regardless;
// an answer under an ended context is never taken as "not revoked".
func TestEndedContextIsNeverNotRevoked(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for _, store := range []attestation.PAAStore{attestation.TestStore(), ctxBlindStore{attestation.TestStore()}} {
		f := newFixture(t, defaultSpec(), defaultCD())
		f.ctx.Store = store
		if _, err := attestation.Validate(context.Background(), f.ctx, f.data); err != nil {
			t.Fatalf("%T: live context: %v", store, err)
		}
		res, err := attestation.Validate(ctx, f.ctx, f.data)
		var ae *attestation.Error
		if !errors.Is(err, context.Canceled) || errors.As(err, &ae) {
			t.Fatalf("%T: ended context: %+v, %v; want context.Canceled, no finding", store, res, err)
		}
	}
}

// TestStoreErrors: a trust-store fault is a plain error, not the peer's
// failure (DAV:405, the PAA parse; DAV:479-493, the revocation lookup).
func TestStoreErrors(t *testing.T) {
	t.Parallel()
	f := newFixture(t, defaultSpec(), defaultCD())
	f.ctx.Store = revokingStore{StaticStore: attestation.TestStore(), err: errors.New("lookup failed")}
	_, err := attestation.Validate(context.Background(), f.ctx, f.data)
	var ae *attestation.Error
	if err == nil || errors.As(err, &ae) {
		t.Fatalf("revocation lookup failure: %v", err)
	}
	f = newFixture(t, defaultSpec(), defaultCD())
	bad := roots(true, attestation.PAA{DER: secattestation.TestPAAFFF1Cert})
	f.ctx.Store = &corruptPAA{bad}
	if _, err := attestation.Validate(context.Background(), f.ctx, f.data); err == nil || errors.As(err, &ae) {
		t.Fatalf("corrupt PAA: %v", err)
	}
}

// corruptPAA returns a PAA whose DER does not parse.
type corruptPAA struct{ *attestation.StaticStore }

func (c *corruptPAA) PAA(_ context.Context, skid []byte) (attestation.PAA, bool) {
	p, ok := c.StaticStore.PAA(context.Background(), skid)
	p.DER = p.DER[:20]
	return p, ok
}

// outdatedStore has no root, and its last update failed.
type outdatedStore struct{ *attestation.StaticStore }

func (outdatedStore) PAA(context.Context, []byte) (attestation.PAA, bool) {
	return attestation.PAA{Outdated: errors.New("no route to the ledger")}, false
}

// TestUnknownRootNamesTheFailedUpdate: the refusal of a device whose root is
// unknown says so when the store may only lack it, through every composition of
// stores.
func TestUnknownRootNamesTheFailedUpdate(t *testing.T) {
	t.Parallel()
	trust, err := attestation.Trust(attestation.Production, &attestation.StaticStore{}, outdatedStore{&attestation.StaticStore{}}, attestation.TrustOptions{})
	if err != nil {
		t.Fatal(err)
	}
	f := newFixture(t, defaultSpec(), defaultCD())
	f.ctx.Store = trust
	_, err = attestation.Validate(t.Context(), f.ctx, f.data)
	var refused *attestation.Error
	if !errors.As(err, &refused) || refused.Check != attestation.PaaNotTrusted || !strings.Contains(refused.Message, "last update was not complete") || !strings.Contains(refused.Message, "no route to the ledger") {
		t.Fatalf("%v, want PaaNotTrusted that names the failed update", err)
	}
}
