// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package attestation

import (
	"context"
	"crypto/ecdsa"
	"fmt"
	"log/slog"
)

// TrustMode is which roots a controller's attestation check trusts. Its
// zero value names no mode: a mode left unset is refused ([Trust]), never
// read as one of the three.
type TrustMode int

// The trust modes.
const (
	// Development trusts the DCL snapshot and the embedded CSA test PAAs
	// ([TestStore]) — devices in development and production devices.
	Development TrustMode = iota + 1
	// Production trusts the DCL snapshot only, with the online ledger on
	// top when one is configured.
	Production
	// None checks no chain, as [Unchecked] does: every attestation carries the DclServiceUnavailable warning finding. Only
	// on an explicit choice.
	None
)

// String is the mode's flag value.
func (m TrustMode) String() string {
	switch m {
	case Development:
		return "development"
	case Production:
		return "production"
	case None:
		return "none"
	}
	return fmt.Sprintf("TrustMode(%d)", int(m))
}

// ParseTrustMode reads a [TrustMode.String] value.
func ParseTrustMode(s string) (TrustMode, error) {
	for _, m := range []TrustMode{Development, Production, None} {
		if s == m.String() {
			return m, nil
		}
	}
	return 0, fmt.Errorf("attestation: trust mode %q, want development, production or none", s)
}

// TrustOptions configures [Trust]; the zero value is the default of each.
type TrustOptions struct {
	// Logger is where the store tells of a root the host makes one of
	// production ([TrustStore.AddPAA]); nil is slog.Default.
	Logger *slog.Logger
}

// Trust is the trust store of mode: in Development the snapshot, the
// online store and the CSA test PAAs, in that order; in Production the
// snapshot and the online store; in None a store that checks no chain, as
// [Unchecked], whatever snapshot and online are. snapshot and online may be
// nil (an empty snapshot, no ledger). Revocation is the online store's and
// that of the sets the host installs: the snapshot holds trust anchors, never
// revocation data. So is the withdrawal of a root, also of one of the snapshot
// (dcl.CertificateOptions.Snapshot of controller/dcl). What a host adds to the store is [TrustStore]'s.
//
// A mode that is none of the three — the zero value, a value out of range
// — is an error and no store: an unset mode never becomes a store that
// trusts the test roots, nor one that checks nothing. Leaving test roots
// out unless asked for mirrors matter.js, whose acceptsTestCertificates is
// false unless an option sets it
// (packages/protocol/src/dcl/DclCertificateService.ts:510-512 at
// 2fc8945be); that an unknown mode is an error is this module's, as
// matter.js has booleans there.
func Trust(mode TrustMode, snapshot, online PAAStore, opts TrustOptions) (*TrustStore, error) {
	t := &TrustStore{mode: mode, logger: opts.Logger}
	for _, s := range []PAAStore{snapshot, online} {
		if s != nil {
			t.base = append(t.base, s)
		}
	}
	switch mode {
	case Development:
		t.tests = Layered{TestStore()}
		return t, nil
	case Production:
		return t, nil
	case None:
		return &TrustStore{mode: None, logger: opts.Logger}, nil
	}
	return nil, fmt.Errorf("attestation: %v, want development, production or none", mode)
}

// Unchecked is the trust store that checks no chain, the explicit form of
// matter.js's validator without a DclCertificateService: [Validate] skips
// the PAA, chain and revocation checks and reports the warning finding
// [DclServiceUnavailable]
// (packages/protocol/src/certificate/DeviceAttestationValidator.ts:359-366
// at 2fc8945be). A controller takes it where it refuses a nil store, so
// checking nothing is always a named choice.
// Inside a [Layered] it is a layer without roots.
func Unchecked() PAAStore { return unchecked{} }

// unchecked is [Unchecked]'s store: no root, no CD signer, no test
// certificates, no revocation information.
type unchecked struct{ NoRevocationCheck }

// PAA implements [PAAStore]: none.
func (unchecked) PAA(context.Context, []byte) (PAA, bool) { return PAA{}, false }

// AcceptsTestCertificates implements [PAAStore]: false.
func (unchecked) AcceptsTestCertificates() bool { return false }

// CDSigner implements [PAAStore]: none.
func (unchecked) CDSigner(context.Context, []byte) (*ecdsa.PublicKey, bool) { return nil, false }

// isUnchecked reports whether s is [Unchecked]'s store or a [TrustStore] in
// [None].
func isUnchecked(s PAAStore) bool {
	switch s := s.(type) {
	case unchecked:
		return true
	case *TrustStore:
		return s.mode == None
	}
	return false
}

// Layered is a [PAAStore] over several: a root or CD signer is the first
// layer's that has it, but a root one layer holds as withdrawn is withdrawn
// ([PAA].WithdrawnAt), and a root none has is missing with the first
// [PAA].Outdated; test certificates are accepted when a layer
// accepts them. Every layer is asked about a revocation — one without
// revocation information (a snapshot, a static store: [NoRevocationCheck])
// answers "not revoked", so a root found in it is still checked against
// the online store's CRLs.
type Layered []PAAStore

var _ PAAStore = Layered(nil)

// PAA implements [PAAStore].
func (l Layered) PAA(ctx context.Context, skid []byte) (PAA, bool) {
	var first PAA
	found := false
	var outdated error
	for _, s := range l {
		p, ok := s.PAA(ctx, skid)
		if ok && p.withdrawn() {
			return p, true
		}
		if ok && !found {
			first, found = p, true
		}
		if !ok && outdated == nil {
			outdated = p.Outdated
		}
	}
	if !found {
		return PAA{Outdated: outdated}, false
	}
	return first, true
}

// AcceptsTestCertificates implements [PAAStore].
func (l Layered) AcceptsTestCertificates() bool {
	for _, s := range l {
		if s.AcceptsTestCertificates() {
			return true
		}
	}
	return false
}

// CDSigner implements [PAAStore].
func (l Layered) CDSigner(ctx context.Context, skid []byte) (*ecdsa.PublicKey, bool) {
	for _, s := range l {
		if k, ok := s.CDSigner(ctx, skid); ok {
			return k, true
		}
	}
	return nil, false
}

// IsRevoked implements [PAAStore]: every layer is asked — a nested
// Layered included. The certificate is revoked when any layer says so;
// otherwise a lookup that failed in any layer is the answer (the first
// such error), so a composition never turns a failed revocation check
// into "not revoked"; an ended ctx is an error as well. Without a layer
// that checks, nothing is revoked.
func (l Layered) IsRevoked(ctx context.Context, akid, serial, issuer []byte) (bool, error) {
	firstErr := ctx.Err()
	for _, s := range l {
		revoked, err := s.IsRevoked(ctx, akid, serial, issuer)
		if revoked {
			return true, nil
		}
		if err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return false, firstErr
}
