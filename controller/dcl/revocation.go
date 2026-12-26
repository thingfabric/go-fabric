// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/protocol/src/dcl/DclCertificateService.ts (matter.js) — pin lifts are followed function by function.

package dcl

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/asn1"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/bdx/otaimage"
	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/controller/attestation"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/dcl"
	"thingfabric.dev/go-fabric/internal/attestcert"
)

// The CRL revocation check of DclCertificateService.isRevoked
// (DclCertificateService.ts:790-830 at 2fc8945be) and the lookups it is
// answered from (#currentRevocations, :837-855; #fetchAndValidateRevocation,
// :1664-1753), Matter Core §6.2.4.1.

// revocationLifetime is how long a lookup answers before the ledger and the
// distribution points are asked again, REVOCATION_LIFETIME
// (DclCertificateService.ts:168 at 2fc8945be), counted from when it was made:
// an issuer asked about all the time gets its new CRLs too.
// BD-Matter-DCL-RevocationCacheHour.
const revocationLifetime = time.Hour

// revocationTimeout bounds each request of a revocation lookup, Seconds(3)
// (DclCertificateService.ts:1666).
const revocationTimeout = 3 * time.Second

// maxConcurrentCRLDownloads bounds the CRL downloads one lookup holds
// open at once, and revocationLookupTimeout the whole lookup: the ledger
// lists an issuer's distribution points without a bound of its own, and
// each download costs a connection and up to maxCRLSize. matter.js starts
// them all at once (Promise.allSettled over crlPoints,
// DclCertificateService.ts:1708-1714 at 2fc8945be) under no total bound.
// A point the bound cuts off answers from its stored CRL; without one the
// lookup is incomplete: not cached, its CRLs that did arrive still count.
const (
	maxConcurrentCRLDownloads = 4
	revocationLookupTimeout   = 10 * time.Second
)

// maxCRLPointsPerIssuer bounds the CRL distribution points one lookup uses
// of the points the ledger lists for one issuer. The ledger's answer
// admits about 10⁵ points within its body bound; past this number the
// rest are not used and the lookup counts as incomplete — not cached (so
// each lookup costs the bound's downloads again), logged once (an
// Ahead-of-matter.js row: matter.js downloads every point,
// DclCertificateService.ts:1691-1695, :1708-1718 at 2fc8945be). The value 64
// is this module's judgement, not a measured figure: the revocations of one
// issuer can be spread over more than one CRL (§6.2.4.1), and 64 is meant to
// sit above any such split.
const maxCRLPointsPerIssuer = 64

// serialSet is a set of certificate serial numbers: a CRL's by the content
// octets of their DER INTEGER, an installed entry's by their [serialValue].
type serialSet map[string]struct{}

func (s serialSet) add(serial []byte) { s[string(serial)] = struct{}{} }

func (s serialSet) has(serial []byte) bool {
	_, ok := s[string(serial)]
	return ok
}

// revocationEntry is DclCertificateService.RevocationEntry
// (DclCertificateService.ts:2543-2546): one authority's revoked serials
// and the DER of its Name: nil for an installed entry that
// names no issuer, empty for one that states a blank name.
type revocationEntry struct {
	serials serialSet
	issuer  []byte
}

// lists reports whether the entry is for the issuer and names the serial
// (matchRevocation, DclCertificateService.ts:282-300 at 2fc8945be). With no name
// stated on one side, nil, the issuer is not compared. What is stated and is no
// Name, a blank one among them, is no other's.
func (e *revocationEntry) lists(serial, issuer []byte) bool {
	return e.serials.has(serial) && (issuer == nil || e.issuer == nil || sameName(e.issuer, issuer))
}

func anyLists(entries []revocationEntry, serial, issuer []byte) bool {
	return slices.ContainsFunc(entries, func(e revocationEntry) bool { return e.lists(serial, issuer) })
}

// revocationLookup is what the points of one issuer gave (RevocationLookup,
// DclCertificateService.ts:171-176 at 2fc8945be). One that is not complete is
// not cached, so the next check asks again.
type revocationLookup struct {
	entries  []revocationEntry
	complete bool
}

// crlRejectedError is CrlRejectedError (DclCertificateService.ts:233): a
// distribution point passed over under §6.2.4.1; another download would end
// the same way.
type crlRejectedError struct {
	msg   string
	cause error
}

func (e *crlRejectedError) Error() string {
	if e.cause != nil {
		return e.msg + ": " + e.cause.Error()
	}
	return e.msg
}

func (e *crlRejectedError) Unwrap() error { return e.cause }

func rejected(format string, args ...any) error {
	return &crlRejectedError{msg: fmt.Sprintf(format, args...)}
}

func rejectedBy(cause error, msg string) error { return &crlRejectedError{msg: msg, cause: cause} }

func isRejected(err error) bool {
	var re *crlRejectedError
	return errors.As(err, &re)
}

type cachedLookup struct {
	lookup   revocationLookup
	loadedAt time.Time
}

type inflightLookup struct {
	done   chan struct{}
	lookup revocationLookup
	err    error
}

// revocationCache answers which certificates are revoked: from the sets
// installed from outside the ledger, and from the CRLs the ledger names,
// each issuer's looked up on first use. A lookup is the AsyncCache's value
// by authority key identifier: reused for an hour after it was made, one fill
// a key, a failed fill not kept.
type revocationCache struct {
	// ledger is the production ledger; nil is an offline store, which asks
	// nothing.
	ledger *dcl.Client
	clock  clock.Clock
	log    *slog.Logger
	// trusted is the trust store's certificate under a key identifier, as
	// the store holds it when it is asked.
	trusted func(skid string) (storedCertificate, bool)
	// records keep the CRLs in use.
	records *crlRecords

	// mu guards the fields below.
	mu       sync.Mutex
	values   map[string]*cachedLookup
	inflight map[string]*inflightLookup
	// last is the newest lookup of each issuer, which answers while a new one
	// fails (#lastRevocations, DclCertificateService.ts:373-377 at 2fc8945be).
	// An incomplete one is kept too. It is held in memory, whatever its age.
	last map[string]revocationLookup
	// lookedUp is when each issuer was last asked about in this process, in
	// Unix milliseconds: a check answered from the cache stores no time
	// (#crlLookups, DclCertificateService.ts:368-372 at 2fc8945be).
	lookedUp map[string]int64
	// reported is what was logged of a distribution point, so that a condition
	// that lasts is a warning once and a debug line after that (#reportedCrls,
	// DclCertificateService.ts:381 at 2fc8945be).
	reported map[crlReport]string
	// installed is #installedRevocations (DclCertificateService.ts:392-393):
	// revocation information supplied out of band, by normalized AKID, for
	// the life of the store and never persisted.
	installed map[string][]revocationEntry
}

