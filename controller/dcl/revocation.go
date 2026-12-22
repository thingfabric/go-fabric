// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package dcl

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/asn1"
	"encoding/base64"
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
)

// The CRL revocation check of DclCertificateService.isRevoked
// (DclCertificateService.ts:691-726) and its lazy, hour-long cache
// (:302-326, :1434-1747), Matter Core §6.2.4.1.

// revocationCacheExpiry is the cache's expiration, Hours(1) (:322-326);
// an entry lives an hour past its last use (AsyncCache, packages/general/
// src/util/Cache.ts:72-78, :114-137).
const revocationCacheExpiry = time.Hour

// revocationTimeout bounds each request of a revocation lookup, Seconds(3)
// (:1436).
const revocationTimeout = 3 * time.Second

// maxConcurrentCRLDownloads bounds the CRL downloads one lookup holds
// open at once, and revocationLookupTimeout the whole lookup: the ledger
// lists an issuer's distribution points without a bound of its own, and
// each download costs a connection and up to maxCRLSize. matter.js starts
// them all at once (Promise.allSettled over crlPoints,
// DclCertificateService.ts:1587-1593 at effbe2151) under no total bound
// (review II, R2-P3-net-05). A lookup the bound cuts short is incomplete:
// not cached, its CRLs that did arrive still count.
const (
	maxConcurrentCRLDownloads = 4
	revocationLookupTimeout   = 10 * time.Second
)

// maxCRLPointsPerIssuer bounds the CRL distribution points one lookup uses
// of the points the ledger lists for one issuer. The ledger's answer
// admits about 10⁵ points within its body bound; past this number the
// rest are not used and the lookup counts as incomplete — not cached (so
// each lookup costs the bound's downloads again), logged once (review II,
// R2-P6-bound-1905; an Ahead-of-matter.js row: matter.js downloads every
// point, DclCertificateService.ts:1575-1579, :1587-1596 at effbe2151). The
// value 64 is this module's judgement, not a measured figure: the revocations
// of one issuer can be spread over more than one CRL (§6.2.4.1), and 64 is
// meant to sit above any such split.
const maxCRLPointsPerIssuer = 64

// revocationEntry is DclCertificateService.RevocationEntry (:2117-2120):
// one authority's revoked serials (uppercase hex) and the DER of its Name,
// nil for an installed entry that names no issuer.
type revocationEntry struct {
	serials map[string]struct{}
	issuer  []byte
}

// issuerQuery is the issuer name a certificate is asked under: stated, and
// its DER, nil when what was stated is no hex.
type issuerQuery struct {
	stated bool
	name   []byte
}

// queryIssuer reads the uppercase hex of a Name, "" for no name.
func queryIssuer(dn string) issuerQuery {
	name, ok := decodeHex(dn)
	if !ok {
		name = nil
	}
	return issuerQuery{stated: dn != "", name: name}
}

// lists reports whether the entry is for the issuer and names the serial
// (:229-247 at effbe2151): an entry or a query without an issuer name
// matches any issuer, and a name that is no hex matches no named entry.
func (e *revocationEntry) lists(serial string, issuer issuerQuery) bool {
	if _, ok := e.serials[serial]; !ok {
		return false
	}
	return !issuer.stated || len(e.issuer) == 0 || (issuer.name != nil && sameName(e.issuer, issuer.name))
}

func anyLists(entries []revocationEntry, serial string, issuer issuerQuery) bool {
	return slices.ContainsFunc(entries, func(e revocationEntry) bool { return e.lists(serial, issuer) })
}

// revocationLookup is RevocationLookup (:153-156): incomplete when a
// distribution point failed transiently.
type revocationLookup struct {
	entries  []revocationEntry
	complete bool
}

// crlRejectedError is CrlRejectedError (:165-166): a distribution point
// passed over under §6.2.4.1; another download would end the same way.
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
	lastUsed time.Time
}

type inflightLookup struct {
	done   chan struct{}
	lookup revocationLookup
	err    error
}

