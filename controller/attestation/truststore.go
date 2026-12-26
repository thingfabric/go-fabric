// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package attestation

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"errors"
	"fmt"
	"log/slog"
	"sync"

	"thingfabric.dev/go-fabric/internal/attestcert"
	"thingfabric.dev/go-fabric/internal/revocation"
)

// TrustStore is the trust store of a [TrustMode] ([Trust]) and what the host
// adds to it: revocations ([TrustStore.InstallRevocationSet]) and Product
// Attestation Authorities ([TrustStore.AddPAA]). Both are possible before a
// controller uses the store and while one does; the next attestation check
// sees them. They live in memory: a host adds them again at each start.
//
// A root is the first one found in the snapshot, the online store, the host's
// additions and, in [Development], the CSA test PAAs. An addition therefore
// never takes the place of a root of the snapshot or the ledger, nor does it
// change whether the store accepts test certificates, which the mode and the
// online store decide.
//
// It is safe for concurrent use. The zero value trusts no root.
type TrustStore struct {
	mode TrustMode
	// base are the snapshot and the online store, tests the CSA test PAAs of
	// Development.
	base, tests Layered
	revoked     revocation.Installed

	mu   sync.RWMutex
	host map[KeyID]PAA // guarded by mu
}

var _ PAAStore = (*TrustStore)(nil)

// ErrUnchecked is the answer of a [TrustStore] in [None] to what a host adds:
// nothing would be checked against it.
var ErrUnchecked = errors.New("attestation: the trust store checks no chain")

// ErrInvalidRevocationSet wraps every refusal of a set
// [TrustStore.InstallRevocationSet] cannot read.
var ErrInvalidRevocationSet = revocation.ErrInvalidSet

// RevocationSetReport says what [TrustStore.InstallRevocationSet] did with a
// set.
type RevocationSetReport struct {
	// Entries is how many entries the set has, one per authority and issuer
	// name.
	Entries int
	// Serials is how many serial numbers they state.
	Serials int
	// Added is how many of those no set installed before had for the same
	// authority and issuer name.
	Added int
}

// InstallRevocationSet installs the revocation set data states, the JSON
// connectedhomeip's credentials/generate_revocation_set.py writes: a device
// whose Device Attestation Certificate or Product Attestation Intermediate it
// lists is refused, with or without an online store. A set is believed as it
// stands, as nothing in it is signed, but it can only add revocations: no set
// takes back what an earlier one or a certificate revocation list says.
//
// All of the set is installed or, with an error that wraps
// [ErrInvalidRevocationSet] and names the entry, none of it. In [None] the
// error is [ErrUnchecked].
//
// Mirrors matter.js packages/protocol/src/dcl/DclCertificateService.ts:
// 725-758 (installRevocations) and :2190-2217 (parseRevocationSet) at
// 2fc8945be.
func (t *TrustStore) InstallRevocationSet(data []byte) (RevocationSetReport, error) {
	if t.mode == None {
		return RevocationSetReport{}, ErrUnchecked
	}
	set, err := revocation.ParseSet(data)
	if err != nil {
		return RevocationSetReport{}, err
	}
	report, err := t.revoked.Install(set)
	return RevocationSetReport(report), err
}

// PAAOutcome is what [TrustStore.AddPAA] did with a certificate.
type PAAOutcome uint8

// The outcomes of AddPAA.
const (
	// PAAAdded is a root the store did not know.
	PAAAdded PAAOutcome = iota + 1
	// PAAUpgraded is a test root, of the host or a CSA test PAA, that is a
	// production root now.
	PAAUpgraded
	// PAAKnown is a root the store has already; nothing changed.
	PAAKnown
)

// String names the outcome.
func (o PAAOutcome) String() string {
	switch o {
	case PAAAdded:
		return "added"
	case PAAUpgraded:
		return "upgraded"
	case PAAKnown:
		return "known"
	}
	return fmt.Sprintf("PAAOutcome(%d)", uint8(o))
}