// newRevocationCache is the revocation side of the trust store s.
func newRevocationCache(s *CertificateStore) *revocationCache {
	return &revocationCache{
		ledger: s.opts.Client, clock: s.clock, log: s.log, trusted: s.lookup,
		records: newCRLRecords(s.opts.CRLStore, s.clock, s.log), lookedUp: map[string]int64{},
		reported: map[crlReport]string{},
		values:   map[string]*cachedLookup{}, inflight: map[string]*inflightLookup{}, last: map[string]revocationLookup{},
		installed: map[string][]revocationEntry{},
	}
}

// current is the lookup of akid at most an hour old or, while none can be
// made, the last one; an error only without one (#currentRevocations,
// DclCertificateService.ts:837-855 at 2fc8945be).
func (c *revocationCache) current(ctx context.Context, akid string) (revocationLookup, error) {
	lookup, err := c.get(ctx, akid)
	if err == nil {
		return lookup, nil
	}
	// fetch logged why.
	c.mu.Lock()
	defer c.mu.Unlock()
	if last, ok := c.last[akid]; ok {
		return last, nil
	}
	return revocationLookup{}, err
}

// get is the lookup of akid, made again once it is an hour old. Every entry
// of that age goes at each call, not only the one asked for, so an authority
// never asked about again does not keep its lookup for the life of the store.
func (c *revocationCache) get(ctx context.Context, akid string) (revocationLookup, error) {
	now := c.clock.Now()
	c.mu.Lock()
	maps.DeleteFunc(c.values, func(_ string, v *cachedLookup) bool { return now.Sub(v.loadedAt) >= revocationLifetime })
	if v, ok := c.values[akid]; ok {
		c.last[akid] = v.lookup
		c.mu.Unlock()
		return v.lookup, nil
	}
	call, ok := c.inflight[akid]
	if !ok {
		call = &inflightLookup{done: make(chan struct{})}
		c.inflight[akid] = call
		c.mu.Unlock()
		call.lookup, call.err = c.fetch(ctx, akid)
		c.mu.Lock()
		delete(c.inflight, akid)
		if call.err == nil {
			c.values[akid] = &cachedLookup{lookup: call.lookup, loadedAt: c.clock.Now()}
			c.last[akid] = call.lookup
		}
		close(call.done)
		c.mu.Unlock()
		return call.lookup, call.err
	}
	c.mu.Unlock()
	select {
	case <-call.done:
		return call.lookup, call.err
	case <-ctx.Done():
		return revocationLookup{}, ctx.Err()
	}
}

// forget drops what is remembered and stored of the issuer akid with its
// certificate (deleteCertificate, DclCertificateService.ts:912-933 at
// 2fc8945be). A cached lookup ends with its hour.
func (c *revocationCache) forget(ctx context.Context, akid string) {
	c.mu.Lock()
	delete(c.last, akid)
	delete(c.lookedUp, akid)
	c.mu.Unlock()
	c.records.remove(ctx, akid)
}

// removeUnused drops what is remembered and stored of every issuer nobody asked
// about for crlRetention (#removeUnusedCrls, DclCertificateService.ts:1951-1974
// at 2fc8945be).
func (c *revocationCache) removeUnused(ctx context.Context) {
	oldest := c.clock.Now().Add(-crlRetention).UnixMilli()
	c.mu.Lock()
	for akid, at := range c.lookedUp {
		if at < oldest {
			delete(c.lookedUp, akid)
			delete(c.last, akid)
		}
	}
	lookedUp := maps.Clone(c.lookedUp)
	c.mu.Unlock()
	c.records.removeUnused(ctx, lookedUp, oldest)
}

func (c *revocationCache) delete(akid string) {
	c.mu.Lock()
	delete(c.values, akid)
	c.mu.Unlock()
}

func (c *revocationCache) close() {
	c.mu.Lock()
	c.values = map[string]*cachedLookup{}
	c.mu.Unlock()
	c.records.close()
}

// IsRevoked implements attestation.PAAStore — isRevoked
// (DclCertificateService.ts:790-830 at 2fc8945be): the CRLs the ledger names
// for the authority akid, fetched and validated on first use and again an hour
// later, list serial (the DER INTEGER content) under the issuer whose Name has
// the DER issuer, or under any with a nil one. While a new lookup fails, the
// last one of the authority answers; without one, and in an offline store, the
// answer is not revoked. The lookup after an incomplete one asks again. A ctx that has ended is
// an error, never "not revoked": the lookup, shared by every caller asking for akid
// meanwhile, runs bounded by revocationLookupTimeout but detached from this caller's
// cancellation, and the caller's ctx is checked after it.
func (s *CertificateStore) IsRevoked(ctx context.Context, akid, serial, issuer []byte) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	// The lookup was cut short by Close, so its false means nothing.
	// Mirrors matter.js packages/protocol/src/dcl/DclCertificateService.ts:795-798
	// at 2fc8945be.
	if s.isClosed() {
		return false, ErrStoreClosed
	}
	return s.revocations.revoked(ctx, akid, serial, issuer)
}

// revoked is IsRevoked on a store that is not closing.
func (c *revocationCache) revoked(ctx context.Context, akid, serial, issuer []byte) (bool, error) {
	id := hexUpper(akid)
	// An installed set answers first, offline too; it can only add
	// revocations. Mirrors matter.js
	// packages/protocol/src/dcl/DclCertificateService.ts:807-809 at 2fc8945be.
	if c.installedLists(id, serialValue(serial), issuer) {
		return true, nil
	}
	if c.ledger == nil {
		return false, nil
	}
	c.mu.Lock()
	c.lookedUp[id] = c.clock.Now().UnixMilli()
	c.mu.Unlock()
	lctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), revocationLookupTimeout)
	defer cancel()
	lookup, err := c.current(lctx, id)
	if cerr := ctx.Err(); cerr != nil {
		return false, cerr
	}
	if err != nil {
		// Not known to be revoked; fetch logged why
		// (DclCertificateService.ts:815-822 at 2fc8945be).
		return false, nil //nolint:nilerr // matter.js answers an unreachable CRL with not revoked
	}
	if !lookup.complete {
		c.delete(id)
	}
	return anyLists(lookup.entries, serial, issuer), nil
}