// revocationCache answers which certificates are revoked: from the sets
// installed from outside the ledger, and from the CRLs the ledger names,
// each issuer's looked up on first use. A lookup is the AsyncCache's value
// by authority key identifier: reused while used within the hour, one fill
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

	// mu guards the fields below.
	mu       sync.Mutex
	values   map[string]*cachedLookup
	inflight map[string]*inflightLookup
	// installed is #installedRevocations (DclCertificateService.ts:319-320):
	// revocation information supplied out of band, by normalized AKID, for
	// the life of the store and never persisted.
	installed map[string][]revocationEntry
}

// newRevocationCache is the revocation side of the trust store s.
func newRevocationCache(s *CertificateStore) *revocationCache {
	return &revocationCache{
		ledger: s.opts.Client, clock: s.clock, log: s.log, trusted: s.lookup,
		values: map[string]*cachedLookup{}, inflight: map[string]*inflightLookup{}, installed: map[string][]revocationEntry{},
	}
}

// get is the lookup of akid. Every entry unused for the hour goes at each
// call, not only one asked again, so an authority never asked again does
// not keep its lookup for the life of the store (review II,
// R2-P6-bound-1904).
func (c *revocationCache) get(ctx context.Context, akid string) (revocationLookup, error) {
	now := c.clock.Now()
	c.mu.Lock()
	maps.DeleteFunc(c.values, func(_ string, v *cachedLookup) bool { return now.Sub(v.lastUsed) >= revocationCacheExpiry })
	if v, ok := c.values[akid]; ok {
		v.lastUsed = now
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
			c.values[akid] = &cachedLookup{lookup: call.lookup, lastUsed: c.clock.Now()}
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

func (c *revocationCache) delete(akid string) {
	c.mu.Lock()
	delete(c.values, akid)
	c.mu.Unlock()
}

func (c *revocationCache) close() {
	c.mu.Lock()
	c.values = map[string]*cachedLookup{}
	c.mu.Unlock()
}

// IsRevoked implements attestation.PAAStore — isRevoked (:691-726): the
// CRLs the ledger names for the authority akid, fetched and validated on
// first use and cached for an hour, list serial (the DER INTEGER content)
// under the issuer issuerDN (uppercase hex of its Name DER). An offline
// store, or a lookup that failed, reports not revoked; a lookup that was
// incomplete is not kept. A ctx that has ended is an error, never "not
// revoked" (E7): the lookup, shared by every caller asking for akid
// meanwhile, runs bounded by revocationLookupTimeout but detached from
// this caller's cancellation, and the caller's ctx is checked after it.
func (s *CertificateStore) IsRevoked(ctx context.Context, akid, serial []byte, issuerDN string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	// A closing store must not answer "not revoked" for a lookup it never
	// ran. Mirrors matter.js
	// packages/protocol/src/dcl/DclCertificateService.ts:714-717 at effbe2151.
	if s.isClosed() {
		return false, ErrStoreClosed
	}
	return s.revocations.revoked(ctx, akid, serial, queryIssuer(issuerDN))
}

// revoked is IsRevoked on a store that is not closing.
func (c *revocationCache) revoked(ctx context.Context, akid, serial []byte, issuer issuerQuery) (bool, error) {
	id := hexUpper(akid)
	// An installed set answers first, offline too; it can only add
	// revocations. Mirrors matter.js
	// packages/protocol/src/dcl/DclCertificateService.ts:726-728 at effbe2151.
	if c.installedLists(id, canonicalSerial(hexUpper(serial)), issuer) {
		return true, nil
	}
	if c.ledger == nil {
		return false, nil
	}
	lctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), revocationLookupTimeout)
	defer cancel()
	lookup, err := c.get(lctx, id)
	if cerr := ctx.Err(); cerr != nil {
		return false, cerr
	}
	if err != nil {
		// The fetch logged the cause; an unreachable CRL is not-revoked
		// (:734-740 at effbe2151).
		return false, nil //nolint:nilerr // matter.js answers an unreachable CRL with not revoked
	}
	if !lookup.complete {
		c.delete(id)
	}
	return anyLists(lookup.entries, hexUpper(serial), issuer), nil
}

