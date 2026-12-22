// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package dcl

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/controller/attestation"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/dcl"
)

// DefaultUpdateInterval is how often the trust store refreshes — matter.js
// DclCertificateService's updateInterval default, Days.one
// (DclCertificateService.ts:353-359).
const DefaultUpdateInterval = 24 * time.Hour

// CertificateOptions configures a [CertificateStore] — the subset of
// matter.js DclCertificateService.Options (DclCertificateService.ts:
// 2016-2071) this port has.
type CertificateOptions struct {
	// Client asks the production ledger. nil is matter.js's offline
	// (DclCertificateService.ts:2178-2187): the store asks nobody for updates,
	// CRLs or missing certificates and holds what Store and AddCertificate
	// gave it.
	Client *dcl.Client
	// TestClient asks the test-net ledger when FetchTestCertificates is
	// set; nil is Client's settings against [dcl.TestNetURL] (DclConfig.test).
	TestClient *dcl.Client
	// FetchTestCertificates also fetches the test-net ledger's roots
	// (fetchTestCertificates, default false).
	FetchTestCertificates bool
	// AcceptTestCertificates trusts test roots as such; nil is
	// FetchTestCertificates (acceptsTestCertificates,
	// DclCertificateService.ts:433-435).
	AcceptTestCertificates *bool
	// FetchGitHubCertificates also fetches connectedhomeip's development PAAs
	// and CD signers from GitHub, with FetchTestCertificates. Off by default —
	// matter.js turns it on with fetchTestCertificates
	// (DclCertificateService.ts:1110-1119); this module asks no third party
	// unless told to.
	FetchGitHubCertificates bool
	// GitHub is the development-certificate repository; the zero value is
	// matter.js DclGithubConfig.defaults (DclConfig.ts:46-52),
	// connectedhomeip's development certificates on master, and an empty
	// APIURL, Owner (with Repo and Branch), CertPath or CDSignerCertPath
	// takes its default.
	GitHub GitHubConfig
	// UpdateInterval is the refresh period; 0 is [DefaultUpdateInterval],
	// a negative one refreshes never (updateInterval null).
	UpdateInterval time.Duration
	// Store keeps the trust store between runs; nil is a [dcl.MemoryStore].
	Store dcl.Store
	// Clock times the refresh and stamps FetchedAt; nil is the system
	// clock.
	Clock clock.Clock
	// Logger receives the store's log; nil discards it.
	Logger *slog.Logger
	// Revocations is revocation information from outside the DCL,
	// installed before the first update as InstallRevocations does —
	// matter.js's revocations option (DclCertificateService.ts:328-330).
	Revocations []RevocationSetEntry
}

// CertificateMetadata is a stored certificate's record — matter.js
// DclCertificateService.CertificateMetadata (DclCertificateService.ts:
// 2094-2108).
type CertificateMetadata struct {
	Subject       string            `json:"subject,omitempty"`
	SubjectAsText string            `json:"subjectAsText,omitempty"`
	SubjectKeyID  string            `json:"subjectKeyId"`
	SerialNumber  string            `json:"serialNumber"`
	VID           datatype.VendorID `json:"vid"`
	IsRoot        bool              `json:"isRoot"`
	IsProduction  bool              `json:"isProduction"`
	Kind          Kind              `json:"kind,omitempty"`
	FetchedAt     time.Time         `json:"fetchedAt"`
}

func (m CertificateMetadata) kind() Kind {
	if m.Kind == "" {
		return KindPAA
	}
	return m.Kind
}

// storedCertificate is one persisted entry: the metadata and the DER.
type storedCertificate struct {
	CertificateMetadata
	DER []byte `json:"der"`
	// ProductionLedger marks a production entry whose bytes the production
	// ledger answered (a root it lists, a CD signer it serves). A production
	// entry without it — one a store wrote before review II R2-P6-sec-1902,
	// whose promotion may have kept a test source's bytes — is fetched again
	// at the next update that sees it listed; until then (an offline store)
	// it keeps its stored bytes.
	ProductionLedger bool `json:"productionLedger,omitempty"`
}

// storedIndex is the persisted trust store.
type storedIndex struct {
	Certificates []storedCertificate `json:"certificates"`
}

// CertificateStore is the controller's DCL trust store — matter.js
// DclCertificateService (packages/protocol/src/dcl/DclCertificateService.ts
// at 0ceb202d) for what the attestation check needs: the PAAs and CD
// signers fetched from the ledger, persisted and refreshed daily, the
// GitHub development-certificate fallback behind an option, and the CRL
// revocation check (revocation.go). It implements attestation.PAAStore;
// commissioner.Context.Attestation takes it.
type CertificateStore struct {
	opts   CertificateOptions
	clock  clock.Clock
	log    *slog.Logger
	store  dcl.Store
	github *githubClient

	// mu guards closed, githubRateLimited, index and timer.
	mu     sync.Mutex
	index  map[string]storedCertificate
	closed bool
	timer  clock.Timer
	// fetching holds the in-flight update (#fetchPromise,
	// DclCertificateService.ts:314): a slot of one, taken by lockFetch, which
	// a waiter leaves when its context ends (review II, R2-P6-bound-1911).
	fetching chan struct{}
	// githubRateLimited skips GitHub for the rest of one update
	// (DclCertificateService.ts:311, DclCertificateService.ts:1275-1282).
	githubRateLimited bool

	revocations *revocationCache

	// periodic is the context of the timer's updates, cancelled by Close
	// so a shutdown does not wait out a multi-minute update (W4-ctlint-12).
	periodic       context.Context
	cancelPeriodic context.CancelFunc

	// verifyCDSigner is attestation.VerifyCDSignerCertificate; a test
	// stands in a CSA-issued signer the CSA CD root cannot sign here, as
	// matter.js's DclCertificateServiceTest.ts:1758-1777 at effbe2151 stands
	// in the crypto.
	verifyCDSigner func(der, skid []byte) (*ecdsa.PublicKey, error)

	// lookupTimeout bounds PAA's and CDSigner's lookups within the
	// caller's context: attestationLookupTimeout, a test sets it shorter.
	lookupTimeout time.Duration
}

