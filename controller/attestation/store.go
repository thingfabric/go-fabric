// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package attestation

import (
	"context"
	"crypto/ecdsa"
	"crypto/x509"
	"errors"
	"fmt"
	"maps"
	"time"

	secattestation "thingfabric.dev/go-fabric/secure/attestation"
)

// PAA is one trusted Product Attestation Authority — what matter.js's
// DclCertificateService keeps of a root certificate: its DER, whether it
// is a production root, and when it was fetched.
type PAA struct {
	// DER is the X.509 certificate.
	DER []byte
	// Production is false for a test or development root.
	Production bool
	// FetchedAt is when the store obtained the root; the zero time is
	// unknown and skips the PaaTrustStoreTimeMismatch check
	// (DeviceAttestationValidator.ts:388-401 at 2fc8945be).
	FetchedAt time.Time
	// WithdrawnAt is when the store learned that the ledger lists the root no
	// more; the zero time is a root that counts. A withdrawn root is no trust
	// anchor: [Validate] refuses a chain that ends in it, and a store that is
	// a composition ([Layered], [TrustStore]) does not answer with the same
	// root of another layer. matter.js keeps trusting it
	// (BD-Matter-Controller-DclWithdrawnRoots).
	WithdrawnAt time.Time
	// Outdated belongs to the answer of a store that has no such root: why the
	// store may not know a root its source lists, such as the error of its last
	// update. nil is a store that is up to date, or that has no source it asks.
	// [Validate] names it in the refusal, so that a ledger nobody reached is not
	// taken for a device without a trusted root.
	Outdated error
}

func (p *PAA) withdrawn() bool { return !p.WithdrawnAt.IsZero() }

// PAAStore is the trust store [Validate] consults — the part of matter.js
// DclCertificateService the validator uses (DeviceAttestationValidator.ts:367-530
// at effbe2151): getCertificate / getCertificateAsDer by subject key
// identifier with test certificates considered, acceptsTestCertificates,
// lookupCdSigner, isRevoked. A lookup takes the validation's context: a
// Commission that is canceled ends the lookups it started.
type PAAStore interface {
	// PAA returns the root whose subject key identifier is skid; false
	// when the store has none or the lookup ended with ctx, the [PAA] then
	// empty but for Outdated.
	PAA(ctx context.Context, skid []byte) (PAA, bool)
	// AcceptsTestCertificates reports whether a test root is trusted as
	// one; when false a test root is an error finding
	// (DeviceAttestationValidator.ts:378-386 at 2fc8945be).
	AcceptsTestCertificates() bool
	// CDSigner returns the public key of the Certification Declaration
	// signer whose subject key identifier is skid. [Validate] asks only
	// for a signer that is not built in ([KnownCDSigner]); the answer is
	// trusted as a CSA-issued signer: a ledger-backed store answers only
	// with a certificate [VerifyCDSignerCertificate] accepts
	// (DclCertificateService.lookupCdSigner, dcl/DclCertificateService.ts:
	// 1014-1083 at 2fc8945be), never with a PAA or PAI key; a [StaticStore]
	// answers with the keys its caller vouches for.
	CDSigner(ctx context.Context, skid []byte) (*ecdsa.PublicKey, bool)
	// IsRevoked reports whether a certificate is revoked: the one with
	// serial, the content of its DER INTEGER, that the authority with the
	// key identifier akid issued under the name issuer, the DER of its
	// Name; a nil issuer asks for every name, one that is no Name for none. [Validate] asks about the
	// DAC and the PAI (DeviceAttestationValidator.ts:477-498 at
	// effbe2151). A lookup that ctx ended is an error, never "not
	// revoked"; a store that checks no revocation embeds
	// [NoRevocationCheck], which says so.
	IsRevoked(ctx context.Context, akid, serial, issuer []byte) (bool, error)
}

// NoRevocationCheck is the revocation part of a [PAAStore] that holds no
// revocation information — a fixed set of roots, a snapshot. Embedded, it
// answers every IsRevoked with "not revoked": the store checks nothing,
// and the embedding states it. Composed with a store that does check
// ([Layered]), it leaves the answer to that one. An ended ctx is still
// its error.
type NoRevocationCheck struct{}

// IsRevoked implements [PAAStore]: not revoked, unchecked — or ctx's
// error when ctx has ended.
func (NoRevocationCheck) IsRevoked(ctx context.Context, _, _, _ []byte) (bool, error) {
	return false, ctx.Err()
}

// StaticStore is a [PAAStore] over a fixed set of roots and CD signers
// ([NewStaticStore]); the zero value holds none. It holds no revocation
// information ([NoRevocationCheck]). It does not change and is safe for
// concurrent use.
type StaticStore struct {
	NoRevocationCheck
	roots      map[KeyID]PAA
	signers    map[KeyID]*ecdsa.PublicKey
	acceptTest bool
}

// NewStaticStore is the store of roots and signers. A root that does not
// parse, or has no subject key identifier to find it by, is an error; of two
// roots with one key identifier the first counts. signers are the public keys
// of the Certification Declaration signers by key identifier: unlike a ledger's
// answer they are not checked against the CSA CD root, so the caller vouches
// that each is one. acceptTest trusts the roots that are not production roots
// as well.
func NewStaticStore(roots []PAA, signers map[KeyID]*ecdsa.PublicKey, acceptTest bool) (*StaticStore, error) {
	s := &StaticStore{roots: make(map[KeyID]PAA, len(roots)), signers: maps.Clone(signers), acceptTest: acceptTest}
	for i, root := range roots {
		c, err := x509.ParseCertificate(root.DER)
		if err != nil {
			return nil, fmt.Errorf("attestation: root %d: %w", i, err)
		}
		if len(c.SubjectKeyId) == 0 {
			return nil, fmt.Errorf("attestation: root %d has no subject key identifier", i)
		}
		id := KeyIDOf(c.SubjectKeyId)
		if _, has := s.roots[id]; !has {
			s.roots[id] = root
		}
	}
	for id, key := range signers {
		if id == "" {
			return nil, errors.New("attestation: a CD signer has no key identifier")
		}
		if key == nil {
			return nil, fmt.Errorf("attestation: CD signer %s has no key", id)
		}
	}
	return s, nil
}

// PAA implements [PAAStore].
func (s *StaticStore) PAA(_ context.Context, skid []byte) (PAA, bool) {
	p, ok := s.roots[KeyIDOf(skid)]
	return p, ok
}

// AcceptsTestCertificates implements [PAAStore].
func (s *StaticStore) AcceptsTestCertificates() bool { return s.acceptTest }

// CDSigner implements [PAAStore].
func (s *StaticStore) CDSigner(_ context.Context, skid []byte) (*ecdsa.PublicKey, bool) {
	k, ok := s.signers[KeyIDOf(skid)]
	return k, ok
}

// TestStore is the CSA test trust store: the two test PAAs of
// secure/attestation (the roots the reference node's chain and
// chip-tool's test chains end in) as test roots, and test certificates
// accepted, which also trusts the Matter test CD signer — built in
// like the CSA CD signing keys ([KnownCDSigner]), so the store lists no CD
// signer.
func TestStore() *StaticStore {
	return &StaticStore{
		roots: map[KeyID]PAA{
			KeyIDOf(secattestation.TestPAAFFF1SKID):  {DER: secattestation.TestPAAFFF1Cert},
			KeyIDOf(secattestation.TestPAANoVIDSKID): {DER: secattestation.TestPAANoVIDCert},
		},
		acceptTest: true,
	}
}