// fetch is #fetchAndValidateRevocation (:1434-1504):
// the issuer's CRL distribution points, each processed; NOT_FOUND is no
// CRL (cached), a transient failure that left nothing usable an error (not
// cached).
func (c *revocationCache) fetch(ctx context.Context, akid string) (revocationLookup, error) {
	empty := revocationLookup{complete: true}
	client := withTimeout(c.ledger, revocationTimeout)
	points, err := client.RevocationPointsByIssuer(ctx, akid)
	if err != nil {
		if dcl.IsNotFound(err) {
			c.log.DebugContext(ctx, "dcl.revocation.none", slog.String("akid", akid))
			return empty, nil
		}
		c.log.WarnContext(ctx, "dcl.revocation.lookup_failed", slog.String("akid", akid), slog.Any("err", err),
			slog.String("message", "DCL revocation lookup failed for AKID "+akid+" (will retry on next check)"))
		return revocationLookup{}, err
	}
	// CRL entries for exactly the issuer asked about (§11.23.11.7).
	var crlPoints []dcl.RevocationPoint
	for i := range points {
		if p := &points[i]; p.RevocationType == dcl.RevocationTypeCRL && normalizeKeyID(p.IssuerSubjectKeyID) == akid {
			crlPoints = append(crlPoints, *p)
		}
	}
	if len(crlPoints) == 0 {
		return empty, nil
	}
	crlPoints, perVID, cut := c.boundPoints(akid, crlPoints)
	// No entry is left out: one issuer's revocations can be spread over more
	// than one CRL (§6.2.4.1); step 7.b applies to entries sharing VendorID
	// and IssuerSubjectKeyID (§11.23.11.8).
	type result struct {
		entry revocationEntry
		err   error
	}
	results := make([]result, len(crlPoints))
	var wg sync.WaitGroup
	slots := make(chan struct{}, maxConcurrentCRLDownloads)
	for i := range crlPoints {
		p := crlPoints[i]
		if err := ctx.Err(); err != nil {
			results[i] = result{err: err}
			continue
		}
		sameVID := perVID[p.VID]
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
			results[i] = result{err: ctx.Err()}
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-slots }()
			e, err := c.processRevocationPoint(ctx, p, sameVID > 1)
			results[i] = result{e, err}
		}()
	}
	wg.Wait()
	var lookup revocationLookup
	transient := 0
	for i := range results {
		r := &results[i]
		if r.err == nil {
			lookup.entries = append(lookup.entries, r.entry)
			continue
		}
		rej := isRejected(r.err)
		if !rej {
			transient++
		}
		verb := "Failed to process"
		if rej {
			verb = "Ignoring"
		}
		c.log.WarnContext(ctx, "dcl.revocation.point_failed", slog.String("akid", crlPoints[i].IssuerSubjectKeyID), slog.String("url", crlPoints[i].DataURL),
			slog.Any("err", r.err), slog.String("message", verb+" revocation point for "+crlPoints[i].IssuerSubjectKeyID+" at "+crlPoints[i].DataURL))
	}
	if len(lookup.entries) == 0 && transient > 0 {
		return revocationLookup{}, dclErrorf("All CRL downloads failed for AKID %s", akid)
	}
	lookup.complete = transient == 0 && !cut
	return lookup, nil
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