var _ attestation.PAAStore = (*CertificateStore)(nil)

// OpenCertificateStore loads the stored trust store, runs the first update
// and starts the periodic one — the service's construction
// (DclCertificateService.ts:332-352). A failed update is logged, not
// returned (update :952-972); a store that cannot be read is an error, one
// whose content does not parse is logged and read as empty. The first
// update runs on ctx: it fetches up to maxRootsPerUpdate roots and
// maxGitHubFilesPerUpdate files (1024 each), one request of at most
// [DefaultTimeout] each, so a ctx with a deadline bounds the open
// (U3-net-1).
func OpenCertificateStore(ctx context.Context, opts CertificateOptions) (*CertificateStore, error) {
	s := &CertificateStore{
		opts: opts, clock: opts.Clock, log: opts.Logger, store: opts.Store, index: map[string]storedCertificate{},
		verifyCDSigner: attestation.VerifyCDSignerCertificate, fetching: make(chan struct{}, 1),
		lookupTimeout: attestationLookupTimeout,
	}
	// The periodic update carries ctx's values, not its end: Close ends it.
	s.periodic, s.cancelPeriodic = context.WithCancel(context.WithoutCancel(ctx))
	if s.clock == nil {
		s.clock = clock.System{}
	}
	if s.log == nil {
		s.log = slog.New(slog.DiscardHandler)
	}
	if s.store == nil {
		s.store = &dcl.MemoryStore{}
	}
	if opts.FetchTestCertificates && opts.FetchGitHubCertificates && opts.Client != nil {
		s.github = newGitHubClient(opts.GitHub, opts.Client)
	}
	s.revocations = newRevocationCache(s)
	if opts.Revocations != nil {
		if err := s.InstallRevocations(opts.Revocations); err != nil {
			return nil, err
		}
	}
	s.log.InfoContext(ctx, "dcl.certificates.init",
		slog.Bool("offline", s.offline()), slog.Bool("test", opts.FetchTestCertificates),
		slog.Bool("github", s.github != nil), slog.Bool("accept_test", s.AcceptsTestCertificates()))
	if err := s.loadIndex(ctx); err != nil {
		return nil, fmt.Errorf("dcl: load the trust store: %w", err)
	}
	// update answers an offline store by doing nothing
	// (DclCertificateService.ts:350-351); a failed first update is logged, and
	// the store opens on what it holds.
	_ = s.Update(ctx, false)
	if !s.offline() && opts.UpdateInterval >= 0 {
		s.scheduleUpdate() //nolint:contextcheck // the periodic update outlives the opening context
	}
	return s, nil
}

func (s *CertificateStore) offline() bool { return s.opts.Client == nil }

func (s *CertificateStore) interval() time.Duration {
	if s.opts.UpdateInterval == 0 {
		return DefaultUpdateInterval
	}
	return s.opts.UpdateInterval
}

// scheduleUpdate arms the periodic update ("DCL Certificate Update",
// DclCertificateService.ts:353-359).
func (s *CertificateStore) scheduleUpdate() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	s.timer = s.clock.AfterFunc(s.interval(), func() {
		_ = s.Update(s.periodic, false) // logged by Update; the next one is scheduled regardless
		s.scheduleUpdate()
	})
}

// Close stops the periodic update and waits for a running one — close
// (DclCertificateService.ts:1006-1016), which awaits #fetchPromise. A running
// periodic update is cancelled first, so Close waits for its fetches to
// return, not for every remaining root to be fetched or time out
// (W4-ctlint-12); an update a caller started runs under the caller's context.
func (s *CertificateStore) Close() {
	s.mu.Lock()
	s.closed = true
	if s.timer != nil {
		s.timer.Stop()
		s.timer = nil
	}
	s.mu.Unlock()
	if s.cancelPeriodic != nil {
		s.cancelPeriodic()
	}
	_ = s.awaitUpdate(context.Background())
	s.revocations.close()
}

// lockFetch takes the update slot, or returns ctx's error when ctx ends
// first; unlockFetch gives it back.
func (s *CertificateStore) lockFetch(ctx context.Context) error {
	select {
	case s.fetching <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// tryLockFetch takes the update slot if it is free.
func (s *CertificateStore) tryLockFetch() bool {
	select {
	case s.fetching <- struct{}{}:
		return true
	default:
		return false
	}
}

func (s *CertificateStore) unlockFetch() { <-s.fetching }

// awaitUpdate waits for a running update to settle (close,
// DclCertificateService.ts:1012-1013), or for ctx to end.
func (s *CertificateStore) awaitUpdate(ctx context.Context) error {
	if err := s.lockFetch(ctx); err != nil {
		return err
	}
	s.unlockFetch()
	return nil
}

func (s *CertificateStore) isClosed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed
}

// AcceptsTestCertificates implements attestation.PAAStore —
// acceptsTestCertificates (DclCertificateService.ts:433-435).
func (s *CertificateStore) AcceptsTestCertificates() bool {
	if s.opts.AcceptTestCertificates != nil {
		return *s.opts.AcceptTestCertificates
	}
	return s.opts.FetchTestCertificates
}

// isRelevant is #isRelevant (DclCertificateService.ts:395-402): a production
// certificate or a CD signer always, a test PAA when test certificates are
// considered.
func (s *CertificateStore) isRelevant(m CertificateMetadata, considerTest bool) bool {
	return m.kind() != KindPAA || m.IsProduction || considerTest
}

// Certificates lists every stored certificate's metadata (certificates,
// DclCertificateService.ts:421-424).
func (s *CertificateStore) Certificates() []CertificateMetadata {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]CertificateMetadata, 0, len(s.index))
	for _, k := range slices.Sorted(maps.Keys(s.index)) {
		out = append(out, s.index[k].CertificateMetadata)
	}
	return out
}

// lookup is #certificateIndex.get with the DER.
func (s *CertificateStore) lookup(skid string) (storedCertificate, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.index[skid]
	return e, ok
}