// fetch is #fetchAndValidateRevocation (DclCertificateService.ts:1664-1753 at
// 2fc8945be): the issuer's CRL distribution points, each processed, and the
// CRLs in use stored. NOT_FOUND is no CRL (cached); a transient failure that
// left nothing usable is an error (not cached). A point whose stored CRL stands
// in for its download did not fail.
func (c *revocationCache) fetch(ctx context.Context, akid string) (revocationLookup, error) {
	empty := revocationLookup{complete: true}
	client := withTimeout(c.ledger, revocationTimeout)
	points, err := client.RevocationPointsByIssuer(ctx, akid)
	if err != nil {
		if dcl.IsNotFound(err) {
			c.log.DebugContext(ctx, "dcl.revocation.none", slog.String("akid", akid))
			c.records.remove(ctx, akid)
			return empty, nil
		}
		c.log.WarnContext(ctx, "dcl.revocation.lookup_failed", slog.String("akid", akid), slog.Any("err", err),
			slog.String("message", "No answer of the ledger on revocations of AKID "+akid+"; the next check asks again"))
		return revocationLookup{}, err
	}
	// A ledger's answer is not trusted to match the query (§11.23.11.7).
	var crlPoints []dcl.RevocationPoint
	for i := range points {
		if p := &points[i]; p.RevocationType == dcl.RevocationTypeCRL && normalizeKeyID(p.IssuerSubjectKeyID) == akid {
			crlPoints = append(crlPoints, *p)
		}
	}
	if len(crlPoints) == 0 {
		c.records.remove(ctx, akid)
		return empty, nil
	}
	listed := crlPoints
	crlPoints, perVID, cut := c.boundPoints(akid, listed)
	stored := c.records.load(ctx, akid)
	results := c.processPoints(ctx, crlPoints, perVID, stored)
	var lookup revocationLookup
	inUse := storedCRLs{}
	transient := 0
	for i := range results {
		p, r := &crlPoints[i], &results[i]
		if r.err == nil {
			lookup.entries = append(lookup.entries, r.crl.entry)
			inUse[p.DataURL] = r.crl.der
			c.reportOutdated(ctx, p.DataURL, r.crl)
			continue
		}
		rej := isRejected(r.err)
		if !rej {
			transient++
		}
		kind, verb := crlFailed, "Failed to process"
		if rej {
			kind, verb = crlRejected, "Ignoring"
		}
		c.reportOnce(ctx, crlReport{kind, p.DataURL}, "", "dcl.revocation.point_failed", slog.String("akid", p.IssuerSubjectKeyID), slog.String("url", p.DataURL),
			slog.Any("err", r.err), slog.String("message", verb+" revocation point for "+p.IssuerSubjectKeyID+" at "+p.DataURL))
	}
	// What is stored of a listed point without a usable CRL stays, for a later
	// lookup.
	for i := range listed {
		url := listed[i].DataURL
		if der, ok := stored[url]; ok && inUse[url] == nil {
			inUse[url] = der
		}
	}
	c.records.save(ctx, akid, inUse)
	if len(lookup.entries) == 0 && transient > 0 {
		return revocationLookup{}, dclErrorf("No CRL of AKID %s could be downloaded", akid)
	}
	lookup.complete = transient == 0 && !cut
	return lookup, nil
}

// acceptedCRL is a CRL the checks of Matter Core §6.2.4.1 let through (AcceptedCrl,
// DclCertificateService.ts:218-223 at 2fc8945be): what it revokes, its DER, and
// the times that decide which of two is newer and whether one is outdated.
type acceptedCRL struct {
	entry      revocationEntry
	der        []byte
	thisUpdate time.Time
	nextUpdate *time.Time // nil when the CRL does not say
}

// pointResult is what one distribution point gave.
type pointResult struct {
	crl acceptedCRL
	err error
}

// processPoints processes every point, with at most maxConcurrentCRLDownloads
// downloads open. No entry is left out: one issuer's revocations can be spread
// over more than one CRL (§6.2.4.1); step 7.b applies to entries sharing
// VendorID and IssuerSubjectKeyID (§11.23.11.8).
func (c *revocationCache) processPoints(ctx context.Context, points []dcl.RevocationPoint, perVID map[datatype.VendorID]int, stored storedCRLs) []pointResult {
	results := make([]pointResult, len(points))
	var wg sync.WaitGroup
	slots := make(chan struct{}, maxConcurrentCRLDownloads)
	for i := range points {
		// A point that gets no slot before the lookup's time is up is processed
		// all the same: its download fails at once, and its stored CRL answers.
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
			slots <- struct{}{}
		}
		wg.Go(func() {
			defer func() { <-slots }()
			p := points[i]
			results[i].crl, results[i].err = c.processRevocationPoint(ctx, p, perVID[p.VID] > 1, stored[p.DataURL])
		})
	}
	wg.Wait()
	return results
}

// boundPoints is points up to maxCRLPointsPerIssuer — cut when some were
// dropped, logged once — and the number of them per vendor, counted once
// for step 7.b.
func (c *revocationCache) boundPoints(akid string, points []dcl.RevocationPoint) (_ []dcl.RevocationPoint, perVID map[datatype.VendorID]int, cut bool) {
	if cut = len(points) > maxCRLPointsPerIssuer; cut {
		c.log.Warn("dcl.revocation.too_many_points", slog.String("akid", akid), slog.Int("count", len(points)),
			slog.Int("max", maxCRLPointsPerIssuer),
			slog.String("message", fmt.Sprintf("DCL lists %d CRL points for AKID %s; the first %d are used and the lookup is incomplete", len(points), akid, maxCRLPointsPerIssuer)))
		points = points[:maxCRLPointsPerIssuer]
	}
	perVID = map[datatype.VendorID]int{}
	for i := range points {
		perVID[points[i].VID]++
	}
	return points, perVID, cut
}

