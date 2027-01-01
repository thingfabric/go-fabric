// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package dcl

import (
	"encoding/base64"
	"net/http"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/controller/attestation"
	"thingfabric.dev/go-fabric/dcl"
)

const rootsPath = "/dcl/pki/root-certificates"

// fail answers path with the ledger's internal error, or as before again.
func (f *fakeDCL) fail(path string, failing bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if failing {
		f.failPath[path] = http.StatusInternalServerError
	} else {
		delete(f.failPath, path)
	}
}

func certificatePath(c testCert) string {
	return "/dcl/pki/certificates/" + encodeURIComponent(base64.StdEncoding.EncodeToString(c.cert.RawSubject)) + "/" + encodeURIComponent(colonHex(c.skid()))
}

// TestFailedUpdateIsTriedAgainSoon: a store opened without the ledger has a new
// root minutes after the ledger answers again, and then asks once a day.
func TestFailedUpdateIsTriedAgainSoon(t *testing.T) {
	t.Parallel()
	f, pki, clock := newFakeDCL(t), newTestPKI(t), newManualClock()
	f.addRoot(pki.paa)
	f.fail(rootsPath, true)
	s := openStore(t, CertificateOptions{Client: f.client(), Clock: clock})
	f.fail(rootsPath, false)
	clock.advance(75 * time.Second)
	if _, ok := s.PAA(t.Context(), pki.paa.skid()); !ok {
		t.Fatal("the root is missing after the first pause")
	}
	asked := f.hit(rootsPath)
	clock.advance(23 * time.Hour)
	if n := f.hit(rootsPath) - asked; n != 0 {
		t.Fatalf("%d updates in the 23 hours after a good one", n)
	}
	clock.advance(time.Hour)
	if n := f.hit(rootsPath) - asked; n != 1 {
		t.Fatalf("%d updates in the day after a good one, want 1", n)
	}
}

// TestUpdatePausesGrowToAnHour: while the ledger stays away the pause grows from
// a minute to an hour.
func TestUpdatePausesGrowToAnHour(t *testing.T) {
	t.Parallel()
	f, clock := newFakeDCL(t), newManualClock()
	f.fail(rootsPath, true)
	openStore(t, CertificateOptions{Client: f.client(), Clock: clock})
	clock.advance(24 * time.Hour)
	// 1, 2, 4 … 32 minutes, each a quarter longer at most, then hours.
	if n := f.hit(rootsPath); n < 25 || n > 31 {
		t.Fatalf("%d updates in a day without the ledger, want about 29", n)
	}
}

// TestRootThatFailedIsTriedAgainSoon: one root that could not be fetched in an
// update that went well otherwise does not wait a day.
func TestRootThatFailedIsTriedAgainSoon(t *testing.T) {
	t.Parallel()
	f, pki, other, clock := newFakeDCL(t), newTestPKI(t), newTestPKI(t), newManualClock()
	f.addRoot(pki.paa)
	f.addRoot(other.paa)
	f.fail(certificatePath(other.paa), true)
	s := openStore(t, CertificateOptions{Client: f.client(), Clock: clock})
	if _, ok := s.PAA(t.Context(), pki.paa.skid()); !ok {
		t.Fatal("the other root is missing")
	}
	if n := f.hit(certificatePath(other.paa)); n != 1 {
		t.Fatalf("%d requests for the root that fails, want 1", n)
	}
	f.fail(certificatePath(other.paa), false)
	clock.advance(75 * time.Second)
	if _, ok := s.PAA(t.Context(), other.paa.skid()); !ok {
		t.Fatal("the root is missing after the first pause")
	}
}