// PAA implements attestation.PAAStore: the certificate whose key
// identifier is skid, test certificates considered — the validator's
// getCertificate and getCertificateAsDer with considerTestCertificates
// (DeviceAttestationValidator.ts:370, :269), the self-heal of
// [CertificateStore.CertificateDER] included.
func (s *CertificateStore) PAA(ctx context.Context, skid []byte) (attestation.PAA, bool) {
	id := hexUpper(skid)
	ctx, cancel := s.attestationContext(ctx)
	defer cancel()
	e, err := s.healed(ctx, id, GetCertificateOptions{ConsiderTestCertificates: &considerAll})
	if err != nil {
		return attestation.PAA{}, false
	}
	return attestation.PAA{DER: e.DER, Production: e.IsProduction, FetchedAt: e.FetchedAt}, true
}

// attestationLookupTimeout bounds PAA's and CDSigner's lookups within the
// caller's context: the ledger request, and the wait for a running update
// in front of PAA's self-heal — an update holds the slot for up to
// maxRootsPerUpdate requests. Past it PAA answers with the stored bytes,
// as when the re-fetch fails (review II, R2-C2-conc-1904); the validator
// does not take an answer under an ended context. The value is
// revocationLookupTimeout's, this module's judgement.
const attestationLookupTimeout = 10 * time.Second

// attestationContext is the context of one PAA or CDSigner lookup: ctx,
// bounded by lookupTimeout (attestationLookupTimeout when unset).
func (s *CertificateStore) attestationContext(ctx context.Context) (context.Context, context.CancelFunc) {
	d := s.lookupTimeout
	if d <= 0 {
		d = attestationLookupTimeout
	}
	return context.WithTimeout(ctx, d)
}

// considerAll is the validator's considerTestCertificates: true.
var considerAll = true

// ErrCertificateNotFound is matter.js's MatterDclError "Certificate not
// found" (DclCertificateService.ts:612-618 at effbe2151): no certificate
// with that key identifier, or one the trust policy filters out.
var ErrCertificateNotFound = errors.New("dcl: certificate not found")

// GetCertificateOptions is DclCertificateService.GetCertificateOptions
// (DclCertificateService.ts:2123-2129 at effbe2151).
type GetCertificateOptions struct {
	// ConsiderTestCertificates also returns test PAAs; nil is
	// [CertificateStore.AcceptsTestCertificates].
	ConsiderTestCertificates *bool
}

// considers is #isRelevant's considerTestCertificates — mirrors matter.js
// packages/protocol/src/dcl/DclCertificateService.ts:395-402.
func (s *CertificateStore) considers(o GetCertificateOptions) bool {
	if o.ConsiderTestCertificates != nil {
		return *o.ConsiderTestCertificates
	}
	return s.AcceptsTestCertificates()
}

// Certificate is a stored certificate's metadata by subject key
// identifier — hex, colons allowed, any case — unless the trust policy
// filters it out. Mirrors matter.js packages/protocol/src/dcl/
// DclCertificateService.ts:408-415 (getCertificate) with :383-388
// (#normalizeSubjectKeyId).
func (s *CertificateStore) Certificate(skid string, o GetCertificateOptions) (CertificateMetadata, bool) {
	e, ok := s.lookup(normalizeKeyID(skid))
	if !ok || !s.isRelevant(e.CertificateMetadata, s.considers(o)) {
		return CertificateMetadata{}, false
	}
	return e.CertificateMetadata, true
}

// storedDER is #getCertificateDer — mirrors matter.js packages/protocol/
// src/dcl/DclCertificateService.ts:604-617.
func (s *CertificateStore) storedDER(id string, o GetCertificateOptions) (storedCertificate, error) {
	e, ok := s.lookup(id)
	if !ok || !s.isRelevant(e.CertificateMetadata, s.considers(o)) {
		return storedCertificate{}, fmt.Errorf("%w: %s", ErrCertificateNotFound, id)
	}
	if len(e.DER) == 0 {
		return storedCertificate{}, fmt.Errorf("dcl: certificate data of %s not found in storage", id)
	}
	return e, nil
}

// CertificatePEM is the certificate as PEM text, [ErrCertificateNotFound]
// when the store holds none the trust policy lets through. Mirrors
// matter.js packages/protocol/src/dcl/DclCertificateService.ts:441-444
// (getCertificateAsPem).
func (s *CertificateStore) CertificatePEM(skid string, o GetCertificateOptions) (string, error) {
	e, err := s.storedDER(normalizeKeyID(skid), o)
	if err != nil {
		return "", err
	}
	return pemEncode(e.DER), nil
}

// CertificateDER is the certificate's DER, [ErrCertificateNotFound] as
// [CertificateStore.CertificatePEM]. A stored certificate that no longer
// parses is re-fetched once from the ledger; if that fails the stored
// bytes are returned for the caller's validation to reject. Mirrors
// matter.js packages/protocol/src/dcl/DclCertificateService.ts:449-480
// (getCertificateAsDer).
func (s *CertificateStore) CertificateDER(ctx context.Context, skid string, o GetCertificateOptions) ([]byte, error) {
	e, err := s.healed(ctx, normalizeKeyID(skid), o)
	return e.DER, err
}

// healed is the row CertificateDER answers from, read once: its bytes and its
// metadata belong together. After the re-fetch it is the row as the store
// holds it then — replaced meanwhile, or gone.
func (s *CertificateStore) healed(ctx context.Context, id string, o GetCertificateOptions) (storedCertificate, error) {
	e, err := s.storedDER(id, o)
	if err != nil {
		return storedCertificate{}, err
	}
	_, err = parseTrustStoreCertificate(e.DER, e.kind())
	if err == nil {
		return e, nil
	}
	s.log.InfoContext(ctx, "dcl.certificates.cached_unparseable", slog.String("skid", id), slog.Any("err", err),
		slog.String("message", "The stored certificate does not parse; the ledger is asked for it once"))
	refetched := s.tryRefetchRootCertificate(ctx, id, e.IsProduction)
	if e, err = s.storedDER(id, o); err != nil {
		return storedCertificate{}, err
	}
	if refetched {
		if _, err := parseTrustStoreCertificate(e.DER, e.kind()); err != nil {
			s.log.WarnContext(ctx, "dcl.certificates.refetched_unparseable", slog.String("skid", id), slog.Any("err", err),
				slog.String("message", "The ledger's certificate does not parse either"))
		}
	}
	return e, nil
}

