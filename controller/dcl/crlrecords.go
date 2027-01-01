// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package dcl

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/dcl"
)

// crlRetention is the time without a check after which the stored CRLs of an
// issuer go, CRL_RETENTION (DclCertificateService.ts:179 at
// 2fc8945be).
const crlRetention = 180 * 24 * time.Hour

// crlLookupPrecision is how much older the stored time of a lookup may be than
// the lookup itself, LOOKUP_TIME_PRECISION (DclCertificateService.ts:194 at
// 2fc8945be): against crlRetention a day decides nothing, and a finer time
// costs writes.
const crlLookupPrecision = 24 * time.Hour

// maxCRLReads bounds the reads the store works on at once: one that never
// returns keeps its goroutine, and further checks do not add to them.
const maxCRLReads = 4

// errCRLRecordsClosed is the end of a use of the records after close.
var errCRLRecordsClosed = errors.New("dcl: the CRL records are closed")

// storedCRLs are the CRLs in use for one issuer, by the URL of their
// distribution point.
type storedCRLs map[string]storedCRL

// storedCRL is an accepted CRL with what its signature is checked with, so that
// it can be authenticated while the ledger does not answer.
type storedCRL struct {
	DER []byte `json:"crl"`
	// Signer is nil for a CRL a version of this module stored that kept the DER
	// alone; such a CRL is used only beside the ledger's record of its point.
	Signer *storedCRLSigner `json:"signer,omitempty"`
}

// storedCRLSigner is the part of a distribution point's ledger record that the
// authentication of its CRL reads. It is trusted no more than the record is:
// the signer has to chain to a PAA of the trust store each time.
type storedCRLSigner struct {
	VID         datatype.VendorID `json:"vid"`
	PID         uint16            `json:"pid,omitempty"`
	IsPAA       bool              `json:"isPAA,omitempty"`
	Certificate string            `json:"certificate"`
	Delegator   string            `json:"delegator,omitempty"`
	// Partitioned says that the ledger listed other points of the same vendor
	// beside this one.
	Partitioned bool `json:"partitioned,omitempty"`
}

// storeCRL is the record of der, accepted from the point p.
func storeCRL(der []byte, p *dcl.RevocationPoint, partitioned bool) storedCRL {
	return storedCRL{DER: der, Signer: &storedCRLSigner{
		VID: p.VID, PID: p.PID, IsPAA: p.IsPAA, Certificate: p.CRLSignerCertificate, Delegator: p.CRLSignerDelegator, Partitioned: partitioned,
	}}
}

// point is the distribution point of akid at url the CRL was accepted from.
func (s *storedCRLSigner) point(akid, url string) dcl.RevocationPoint {
	return dcl.RevocationPoint{
		VID: s.VID, PID: s.PID, IsPAA: s.IsPAA, CRLSignerCertificate: s.Certificate, CRLSignerDelegator: s.Delegator,
		IssuerSubjectKeyID: akid, DataURL: url, RevocationType: dcl.RevocationTypeCRL,
	}
}

// UnmarshalJSON reads the former record too, which is the DER alone.
func (s *storedCRL) UnmarshalJSON(b []byte) error {
	if len(b) > 0 && b[0] == '"' {
		*s = storedCRL{}
		return json.Unmarshal(b, &s.DER)
	}
	type record storedCRL
	return json.Unmarshal(b, (*record)(s))
}

// crlRecords is what a revocation cache keeps in its [dcl.CRLStore]: under an
// issuer's authority key identifier its CRLs, as a JSON object of URL and
// [storedCRL], and the time it was last asked about, as Unix milliseconds in
// decimal. A store that fails is logged and costs what it would have given; one
// that does not return within revocationTimeout is given up, and what waits for
// it goes on without it.
type crlRecords struct {
	store openCRLStore
	clock clock.Clock
	log   *slog.Logger
	// changing is a slot of one, held while the records change, so that what
	// one change read no other replaces before it wrote (#changeStoredCrls,
	// DclCertificateService.ts:1980-1988 at 2fc8945be).
	changing chan struct{}
	// reading holds a slot for each read of a check, so that close can wait for
	// them.
	reading chan struct{}

	// mu guards the fields below.
	mu sync.Mutex
	// pending is what is still to be stored of each issuer: a lookup answers
	// before its CRLs are stored, and the next one reads them here.
	pending map[string]*pendingCRLs
	// writes counts what save began and has not ended; written is closed when
	// it is back at 0.
	writes  int
	written chan struct{}
}