// processRevocationPoint is #processRevocationPoint (:1510-1565): the
// signer chain, the CRL download, its size and digest, its authentication.
func (c *revocationCache) processRevocationPoint(ctx context.Context, p dcl.RevocationPoint, partitioned bool) (revocationEntry, error) {
	auth, err := c.anchorCRLSigner(p)
	if err != nil {
		if isRejected(err) {
			return revocationEntry{}, err
		}
		return revocationEntry{}, rejectedBy(err, "CRL signer certificate is unusable")
	}
	crl, err := c.downloadCRL(ctx, p.DataURL, p.DataFileSize)
	if err != nil {
		return revocationEntry{}, err
	}
	if p.DataFileSize > 0 && uint64(len(crl)) != p.DataFileSize {
		return revocationEntry{}, rejected("CRL size mismatch: expected %d bytes, got %d", p.DataFileSize, len(crl))
	}
	if p.DataDigest != "" && p.DataDigestType != 0 {
		if h := otaimage.NewDigest(p.DataDigestType); h != nil {
			h.Write(crl)
			if actual := base64.StdEncoding.EncodeToString(h.Sum(nil)); actual != p.DataDigest {
				return revocationEntry{}, rejected("CRL digest mismatch: expected %s, got %s", p.DataDigest, actual)
			}
		} else {
			c.log.InfoContext(ctx, "dcl.revocation.digest_unsupported", slog.Int("type", int(p.DataDigestType)),
				slog.String("message", fmt.Sprintf("Skipping CRL digest verification: unsupported digest type %d", p.DataDigestType)))
		}
	}
	entry, err := authenticateCRL(p, crl, auth, partitioned)
	if err != nil {
		if isRejected(err) {
			return revocationEntry{}, err
		}
		return revocationEntry{}, rejectedBy(err, "CRL from "+p.DataURL+" is malformed")
	}
	return entry, nil
}

// maxCRLSize bounds a CRL download: the point's DataFileSize up to it,
// and the whole body without one; 1 MiB holds any Matter CRL. A point that
// announces more is rejected before the download, since DataFileSize is
// the vendor's statement and must not raise the bound.
const maxCRLSize = 1 << 20

// downloadCRL fetches dataUrl (DclCertificateService.ts:1639-1647 at
// effbe2151): a client error is a rejection, a server error, request
// timeout or rate limit transient. The point's URL may be http or https:
// matter.js fetches it without a scheme check (:1639-1641), and the
// schema text it carries names both schemes, one of which a URL SHALL use
// (Core §11.23.11.8; packages/types/src/dcl/device-attestation-revocation.ts:98-101
// at effbe2151); either way the destination is guarded
// ([dcl.Client].AllowPrivateDestinations) and the CRL is authenticated by its
// signature. The body is read up to the point's DataFileSize plus one
// byte — a longer body then fails processRevocationPoint's size check —
// and, without a DataFileSize, up to maxCRLSize, past which it is a
// rejection. matter.js reads the whole body
// (DclCertificateService.ts:1639-1648, fetch + arrayBuffer) and rejects a size
// mismatch afterwards (:1651-1657); the bound keeps that verdict without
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

// crlAuthority is CrlAuthority (:159-163): the validated CRL signer and the
// Name of the authority whose revocations its CRL speaks for.
type crlAuthority struct {
	signer *trustCert
	name   []byte
}