// GetOrFetchCertificateOptions is getOrFetchCertificate's options
// (DclCertificateService.ts:757 at effbe2151).
type GetOrFetchCertificateOptions struct {
	GetCertificateOptions
	// IsProduction asks the production ledger, false the test ledger; nil
	// is the production one.
	IsProduction *bool
}

// GetOrFetchCertificate is a certificate's metadata, fetched from the
// ledger's roots and stored when the store lacks it and is not offline.
// [ErrCertificateNotFound] is an answer — neither has it, or the trust
// policy filters it out; any other error is a failed fetch or the end of
// ctx. Mirrors matter.js packages/protocol/src/dcl/
// DclCertificateService.ts:747-792 (getOrFetchCertificate).
func (s *CertificateStore) GetOrFetchCertificate(ctx context.Context, skid string, o GetOrFetchCertificateOptions) (CertificateMetadata, error) {
	id := normalizeKeyID(skid)
	if m, ok := s.Certificate(id, o.GetCertificateOptions); ok {
		return m, nil
	}
	if s.offline() {
		return CertificateMetadata{}, ErrCertificateNotFound
	}
	if !s.tryLockFetch() {
		// An update is running: its outcome is the answer
		// (DclCertificateService.ts:772-776 at effbe2151), unless the caller's
		// context ends first.
		if err := s.awaitUpdate(ctx); err != nil {
			return CertificateMetadata{}, err
		}
		return s.certificate(id, o.GetCertificateOptions)
	}
	defer s.unlockFetch()
	isProduction := o.IsProduction == nil || *o.IsProduction
	stored, err := s.fetchAndStoreRootCertificateBySkid(ctx, id, isProduction, false)
	if err != nil {
		s.log.DebugContext(ctx, "dcl.certificates.fetch_failed", slog.String("skid", id), slog.Any("err", err))
		return CertificateMetadata{}, err
	}
	if !stored {
		s.log.DebugContext(ctx, "dcl.certificates.not_in_dcl", slog.String("skid", id), slog.Bool("production", isProduction))
		return CertificateMetadata{}, ErrCertificateNotFound
	}
	return s.certificate(id, o.GetCertificateOptions)
}

// certificate is [CertificateStore.Certificate] with
// [ErrCertificateNotFound] for false.
func (s *CertificateStore) certificate(id string, o GetCertificateOptions) (CertificateMetadata, error) {
	if m, ok := s.Certificate(id, o); ok {
		return m, nil
	}
	return CertificateMetadata{}, ErrCertificateNotFound
}

// DeleteCertificate removes a certificate from the store; one it does not
// hold is no error. Mirrors matter.js packages/protocol/src/dcl/
// DclCertificateService.ts:797-812 (deleteCertificate).
func (s *CertificateStore) DeleteCertificate(ctx context.Context, skid string) {
	id := normalizeKeyID(skid)
	s.mu.Lock()
	delete(s.index, id)
	s.mu.Unlock()
	s.saveIndex(ctx)
	s.log.DebugContext(ctx, "dcl.certificates.deleted", slog.String("skid", id))
}

// pemEncode is Pem.encode for a certificate: base64 in lines of 64, no
// trailing newline. Mirrors matter.js packages/general/src/crypto/
// Pem.ts:18-33.
func pemEncode(der []byte) string {
	b := base64.StdEncoding.EncodeToString(der)
	var lines []string
	for len(b) > 64 {
		lines = append(lines, b[:64])
		b = b[64:]
	}
	lines = append(lines, b)
	return "-----BEGIN CERTIFICATE-----\n" + strings.Join(lines, "\n") + "\n-----END CERTIFICATE-----"
}

// tryRefetchRootCertificate is #tryRefetchRootCertificate
// (DclCertificateService.ts:539-571): best effort, never an error. It reports
// whether the ledger's certificate was stored.
func (s *CertificateStore) tryRefetchRootCertificate(ctx context.Context, id string, isProduction bool) bool {
	if s.offline() {
		return false
	}
	if s.lockFetch(ctx) != nil {
		return false
	}
	defer s.unlockFetch()
	stored, err := s.fetchAndStoreRootCertificateBySkid(ctx, id, isProduction, true)
	if err != nil {
		s.log.WarnContext(ctx, "dcl.certificates.refetch_failed", slog.String("skid", id), slog.Any("err", err))
	}
	return stored && err == nil
}

// fetchAndStoreRootCertificateBySkid is #fetchAndStoreRootCertificateBySkid
// (DclCertificateService.ts:578-609).
func (s *CertificateStore) fetchAndStoreRootCertificateBySkid(ctx context.Context, id string, isProduction, force bool) (bool, error) {
	client := s.clientFor(isProduction)
	refs, err := client.RootCertificates(ctx)
	if err != nil {
		return false, err
	}
	withColons := strings.ToUpper(strings.Join(hexPairs.FindAllString(id, -1), ":"))
	i := slices.IndexFunc(refs, func(r dcl.SubjectReference) bool { return r.SubjectKeyID == withColons })
	if i < 0 {
		return false, nil
	}
	stored := s.fetchAndStoreCertificate(ctx, client, refs[i], isProduction, force)
	s.saveIndex(ctx)
	return stored, nil
}

// clientFor is the ledger of a production or test certificate.
func (s *CertificateStore) clientFor(isProduction bool) *dcl.Client {
	if isProduction || s.opts.TestClient != nil {
		if isProduction {
			return s.opts.Client
		}
		return s.opts.TestClient
	}
	c := *s.opts.Client
	c.BaseURL = dcl.TestNetURL
	return &c
}

