// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package dcl

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/dcl"
)

// brokenCRLStore fails every call.
type brokenCRLStore struct{ err error }

func (b brokenCRLStore) Get(context.Context, dcl.CRLNamespace, string) ([]byte, error) {
	return nil, b.err
}

func (b brokenCRLStore) Set(context.Context, dcl.CRLNamespace, string, []byte) error { return b.err }

func (b brokenCRLStore) Delete(context.Context, dcl.CRLNamespace, string) error { return b.err }

func (b brokenCRLStore) Keys(context.Context, dcl.CRLNamespace) ([]string, error) { return nil, b.err }

// readOnlyCRLStore fails every write.
type readOnlyCRLStore struct {
	dcl.MemoryCRLStore

	err error
}

func (r *readOnlyCRLStore) Set(context.Context, dcl.CRLNamespace, string, []byte) error { return r.err }

// TestCRLStoreFailureChangesNoAnswer: with a store that fails the lookup
// answers from its downloads, and each failure is logged.
func TestCRLStoreFailureChangesNoAnswer(t *testing.T) {
	t.Parallel()
	failure := errors.New("disk on fire")
	for name, tc := range map[string]struct {
		store dcl.CRLStore
		lines []string
	}{
		"every call": {brokenCRLStore{failure}, []string{"dcl.revocation.unused_kept", "dcl.revocation.stored_unreadable"}},
		"writes":     {&readOnlyCRLStore{err: failure}, []string{"dcl.revocation.store_failed"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := newDclCrlDates(t)
			d.opts.CRLStore = tc.store
			d.serve(t, d.point(t, dclCrlOptions{thisUpdate: d.daysAgo(1)}, dclCrlRevokedSerial))
			d.want(t, true)
			for _, line := range tc.lines {
				if !d.log.hasMessage(line) {
					t.Errorf("no line %s", line)
				}
			}
		})
	}
}

// failOnceCRLStore fails the first read of an issuer's CRLs once fail is set.
type failOnceCRLStore struct {
	dcl.MemoryCRLStore

	fail atomic.Bool
}

func (f *failOnceCRLStore) Get(ctx context.Context, ns dcl.CRLNamespace, key string) ([]byte, error) {
	if ns == dcl.CRLRecords && f.fail.CompareAndSwap(true, false) {
		return nil, errors.New("not now")
	}
	return f.MemoryCRLStore.Get(ctx, ns, key)
}

// TestUnreadCRLsAreNotReplaced: a lookup that could not read what is stored
// leaves it alone, so the next one that can has the newer CRL again.
func TestUnreadCRLsAreNotReplaced(t *testing.T) {
	t.Parallel()
	for name, meanwhile := range map[string]func(t *testing.T, d *dclCrlDates){
		"an older download": func(t *testing.T, d *dclCrlDates) {
			t.Helper()
			d.f.bytes("/0.crl", d.crl(t, dclCrlOptions{thisUpdate: d.daysAgo(30)}))
		},
		"no download": func(_ *testing.T, d *dclCrlDates) { d.f.bytes("/0.crl", []byte("no list")) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := newDclCrlDates(t)
			store := &failOnceCRLStore{}
			d.opts.CRLStore = store
			point := d.point(t, dclCrlOptions{thisUpdate: d.daysAgo(1)}, dclCrlRevokedSerial)
			d.serve(t, point)
			d.want(t, true)
			d.serve(t, point) // a restart: nothing is remembered
			meanwhile(t, d)
			store.fail.Store(true)
			d.want(t, false)
			d.clock.advance(time.Hour)
			d.want(t, true)
		})
	}
}

// TestStoredCRLIsNotTrusted: what the store returns counts only when it reads
// and its signature verifies. The distribution point serves nothing, so the
// stored CRL alone could answer.
func TestStoredCRLIsNotTrusted(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		stored func(t *testing.T, url string, crl []byte) []byte
		want   bool
	}{
		"as stored": {func(t *testing.T, url string, crl []byte) []byte {
			t.Helper()
			return crlJSON(t, url, crl)
		}, true},
		"an altered CRL": {func(t *testing.T, url string, crl []byte) []byte {
			t.Helper()
			altered := append([]byte(nil), crl...)
			altered[len(altered)-1] ^= 1
			return crlJSON(t, url, altered)
		}, false},
		"no DER":           {func(t *testing.T, url string, _ []byte) []byte { t.Helper(); return crlJSON(t, url, []byte("x")) }, false},
		"no JSON":          {func(*testing.T, string, []byte) []byte { return []byte("garbage") }, false},
		"another point's":  {func(t *testing.T, _ string, crl []byte) []byte { t.Helper(); return crlJSON(t, "https://x", crl) }, false},
		"an empty record":  {func(*testing.T, string, []byte) []byte { return []byte{} }, false},
		"a record of null": {func(*testing.T, string, []byte) []byte { return []byte("null") }, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := newDclCrlDates(t)
			point := d.point(t, dclCrlOptions{thisUpdate: d.daysAgo(1)}, dclCrlRevokedSerial)
			store := &dcl.MemoryCRLStore{}
			d.opts.CRLStore = store
			d.serve(t, point)
			d.unavailable("/0.crl")
			if err := store.Set(t.Context(), dcl.CRLRecords, hexUpper(d.paa.skid), tc.stored(t, d.f.url("/0.crl"), point.crl)); err != nil {
				t.Fatal(err)
			}
			d.want(t, tc.want)
		})
	}
}

