// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package dcl

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"strconv"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/dcl"
)

// crlRetention is how long the CRLs of an issuer stay stored after the last
// check that asked about it, CRL_RETENTION (DclCertificateService.ts:179 at
// 2fc8945be).
const crlRetention = 180 * 24 * time.Hour

// crlLookupPrecision is how much older the stored time of a lookup may be than
// the lookup itself, LOOKUP_TIME_PRECISION (DclCertificateService.ts:194 at
// 2fc8945be): against crlRetention a day decides nothing, and a finer time
// costs writes.
const crlLookupPrecision = 24 * time.Hour

// storedCRLs are the CRLs in use for one issuer, by the URL of their
// distribution point.
type storedCRLs map[string][]byte

// crlRecords is what a revocation cache keeps in its [dcl.CRLStore]: under an
// issuer's authority key identifier its CRLs, as a JSON object of URL and
// base64 DER, and the time it was last asked about, as Unix milliseconds in
// decimal. A store that fails is logged and costs what it would have given.
type crlRecords struct {
	store dcl.CRLStore
	clock clock.Clock
	log   *slog.Logger
	// changing is a slot of one, held while the records change, so that what
	// one change read no other replaces before it wrote (#changeStoredCrls,
	// DclCertificateService.ts:1980-1988 at 2fc8945be).
	changing chan struct{}
	// closed is guarded by the slot: a store that closed changes nothing.
	closed bool
}

func newCRLRecords(store dcl.CRLStore, clk clock.Clock, log *slog.Logger) *crlRecords {
	if store == nil {
		store = &dcl.MemoryCRLStore{}
	}
	return &crlRecords{store: store, clock: clk, log: log, changing: make(chan struct{}, 1)}
}

// bounded is ctx for one use of the records on behalf of a check: a store
// that hangs holds a check no longer than a request does, and one that answers
// still keeps the CRLs of a lookup whose own time is up.
func (r *crlRecords) bounded(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), revocationTimeout)
}

// load is #loadStoredCrls (DclCertificateService.ts:1912-1919 at 2fc8945be):
// the CRLs stored for akid, none when they cannot be read.
func (r *crlRecords) load(ctx context.Context, akid string) storedCRLs {
	ctx, cancel := r.bounded(ctx)
	defer cancel()
	b, err := r.store.Get(ctx, dcl.CRLRecords, akid)
	if err == nil && len(b) == 0 {
		return nil
	}
	var crls storedCRLs
	if err == nil {
		err = json.Unmarshal(b, &crls)
	}
	if err != nil {
		r.log.WarnContext(ctx, "dcl.revocation.stored_unreadable", slog.String("akid", akid), slog.Any("err", err),
			slog.String("message", "The stored CRLs of AKID "+akid+" cannot be read and are not used"))
		return nil
	}
	return crls
}

// save is #storeCrls (DclCertificateService.ts:1925-1945 at 2fc8945be): crls
// in place of what is stored for akid, written only when it differs, and the
// time of the lookup that gave them; without any CRL both records go.
func (r *crlRecords) save(ctx context.Context, akid string, crls storedCRLs) {
	ctx, cancel := r.bounded(ctx)
	defer cancel()
	err := r.change(ctx, func() error {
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
		stored, err := r.store.Get(ctx, dcl.CRLRecords, akid)
		if err != nil || bytes.Equal(stored, value) {
			return err
		}
		return r.store.Set(ctx, dcl.CRLRecords, akid, value)
	})
	if err != nil {
		r.log.WarnContext(ctx, "dcl.revocation.store_failed", slog.String("akid", akid), slog.Any("err", err),
			slog.String("message", "The CRLs of AKID "+akid+" are not stored"))
	}
}

// remove drops what is stored for akid, with its certificate
// (DclCertificateService.ts:917-924 at 2fc8945be).
func (r *crlRecords) remove(ctx context.Context, akid string) { r.save(ctx, akid, nil) }

// removeUnused is the storage half of #removeUnusedCrls
// (DclCertificateService.ts:1951-1974 at 2fc8945be): the records of every
// issuer last asked about before oldest go; lookedUp holds the times of this
// process, which a check answered from the cache does not store.
func (r *crlRecords) removeUnused(ctx context.Context, lookedUp map[string]int64, oldest int64) {
	err := r.change(ctx, func() error {
		issuers := map[string]struct{}{}
		for _, ns := range []dcl.CRLNamespace{dcl.CRLRecords, dcl.CRLLookupRecords} {
			keys, err := r.store.Keys(ctx, ns)
			if err != nil {
				return err
			}
			for _, akid := range keys {
				issuers[akid] = struct{}{}
			}
		}
		for akid := range issuers {
			stored, err := r.lookupTime(ctx, akid)
			if err != nil {
				return err
			}
			if last := max(stored, lookedUp[akid]); last >= oldest {
				err = r.saveLookupTime(ctx, akid, last)
			} else {
				err = r.drop(ctx, akid)
			}
			if err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil && ctx.Err() == nil {
		r.log.WarnContext(ctx, "dcl.revocation.unused_kept", slog.Any("err", err),
			slog.String("message", "The stored CRLs nobody asks for cannot be removed"))
	}
}

// close waits for a change that runs and lets none run after it.
func (r *crlRecords) close() {
	r.changing <- struct{}{}
	r.closed = true
	<-r.changing
}

// change runs do in the slot, unless ctx ends first; after close it runs
// nothing.
func (r *crlRecords) change(ctx context.Context, do func() error) error {
	select {
	case r.changing <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-r.changing }()
	if r.closed {
		return nil
	}
	return do()
}

// lookupTime is the stored time of the last lookup of akid; 0 for none, or for
// one that does not read.
func (r *crlRecords) lookupTime(ctx context.Context, akid string) (int64, error) {
	b, err := r.store.Get(ctx, dcl.CRLLookupRecords, akid)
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
	return r.store.Set(ctx, dcl.CRLLookupRecords, akid, strconv.AppendInt(nil, at, 10))
}

// drop deletes the records of akid that are there (deleteIfStored,
// DclCertificateService.ts:203-207 at 2fc8945be).
func (r *crlRecords) drop(ctx context.Context, akid string) error {
	for _, ns := range []dcl.CRLNamespace{dcl.CRLRecords, dcl.CRLLookupRecords} {
		b, err := r.store.Get(ctx, ns, akid)
		if err != nil {
			return err
		}
		if len(b) == 0 {
			continue
		}
		if err := r.store.Delete(ctx, ns, akid); err != nil {
			return err
		}
	}
	return nil
}