// processRevocationPoint is #processRevocationPoint
// (DclCertificateService.ts:1764-1819 at 2fc8945be): the signer chain, then the
// CRL to use: the download, or the stored one that the point gave at an earlier
// lookup. As long as the stored CRL passes the checks, what it revokes stays
// revoked although the download fails, is refused or carries an earlier issue
// date. A stored CRL whose issue date is still to come yields to any good
// download: a single wrong date would shut out all that follow.
func (c *revocationCache) processRevocationPoint(ctx context.Context, p dcl.RevocationPoint, partitioned bool, stored []byte) (acceptedCRL, error) {
	auth, err := c.anchorCRLSigner(p)
	if err != nil {
		if isRejected(err) {
			return acceptedCRL{}, err
		}
		return acceptedCRL{}, rejectedBy(err, "CRL signer certificate is unusable")
	}
	var previous *acceptedCRL
	if stored != nil {
		crl, err := authenticateCRL(p, stored, auth, partitioned)
		if err == nil {
			previous = &crl
		} else {
			c.log.DebugContext(ctx, "dcl.revocation.stored_refused", slog.String("url", p.DataURL), slog.Any("err", err),
				slog.String("message", "The stored CRL of "+p.DataURL+" no longer passes the checks and is not used"))
		}
	}
	downloaded, err := c.acceptDownload(ctx, p, auth, partitioned)
	if err == nil {
		c.forgetFailures(p.DataURL)
	}
	switch {
	case previous == nil:
		return downloaded, err
	case err != nil:
		c.reportOnce(ctx, crlReport{crlFallback, p.DataURL}, "", "dcl.revocation.fallback", slog.String("url", p.DataURL), slog.Any("err", err),
			slog.String("message", "No usable CRL from "+p.DataURL+"; the stored one, issued "+previous.thisUpdate.Format(time.RFC3339)+", stays in use"))
		return *previous, nil
	case previous.thisUpdate.After(downloaded.thisUpdate) && !previous.thisUpdate.After(c.clock.Now()):
		c.reportOnce(ctx, crlReport{crlOlder, p.DataURL}, downloaded.thisUpdate.Format(time.RFC3339), "dcl.revocation.older", slog.String("url", p.DataURL),
			slog.String("message", "The CRL at "+p.DataURL+", issued "+downloaded.thisUpdate.Format(time.RFC3339)+
				", is older than the stored one, issued "+previous.thisUpdate.Format(time.RFC3339)+", which stays in use"))
		return *previous, nil
	}
	return downloaded, nil
}

// crlReport is a condition of a distribution point that is logged.
type crlReport struct {
	kind crlReportKind
	url  string
}

type crlReportKind uint8

const (
	crlFailed   crlReportKind = iota // no answer to use, and no stored CRL
	crlRejected                      // refused under Matter Core §6.2.4.1, and no stored CRL
	crlFallback                      // the stored CRL stands in
	crlOlder                         // the download was issued before the stored CRL
	crlOutdated                      // the CRL in use may not list recent revocations
)

// reportOnce is #reportOnce (DclCertificateService.ts:1894-1902 at 2fc8945be):
// a warning the first time r is reported with of, and a debug line while it
// stays so. Only the last value of of is kept for r, so that what is remembered
// grows with the distribution points and not with the lists they publish.
func (c *revocationCache) reportOnce(ctx context.Context, r crlReport, of, name string, attrs ...slog.Attr) {
	level := slog.LevelWarn
	c.mu.Lock()
	if last, ok := c.reported[r]; ok && last == of {
		level = slog.LevelDebug
	}
	c.reported[r] = of
	c.mu.Unlock()
	c.log.LogAttrs(ctx, level, name, attrs...)
}

// forgetFailures is #forgetFailures (DclCertificateService.ts:1905-1909 at
// 2fc8945be): after a download that was accepted the next failure warns again.
func (c *revocationCache) forgetFailures(url string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, kind := range []crlReportKind{crlFailed, crlRejected, crlFallback} {
		delete(c.reported, crlReport{kind, url})
	}
}

// reportOutdated is #reportOutdatedCrl (DclCertificateService.ts:1874-1891 at
// 2fc8945be), what Matter Core §6.2.4.2 asks to be told: crl still revokes, but
// a device revoked since it was issued passes.
func (c *revocationCache) reportOutdated(ctx context.Context, url string, crl acceptedCRL) {
	now := c.clock.Now()
	var reasons []string
	if crl.nextUpdate == nil {
		reasons = append(reasons, "it names no next update")
	} else if crl.nextUpdate.Before(now) {
		reasons = append(reasons, "its successor was due "+crl.nextUpdate.Format(time.RFC3339))
	}
	if crl.thisUpdate.After(now) {
		reasons = append(reasons, "its issue date "+crl.thisUpdate.Format(time.RFC3339)+" is still to come; check the clock")
	}
	if len(reasons) == 0 {
		return
	}
	c.reportOnce(ctx, crlReport{crlOutdated, url}, crl.thisUpdate.Format(time.RFC3339), "dcl.revocation.outdated", slog.String("url", url),
		slog.String("message", "The CRL of "+url+" may miss recent revocations, so a revoked device may pass attestation: "+strings.Join(reasons, ", ")))
}

// acceptDownload is #downloadCrl (DclCertificateService.ts:1822-1868 at
// 2fc8945be): the CRL download, its size and digest, its authentication.
func (c *revocationCache) acceptDownload(ctx context.Context, p dcl.RevocationPoint, auth crlAuthority, partitioned bool) (acceptedCRL, error) {
	der, err := c.downloadCRL(ctx, p.DataURL, p.DataFileSize)
	if err != nil {
		return acceptedCRL{}, err
	}
	if p.DataFileSize > 0 && uint64(len(der)) != p.DataFileSize {
		return acceptedCRL{}, rejected("%d bytes stated, but the CRL has %d", p.DataFileSize, len(der))
	}
	if p.DataDigest != "" && p.DataDigestType != 0 {
		if h := otaimage.NewDigest(p.DataDigestType); h != nil {
			h.Write(der)
			if actual := base64.StdEncoding.EncodeToString(h.Sum(nil)); actual != p.DataDigest {
				return acceptedCRL{}, rejected("CRL digest mismatch: expected %s, got %s", p.DataDigest, actual)
			}
		} else {
			c.log.InfoContext(ctx, "dcl.revocation.digest_unsupported", slog.Int("type", int(p.DataDigestType)),
				slog.String("message", fmt.Sprintf("The CRL's digest is of the unknown type %d and is not checked", p.DataDigestType)))
		}
	}
	crl, err := authenticateCRL(p, der, auth, partitioned)
	if err != nil {
		if isRejected(err) {
			return acceptedCRL{}, err
		}
		return acceptedCRL{}, rejectedBy(err, "CRL from "+p.DataURL+" is malformed")
	}
	return crl, nil
}

// maxCRLSize bounds a CRL download: the point's DataFileSize up to it,
// and the whole body without one; 1 MiB holds any Matter CRL. A point that
// announces more is rejected before the download, since DataFileSize is
// the vendor's statement and must not raise the bound.
const maxCRLSize = 1 << 20

