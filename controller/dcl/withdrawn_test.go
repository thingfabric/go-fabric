// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package dcl

import (
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"testing"

	"thingfabric.dev/go-fabric/controller/attestation"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/dcl"
)

const rootListPath = "/dcl/pki/root-certificates"

// listRoots makes certs the ledger's list of approved roots; the record of each
// root stays as it was published.
func (f *fakeDCL) listRoots(certs ...testCert) {
	refs := make([]map[string]any, 0, len(certs))
	for _, c := range certs {
		refs = append(refs, map[string]any{"subject": base64.StdEncoding.EncodeToString(c.cert.RawSubject), "subjectKeyId": colonHex(c.skid())})
	}
	f.json(rootListPath, 200, map[string]any{"approvedRootCertificates": map[string]any{"certs": refs, "schemaVersion": 0}})
}

func mintRoots(t *testing.T, n int) []testCert {
	t.Helper()
	out := make([]testCert, n)
	for i := range out {
		out[i] = mint(t, certSpec{cn: fmt.Sprintf("PAA %d", i), vid: new(datatype.VendorID(0xFFF1)), ca: true, noAKID: true}, nil)
	}
	return out
}

// snapshotOf is a LedgerSnapshot, and the store of its roots.
type snapshotOf struct {
	*attestation.StaticStore
	ledger string
	roots  map[attestation.KeyID]attestation.PAA
}

func (s snapshotOf) Roots() (ledger string, roots map[attestation.KeyID]attestation.PAA) {
	return s.ledger, s.roots
}

