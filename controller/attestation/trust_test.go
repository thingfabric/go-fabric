// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package attestation_test

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/controller/attestation"
	secattestation "thingfabric.dev/go-fabric/secure/attestation"
)

// onlineStore is a PAAStore with revocations, recording each question.
type onlineStore struct {
	attestation.StaticStore
	asked   [][]byte
	revoked bool
}

func (o *onlineStore) IsRevoked(_ context.Context, akid, _, _ []byte) (bool, error) {
	o.asked = append(o.asked, akid)
	return o.revoked, nil
}

func TestTrustModes(t *testing.T) {
	snap := &attestation.StaticStore{PAAs: []attestation.PAA{{DER: secattestation.TestPAAFFF1Cert, Production: true}}}
	online := &onlineStore{revoked: true}

	// None is the Unchecked store, whatever the snapshot and the online
	// store hold: no root, no test certificates.
	none, err := attestation.Trust(attestation.None, snap, online)
	if err != nil || none != attestation.Unchecked() {
		t.Fatalf("Trust(None) = %v, %v; want Unchecked", none, err)
	}
	if _, ok := none.PAA(context.Background(), secattestation.TestPAAFFF1SKID); ok || none.AcceptsTestCertificates() {
		t.Fatal("None trusts a root")
	}
	prod := mustTrust(t, attestation.Production, snap, online)
	if p, ok := prod.PAA(context.Background(), secattestation.TestPAAFFF1SKID); !ok || !p.Production {
		t.Fatal("Production misses the snapshot's root")
	}
	if _, ok := prod.PAA(context.Background(), secattestation.TestPAANoVIDSKID); ok || prod.AcceptsTestCertificates() {
		t.Fatal("Production trusts the test roots")
	}
	dev := mustTrust(t, attestation.Development, snap, nil)
	if _, ok := dev.PAA(context.Background(), secattestation.TestPAANoVIDSKID); !ok || !dev.AcceptsTestCertificates() {
		t.Fatal("Development misses the test roots")
	}
	// The test CD signer is built in and trusted while test certificates
	// are (CdSigners.ts:76-83 at effbe2151), so no store lists it.
	if s, ok := attestation.KnownCDSigner(secattestation.TestCMSSignerSKID); !ok || !s.IsTestSigner {
		t.Fatal("the test CD signer is not built in")
	}
	if _, ok := dev.CDSigner(context.Background(), secattestation.TestCMSSignerSKID); ok {
		t.Fatal("Development lists the built-in test CD signer")
	}

	// The snapshot holds the root, yet the revocation question goes to
	// the online store: the snapshot never short-circuits the CRL path.
	revoked, err := prod.IsRevoked(context.Background(), secattestation.TestPAAFFF1SKID, []byte{1}, []byte("DN"))
	if err != nil || !revoked || len(online.asked) != 1 || !bytes.Equal(online.asked[0], secattestation.TestPAAFFF1SKID) {
		t.Fatalf("revocation: %v %v %d", revoked, err, len(online.asked))
	}
	// Without an online store nothing is revoked (no CRL is known offline).
	if revoked, err := mustTrust(t, attestation.Production, snap, nil).IsRevoked(context.Background(), []byte{1}, []byte{1}, nil); revoked || err != nil {
		t.Fatalf("offline revocation: %v %v", revoked, err)
	}

	for _, m := range []attestation.TrustMode{attestation.Development, attestation.Production, attestation.None} {
		if got, err := attestation.ParseTrustMode(m.String()); err != nil || got != m {
			t.Fatalf("%v: %v %v", m, got, err)
		}
	}
	if _, err := attestation.ParseTrustMode("off"); err == nil {
		t.Fatal("an unknown mode parsed")
	}
	if attestation.TrustMode(9).String() == "" {
		t.Fatal("no name for an unknown mode")
	}
}