// CDSigner implements attestation.PAAStore — lookupCdSigner
// (dcl/DclCertificateService.ts:901-970 at effbe2151): a key identifier of
// 20 bytes, then a built-in CSA signing key (the Matter test CD signer is
// left to the validator, which applies its test policy), then a stored
// CD signer certificate that attestation.VerifyCDSignerCertificate
// accepts — the store is a cache of DCL answers whose certificates count
// only if they verify — then, online, the production ledger's
// certificates with that key identifier, the first that verifies stored
// as a production CD signer in place of a stored one that failed. Any
// other certificate, a PAA or PAI under that key identifier in
// particular, is no CD signer.
func (s *CertificateStore) CDSigner(ctx context.Context, skid []byte) (*ecdsa.PublicKey, bool) {
	if len(skid) != cdSignerKeyIDLength {
		return nil, false
	}
	if known, ok := attestation.KnownCDSigner(skid); ok {
		if known.IsTestSigner {
			return nil, false
		}
		return known.PublicKey, true
	}
	id := hexUpper(skid)
	e, stored := s.lookup(id)
	if stored && e.kind() == KindCDSigner {
		k, err := s.verifyCDSigner(e.DER, skid)
		if err == nil {
			return k, true
		}
		s.log.DebugContext(ctx, "dcl.certificates.cd_signer_unverified", slog.String("skid", id), slog.String("source", "store"), slog.Any("err", err))
	}
	if s.offline() {
		return nil, false
	}
	lctx, cancel := s.attestationContext(ctx)
	certs, err := s.opts.Client.CertificatesBySubjectKeyID(lctx, id)
	cancel()
	if err != nil {
		s.log.InfoContext(lctx, "dcl.certificates.cd_signer_fetch_failed", slog.String("skid", id), slog.Any("err", err),
			slog.String("message", "The ledger's answer for CD signer "+id+" did not come"))
		return nil, false
	}
	for i := range certs {
		der, err := pemToDER(certs[i].PEMCert)
		var k *ecdsa.PublicKey
		if err == nil {
			k, err = s.verifyCDSigner(der, skid)
		}
		if err != nil {
			s.log.DebugContext(lctx, "dcl.certificates.cd_signer_unverified", slog.String("skid", id), slog.String("source", "DCL"), slog.Any("err", err))
			continue
		}
		// Only a CD signer makes room, one the store could not verify; a PAA
		// with this key identifier is kept (DclCertificateService.ts:962-966
		// at effbe2151).
		if !stored || e.kind() == KindCDSigner {
			// The store write outlives the lookup's cancel: it is bounded
			// by the Store, and a verified signer is worth keeping.
			s.putCDSigner(context.WithoutCancel(ctx), id, der)
		}
		return k, true
	}
	return nil, false
}

// cdSignerKeyIDLength is CertificationDeclaration.SIGNER_SUBJECT_KEY_ID_LENGTH
// (kinds/CertificationDeclaration.ts:261-266 at effbe2151).
const cdSignerKeyIDLength = 20

// putCDSigner is #putCertificate for a verified CD signer
// (dcl/DclCertificateService.ts:862-884 at effbe2151): stored as a
// production CD signer, replacing what is stored under its key identifier.
func (s *CertificateStore) putCDSigner(ctx context.Context, id string, der []byte) {
	c, err := parseTrustStoreCertificate(der, KindCDSigner)
	if err != nil {
		return
	}
	s.storeCertificate(id, der, CertificateMetadata{
		Subject: c.X509.Subject.CommonName, SubjectKeyID: id, SerialNumber: hex.EncodeToString(serialContent(c.X509.SerialNumber)),
		VID: datatype.VendorID(vidOrZero(c)), IsProduction: true, Kind: KindCDSigner,
	}, true)
	s.saveIndex(ctx)
	s.log.InfoContext(ctx, "dcl.certificates.added", slog.String("kind", string(KindCDSigner)), slog.String("skid", id), slog.Bool("production", true))
}

// AddCertificate stores a trusted certificate the caller has, a PAA or a CD
// signer — matter.js addCertificate (dcl/DclCertificateService.ts:822-859 at
// effbe2151). It reports false when a certificate with the same key identifier
// is stored already (the store is then unchanged). As a CD signer it takes the
// Matter test CD signer's certificate and those
// attestation.VerifyCDSignerCertificate accepts: no other key signs CDs.
func (s *CertificateStore) AddCertificate(ctx context.Context, der []byte, kind Kind, production bool) (bool, error) {
	c, err := parseTrustStoreCertificate(der, kind)
	if err != nil {
		return false, err
	}
	if kind == KindCDSigner {
		if err := s.checkCDSigner(c, der); err != nil {
			return false, err
		}
	}
	id := hexUpper(c.X509.SubjectKeyId)
	// The look-up and the store under one lock: a certificate another
	// writer stores in between makes this add report false, not true over
	// a store that kept the other (review II, R2-P6-sec-1902).
	s.mu.Lock()
	_, exists := s.index[id]
	added := !exists && s.storeCertificateLocked(id, der, CertificateMetadata{
		Subject: c.X509.Subject.CommonName, SubjectKeyID: id, SerialNumber: hex.EncodeToString(serialContent(c.X509.SerialNumber)),
		VID: datatype.VendorID(vidOrZero(c)), IsRoot: kind == KindPAA, IsProduction: production, Kind: kind,
	}, false)
	s.mu.Unlock()
	if !added {
		return false, nil
	}
	s.saveIndex(ctx)
	s.log.InfoContext(ctx, "dcl.certificates.added", slog.String("kind", string(kind)), slog.String("skid", id), slog.Bool("production", production))
	return true, nil
}

// checkCDSigner is addCertificate's CD signer rule
// (DclCertificateService.ts:843-851 at effbe2151).
func (s *CertificateStore) checkCDSigner(c *trustCert, der []byte) error {
	skid := c.X509.SubjectKeyId
	if !attestation.IsTestCDSigner(skid) {
		_, err := s.verifyCDSigner(der, skid)
		return err
	}
	test, _ := attestation.KnownCDSigner(skid)
	if k, err := attestation.P256Key(c.X509); err != nil || !k.Equal(test.PublicKey) {
		return errors.New("dcl: certificate has the key identifier of the test CD signer and a key of its own")
	}
	return nil
}