// downloadCRL fetches dataUrl (DclCertificateService.ts:1828-1836 at
// 2fc8945be): a client error is a rejection; statuses of 500 and above, 408
// and 429 are transient. The point's URL may be http or https: matter.js
// fetches it without a scheme check (DclCertificateService.ts:1828-1830), and
// the schema text it carries allows both schemes for the URL
// (Core §11.23.11.8;
// packages/types/src/dcl/device-attestation-revocation.ts:98-101 at
// 2fc8945be); either way the destination is guarded
// ([dcl.Client].AllowPrivateDestinations) and the CRL is authenticated by its
// signature. The body is read up to the point's DataFileSize plus one byte — a
// longer body then fails acceptDownload's size check — and, without a
// DataFileSize, up to maxCRLSize, past which it is a rejection. matter.js
// reads the whole body (DclCertificateService.ts:1828-1837, fetch and
// arrayBuffer) and rejects a size mismatch afterwards
// (DclCertificateService.ts:1840-1846); the bound keeps that verdict without
// buffering what a hostile CRL host sends past it.
func (c *revocationCache) downloadCRL(ctx context.Context, dataURL string, dataFileSize uint64) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, revocationTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, dataURL, http.NoBody)
	if err != nil {
		return nil, err
	}
	resp, err := ledgerURLClient(c.ledger).Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		msg := fmt.Sprintf("Failed to fetch CRL from %s: %d", dataURL, resp.StatusCode)
		if resp.StatusCode >= 500 || resp.StatusCode == http.StatusRequestTimeout || resp.StatusCode == http.StatusTooManyRequests {
			return nil, &dcl.Error{Message: msg}
		}
		return nil, rejected("%s", msg)
	}
	if dataFileSize > maxCRLSize {
		return nil, rejected("CRL from %s announces %d bytes, more than %d", dataURL, dataFileSize, maxCRLSize)
	}
	limit := uint64(maxCRLSize)
	if dataFileSize > 0 {
		limit = dataFileSize
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, int64(limit)+1)) //nolint:gosec // limit <= maxCRLSize
	if err != nil {
		return nil, err
	}
	if dataFileSize == 0 && uint64(len(body)) > limit {
		return nil, rejected("CRL from %s exceeds %d bytes", dataURL, limit)
	}
	return body, nil
}

// crlAuthority is CrlAuthority (DclCertificateService.ts:226-230 at 2fc8945be): the
// validated CRL signer and the Name of the authority whose revocations its CRL
// speaks for.
type crlAuthority struct {
	signer *attestcert.Cert
	name   []byte
}

// authenticateCRL is #authenticateCrl (DclCertificateService.ts:1991-2058 at
// 2fc8945be),
// Matter Core §6.2.4.1 steps 7-10.
func authenticateCRL(p dcl.RevocationPoint, crlDER []byte, auth crlAuthority, partitioned bool) (acceptedCRL, error) {
	crl, err := parseCRL(crlDER, auth.name)
	if err != nil {
		return acceptedCRL{}, err
	}
	// RFC 5280 §5.1.2.4. No date refuses a CRL: one past its nextUpdate, or
	// issued in the future, still revokes.
	if crl.thisUpdate == nil {
		return acceptedCRL{}, rejected("CRL from %s has no thisUpdate", p.DataURL)
	}
	// RFC 5280 §6.3.3; a delta CRL falls under it too.
	if crl.unsupportedCriticalExtension != "" {
		return acceptedCRL{}, rejected("CRL carries unsupported critical extension %s", crl.unsupportedCriticalExtension)
	}
	// Step 7.1.
	signerSKID := hexUpper(auth.signer.X509.SubjectKeyId)
	if crl.authorityKeyID != signerSKID {
		got := crl.authorityKeyID
		if got == "" {
			got = "(none)"
		}
		return acceptedCRL{}, rejected("CRL states the authority key %s, its signer has %s", got, signerSKID)
	}
	// RFC 5280 §5.1.2.3.
	if len(crl.issuer) == 0 || !sameName(crl.issuer, auth.signer.X509.RawSubject) {
		return acceptedCRL{}, rejected("CRL has another issuer name than its signer")
	}
	// Step 7.2.
	if partitioned && crl.issuingDistributionPointURI != p.DataURL {
		named := crl.issuingDistributionPointURI
		if named == "" {
			named = "no single URI"
		}
		return acceptedCRL{}, rejected("CRL from %s has siblings of the same issuer, and its Issuing Distribution Point names %s", p.DataURL, named)
	}
	// Step 8, the validation of RFC 5280 §6.3; its trust anchor is the signer
	// of the CRL.
	if crl.tbs == nil || crl.signatureAlgorithm == nil || crl.signatureValue == nil {
		return acceptedCRL{}, rejected("CRL from %s: signature or algorithm missing or malformed", p.DataURL)
	}
	if err := verifyCRLSignature(auth.signer.X509, crl.tbs, crl.signatureAlgorithm, crl.signatureValue); err != nil {
		return acceptedCRL{}, rejectedBy(err, "the CRL's signature does not verify with the CRLSignerCertificate")
	}
	// Steps 9-10, by the authority's name. In an indirect CRL the issuer's
	// differs.
	return acceptedCRL{
		entry: revocationEntry{serials: crl.serials, issuer: auth.name},
		der:   crlDER, thisUpdate: *crl.thisUpdate, nextUpdate: crl.nextUpdate,
	}, nil
}

// oidECDSAWithSHA256 is X962.EcdsaWithSHA256 (1.2.840.10045.4.3.2).
var oidECDSAWithSHA256 = asn1.ObjectIdentifier{1, 2, 840, 10045, 4, 3, 2}

// verifyCRLSignature is certificateSignatureOf and verifyCertificateSignature
// (kinds/CertificateSignature.ts:67-120) for an EC P-256 signer: the
// algorithm must be ecdsa-with-SHA256 (ML-DSA is PQC Phase 1, not
// admitted here) and the DER signature must verify over the TBS.
func verifyCRLSignature(signer *x509.Certificate, tbs, algorithm, value []byte) error {
	alg, err := derDecode(algorithm)
	if err != nil || len(alg.Elements) == 0 || alg.Elements[0].Tag != derObjectID {
		return errors.New("dcl: signature algorithm without an OID")
	}
	var oid asn1.ObjectIdentifier
	if _, err := asn1.Unmarshal(derEncode(alg.Elements[0]), &oid); err != nil || !oid.Equal(oidECDSAWithSHA256) {
		return fmt.Errorf("dcl: signature algorithm %s, want ecdsa-with-SHA256", strings.ToLower(hexUpper(alg.Elements[0].Bytes)))
	}
	key, err := attestation.P256Key(signer)
	if err != nil {
		return errors.New("dcl: an ecdsa-with-SHA256 signature needs an ECDSA-P256 signer key")
	}
	digest := sha256.Sum256(tbs)
	if !ecdsa.VerifyASN1(key, digest[:], value) {
		return errors.New("dcl: signature does not verify")
	}
	return nil
}