// TestTrustRefusesAnUnsetOrUnknownMode (K10, review findings 5 and 145):
// the zero TrustMode and a value out of range are an error and no store —
// never the test roots, never the Unchecked store — and ParseTrustMode
// names no zero mode.
func TestTrustRefusesAnUnsetOrUnknownMode(t *testing.T) {
	t.Parallel()
	snap := &attestation.StaticStore{PAAs: []attestation.PAA{{DER: secattestation.TestPAAFFF1Cert, Production: true}}}
	var unset attestation.TrustMode
	for _, mode := range []attestation.TrustMode{unset, attestation.TrustMode(99), attestation.TrustMode(-1)} {
		if store, err := attestation.Trust(mode, snap, nil); err == nil || store != nil {
			t.Fatalf("Trust(%v) = %v, %v; want an error and no store", mode, store, err)
		}
	}
	for _, m := range []attestation.TrustMode{attestation.Development, attestation.Production, attestation.None} {
		if m == unset {
			t.Fatalf("%v is the zero TrustMode", m)
		}
	}
	if m, err := attestation.ParseTrustMode(""); err == nil {
		t.Fatalf("ParseTrustMode(\"\") = %v, want an error", m)
	}
}

// mustTrust is attestation.Trust of a valid mode.
func mustTrust(t *testing.T, mode attestation.TrustMode, snapshot, online attestation.PAAStore) attestation.PAAStore {
	t.Helper()
	s, err := attestation.Trust(mode, snapshot, online)
	if err != nil {
		t.Fatalf("Trust(%v): %v", mode, err)
	}
	return s
}

// errRevoker is a layer whose revocation lookup fails.
type errRevoker struct{ attestation.StaticStore }

func (*errRevoker) IsRevoked(_ context.Context, _, _, _ []byte) (bool, error) {
	return false, errLookup
}

var errLookup = errors.New("lookup failed")

// TestLayeredRevocationAsksEveryLayer holds R2-C2-sec-1802: a Layered asks
// every layer — a nested Layered without a revoker,
// a snapshot that is itself Layered, a second revoker behind a first that
// says "not revoked" — and a failed lookup in any layer is the answer.
func TestLayeredRevocationAsksEveryLayer(t *testing.T) {
	snap := &attestation.StaticStore{}
	cases := []struct {
		name  string
		store func(online *onlineStore) attestation.PAAStore
	}{
		{"flat", func(o *onlineStore) attestation.PAAStore { return attestation.Layered{snap, o} }},
		{"nested", func(o *onlineStore) attestation.PAAStore {
			return attestation.Layered{attestation.Layered{snap}, o}
		}},
		{"layered snapshot via Trust", func(o *onlineStore) attestation.PAAStore {
			return mustTrust(t, attestation.Production, attestation.Layered{snap}, o)
		}},
		{"second revoker", func(o *onlineStore) attestation.PAAStore {
			return attestation.Layered{&onlineStore{}, o}
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			online := &onlineStore{revoked: true}
			revoked, err := c.store(online).IsRevoked(context.Background(), []byte{7}, []byte{1}, []byte("DN"))
			if err != nil || !revoked || len(online.asked) != 1 {
				t.Fatalf("IsRevoked = %v, %v (online asked %d), want true, nil (asked 1)", revoked, err, len(online.asked))
			}
		})
	}
	// An ended context is never "not revoked": not from a layer that
	// checks nothing, not from a composition of such layers (E7).
	t.Run("ended context", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		for _, s := range []attestation.PAAStore{snap, attestation.Layered{snap, attestation.Layered{snap}}} {
			if revoked, err := s.IsRevoked(ctx, []byte{7}, []byte{1}, []byte("DN")); !errors.Is(err, context.Canceled) {
				t.Fatalf("%T: IsRevoked = %v, %v, want context.Canceled", s, revoked, err)
			}
		}
	})
	t.Run("error in a later layer", func(t *testing.T) {
		l := attestation.Layered{&onlineStore{}, &errRevoker{}}
		if revoked, err := l.IsRevoked(context.Background(), []byte{7}, []byte{1}, []byte("DN")); !errors.Is(err, errLookup) {
			t.Fatalf("IsRevoked = %v, %v, want errLookup", revoked, err)
		}
	})
}