// AddPAA trusts the Product Attestation Authority certificate der, an X.509
// certificate in DER, as the root of attestation chains.
//
// With production false it is a root for tests: trusted in [Development], the
// error finding [TrustedAsTestCertificate] in [Production]. With production
// true it is trusted in both. The caller vouches for it: every device the
// authority attests is genuine to this store, as one of a CSA-listed vendor
// is. Each root that becomes one of production is logged as a warning on
// slog.Default.
//
// A certificate with the key identifier of a root of the snapshot or the
// online store is [PAAKnown] and left to them, whatever production says; the
// online store may ask the ledger for it. A test root added again as one of
// production is [PAAUpgraded]. Nothing makes a production root a test root.
//
// A certificate [Validate] could not use as a root is an error, and nothing
// is added; so is a ctx that ends before the store is asked. In [None] the
// error is [ErrUnchecked].
//
// Mirrors matter.js packages/protocol/src/dcl/DclCertificateService.ts:
// 947-973 at 2fc8945be (addCertificate) for a "PAA" and, for the upgrade,
// matterjs-server packages/matter-server/src/certificates.ts:109-120 at
// 0bd06f22 (storePaa). BD-Matter-Attestation-HostPAAInMemory.
func (t *TrustStore) AddPAA(ctx context.Context, der []byte, production bool) (PAAOutcome, error) {
	if t.mode == None {
		return 0, ErrUnchecked
	}
	// The reading Validate has of a root, not that of the DCL trust store
	// (internal/dclcert), which takes an issuer Validate refuses.
	cert, err := attestcert.Parse(der, attestcert.KindPAA, false)
	if err != nil {
		return 0, fmt.Errorf("attestation: PAA certificate: %w", err)
	}
	if isCSACDRoot(cert.X509) {
		return 0, errors.New("attestation: PAA certificate: it is the root of the CD signers, which issues no PAI")
	}
	skid := cert.X509.SubjectKeyId
	if len(skid) == 0 {
		return 0, errors.New("attestation: PAA certificate: its subject key identifier is empty")
	}
	root := PAA{DER: bytes.Clone(der), Production: production}
	_, known := t.base.PAA(ctx, skid)
	if err := ctx.Err(); err != nil {
		return 0, fmt.Errorf("attestation: PAA lookup: %w", err)
	}
	if known {
		return PAAKnown, nil
	}
	outcome := t.addHostRoot(KeyIDOf(skid), skid, root)
	if production && outcome != PAAKnown {
		slog.Default().WarnContext(ctx, "attestation.paa.production",
			slog.String("skid", KeyIDOf(skid).String()), slog.String("subject", cert.X509.Subject.String()),
			slog.String("message", "The host trusts this PAA as one of production; every device it attests is genuine to this controller"))
	}
	return outcome, nil
}

// addHostRoot puts root among the host's unless the store has the key
// identifier as good.
func (t *TrustStore) addHostRoot(id KeyID, skid []byte, root PAA) PAAOutcome {
	t.mu.Lock()
	defer t.mu.Unlock()
	have, ok := t.host[id]
	if !ok {
		// The CSA test PAAs are a fixed set, no lookup that a context ends.
		have, ok = t.tests.PAA(context.Background(), skid)
	}
	if ok && (have.Production || !root.Production) {
		return PAAKnown
	}
	if t.host == nil {
		t.host = map[KeyID]PAA{}
	}
	t.host[id] = root
	if ok {
		return PAAUpgraded
	}
	return PAAAdded
}

// PAA implements [PAAStore].
func (t *TrustStore) PAA(ctx context.Context, skid []byte) (PAA, bool) {
	if p, ok := t.base.PAA(ctx, skid); ok {
		return p, true
	}
	t.mu.RLock()
	p, ok := t.host[KeyIDOf(skid)]
	t.mu.RUnlock()
	if ok {
		return p, true
	}
	return t.tests.PAA(ctx, skid)
}

// AcceptsTestCertificates implements [PAAStore]: the CSA test PAAs of
// [Development] or an online store that accepts them; never what a host added.
func (t *TrustStore) AcceptsTestCertificates() bool {
	return t.base.AcceptsTestCertificates() || t.tests.AcceptsTestCertificates()
}

// CDSigner implements [PAAStore].
func (t *TrustStore) CDSigner(ctx context.Context, skid []byte) (*ecdsa.PublicKey, bool) {
	if k, ok := t.base.CDSigner(ctx, skid); ok {
		return k, true
	}
	return t.tests.CDSigner(ctx, skid)
}

// IsRevoked implements [PAAStore]: revoked when an installed set or a layer
// says so ([Layered.IsRevoked]). The installed sets answer first, so a lookup
// that fails hides none of them, as matter.js asks them before its ledger
// (matchRevocation, packages/protocol/src/dcl/DclCertificateService.ts:807-813
// at 2fc8945be).
func (t *TrustStore) IsRevoked(ctx context.Context, akid, serial, issuer []byte) (bool, error) {
	if t.revoked.Lists(akid, serial, issuer) {
		return true, nil
	}
	return t.base.IsRevoked(ctx, akid, serial, issuer)
}