func vidOrZero(c *trustCert) uint16 {
	if c.VendorID == nil {
		return 0
	}
	return uint16(*c.VendorID)
}

// loadIndex is #loadIndex (DclCertificateService.ts:1021-1057): every stored
// entry with its DER; an entry without one is dropped with a warning.
func (s *CertificateStore) loadIndex(ctx context.Context) error {
	data, err := s.store.Load(ctx)
	if err != nil {
		return err
	}
	if len(data) == 0 {
		return nil
	}
	var idx storedIndex
	if err := json.Unmarshal(data, &idx); err != nil {
		// A cache of ledger answers: read as empty, refetched (review II,
		// R2-P6-store-1910).
		s.log.WarnContext(ctx, "dcl.certificates.store_unreadable", slog.Any("err", err),
			slog.String("message", "The stored trust store does not parse; it is read as empty and refetched"))
		return nil
	}
	valid, invalid := 0, 0
	s.mu.Lock()
	for i := range idx.Certificates {
		e := &idx.Certificates[i]
		if len(e.DER) == 0 || e.SubjectKeyID == "" {
			s.log.WarnContext(ctx, "dcl.certificates.missing_in_storage", slog.String("skid", e.SubjectKeyID),
				slog.String("message", "The index lists a certificate whose DER is not stored"))
			invalid++
			continue
		}
		s.index[e.SubjectKeyID] = *e
		valid++
	}
	s.mu.Unlock()
	s.log.InfoContext(ctx, "dcl.certificates.loaded", slog.Int("count", valid), slog.Int("missing", invalid))
	return nil
}

// saveIndex is #saveIndex (DclCertificateService.ts:1156-1165); a failure is
// logged.
func (s *CertificateStore) saveIndex(ctx context.Context) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	idx := storedIndex{Certificates: make([]storedCertificate, 0, len(s.index))}
	for _, k := range slices.Sorted(maps.Keys(s.index)) {
		idx.Certificates = append(idx.Certificates, s.index[k])
	}
	s.mu.Unlock()
	data, err := json.Marshal(idx)
	if err == nil {
		err = s.store.Save(ctx, data)
	}
	if err != nil {
		s.log.WarnContext(ctx, "dcl.certificates.save_failed", slog.Any("err", err))
	}
}

// storeCertificate is #storeCertificate (DclCertificateService.ts:1442-1464
// at effbe2151): never downgrade a production certificate to test, keep
// the first FetchedAt. A non-production source (the test ledger, GitHub, a
// test AddCertificate) never replaces a production entry: the entry, its
// DER included, stays as the production source stored it, so the bytes
// [CertificateStore.PAA] reports as production are the production
// ledger's — for a store written before this rule, once an update has
// fetched the entry again (storedCertificate.ProductionLedger). matter.js
// keeps the production flag and stores the new bytes under it
// (DclCertificateService.ts:1449-1452, :1460 at effbe2151); review II,
// R2-P6-sec-1902, the Ahead-of-matter.js row of the promotion and of this
// rule. fromLedger says the bytes are the production ledger's answer
// (storedCertificate.ProductionLedger).
func (s *CertificateStore) storeCertificate(id string, der []byte, m CertificateMetadata, fromLedger bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.storeCertificateLocked(id, der, m, fromLedger)
}

// storeCertificateLocked is storeCertificate under s.mu; it reports
// whether it stored.
func (s *CertificateStore) storeCertificateLocked(id string, der []byte, m CertificateMetadata, fromLedger bool) bool {
	existing, ok := s.index[id]
	if ok && existing.IsProduction && !m.IsProduction {
		return false
	}
	if m.FetchedAt.IsZero() {
		if ok && !existing.FetchedAt.IsZero() {
			m.FetchedAt = existing.FetchedAt
		} else {
			m.FetchedAt = s.clock.Now().UTC().Truncate(time.Millisecond)
		}
	}
	s.index[id] = storedCertificate{CertificateMetadata: m, DER: bytes.Clone(der), ProductionLedger: fromLedger && m.IsProduction}
	return true
}

// Update fetches the ledger's roots (and, with the options, the test ledger's
// and GitHub's) — update (DclCertificateService.ts:1062-1082). One update runs
// at a time; an offline or closed store does nothing. A failed update is
// logged and returned.
func (s *CertificateStore) Update(ctx context.Context, force bool) error {
	if s.isClosed() || s.offline() {
		return nil
	}
	if err := s.lockFetch(ctx); err != nil {
		s.log.InfoContext(ctx, "dcl.certificates.update_failed", slog.Any("err", err), slog.String("message", "Certificate update failed"))
		return err
	}
	defer s.unlockFetch()
	s.log.DebugContext(ctx, "dcl.certificates.update", slog.Bool("force", force))
	if err := s.fetchCertificates(ctx, force); err != nil {
		s.log.InfoContext(ctx, "dcl.certificates.update_failed", slog.Any("err", err), slog.String("message", "Certificate update failed"))
		return err
	}
	return nil
}

// fetchCertificates is #fetchCertificates
// (DclCertificateService.ts:1087-1133).
func (s *CertificateStore) fetchCertificates(ctx context.Context, force bool) error {
	if s.isClosed() {
		return nil
	}
	s.mu.Lock()
	initial := len(s.index)
	s.githubRateLimited = false
	s.mu.Unlock()
	if err := s.fetchDclCertificates(ctx, true, force); err != nil {
		return err
	}
	if s.isClosed() {
		return nil
	}
	if s.opts.FetchTestCertificates {
		if err := s.fetchDclCertificates(ctx, false, force); err != nil {
			return err
		}
		if s.isClosed() {
			return nil
		}
		if s.github != nil {
			s.fetchGitHubCertificates(ctx, force)
			if s.isClosed() {
				return nil
			}
			s.fetchGitHubCdSignerCertificates(ctx, force)
		}
	}
	if s.isClosed() {
		return nil
	}
	s.saveIndex(ctx)
	s.mu.Lock()
	total := len(s.index)
	s.mu.Unlock()
	s.log.InfoContext(ctx, "dcl.certificates.updated", slog.Int("new", total-initial), slog.Int("total", total))
	return nil
}