// anchorCRLSigner is #anchorCrlSigner (DclCertificateService.ts:2066-2148):
// whose key signs the list of p, and for which authority it speaks (Matter
// Core §6.2.4.1 steps 2-5 and 9, §11.23.11.6).
func (c *revocationCache) anchorCRLSigner(p dcl.RevocationPoint) (crlAuthority, error) {
	entrySKID := normalizeKeyID(p.IssuerSubjectKeyID)

	// Step 2. The delegator is a PAI and held to the PAI profile, as is a
	// PAI that signs for itself. A signer of a PAA entry, or one with a
	// delegator, may be a delegate, which is no CA: it needs its key usage
	// and key identifiers alone, and without basic constraints it reads as no
	// CA (acceptProfileViolation, DclCertificateService.ts:2069-2076 at
	// 2fc8945be).
	var delegator *attestcert.Cert
	if p.CRLSignerDelegator != "" {
		der, err := pemToDER(p.CRLSignerDelegator)
		if err != nil {
			return crlAuthority{}, err
		}
		if delegator, err = attestcert.Parse(der, attestcert.KindPAI, false); err != nil {
			return crlAuthority{}, err
		}
	}
	signerDER, err := pemToDER(p.CRLSignerCertificate)
	if err != nil {
		return crlAuthority{}, err
	}
	signerKind := attestcert.KindPAI
	if p.IsPAA {
		signerKind = attestcert.KindPAA
	}
	signer, err := attestcert.Parse(signerDER, signerKind, p.IsPAA || delegator != nil)
	if err != nil {
		return crlAuthority{}, err
	}
	selfSigned := sameName(signer.X509.RawSubject, signer.X509.RawIssuer) && signsItself(signer)
	if err := checkSignerForm(p, signer, delegator, selfSigned); err != nil {
		return crlAuthority{}, err
	}
	authority, err := c.crlAuthorityOf(p, signer, signerDER, delegator, selfSigned)
	if err != nil {
		return crlAuthority{}, err
	}
	if authoritySKID := hexUpper(authority.X509.SubjectKeyId); authoritySKID != entrySKID {
		return crlAuthority{}, rejected("CRL speaks for authority %s, the entry is of issuer %s", authoritySKID, entrySKID)
	}
	return crlAuthority{signer: signer, name: authority.X509.RawSubject}, nil
}

// checkSignerForm is the part of #anchorCrlSigner at
// DclCertificateService.ts:2080-2105: the signer forms of §11.23.11.6 and the
// vendor and product of §6.2.4.1 steps 3-4.
func checkSignerForm(p dcl.RevocationPoint, signer, delegator *attestcert.Cert, selfSigned bool) error {
	// RFC 5280 §6.3.3(f), then the CA flag by form (§11.23.11.6).
	if signer.X509.KeyUsage&x509.KeyUsageCRLSign == 0 {
		return rejected("CRL signer may not sign CRLs, its key usage has no cRLSign")
	}
	delegated := delegator != nil
	if p.IsPAA {
		delegated = !selfSigned
	}
	if signer.X509.IsCA == delegated {
		if delegated {
			return rejected("delegated CRL signer is a CA")
		}
		return rejected("CRL signer without a delegator is no CA, so neither PAA nor PAI")
	}
	// Steps 3.1 and 4.1; only a PAA may lack the VendorID.
	vidHolder := signer
	if !p.IsPAA && delegator != nil {
		vidHolder = delegator
	}
	if vid := vidHolder.VendorID; (vid != nil || !p.IsPAA) && (vid == nil || *vid != p.VID) {
		return rejected("CRL signer is of vendor %s, the entry of vendor %d", idText(vid), p.VID)
	}
	// The PAI's ProductID; the entry's absent ProductID reads as 0, which a
	// PAI may state too.
	if !p.IsPAA && vidHolder.ProductID != nil && *vidHolder.ProductID != p.PID {
		return rejected("CRL signer is of product %d, the entry of product %d", *vidHolder.ProductID, p.PID)
	}
	return nil
}

// crlAuthorityOf finds whose certificates the CRL may revoke (§6.2.4.1 steps 5
// and 9; DclCertificateService.ts:2107-2140). A PAA signing for itself must be
// the approved one byte for byte.
func (c *revocationCache) crlAuthorityOf(p dcl.RevocationPoint, signer *attestcert.Cert, signerDER []byte, delegator *attestcert.Cert, selfSigned bool) (*attestcert.Cert, error) {
	switch {
	case p.IsPAA && selfSigned:
		approved, err := c.trustedPAADER(hexUpper(signer.X509.SubjectKeyId))
		if err != nil {
			return nil, err
		}
		if !bytes.Equal(approved, signerDER) {
			return nil, rejected("self-signed CRL signer differs from the approved PAA of that key")
		}
		return signer, nil
	case p.IsPAA:
		// A delegate, issued by the PAA the entry names.
		paa, err := c.trustedPAA(normalizeKeyID(p.IssuerSubjectKeyID))
		if err != nil {
			return nil, err
		}
		if err := assertIssuedBy(signer, paa); err != nil {
			return nil, err
		}
		return paa, nil
	case selfSigned:
		return nil, rejected("self-signed CRL signer for a PAI")
	}
	// The entry's issuer is a PAI here, which signed the CRL or
	// had a delegate sign it.
	pai := signer
	if delegator != nil {
		pai = delegator
		if err := assertIssuedBy(signer, delegator); err != nil {
			return nil, err
		}
	}
	if len(pai.X509.AuthorityKeyId) == 0 {
		return nil, rejected("PAI of the CRL has no authority key identifier")
	}
	paa, err := c.trustedPAA(hexUpper(pai.X509.AuthorityKeyId))
	if err != nil {
		return nil, err
	}
	if err := assertIssuedBy(pai, paa); err != nil {
		return nil, err
	}
	return pai, nil
}