func crlJSON(t *testing.T, url string, crl []byte) []byte {
	t.Helper()
	b, err := json.Marshal(storedCRLs{url: crl})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// TestDirectoryCRLStoreKeepsRevocations: over a directory a revocation outlives
// the store, though the point serves an older CRL after the restart; a damaged
// lookup time counts as none.
func TestDirectoryCRLStoreKeepsRevocations(t *testing.T) {
	t.Parallel()
	d := newDclCrlDates(t)
	store := dcl.DirectoryCRLStore{Path: t.TempDir()}
	d.opts.CRLStore = store
	d.serve(t, d.point(t, dclCrlOptions{thisUpdate: d.daysAgo(1)}, dclCrlRevokedSerial))
	d.want(t, true)
	older := d.point(t, dclCrlOptions{thisUpdate: d.daysAgo(30)})
	d.serve(t, older)
	d.want(t, true)
	if err := store.Set(t.Context(), dcl.CRLLookupRecords, hexUpper(d.paa.skid), []byte("yesterday")); err != nil {
		t.Fatal(err)
	}
	d.serve(t, older)
	d.want(t, false)
}

// TestStoredCRLStandsInWhenTheLookupTimesOut: the points a lookup had no time
// for answer from the CRLs accepted before.
func TestStoredCRLStandsInWhenTheLookupTimesOut(t *testing.T) {
	t.Parallel()
	d := newDclCrlDates(t)
	points := make([]dclCrlPoint, maxConcurrentCRLDownloads+2)
	for i := range points {
		points[i] = d.point(t, dclCrlOptions{thisUpdate: d.daysAgo(1)}, dclCrlRevokedSerial)
		points[i].vid = u16(uint16(0xFFF1 + i)) //nolint:gosec // a handful
	}
	d.serve(t, points...)
	d.want(t, true)
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	for i := range points {
		d.f.route(dclCrlPath(points[i], i), func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
	}
	akid := hexUpper(d.paa.skid)
	lookup, err := d.s.revocations.fetch(ctx, akid, &inflightLookup{})
	if err != nil || !lookup.complete || len(lookup.entries) != len(points) {
		t.Fatalf("%d entries, complete %v, %v; want all %d of the points", len(lookup.entries), lookup.complete, err, len(points))
	}
}

// countingCRLStore counts the calls that reach it.
type countingCRLStore struct {
	dcl.MemoryCRLStore

	calls atomic.Int64
}

func (c *countingCRLStore) Get(ctx context.Context, ns dcl.CRLNamespace, key string) ([]byte, error) {
	c.calls.Add(1)
	return c.MemoryCRLStore.Get(ctx, ns, key)
}

func (c *countingCRLStore) Set(ctx context.Context, ns dcl.CRLNamespace, key string, value []byte) error {
	c.calls.Add(1)
	return c.MemoryCRLStore.Set(ctx, ns, key, value)
}

// TestCRLStoreAfterClose: a lookup that was running when the store closed
// asks the store nothing after Close returned, wherever it was.
func TestCRLStoreAfterClose(t *testing.T) {
	t.Parallel()
	for name, held := range map[string]func(d *dclCrlDates) string{
		"before the stored CRLs are read": (*dclCrlDates).pointsPath,
		"before the CRLs are stored":      func(*dclCrlDates) string { return "/0.crl" },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := newDclCrlDates(t)
			store := &countingCRLStore{}
			d.opts.CRLStore = store
			d.serve(t, d.point(t, dclCrlOptions{}, dclCrlRevokedSerial))
			asked, answer := make(chan struct{}), make(chan struct{})
			d.f.mu.Lock()
			serve := d.f.routes[held(d)]
			d.f.mu.Unlock()
			d.f.route(held(d), func(w http.ResponseWriter, r *http.Request) {
				close(asked)
				<-answer
				serve(w, r)
			})
			var wg sync.WaitGroup
			wg.Go(func() { _, _ = d.s.IsRevoked(t.Context(), d.paa.skid, []byte{1}, nil) })
			<-asked
			d.s.Close()
			before := store.calls.Load()
			close(answer)
			wg.Wait()
			if n := store.calls.Load() - before; n != 0 {
				t.Fatalf("%d calls after Close", n)
			}
		})
	}
}

// TestRevocationConcurrentChecks: checks, a deletion and an update at once over
// one store, for the race detector.
func TestRevocationConcurrentChecks(t *testing.T) {
	t.Parallel()
	d := newDclCrlDates(t)
	d.serve(t, d.point(t, dclCrlOptions{thisUpdate: d.daysAgo(1)}, dclCrlRevokedSerial))
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 5 {
				_, _ = d.s.IsRevoked(t.Context(), d.paa.skid, []byte{1}, nil)
				d.clock.advance(20 * time.Minute)
			}
		})
	}
	wg.Go(func() { _ = d.s.Update(t.Context(), true) })
	wg.Go(func() { d.s.DeleteCertificate(t.Context(), "AB") })
	wg.Wait()
	d.want(t, true)
}