// maxRootsPerUpdate and maxGitHubFilesPerUpdate bound the roots of one
// ledger and the .der files of one GitHub directory an update fetches,
// one request each, while it holds the update slot: past them the rest
// is not fetched, logged once (review II, R2-P6-bound-1911; an
// Ahead-of-matter.js row: matter.js loops every listed root and file,
// DclCertificateService.ts:1144-1147, :1304-1307, :1335-1338 at
// effbe2151). The value 1024 is this module's judgement, not a measured
// figure: it is meant to sit well above both lists; the ledger's current
// root count was not measured.
const (
	maxRootsPerUpdate       = 1024
	maxGitHubFilesPerUpdate = 1024
)

// maxCertificatesPerRootAnswer bounds the certificates one root's answer
// (the approved certificates of one subject and key identifier) adds to
// the store: an answer is a handful, and the index and the blob saveIndex
// writes at every update otherwise grow with whatever the ledger sends —
// about 2·10⁴ certificates per answer within its body bound, per root.
// Past the bound the rest is not stored, logged once per answer (review II,
// R2-C2-bound-1903). The value 16 is this module's judgement, not a
// measured figure.
const maxCertificatesPerRootAnswer = 16

// fetchDclCertificates is #fetchDclCertificates
// (DclCertificateService.ts:1136-1153 at effbe2151).
func (s *CertificateStore) fetchDclCertificates(ctx context.Context, isProduction, force bool) error {
	client := s.clientFor(isProduction)
	refs, err := client.RootCertificates(ctx)
	if err != nil {
		return err
	}
	s.log.DebugContext(ctx, "dcl.certificates.roots", slog.Bool("production", isProduction), slog.Int("count", len(refs)))
	if len(refs) > maxRootsPerUpdate {
		s.log.WarnContext(ctx, "dcl.certificates.too_many_roots", slog.Bool("production", isProduction), slog.Int("count", len(refs)),
			slog.Int("max", maxRootsPerUpdate))
		refs = refs[:maxRootsPerUpdate]
	}
	for _, ref := range refs {
		if s.isClosed() {
			return nil
		}
		s.fetchAndStoreCertificate(ctx, client, ref, isProduction, force)
	}
	return nil
}

// fetchAndStoreCertificate is #fetchAndStoreCertificate
// (DclCertificateService.ts:1171-1258 at effbe2151): one root's certificates,
// each stored under its own key identifier once its DER parses as a PAA and
// carries the key identifier the ledger states — at most
// maxCertificatesPerRootAnswer of them, ref's own first. It reports whether
// the store holds a usable certificate for ref.
func (s *CertificateStore) fetchAndStoreCertificate(ctx context.Context, client *dcl.Client, ref dcl.SubjectReference, isProduction, force bool) bool {
	refID := normalizeKeyID(ref.SubjectKeyID)
	if !force {
		s.mu.Lock()
		existing, ok := s.index[refID]
		s.mu.Unlock()
		// A stored test certificate the production ledger lists is upgraded
		// (DclCertificateService.ts:1186-1192 at effbe2151) by the production
		// ledger's own record: it is fetched
		// and stored below, its DER replacing the test source's, and the
		// entry stays a test certificate when that fetch fails. matter.js
		// sets the flag on the stored entry by key identifier alone and
		// returns before the fetch (DclCertificateService.ts:1184-1188,
		// :1199 at effbe2151); this is ahead of it (review II,
		// R2-P6-sec-1902).
		// A production entry the production ledger did not answer the bytes
		// of (one a store wrote before that rule) is fetched again too.
		upgrade := isProduction && (!existing.IsProduction || !existing.ProductionLedger)
		if ok && !upgrade {
			return true
		}
	}
	certs, err := client.RootCertificateBySubject(ctx, ref)
	if err != nil {
		s.log.InfoContext(ctx, "dcl.certificates.fetch_failed", slog.String("subject", ref.Subject), slog.String("skid", ref.SubjectKeyID), slog.Any("err", err))
		return false
	}
	// The certificates of the root asked for first, so the bound below
	// never drops them for others the answer carries.
	slices.SortStableFunc(certs, func(a, b dcl.Certificate) int {
		aRef, bRef := normalizeKeyID(a.SubjectKeyID) == refID, normalizeKeyID(b.SubjectKeyID) == refID
		switch {
		case aRef && !bRef:
			return -1
		case bRef && !aRef:
			return 1
		}
		return 0
	})
	stored, taken := false, 0
	for i := range certs {
		cert := &certs[i]
		if taken == maxCertificatesPerRootAnswer {
			s.log.WarnContext(ctx, "dcl.certificates.too_many_in_answer", slog.String("subject", ref.Subject), slog.String("skid", ref.SubjectKeyID),
				slog.Int("count", len(certs)), slog.Int("max", maxCertificatesPerRootAnswer))
			break
		}
		if cert.SubjectKeyID == "" {
			s.log.WarnContext(ctx, "dcl.certificates.missing_skid", slog.String("subject", cert.Subject))
			continue
		}
		id := normalizeKeyID(cert.SubjectKeyID)
		der, err := pemToDER(cert.PEMCert)
		if err != nil {
			s.log.InfoContext(ctx, "dcl.certificates.unusable", slog.String("skid", id), slog.Any("err", err),
				slog.String("message", "The ledger's certificate does not parse as a PAA; it is not stored"))
			continue
		}
		if !s.parseAndCheckSkid(der, KindPAA, id, "DCL") {
			continue
		}
		s.storeCertificate(id, der, CertificateMetadata{
			Subject: cert.Subject, SubjectAsText: cert.SubjectAsText, SubjectKeyID: id, SerialNumber: cert.SerialNumber,
			VID: cert.VID, IsRoot: cert.IsRoot, IsProduction: isProduction, Kind: KindPAA,
		}, isProduction)
		taken++
		stored = stored || id == refID
	}
	return stored
}