// trustedPAA is Paa.fromAsn1 of #trustedPaaDer.
func (c *revocationCache) trustedPAA(skid string) (*attestcert.Cert, error) {
	der, err := c.trustedPAADER(skid)
	if err != nil {
		return nil, err
	}
	return attestcert.Parse(der, attestcert.KindPAA, false)
}

func idText(id *datatype.VendorID) string {
	if id == nil {
		return "undefined"
	}
	return strconv.FormatUint(uint64(*id), 10)
}

// signsItself is #signsItself (DclCertificateService.ts:2151-2158).
func signsItself(c *attestcert.Cert) bool {
	key, err := attestation.P256Key(c.X509)
	return err == nil && attestation.VerifySignedBy(c.X509, key) == nil
}

// trustedPAADER is #trustedPaaDer (DclCertificateService.ts:2160-2166): the
// stored PAA with that key identifier, test PAAs honoured; an entry of another
// kind is a rejection, an absent one an error.
func (c *revocationCache) trustedPAADER(skid string) ([]byte, error) {
	e, ok := c.trusted(skid)
	if ok && e.kind() != KindPAA {
		return nil, rejected("CRL signer leads to %s, a trusted certificate of another kind", skid)
	}
	if !ok {
		return nil, dclErrorf("Certificate not found (skid %s)", skid)
	}
	return e.DER, nil
}

// assertIssuedBy rejects a pair of certificates that does not chain: by key
// usage, by name or by signature (#assertIssuedBy,
// DclCertificateService.ts:2169-2182).
func assertIssuedBy(subject, issuer *attestcert.Cert) error {
	// RFC 5280 §6.1.4(n).
	if issuer.X509.KeyUsage&x509.KeyUsageCertSign == 0 {
		return rejected("an issuer above the CRL signer may not sign certificates, its key usage has no keyCertSign")
	}
	if !sameName(subject.X509.RawIssuer, issuer.X509.RawSubject) {
		return rejected("CRL signer's chain is broken, issuer and subject differ")
	}
	key, err := attestation.P256Key(issuer.X509)
	if err == nil {
		err = attestation.VerifySignedBy(subject.X509, key)
	}
	if err != nil {
		return rejectedBy(err, "CRL signer's chain is broken, a signature does not verify")
	}
	return nil
}

// Revocations of the host's own: matter.js's installRevocations and
// installedRevocations
// (packages/protocol/src/dcl/DclCertificateService.ts:725-772) and
// parseRevocationSet (DclCertificateService.ts:2184-2217).

// RevocationSetEntry is what InstallRevocations takes per authority
// (DclCertificateService.RevocationSetEntry,
// DclCertificateService.ts:2500-2512).
type RevocationSetEntry struct {
	// IssuerSubjectKeyID names the authority; colons between the bytes are
	// allowed.
	IssuerSubjectKeyID string
	// IssuerName is base64 of the issuer's Name DER; "" matches on the key
	// identifier alone.
	IssuerName string
	// RevokedSerialNumbers are hex, with or without colons.
	RevokedSerialNumbers []string
}

// InstalledRevocation is DclCertificateService.InstalledRevocation
// (DclCertificateService.ts:2537-2540), as
// [CertificateStore.InstalledRevocations] reports it.
type InstalledRevocation struct {
	// Serials are the revoked serial numbers, big-endian without leading zero
	// bytes, in ascending order of their bytes.
	Serials [][]byte
	// Issuer is the DER of the issuer's Name, nil when the entry states none
	// and empty when it states a blank one.
	Issuer []byte
}

// ErrInvalidRevocationSet wraps every refusal of [ParseRevocationSet] and
// [CertificateStore.InstallRevocations] (matter.js ImplementationError).
var ErrInvalidRevocationSet = errors.New("dcl: invalid revocation set")

// ErrStoreClosed is IsRevoked's answer on a store that is closing or
// closed — matter.js's ClosedError (DclCertificateService.ts:787-791) — and
// that of a [CertificateStore.Update] Close cut short.
var ErrStoreClosed = errors.New("dcl: certificate store closed")

func revocationSetErrorf(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalidRevocationSet, fmt.Sprintf(format, args...))
}

// serialValue is a serial number without its leading zero bytes, one zero byte
// for zero, so a certificate's DER INTEGER content (00E1…) and a set's number
// (E1…) agree (canonicalSerial, DclCertificateService.ts:345-349).
func serialValue(serial []byte) []byte {
	if v := bytes.TrimLeft(serial, "\x00"); len(v) > 0 {
		return v
	}
	return []byte{0}
}

// statedHex is statedHex (DclCertificateService.ts:83-91): a field without
// colons, refused unless it is a non-empty, even number of hex digits.
func statedHex(value, field string, index int) ([]byte, error) {
	stated := strings.ReplaceAll(value, ":", "")
	b, err := hex.DecodeString(stated)
	if stated == "" || err != nil {
		return nil, revocationSetErrorf("Revocation set, entry %d: %s is %q, want hex digits, an even number", index, field, stated)
	}
	return b, nil
}

// statedIssuerName is statedIssuerName and issuerDnOf
// (DclCertificateService.ts:106-136): the Name DER an entry states as base64,
// nil when it states none, empty when it states only whitespace.
func statedIssuerName(value string, index int) ([]byte, error) {
	if value == "" {
		return nil, nil
	}
	name, err := forgivingBase64(value)
	if err != nil {
		return nil, revocationSetErrorf("Revocation set, entry %d: issuer_name is no base64: %v", index, err)
	}
	return name, nil
}

// forgivingBase64 is atob, which Bytes.fromBase64 (packages/general/src/
// util/Bytes.ts:115-123) decodes with: ASCII whitespace dropped, padding
// optional.
func forgivingBase64(s string) ([]byte, error) {
	s = strings.Map(func(r rune) rune {
		if strings.ContainsRune(" \t\n\f\r", r) {
			return -1
		}
		return r
	}, s)
	if len(s)%4 == 0 {
		s = strings.TrimSuffix(strings.TrimSuffix(s, "="), "=")
	}
	return base64.RawStdEncoding.DecodeString(s)
}