// authenticateCRL is #authenticateCrl (:1568-1624), Matter Core §6.2.4.1
// steps 7-10.
func authenticateCRL(p dcl.RevocationPoint, crlDER []byte, auth crlAuthority, partitioned bool) (revocationEntry, error) {
	crl, err := parseCRL(crlDER, auth.name)
	if err != nil {
		return revocationEntry{}, err
	}
	// RFC 5280 §6.3.3: delta CRLs and other unknown critical extensions
	// forbid use.
	if crl.unsupportedCriticalExtension != "" {
		return revocationEntry{}, rejected("CRL carries unsupported critical extension %s", crl.unsupportedCriticalExtension)
	}
	// Step 7.1.
	signerSKID := hexUpper(auth.signer.X509.SubjectKeyId)
	if crl.authorityKeyID != signerSKID {
		got := crl.authorityKeyID
		if got == "" {
			got = "(none)"
		}
		return revocationEntry{}, rejected("CRL authority key identifier %s does not match CRL signer %s", got, signerSKID)
	}
	// RFC 5280 §5.1.2.3: the CRL names the signer as its issuer.
	issuer, ok := decodeHex(crl.issuerDN)
	if crl.issuerDN == "" || !ok || !sameName(issuer, auth.signer.X509.RawSubject) {
		return revocationEntry{}, rejected("CRL issuer name is not the CRL signer's subject")
	}
	// Step 7.2.
	if partitioned && crl.issuingDistributionPointURI != p.DataURL {
		named := crl.issuingDistributionPointURI
		if named == "" {
			named = "no single URI"
		}
		return revocationEntry{}, rejected("CRL from %s is one of several for its issuer but its Issuing Distribution Point names %s", p.DataURL, named)
	}
	// Step 8, RFC 5280 §6.3 with the CRL signer as trust anchor.
	if crl.tbs == nil || crl.signatureAlgorithm == nil || crl.signatureValue == nil {
		return revocationEntry{}, rejected("CRL from %s carries no valid signature", p.DataURL)
	}
	if err := verifyCRLSignature(auth.signer.X509, crl.tbs, crl.signatureAlgorithm, crl.signatureValue); err != nil {
		return revocationEntry{}, rejectedBy(err, "CRL signature verification failed against CRLSignerCertificate")
	}
	// Steps 9-10: the revocations belong to the authority, whatever issuer
	// name an indirect CRL states.
	return revocationEntry{serials: crl.serials, issuer: auth.name}, nil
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
		return errors.New("dcl: signature algorithm identifier holds no OID")
	}
	var oid asn1.ObjectIdentifier
	if _, err := asn1.Unmarshal(derEncode(alg.Elements[0]), &oid); err != nil || !oid.Equal(oidECDSAWithSHA256) {
		return fmt.Errorf("dcl: signature algorithm %s is neither ecdsa-with-SHA256 nor ML-DSA", strings.ToLower(hexUpper(alg.Elements[0].Bytes)))
	}
	key, err := attestation.P256Key(signer)
	if err != nil {
		return errors.New("dcl: signature is ecdsa-with-SHA256 but the signer key is not ECDSA-P256")
	}
	digest := sha256.Sum256(tbs)
	if !ecdsa.VerifyASN1(key, digest[:], value) {
		return errors.New("dcl: signature does not verify")
	}
	return nil
}

// anchorCRLSigner is #anchorCrlSigner (:1632-1713): who signs the CRL of a
// distribution point, and for which authority (Matter Core §6.2.4.1
// steps 2-5 and 9, §11.23.11.6).
func (c *revocationCache) anchorCRLSigner(p dcl.RevocationPoint) (crlAuthority, error) {
	entrySKID := normalizeKeyID(p.IssuerSubjectKeyID)

	// Step 2.
	signerDER, err := pemToDER(p.CRLSignerCertificate)
	if err != nil {
		return crlAuthority{}, err
	}
	signer, err := parseCert(signerDER, p.IsPAA)
	if err != nil {
		return crlAuthority{}, err
	}
	var delegator *trustCert
	if p.CRLSignerDelegator != "" {
		der, err := pemToDER(p.CRLSignerDelegator)
		if err != nil {
			return crlAuthority{}, err
		}
		if delegator, err = parseCert(der, false); err != nil {
			return crlAuthority{}, err
		}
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
		return crlAuthority{}, rejected("CRL authority %s is not the entry's issuer %s", authoritySKID, entrySKID)
	}
	return crlAuthority{signer: signer, name: authority.X509.RawSubject}, nil
}

// checkSignerForm is :1642-1670: the signer forms of §11.23.11.6 and the
// vendor and product of §6.2.4.1 steps 3-4.
func checkSignerForm(p dcl.RevocationPoint, signer, delegator *trustCert, selfSigned bool) error {
	// RFC 5280 §6.3.3(f) and the §11.23.11.6 formats: every signer may sign
	// CRLs, and only a PAA or PAI signs as CA.
	if signer.X509.KeyUsage&x509.KeyUsageCRLSign == 0 {
		return rejected("CRL signer certificate lacks the cRLSign key usage")
	}
	delegated := delegator != nil
	if p.IsPAA {
		delegated = !selfSigned
	}
	if signer.X509.IsCA == delegated {
		if delegated {
			return rejected("A delegated CRL signer must not be a CA certificate")
		}
		return rejected("A CRL signer that is not delegated must be the PAA or PAI itself")
	}
	if delegator != nil && !delegator.X509.IsCA {
		return rejected("CRLSignerDelegator is not a PAI")
	}
	// Steps 3-4: a PAA may omit its VendorID (step 3.1); a PAI states
	// exactly one, which must match (step 4.1).
	vidHolder := signer
	if !p.IsPAA && delegator != nil {
		vidHolder = delegator
	}
	if vid := vidHolder.VendorID; (vid != nil || !p.IsPAA) && (vid == nil || *vid != p.VID) {
		return rejected("CRL signer VendorID %s does not match entry VendorID %d", idText(vid), p.VID)
	}
	// The PAI's ProductID; the entry's absent ProductID reads as 0, which a
	// PAI may state too.
	if !p.IsPAA && vidHolder.ProductID != nil && *vidHolder.ProductID != p.PID {
		return rejected("CRL signer ProductID %d does not match entry ProductID %d", *vidHolder.ProductID, p.PID)
	}
	return nil
}