// pendingCRLs are the CRLs to store for an issuer; none deletes its records.
type pendingCRLs struct{ crls storedCRLs }

// openCRLStore is a store that is asked nothing after closed is set, nor on
// behalf of a context that ended: a use that was given up ends at its next call.
type openCRLStore struct {
	store  dcl.CRLStore
	closed *atomic.Bool
}

func (s openCRLStore) usable(ctx context.Context) error {
	if s.closed.Load() {
		return errCRLRecordsClosed
	}
	return ctx.Err()
}

func (s openCRLStore) get(ctx context.Context, ns dcl.CRLNamespace, key string) ([]byte, error) {
	if err := s.usable(ctx); err != nil {
		return nil, err
	}
	return s.store.Get(ctx, ns, key)
}

func (s openCRLStore) set(ctx context.Context, ns dcl.CRLNamespace, key string, value []byte) error {
	if err := s.usable(ctx); err != nil {
		return err
	}
	return s.store.Set(ctx, ns, key, value)
}

func (s openCRLStore) remove(ctx context.Context, ns dcl.CRLNamespace, key string) error {
	if err := s.usable(ctx); err != nil {
		return err
	}
	return s.store.Delete(ctx, ns, key)
}

func (s openCRLStore) keys(ctx context.Context, ns dcl.CRLNamespace) ([]string, error) {
	if err := s.usable(ctx); err != nil {
		return nil, err
	}
	return s.store.Keys(ctx, ns)
}

func newCRLRecords(store dcl.CRLStore, clk clock.Clock, log *slog.Logger) *crlRecords {
	if store == nil { // an offline store accepts no CRL
		store = &dcl.MemoryCRLStore{}
	}
	return &crlRecords{
		store: openCRLStore{store, &atomic.Bool{}}, clock: clk, log: log, pending: map[string]*pendingCRLs{},
		changing: make(chan struct{}, 1), reading: make(chan struct{}, maxCRLReads),
	}
}