func newSnapshotOf(t *testing.T, ledger string, certs ...testCert) snapshotOf {
	t.Helper()
	roots, list := map[attestation.KeyID]attestation.PAA{}, make([]attestation.PAA, 0, len(certs))
	for _, c := range certs {
		p := attestation.PAA{DER: c.der, Production: true}
		roots[attestation.KeyIDOf(c.skid())] = p
		list = append(list, p)
	}
	static, err := attestation.NewStaticStore(list, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	return snapshotOf{static, ledger, roots}
}

// trusts reports whether store has the root of c and counts it.
func trusts(t *testing.T, store attestation.PAAStore, c testCert) bool {
	t.Helper()
	p, ok := store.PAA(t.Context(), c.skid())
	return ok && p.WithdrawnAt.IsZero()
}

func update(t *testing.T, s *CertificateStore) {
	t.Helper()
	if err := s.Update(t.Context(), false); err != nil {
		t.Fatal(err)
	}
}

// TestUnlistedRootIsWithdrawn: a root the production ledger lists no more is
// kept and refused, after a restart without the ledger too; listed again it
// counts again.
func TestUnlistedRootIsWithdrawn(t *testing.T) {
	t.Parallel()
	f, log := newFakeDCL(t), &logRecorder{}
	roots := mintRoots(t, 2)
	for _, c := range roots {
		f.addRoot(c)
	}
	s := openStore(t, CertificateOptions{Client: f.client(), Clock: newManualClock(), UpdateInterval: -1, Logger: slog.New(log)})
	if !trusts(t, s, roots[0]) || !trusts(t, s, roots[1]) {
		t.Fatal("the listed roots are not trusted")
	}
	f.listRoots(roots[1])
	update(t, s)
	check := func(s *CertificateStore) {
		t.Helper()
		if trusts(t, s, roots[0]) || !trusts(t, s, roots[1]) {
			t.Fatal("want the first root refused and the second trusted")
		}
		if p, ok := s.PAA(t.Context(), roots[0].skid()); !ok || p.WithdrawnAt.IsZero() {
			t.Fatalf("the withdrawn root is answered as %v, %v; want it with the time of the withdrawal", p.WithdrawnAt, ok)
		}
		if len(s.Certificates()) != 2 {
			t.Fatalf("%d certificates kept, want 2", len(s.Certificates()))
		}
		if _, ok := s.Certificate(roots[0].skidHex(), GetCertificateOptions{}); ok {
			t.Fatal("Certificate answers with the withdrawn root")
		}
		if _, err := s.CertificateDER(t.Context(), roots[0].skidHex(), GetCertificateOptions{}); !errors.Is(err, ErrCertificateNotFound) {
			t.Fatalf("CertificateDER of the withdrawn root: %v", err)
		}
	}
	check(s)
	if n := len(log.named("dcl.certificates.withdrawn")); n != 1 {
		t.Fatalf("%d log lines for the withdrawal, want 1", n)
	}
	// The next update finds nothing new.
	update(t, s)
	check(s)
	if n := len(log.named("dcl.certificates.withdrawn")); n != 1 {
		t.Fatalf("%d log lines after another update, want 1", n)
	}
	check(openStore(t, CertificateOptions{Store: storeOf(t, s)}))

	f.listRoots(roots...)
	update(t, s)
	if !trusts(t, s, roots[0]) {
		t.Fatal("the root listed again does not count")
	}
	if !trusts(t, openStore(t, CertificateOptions{Store: storeOf(t, s)}), roots[0]) {
		t.Fatal("the root listed again does not count after a restart")
	}
}

// TestGetOrFetchFindsARelistedRoot: the ledger's list is asked for a withdrawn
// root, and one it lists again counts before the next update.
func TestGetOrFetchFindsARelistedRoot(t *testing.T) {
	t.Parallel()
	f := newFakeDCL(t)
	roots := mintRoots(t, 2)
	for _, c := range roots {
		f.addRoot(c)
	}
	s := openStore(t, CertificateOptions{Client: f.client(), Clock: newManualClock(), UpdateInterval: -1})
	f.listRoots(roots[1])
	update(t, s)
	if _, err := s.GetOrFetchCertificate(t.Context(), roots[0].skidHex(), GetOrFetchCertificateOptions{}); !errors.Is(err, ErrCertificateNotFound) {
		t.Fatalf("a withdrawn root: %v, want ErrCertificateNotFound", err)
	}
	f.listRoots(roots...)
	if _, err := s.GetOrFetchCertificate(t.Context(), roots[0].skidHex(), GetOrFetchCertificateOptions{}); err != nil || !trusts(t, s, roots[0]) {
		t.Fatalf("a root listed again: %v", err)
	}
}

// TestUnusableListingWithdrawsNothing: only a listing that arrived whole and
// names roots says that one is missing.
func TestUnusableListingWithdrawsNothing(t *testing.T) {
	t.Parallel()
	cutList := make([]map[string]any, maxRootsPerUpdate+1)
	for i := range cutList {
		cutList[i] = map[string]any{"subject": "x", "subjectKeyId": fmt.Sprintf("%08X", i)}
	}
	list := func(certs any) map[string]any {
		return map[string]any{"approvedRootCertificates": map[string]any{"certs": certs, "schemaVersion": 0}}
	}
	for _, tc := range []struct {
		name   string
		status int
		body   any
	}{
		{"an error", 500, map[string]any{"code": 13, "message": "internal", "details": []any{}}},
		{"no roots", 200, list([]any{})},
		{"no key identifiers", 200, list([]any{map[string]any{"subject": "x"}})},
		{"more roots than an update takes", 200, list(cutList)},
		{"another schema", 200, map[string]any{"approvedRootCertificates": map[string]any{"certs": []any{}, "schemaVersion": 1}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFakeDCL(t)
			root := mintRoots(t, 1)[0]
			f.addRoot(root)
			s := openStore(t, CertificateOptions{
				Client: f.client(), Clock: newManualClock(), UpdateInterval: -1, Snapshot: newSnapshotOf(t, f.srv.URL, root),
			})
			f.json(rootListPath, tc.status, tc.body)
			_ = s.Update(t.Context(), false)
			if !trusts(t, s, root) {
				t.Fatal("the root is withdrawn")
			}
		})
	}
}

// TestHostRootsAreNotWithdrawn: the production ledger's listing says nothing
// about a root the host added, also one the ledger listed for a while, nor about
// a test root or one an earlier store does not know the source of. One the host
// adds after the withdrawal is the host's.
func TestHostRootsAreNotWithdrawn(t *testing.T) {
	t.Parallel()
	f := newFakeDCL(t)
	roots := mintRoots(t, 5)
	listed, host, hostListed, test, readded := roots[0], roots[1], roots[2], roots[3], roots[4]
	f.addRoot(listed)
	f.addRoot(readded)
	s := openStore(t, CertificateOptions{Client: f.client(), Clock: newManualClock(), UpdateInterval: -1})
	add := func(c testCert, production bool) {
		t.Helper()
		if added, err := s.AddCertificate(t.Context(), c.der, KindPAA, production); err != nil || !added {
			t.Fatalf("AddCertificate: %v, %v", added, err)
		}
	}
	add(host, true)
	add(hostListed, true)
	add(test, false)
	f.addRoot(hostListed)
	update(t, s) // The ledger's record replaces the host's bytes.
	if e, _ := s.lookup(hostListed.skidHex()); !e.ProductionLedger {
		t.Fatal("the listed root was not fetched")
	}
	f.listRoots(listed)
	update(t, s)
	if !trusts(t, s, host) || !trusts(t, s, hostListed) || !trusts(t, s, test) {
		t.Error("a root the host added is withdrawn")
	}
	if trusts(t, s, readded) {
		t.Fatal("the ledger's own root is not withdrawn")
	}
	if added, _ := s.AddCertificate(t.Context(), readded.der, KindPAA, false); added || trusts(t, s, readded) {
		t.Error("a withdrawn production root became one for tests")
	}
	add(readded, true)
	update(t, s)
	if !trusts(t, s, readded) {
		t.Error("the withdrawn root the host added is refused")
	}

	unmarked := &dcl.MemoryStore{}
	_ = unmarked.Save(t.Context(), fmt.Appendf(nil, `{"certificates":[{"subjectKeyId":%q,"isProduction":true,"kind":"PAA","isRoot":true,"der":%q}]}`,
		host.skidHex(), base64.StdEncoding.EncodeToString(host.der)))
	if old := openStore(t, CertificateOptions{Client: f.client(), Clock: newManualClock(), Store: unmarked}); !trusts(t, old, host) {
		t.Error("a root of an earlier store whose source is unknown is withdrawn")
	}
}

// TestSnapshotRootIsWithdrawn: a root of the snapshot the ledger lists no more
// is refused in the composed trust store, although the online store never
// fetched it; a listing of another ledger says nothing about it.
func TestSnapshotRootIsWithdrawn(t *testing.T) {
	t.Parallel()
	roots := mintRoots(t, 2)
	for _, tc := range []struct {
		name   string
		ledger func(asked string) string
		want   bool
	}{
		{"of the ledger asked", func(asked string) string { return asked + "/" }, false},
		{"of another ledger", func(string) string { return dcl.ProductionURL }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFakeDCL(t)
			f.addRoot(roots[1])
			snap := newSnapshotOf(t, tc.ledger(f.srv.URL), roots...)
			s := openStore(t, CertificateOptions{Client: f.client(), Clock: newManualClock(), UpdateInterval: -1, Snapshot: snap})
			trust, err := attestation.Trust(attestation.Production, snap, s, attestation.TrustOptions{Logger: slog.New(&logRecorder{})})
			if err != nil {
				t.Fatal(err)
			}
			if got := trusts(t, trust, roots[0]); got != tc.want {
				t.Fatalf("the unlisted root is trusted: %v, want %v", got, tc.want)
			}
			if !trusts(t, trust, roots[1]) {
				t.Fatal("the listed root is refused")
			}
			if outcome, err := trust.AddPAA(t.Context(), roots[0].der, true); err != nil || !trusts(t, trust, roots[0]) {
				t.Fatalf("the root the host vouches for: %v, %v", outcome, err)
			}
			f.addRoot(roots[0])
			update(t, s)
			if !trusts(t, s, roots[0]) {
				t.Fatal("the root listed again is refused")
			}
		})
	}
}

// TestListingThatLacksManyRootsWithdrawsNone: of many known roots a listing may
// lack a quarter; one that lacks more is taken for incomplete.
func TestListingThatLacksManyRootsWithdrawsNone(t *testing.T) {
	t.Parallel()
	f, log := newFakeDCL(t), &logRecorder{}
	roots := mintRoots(t, minRootsForShare)
	for _, c := range roots {
		f.addRoot(c)
	}
	s := openStore(t, CertificateOptions{Client: f.client(), Clock: newManualClock(), UpdateInterval: -1, Logger: slog.New(log)})
	most := minRootsForShare / maxWithdrawnShare
	f.listRoots(roots[most+1:]...)
	update(t, s)
	for i, c := range roots {
		if !trusts(t, s, c) {
			t.Fatalf("root %d is withdrawn by a listing that lacks %d of %d", i, most+1, len(roots))
		}
	}
	if len(log.named("dcl.certificates.withdrawals_refused")) != 1 {
		t.Fatal("the refused listing is not logged")
	}
	f.listRoots(roots[most:]...)
	update(t, s)
	for i, c := range roots {
		if trusts(t, s, c) != (i >= most) {
			t.Fatalf("root %d trusted: %v", i, i < most)
		}
	}
}