// crlAuthorityOf is :1672-1705, step 5 and the step 9 authority: the
// approved PAA a self-signed PAA signer must be byte for byte, the PAA
// that issued a delegated PAA signer, or the PAI a PAI entry names.
func (c *revocationCache) crlAuthorityOf(p dcl.RevocationPoint, signer *trustCert, signerDER []byte, delegator *trustCert, selfSigned bool) (*trustCert, error) {
	switch {
	case p.IsPAA && selfSigned:
		approved, err := c.trustedPAADER(hexUpper(signer.X509.SubjectKeyId))
		if err != nil {
			return nil, err
		}
		if !bytes.Equal(approved, signerDER) {
			return nil, rejected("Self-signed CRL signer is not an approved PAA")
		}
		return signer, nil
	case p.IsPAA:
		// A PAA-delegated signer: the entry names the PAA, which issued it.
		paa, err := c.trustedPAA(normalizeKeyID(p.IssuerSubjectKeyID))
		if err != nil {
			return nil, err
		}
		if err := assertIssuedBy(signer, paa); err != nil {
			return nil, err
		}
		return paa, nil
	case selfSigned:
		return nil, rejected("Self-signed CRL signer on an entry that is not for a PAA")
	}
	// A PAI, or a signer the delegating PAI issued; either way the entry
	// names that PAI.
	pai := signer
	if delegator != nil {
		pai = delegator
		if err := assertIssuedBy(signer, delegator); err != nil {
			return nil, err
		}
	}
	if len(pai.X509.AuthorityKeyId) == 0 {
		return nil, rejected("CRL signing PAI names no authority key identifier")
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
func (c *revocationCache) trustedPAA(skid string) (*trustCert, error) {
	der, err := c.trustedPAADER(skid)
	if err != nil {
		return nil, err
	}
	return parseCert(der, true)
}

func idText(id *datatype.VendorID) string {
	if id == nil {
		return "undefined"
	}
	return strconv.FormatUint(uint64(*id), 10)
}

// signsItself is #signsItself (:1716-1723).
func signsItself(c *trustCert) bool {
	key, err := attestation.P256Key(c.X509)
	return err == nil && attestation.VerifySignedBy(c.X509, key) == nil
}

// trustedPAADER is #trustedPaaDer (:1725-1731): the stored PAA with that
// key identifier, test PAAs honoured; an entry of another kind is a
// rejection, an absent one an error.
func (c *revocationCache) trustedPAADER(skid string) ([]byte, error) {
	e, ok := c.trusted(skid)
	if ok && e.kind() != KindPAA {
		return nil, rejected("CRL signer chain names %s, which is not a PAA", skid)
	}
	if !ok {
		return nil, dclErrorf("Certificate not found (skid %s)", skid)
	}
	return e.DER, nil
}

// assertIssuedBy is #assertIssuedBy (:1734-1747): an issuer that may sign
// certificates, matching names and its signature.
func assertIssuedBy(subject, issuer *trustCert) error {
	// RFC 5280 §6.1.4(n).
	if issuer.X509.KeyUsage&x509.KeyUsageCertSign == 0 {
		return rejected("CRL signer chain issuer lacks the keyCertSign key usage")
	}
	if !sameName(subject.X509.RawIssuer, issuer.X509.RawSubject) {
		return rejected("CRL signer chain names do not match")
	}
	key, err := attestation.P256Key(issuer.X509)
	if err == nil {
		err = attestation.VerifySignedBy(subject.X509, key)
	}
	if err != nil {
		return rejectedBy(err, "CRL signer chain signature does not verify")
	}
	return nil
}

// Revocation information installed from outside the DCL.
// Mirrors matter.js packages/protocol/src/dcl/DclCertificateService.ts:640-687
// (installRevocations, installedRevocations) and :1864-1897
// (parseRevocationSet).

// RevocationSetEntry is DclCertificateService.RevocationSetEntry
// (DclCertificateService.ts:2191-2203): one authority's revoked serial
// numbers, as a revocation set states them.
type RevocationSetEntry struct {
	// IssuerSubjectKeyID is the key identifier of the certificate that
	// issued the revoked ones, hex with or without colons.
	IssuerSubjectKeyID string
	// IssuerName is base64 of the issuer's Name DER; "" matches on the key
	// identifier alone.
	IssuerName string
	// RevokedSerialNumbers are hex, with or without colons.
	RevokedSerialNumbers []string
}

// InstalledRevocation is DclCertificateService.InstalledRevocation
// (:2128-2132), as [CertificateStore.InstalledRevocations] reports it.
type InstalledRevocation struct {
	// Serials are the revoked serials as canonical uppercase hex, sorted.
	Serials []string
	// IssuerDN is uppercase hex of the issuer Name DER; "" when the entry
	// named none.
	IssuerDN string
}

// ErrInvalidRevocationSet wraps every refusal of [ParseRevocationSet] and
// [CertificateStore.InstallRevocations] (matter.js ImplementationError).
var ErrInvalidRevocationSet = errors.New("dcl: invalid revocation set")

// ErrStoreClosed is IsRevoked's answer on a store that is closing or
// closed — matter.js's ClosedError (DclCertificateService.ts:706-710).
var ErrStoreClosed = errors.New("dcl: certificate store closed")

func revocationSetErrorf(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalidRevocationSet, fmt.Sprintf(format, args...))
}

// canonicalSerial is canonicalSerial (:276-288): uppercase hex without
// separators or leading zero bytes, so a certificate's DER INTEGER content
// (00E1…) and a set's number (E1…) agree.
func canonicalSerial(serial string) string {
	h := strings.ToUpper(strings.ReplaceAll(serial, ":", ""))
	for strings.HasPrefix(h, "00") {
		h = h[2:]
	}
	if h == "" {
		return "00"
	}
	return h
}

// statedHex is statedHex (:82-90): a field without colons, refused unless
// it is a non-empty, even number of hex digits.
func statedHex(value, field string, index int) (string, error) {
	stated := strings.ReplaceAll(value, ":", "")
	if _, ok := decodeHex(stated); stated == "" || !ok {
		return "", revocationSetErrorf("Revocation set entry %d states %s as %q, which is not an even number of hex digits", index, field, stated)
	}
	return stated, nil
}

// statedIssuerName is statedIssuerName and issuerDnOf (:105-135): the Name
// DER an entry states as base64, nil when it states none.
func statedIssuerName(value string, index int) ([]byte, error) {
	name, err := forgivingBase64(value)
	if err != nil {
		return nil, revocationSetErrorf("Revocation set entry %d states an issuer_name that is not base64: %v", index, err)
	}
	if len(name) == 0 {
		return nil, nil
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

// InstallRevocations is installRevocations (:640-673): revocation
// information that did not come from the DCL, trusted as it stands (no
// signer chain, no CRL signature), held in memory for the life of the
// store and never persisted. A listed serial is revoked; every other one
// still goes to the DCL. Nothing is installed unless every entry reads;
// installing a set twice changes nothing. An entry that names no issuer
// matches on its key identifier alone.
func (s *CertificateStore) InstallRevocations(entries []RevocationSetEntry) error {
	type read struct {
		akid    string
		issuer  []byte
		serials []string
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
		r := read{akid: strings.ToUpper(akid), issuer: issuer, serials: make([]string, len(e.RevokedSerialNumbers))}
		for j, serial := range e.RevokedSerialNumbers {
			h, err := statedHex(serial, fmt.Sprintf("revokedSerialNumbers[%d]", j), i)
			if err != nil {
				return err
			}
			r.serials[j] = canonicalSerial(h)
		}
		reads = append(reads, r)
	}
	c := s.revocations
	c.mu.Lock()
	for _, r := range reads {
		installed := c.installed[r.akid]
		k := slices.IndexFunc(installed, func(e revocationEntry) bool { return bytes.Equal(e.issuer, r.issuer) })
		if k < 0 {
			installed = append(installed, revocationEntry{serials: map[string]struct{}{}, issuer: r.issuer})
			k = len(installed) - 1
			c.installed[r.akid] = installed
		}
		for _, serial := range r.serials {
			installed[k].serials[serial] = struct{}{}
		}
	}
	authorities := len(c.installed)
	c.mu.Unlock()
	if len(reads) > 0 {
		s.log.Info("dcl.revocation.installed", slog.Int("entries", len(reads)), slog.Int("authorities", authorities),
			slog.String("message", "Installed revocation information from outside the DCL"))
	}
	return nil
}

// InstalledRevocations is installedRevocations (:675-687): a copy of the
// installed revocation information by the key identifier it was stated
// for; the store's own can only be added to, through InstallRevocations.
func (s *CertificateStore) InstalledRevocations() map[string][]InstalledRevocation {
	c := s.revocations
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make(map[string][]InstalledRevocation, len(c.installed))
	for akid, entries := range c.installed {
		list := make([]InstalledRevocation, len(entries))
		for i, e := range entries {
			serials := make([]string, 0, len(e.serials))
			for serial := range e.serials {
				serials = append(serials, serial)
			}
			slices.Sort(serials)
			list[i] = InstalledRevocation{Serials: serials, IssuerDN: hexUpper(e.issuer)}
		}
		out[akid] = list
	}
	return out
}

func (c *revocationCache) installedLists(akid, serial string, issuer issuerQuery) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return anyLists(c.installed[akid], serial, issuer)
}

// ParseRevocationSet is parseRevocationSet (:1870-1897): the per-issuer
// list of revoked serial numbers connectedhomeip's
// generate_revocation_set.py writes — that tool's format, not a DCL wire
// format. Fields beyond the ones InstallRevocations needs are ignored; a
// key counts as it is spelled.
func ParseRevocationSet(data []byte) ([]RevocationSetEntry, error) {
	if !json.Valid(data) {
		var v any
		return nil, revocationSetErrorf("Revocation set is not JSON: %v", json.Unmarshal(data, &v))
	}
	list, ok := jsonAs[[]json.RawMessage](data, '[')
	if !ok {
		return nil, revocationSetErrorf("Revocation set must be an array of entries")
	}
	out := make([]RevocationSetEntry, len(list))
	for i, item := range list {
		// A map keeps the keys' case; the fields of a struct would match
		// another one.
		fields, ok := jsonAs[map[string]json.RawMessage](item, '{')
		if !ok {
			return nil, revocationSetErrorf("Revocation set entry %d is not an object", i)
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
			return RevocationSetEntry{}, revocationSetErrorf("Revocation set entry %d states type %q rather than %q", index, text, setType)
		}
	}
	stated := func(raw json.RawMessage, field string) (string, error) {
		text, ok := jsonAs[string](raw, '"')
		if !ok {
			return "", revocationSetErrorf("Revocation set entry %d states %s as something other than a string", index, field)
		}
		return text, nil
	}
	hexField := func(raw json.RawMessage, field string) (string, error) {
		text, err := stated(raw, field)
		if err != nil {
			return "", err
		}
		return statedHex(text, field, index)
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
		return RevocationSetEntry{}, revocationSetErrorf("Revocation set entry %d states revoked_serial_numbers as something other than a list", index)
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