// parseAndCheckSkid is #parseAndCheckSkid (DclCertificateService.ts:507-531):
// the DER parses as kind and its own key identifier is the one stated for it.
func (s *CertificateStore) parseAndCheckSkid(der []byte, kind Kind, statedSkid, source string) bool {
	c, err := parseTrustStoreCertificate(der, kind)
	if err != nil {
		s.log.Info("dcl.certificates.unusable", slog.String("source", source), slog.String("kind", string(kind)),
			slog.String("skid", statedSkid), slog.Any("err", err))
		return false
	}
	if derived := hexUpper(c.X509.SubjectKeyId); derived != statedSkid {
		s.log.Warn("dcl.certificates.skid_mismatch", slog.String("source", source), slog.String("kind", string(kind)),
			slog.String("message", fmt.Sprintf("%s: the certificate for %s has the key identifier %s; it is not stored", source, statedSkid, derived)))
		return false
	}
	return true
}

// hasTestCertificatesOfKind is #hasTestCertificatesOfKind
// (DclCertificateService.ts:1260-1267).
func (s *CertificateStore) hasTestCertificatesOfKind(kind Kind) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for k := range s.index {
		if e := s.index[k]; !e.IsProduction && e.kind() == kind {
			return true
		}
	}
	return false
}

// logGitHubFetchFailure is #logGithubFetchFailure
// (DclCertificateService.ts:1275-1282): a rate limit flags the rest of the
// update to skip GitHub and is debug-worthy only when test certificates of the
// kind are held already.
func (s *CertificateStore) logGitHubFetchFailure(ctx context.Context, message string, err error, kind Kind) {
	var he *gitHubHTTPError
	rateLimited := errors.As(err, &he) && he.isRateLimit()
	if rateLimited {
		s.mu.Lock()
		s.githubRateLimited = true
		s.mu.Unlock()
	}
	level := slog.LevelInfo
	if rateLimited && s.hasTestCertificatesOfKind(kind) {
		level = slog.LevelDebug
	}
	s.log.Log(ctx, level, "dcl.certificates.github_failed", slog.String("message", message), slog.Any("err", err))
}

func (s *CertificateStore) rateLimited() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.githubRateLimited
}

// fetchGitHubCertificates is #fetchGitHubCertificates
// (DclCertificateService.ts:1287-1316): the .der files of the PAA directory
// but the dcld_mirror_ ones, which the ledger serves itself.
func (s *CertificateStore) fetchGitHubCertificates(ctx context.Context, force bool) {
	if s.rateLimited() {
		return
	}
	dir, err := s.github.repo().cd(ctx, s.github.cfg.CertPath)
	var files []string
	if err == nil {
		files, err = dir.ls(ctx)
	}
	if err != nil {
		s.logGitHubFetchFailure(ctx, "No PAAs from GitHub", err, KindPAA)
		return
	}
	paa := func(name string) bool { return !strings.HasPrefix(name, "dcld_mirror_") }
	for _, name := range s.capGitHubFiles(files, s.github.cfg.CertPath, paa) {
		if s.isClosed() {
			return
		}
		s.fetchGitHubCertificate(ctx, dir, name, KindPAA, force)
	}
}

// fetchGitHubCdSignerCertificates is #fetchGitHubCdSignerCertificates
// (DclCertificateService.ts:1322-1347): every .der file of the CD signer
// directory.
func (s *CertificateStore) fetchGitHubCdSignerCertificates(ctx context.Context, force bool) {
	if s.rateLimited() {
		return
	}
	dir, err := s.github.repo().cd(ctx, s.github.cfg.CDSignerCertPath)
	var files []string
	if err == nil {
		files, err = dir.ls(ctx)
	}
	if err != nil {
		s.logGitHubFetchFailure(ctx, "No CD signers from GitHub", err, KindCDSigner)
		return
	}
	for _, name := range s.capGitHubFiles(files, s.github.cfg.CDSignerCertPath, nil) {
		if s.isClosed() {
			return
		}
		s.fetchGitHubCertificate(ctx, dir, name, KindCDSigner, force)
	}
}

// capGitHubFiles is files' .der entries that keep accepts (nil: all), up
// to maxGitHubFilesPerUpdate — the cap counts only files that would be
// fetched; the rest is logged once and dropped.
func (s *CertificateStore) capGitHubFiles(files []string, dir string, keep func(string) bool) []string {
	der := make([]string, 0, min(len(files), maxGitHubFilesPerUpdate))
	skipped := 0
	for _, name := range files {
		if !strings.HasSuffix(name, ".der") || (keep != nil && !keep(name)) {
			continue
		}
		if len(der) == maxGitHubFilesPerUpdate {
			skipped++
			continue
		}
		der = append(der, name)
	}
	if skipped > 0 {
		s.log.Warn("dcl.certificates.too_many_github_files", slog.String("path", dir), slog.Int("count", len(der)+skipped), slog.Int("max", maxGitHubFilesPerUpdate))
	}
	return der
}

// fetchGitHubCertificate is #fetchGitHubCertificate and
// #fetchGitHubCdSignerCertificate (DclCertificateService.ts:1352-1437): stored
// as a test certificate under its own key identifier, named by its file.
func (s *CertificateStore) fetchGitHubCertificate(ctx context.Context, dir *githubDir, name string, kind Kind, force bool) {
	der, err := dir.getBinary(ctx, name)
	var c *trustCert
	if err == nil {
		c, err = parseTrustStoreCertificate(der, kind)
	}
	if err != nil {
		s.log.InfoContext(ctx, "dcl.certificates.github_certificate_failed", slog.String("file", name), slog.Any("err", err))
		return
	}
	id := hexUpper(c.X509.SubjectKeyId)
	if _, ok := s.lookup(id); ok && !force {
		return
	}
	s.storeCertificate(id, der, CertificateMetadata{
		Subject: strings.Replace(name, ".der", "", 1), SubjectKeyID: id, SerialNumber: hex.EncodeToString(serialContent(c.X509.SerialNumber)),
		VID: datatype.VendorID(vidOrZero(c)), IsRoot: kind == KindPAA, IsProduction: false, Kind: kind,
	}, false)
}