// use runs do in one of slots and waits for it, at most until ctx ends. A do
// that a store holds longer is given up: it keeps its slot until it returns, so
// that no change overtakes one that may still be written, and what it leaves
// behind is not to be read.
func (r *crlRecords) use(ctx context.Context, slots chan struct{}, do func() error) error {
	select {
	case slots <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	done := make(chan error, 1)
	go func() {
		defer func() { <-slots }()
		done <- do()
	}()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// load is #loadStoredCrls (DclCertificateService.ts:1912-1919 at 2fc8945be):
// the CRLs stored for akid, those still to be stored included; none for a
// record that does not parse. ok is false when the store did not answer, and
// what it holds is then unknown. ctx is the lookup's, which load does not
// outlast.
func (r *crlRecords) load(ctx context.Context, akid string) (_ storedCRLs, ok bool) {
	if p := r.awaiting(akid); p != nil {
		return p.crls, true
	}
	ctx, cancel := clock.WithTimeout(ctx, r.clock, revocationTimeout)
	defer cancel()
	var b []byte
	err := r.use(ctx, r.reading, func() (err error) {
		b, err = r.store.get(ctx, dcl.CRLRecords, akid)
		return err
	})
	switch {
	case errors.Is(err, errCRLRecordsClosed):
		return nil, false
	case err != nil:
		r.unreadable(ctx, akid, err)
		return nil, false
	case len(b) == 0:
		return nil, true
	}
	var crls storedCRLs
	if err := json.Unmarshal(b, &crls); err != nil {
		r.unreadable(ctx, akid, err)
		return nil, true
	}
	return crls, true
}

func (r *crlRecords) unreadable(ctx context.Context, akid string, err error) {
	r.log.WarnContext(ctx, "dcl.revocation.stored_unreadable", slog.String("akid", akid), slog.Any("err", err),
		slog.String("message", "What is stored for AKID "+akid+" cannot be read; its CRLs are not used"))
}

// keep makes crls what is stored for akid, at the next write; without any CRL
// both records go. It asks nothing of the store.
func (r *crlRecords) keep(akid string, crls storedCRLs) {
	r.mu.Lock()
	r.pending[akid] = &pendingCRLs{crls}
	r.mu.Unlock()
}

// awaiting is what is still to be stored for akid, or nil.
func (r *crlRecords) awaiting(akid string) *pendingCRLs {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.pending[akid]
}

// settled ends the wait of p, unless newer CRLs took its place.
func (r *crlRecords) settled(akid string, p *pendingCRLs) {
	r.mu.Lock()
	if r.pending[akid] == p {
		delete(r.pending, akid)
	}
	r.mu.Unlock()
}

// save is write in a goroutine of its own: a check has its answer without the
// store. close waits for it.
func (r *crlRecords) save(ctx context.Context, akid string) {
	if r.awaiting(akid) == nil {
		return
	}
	r.mu.Lock()
	if r.writes == 0 {
		r.written = make(chan struct{})
	}
	r.writes++
	r.mu.Unlock()
	go func() {
		defer func() {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.writes--
			if r.writes == 0 {
				close(r.written)
			}
		}()
		r.write(ctx, akid)
	}()
}

// awaitSaved waits, at most until ctx ends, until no save runs.
func (r *crlRecords) awaitSaved(ctx context.Context) {
	r.mu.Lock()
	writes, written := r.writes, r.written
	r.mu.Unlock()
	if writes == 0 {
		return
	}
	select {
	case <-written:
	case <-ctx.Done():
	}
}

// write is #storeCrls (DclCertificateService.ts:1925-1945 at 2fc8945be) for
// what keep left for akid, if anything: the newest, whichever call gets the
// turn. Its time is its own and not the lookup's, so the CRLs of a lookup whose
// time is up are stored too. What a store that fails refuses is not tried
// again; what found no time, here or behind another change, waits for the next
// write.
func (r *crlRecords) write(ctx context.Context, akid string) {
	if r.awaiting(akid) == nil {
		return
	}
	err := r.change(context.WithoutCancel(ctx), func(ctx context.Context) error {
		p := r.awaiting(akid)
		if p == nil {
			return nil
		}
		err := r.replace(ctx, akid, p.crls)
		if err == nil || ctx.Err() == nil {
			r.settled(akid, p)
		}
		return err
	})
	if err != nil && !errors.Is(err, errCRLRecordsClosed) {
		r.log.WarnContext(ctx, "dcl.revocation.store_failed", slog.String("akid", akid), slog.Any("err", err),
			slog.String("message", "The CRLs of AKID "+akid+" are not stored"))
	}
}

// replace puts crls in place of what is stored for akid, written only when it
// differs, with the time of the lookup that gave them.
func (r *crlRecords) replace(ctx context.Context, akid string, crls storedCRLs) error {
	if len(crls) == 0 {
		return r.drop(ctx, akid)
	}
	// The time first: CRLs without one count as unused.
	if err := r.saveLookupTime(ctx, akid, r.clock.Now().UnixMilli()); err != nil {
		return err
	}
	value, err := json.Marshal(crls)
	if err != nil {
		return err
	}
	stored, err := r.store.get(ctx, dcl.CRLRecords, akid)
	if err != nil || bytes.Equal(stored, value) {
		return err
	}
	return r.store.set(ctx, dcl.CRLRecords, akid, value)
}

// remove drops what is stored for akid, with its certificate
// (deleteCertificate, DclCertificateService.ts:917-924 at 2fc8945be).
func (r *crlRecords) remove(ctx context.Context, akid string) {
	r.keep(akid, nil)
	r.write(ctx, akid)
}

// removeUnused is the storage half of #removeUnusedCrls
// (DclCertificateService.ts:1951-1974 at 2fc8945be): the records of every
// issuer last asked about before oldest go; lookedUp holds the times of this
// process, which a check answered from the cache does not store.
func (r *crlRecords) removeUnused(ctx context.Context, lookedUp map[string]int64, oldest int64) {
	issuers := map[string]struct{}{}
	err := r.change(ctx, func(ctx context.Context) error {
		for _, ns := range []dcl.CRLNamespace{dcl.CRLRecords, dcl.CRLLookupRecords} {
			keys, err := r.store.keys(ctx, ns)
			if err != nil {
				return err
			}
			for _, akid := range keys {
				issuers[akid] = struct{}{}
			}
		}
		return nil
	})
	if err == nil {
		for akid := range issuers {
			if err = r.change(ctx, func(ctx context.Context) error { return r.removeIfUnused(ctx, akid, lookedUp[akid], oldest) }); err != nil {
				break
			}
		}
	}
	if err != nil && ctx.Err() == nil && !errors.Is(err, errCRLRecordsClosed) {
		r.log.WarnContext(ctx, "dcl.revocation.unused_kept", slog.Any("err", err),
			slog.String("message", "The stored CRLs nobody asks for cannot be removed"))
	}
}

// removeIfUnused drops the records of akid when neither the stored time of its
// last lookup nor lookedUp reaches oldest, and stores the later one otherwise.
func (r *crlRecords) removeIfUnused(ctx context.Context, akid string, lookedUp, oldest int64) error {
	stored, err := r.lookupTime(ctx, akid)
	if err != nil {
		return err
	}
	if last := max(stored, lookedUp); last >= oldest {
		return r.saveLookupTime(ctx, akid, last)
	}
	return r.drop(ctx, akid)
}

// close waits for the saves and the uses that run, at most revocationTimeout, and
// lets the store be asked nothing after it. A call the store does not return from
// is left behind.
func (r *crlRecords) close(ctx context.Context) {
	ctx, cancel := clock.WithTimeout(ctx, r.clock, revocationTimeout)
	defer cancel()
	r.awaitSaved(ctx)
	var held []chan struct{}
	for _, slots := range []chan struct{}{r.changing, r.reading} {
		for range cap(slots) {
			select {
			case slots <- struct{}{}:
				held = append(held, slots)
			case <-ctx.Done():
			}
		}
	}
	r.store.closed.Store(true)
	for _, slots := range held {
		<-slots
	}
}

// change runs do in the slot of the changes, for at most revocationTimeout.
func (r *crlRecords) change(ctx context.Context, do func(ctx context.Context) error) error {
	ctx, cancel := clock.WithTimeout(ctx, r.clock, revocationTimeout)
	defer cancel()
	return r.use(ctx, r.changing, func() error { return do(ctx) })
}

// lookupTime is the stored time of the last lookup of akid; 0 for none, or for
// one that does not read.
func (r *crlRecords) lookupTime(ctx context.Context, akid string) (int64, error) {
	b, err := r.store.get(ctx, dcl.CRLLookupRecords, akid)
	if err != nil {
		return 0, err
	}
	ms, err := strconv.ParseInt(string(b), 10, 64)
	if err != nil {
		return 0, nil //nolint:nilerr // a damaged time is no time
	}
	return ms, nil
}

// saveLookupTime is storeLookupTime (DclCertificateService.ts:197-201 at
// 2fc8945be).
func (r *crlRecords) saveLookupTime(ctx context.Context, akid string, at int64) error {
	stored, err := r.lookupTime(ctx, akid)
	if err != nil || at-stored < crlLookupPrecision.Milliseconds() {
		return err
	}
	return r.store.set(ctx, dcl.CRLLookupRecords, akid, strconv.AppendInt(nil, at, 10))
}

// drop deletes the records of akid that are there (deleteIfStored,
// DclCertificateService.ts:203-207 at 2fc8945be).
func (r *crlRecords) drop(ctx context.Context, akid string) error {
	for _, ns := range []dcl.CRLNamespace{dcl.CRLRecords, dcl.CRLLookupRecords} {
		b, err := r.store.get(ctx, ns, akid)
		if err != nil {
			return err
		}
		if len(b) == 0 {
			continue
		}
		if err := r.store.remove(ctx, ns, akid); err != nil {
			return err
		}
	}
	return nil
}