// TestUpdateThatCannotSucceedWaitsThePeriod: an answer that would be the same a
// minute later is no reason to ask again early, and a store without a periodic
// update is never updated by itself.
func TestUpdateThatCannotSucceedWaitsThePeriod(t *testing.T) {
	t.Parallel()
	f, clock := newFakeDCL(t), newManualClock()
	f.json(rootsPath, http.StatusOK, map[string]any{"approvedRootCertificates": map[string]any{"certs": []any{}, "schemaVersion": 7}})
	openStore(t, CertificateOptions{Client: f.client(), Clock: clock})
	clock.advance(23 * time.Hour)
	if n := f.hit(rootsPath); n != 1 {
		t.Fatalf("%d updates of a list this module cannot read, want 1", n)
	}

	never := newManualClock()
	g := newFakeDCL(t)
	g.fail(rootsPath, true)
	openStore(t, CertificateOptions{Client: g.client(), Clock: never, UpdateInterval: -1})
	if never.pending() != 0 {
		t.Fatal("a store without a periodic update tries again")
	}
}

// TestFailingTestLedgerKeepsTheProductionRoots: what an update fetched before a
// later source failed is stored.
func TestFailingTestLedgerKeepsTheProductionRoots(t *testing.T) {
	t.Parallel()
	prod, test, pki := newFakeDCL(t), newFakeDCL(t), newTestPKI(t)
	prod.addRoot(pki.paa)
	test.fail(rootsPath, true)
	store := &dcl.MemoryStore{}
	openStore(t, CertificateOptions{Client: prod.client(), TestClient: test.client(), FetchTestCertificates: true, Store: store, UpdateInterval: -1}).Close()
	s := openStore(t, CertificateOptions{Store: store})
	if _, ok := s.PAA(t.Context(), pki.paa.skid()); !ok {
		t.Fatal("the production root is lost with the restart")
	}
}

// TestUpdateEndsWhenNobodyAnswers: an update does not ask for every root of a
// ledger that went away after its list.
func TestUpdateEndsWhenNobodyAnswers(t *testing.T) {
	t.Parallel()
	f := newMemoryDCL(t)
	const listed = 12
	paths := make([]string, listed)
	for i := range listed {
		pki := newTestPKI(t)
		f.addRoot(pki.paa)
		paths[i] = certificatePath(pki.paa)
	}
	client := f.client()
	client.HTTPClient = &http.Client{Transport: silentAfterList{f}}
	s := openStore(t, CertificateOptions{Client: client, Clock: newManualClock()})
	if n := len(s.Certificates()); n != 0 {
		t.Fatalf("%d certificates from a silent ledger", n)
	}
	asked := 0
	for _, path := range paths {
		asked += f.hit(path)
	}
	if asked != 3 {
		t.Fatalf("%d of %d roots asked for, want 3", asked, listed)
	}
}

// silentAfterList is a ledger that answers its list of roots and then nothing.
type silentAfterList struct{ f *fakeDCL }

func (s silentAfterList) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := s.f.RoundTrip(r)
	if r.URL.Path == rootsPath {
		return resp, err
	}
	if err == nil {
		_ = resp.Body.Close()
	}
	return nil, http.ErrHandlerTimeout
}

// TestMissingRootSaysTheUpdateFailed: a root the store does not have is missing
// with the reason the store may lack it, until an update went well.
func TestMissingRootSaysTheUpdateFailed(t *testing.T) {
	t.Parallel()
	f, pki, clock := newFakeDCL(t), newTestPKI(t), newManualClock()
	f.addRoot(pki.paa)
	f.fail(rootsPath, true)
	s := openStore(t, CertificateOptions{Client: f.client(), Clock: clock})
	trust, err := attestation.Trust(attestation.Production, nil, s, attestation.TrustOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if p, ok := trust.PAA(t.Context(), pki.paa.skid()); ok || p.Outdated == nil {
		t.Fatalf("%v, outdated %v; want it missing with the failed update", ok, p.Outdated)
	}
	f.fail(rootsPath, false)
	clock.advance(75 * time.Second)
	if p, ok := trust.PAA(t.Context(), []byte{1}); ok || p.Outdated != nil {
		t.Fatalf("%v, outdated %v; want it missing from a store that is up to date", ok, p.Outdated)
	}
}