// InstallRevocations makes isRevoked answer true for the serials of entries,
// before it asks the ledger (installRevocations,
// DclCertificateService.ts:725-758). It is for a host with a source of its
// own, which it has to trust: nothing here is signed. Entries live in memory,
// until the store closes; a host installs them again at each start. All or
// none are installed; an entry already there changes nothing. IssuerName is
// optional and narrows the match.
func (s *CertificateStore) InstallRevocations(entries []RevocationSetEntry) error {
	type read struct {
		akid    string
		issuer  []byte
		serials [][]byte
	}
	reads := make([]read, 0, len(entries))
	for i := range entries {
		e := &entries[i]
		akid, err := statedHex(e.IssuerSubjectKeyID, "issuerSubjectKeyId", i)
		if err != nil {
			return err
		}
		issuer, err := statedIssuerName(e.IssuerName, i)
		if err != nil {
			return err
		}
		r := read{akid: hexUpper(akid), issuer: issuer, serials: make([][]byte, len(e.RevokedSerialNumbers))}
		for j, serial := range e.RevokedSerialNumbers {
			stated, err := statedHex(serial, fmt.Sprintf("revokedSerialNumbers[%d]", j), i)
			if err != nil {
				return err
			}
			r.serials[j] = serialValue(stated)
		}
		reads = append(reads, r)
	}
	c := s.revocations
	c.mu.Lock()
	for _, r := range reads {
		installed := c.installed[r.akid]
		k := slices.IndexFunc(installed, func(e revocationEntry) bool {
			return bytes.Equal(e.issuer, r.issuer) && (e.issuer == nil) == (r.issuer == nil)
		})
		if k < 0 {
			installed = append(installed, revocationEntry{serials: serialSet{}, issuer: r.issuer})
			k = len(installed) - 1
			c.installed[r.akid] = installed
		}
		for _, serial := range r.serials {
			installed[k].serials.add(serial)
		}
	}
	authorities := len(c.installed)
	c.mu.Unlock()
	if len(reads) > 0 {
		s.log.Info("dcl.revocation.installed", slog.Int("entries", len(reads)), slog.Int("authorities", authorities),
			slog.String("message", "Revocations installed that do not come from the ledger"))
	}
	return nil
}

// InstalledRevocations returns a copy of what InstallRevocations holds, the
// serial numbers by the key identifier of their authority
// (installedRevocations, DclCertificateService.ts:765-772).
func (s *CertificateStore) InstalledRevocations() map[string][]InstalledRevocation {
	c := s.revocations
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make(map[string][]InstalledRevocation, len(c.installed))
	for akid, entries := range c.installed {
		list := make([]InstalledRevocation, len(entries))
		for i, e := range entries {
			serials := make([][]byte, 0, len(e.serials))
			for _, serial := range slices.Sorted(maps.Keys(e.serials)) {
				serials = append(serials, []byte(serial))
			}
			list[i] = InstalledRevocation{Serials: serials, Issuer: bytes.Clone(e.issuer)}
		}
		out[akid] = list
	}
	return out
}

func (c *revocationCache) installedLists(akid string, serial, issuer []byte) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return anyLists(c.installed[akid], serial, issuer)
}

// ParseRevocationSet reads the JSON of connectedhomeip's
// generate_revocation_set.py for InstallRevocations: a host that runs the
// script itself needs no ledger for revocations (parseRevocationSet,
// DclCertificateService.ts:2190-2217). Members it has no use for do no harm;
// member names must match in case.
func ParseRevocationSet(data []byte) ([]RevocationSetEntry, error) {
	if !json.Valid(data) {
		var v any
		return nil, revocationSetErrorf("Revocation set is not JSON: %v", json.Unmarshal(data, &v))
	}
	list, ok := jsonAs[[]json.RawMessage](data, '[')
	if !ok {
		return nil, revocationSetErrorf("Revocation set is no array of entries")
	}
	out := make([]RevocationSetEntry, len(list))
	for i, item := range list {
		// A map keeps the keys' case; the fields of a struct would match
		// another one.
		fields, ok := jsonAs[map[string]json.RawMessage](item, '{')
		if !ok {
			return nil, revocationSetErrorf("Revocation set, entry %d: no object", i)
		}
		var err error
		if out[i], err = parseRevocationSetEntry(fields, i); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func parseRevocationSetEntry(fields map[string]json.RawMessage, index int) (RevocationSetEntry, error) {
	const setType = "revocation_set"
	if stated, ok := fields["type"]; ok {
		text, isText := jsonAs[string](stated, '"')
		if !isText {
			text = string(stated)
		}
		if !isText || text != setType {
			return RevocationSetEntry{}, revocationSetErrorf("Revocation set, entry %d: the type is %q, want %q", index, text, setType)
		}
	}
	stated := func(raw json.RawMessage, field string) (string, error) {
		text, ok := jsonAs[string](raw, '"')
		if !ok {
			return "", revocationSetErrorf("Revocation set, entry %d: %s is no string", index, field)
		}
		return text, nil
	}
	hexField := func(raw json.RawMessage, field string) (string, error) {
		text, err := stated(raw, field)
		if err != nil {
			return "", err
		}
		if _, err := statedHex(text, field, index); err != nil {
			return "", err
		}
		return strings.ReplaceAll(text, ":", ""), nil
	}
	var e RevocationSetEntry
	var err error
	if e.IssuerSubjectKeyID, err = hexField(fields["issuer_subject_key_id"], "issuer_subject_key_id"); err != nil {
		return RevocationSetEntry{}, err
	}
	if name, ok := fields["issuer_name"]; ok {
		if e.IssuerName, err = stated(name, "issuer_name"); err != nil {
			return RevocationSetEntry{}, err
		}
		if _, err := statedIssuerName(e.IssuerName, index); err != nil {
			return RevocationSetEntry{}, err
		}
	}
	serials, ok := jsonAs[[]json.RawMessage](fields["revoked_serial_numbers"], '[')
	if !ok {
		return RevocationSetEntry{}, revocationSetErrorf("Revocation set, entry %d: revoked_serial_numbers is no list", index)
	}
	e.RevokedSerialNumbers = make([]string, len(serials))
	for j, serial := range serials {
		if e.RevokedSerialNumbers[j], err = hexField(serial, fmt.Sprintf("revoked_serial_numbers[%d]", j)); err != nil {
			return RevocationSetEntry{}, err
		}
	}
	return e, nil
}

// jsonAs decodes a value of the JSON type that begins with open; false for
// any other type, null and an absent value among them.
func jsonAs[T any](raw json.RawMessage, open byte) (v T, ok bool) {
	raw = bytes.TrimLeft(raw, " \t\r\n")
	if len(raw) == 0 || raw[0] != open {
		return v, false
	}
	ok = json.Unmarshal(raw, &v) == nil
	return v, ok
}
