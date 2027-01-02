// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/protocol/src/dcl/DclCertificateService.ts (matter.js) — pin lifts are followed function by function.

package dcl

import (
	"bytes"
	"cmp"
	"context"
	"crypto/ecdsa"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/controller/attestation"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/dcl"
	"thingfabric.dev/go-fabric/internal/dclseam"
)

// DefaultUpdateInterval is how often the trust store refreshes — matter.js
// DclCertificateService's updateInterval default, Days.one
// (DclCertificateService.ts:430-436).
const DefaultUpdateInterval = 24 * time.Hour

// TestCertificates is whether test certificates count: the roots a ledger or a
// host does not state as production roots.
type TestCertificates uint8

const (
	// TestCertificatesDefault leaves it to the default of the option it is in.
	TestCertificatesDefault TestCertificates = iota
	// TestCertificatesAccepted lets them count.
	TestCertificatesAccepted
	// TestCertificatesRefused does not.
	TestCertificatesRefused
)

// or is whether test certificates count, byDefault for the default.
func (c TestCertificates) or(byDefault bool) bool {
	if c == TestCertificatesDefault {
		return byDefault
	}
	return c == TestCertificatesAccepted
}

// CertificateOptions configures a [CertificateStore] — the subset of
// matter.js DclCertificateService.Options (DclCertificateService.ts:
// 2440-2497) this port has.
type CertificateOptions struct {
	// Client asks the production ledger. With nil the store works from Store
	// and AddCertificate alone, which is matter.js's offline
	// (DclCertificateService.ts:2487-2496).
	Client *dcl.Client
	// TestClient asks the test-net ledger when FetchTestCertificates is
	// set; nil is Client's settings against [dcl.TestNetURL] (DclConfig.test).
	TestClient *dcl.Client
	// FetchTestCertificates also fetches the test-net ledger's roots
	// (fetchTestCertificates, default false).
	FetchTestCertificates bool
	// TestCertificates is whether the store trusts test roots; by default
	// it does when FetchTestCertificates is set
	// (acceptsTestCertificates, DclCertificateService.ts:510-512 at
	// 2fc8945be).
	TestCertificates TestCertificates
	// FetchGitHubCertificates also fetches connectedhomeip's development PAAs
	// and CD signers from GitHub, with FetchTestCertificates. Off by default —
	// matter.js turns it on with fetchTestCertificates
	// (DclCertificateService.ts:1217-1233); this module asks no third party
	// unless told to.
	FetchGitHubCertificates bool
	// GitHub is the development-certificate repository; the zero value is
	// matter.js DclGithubConfig.defaults (DclConfig.ts:46-52),
	// connectedhomeip's development certificates on master, and an empty
	// APIURL, Owner (with Repo and Branch), CertPath or CDSignerCertPath
	// takes its default.
	GitHub GitHubConfig
	// Snapshot are the roots that stand beside the store in
	// [attestation.Trust], the DCL snapshot's. The store does not answer with
	// them; it needs to know them to refuse one the production ledger has
	// withdrawn since the snapshot was taken, which it never fetched itself.
	// They are compared only with a Client of the ledger they were taken from.
	Snapshot LedgerSnapshot
	// UpdateInterval is the refresh period; 0 is [DefaultUpdateInterval],
	// a negative one refreshes never (updateInterval null), nor after a failure.
	UpdateInterval time.Duration
	// Store keeps the trust store between runs; nil is a [dcl.MemoryStore].
	// It belongs to one production ledger: a Client of another one takes a
	// Store of its own, or it withdraws the roots of the first.
	Store dcl.Store
	// CRLStore keeps the revocation lists in use between runs, so that an
	// older list served after a restart does not undo a revocation the store
	// knew of. With a Client it is required ([ErrCRLStoreRequired]):
	// [dcl.DirectoryCRLStore] keeps them in files, and a [dcl.MemoryCRLStore],
	// for a host that keeps nothing, for the life of the process. Without a
	// Client nil is no store; one that is set is only deleted from, with a
	// certificate.
	CRLStore dcl.CRLStore
	// Clock times the refresh and stamps FetchedAt; nil is the system
	// clock.
	Clock clock.Clock
	// Logger receives the store's log; nil discards it.
	Logger *slog.Logger
	// Revocations is revocation information from outside the DCL,
	// installed before the first update as InstallRevocations does —
	// matter.js's revocations option (DclCertificateService.ts:409-411,
	// :2484-2485).
	Revocations []RevocationSetEntry
}

// CertificateMetadata is a stored certificate's record — matter.js
// DclCertificateService.CertificateMetadata (DclCertificateService.ts:
// 2520-2534).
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
	// WithdrawnAt is when an update found that the production ledger lists the
	// root no more; the zero time is a certificate that counts. A withdrawn
	// root is kept and listed by [CertificateStore.Certificates]; no other
	// method answers with it as a trusted one. It counts again once the ledger
	// lists it again.
	WithdrawnAt time.Time `json:"withdrawnAt,omitzero"`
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
	// entry without it — one an earlier store wrote, whose promotion may have
	// kept a test source's bytes — is fetched again at the next update that
	// sees it listed; until then (an offline store) it keeps its stored
	// bytes.
	ProductionLedger bool `json:"productionLedger,omitempty"`
	// HostAdded marks a production root the host added itself
	// (AddCertificate), which no ledger withdraws, also after the ledger
	// listed it. An entry an earlier store wrote does not have it.
	HostAdded bool `json:"hostAdded,omitempty"`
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

	// mu guards index, refresh, timer, updating and outdated.
	mu    sync.Mutex
	index map[string]storedCertificate
	// refresh says when the next periodic update is due, and timer starts it;
	// both are nil without one.
	refresh *dclseam.Refresh
	timer   clock.Timer
	// outdated is why the last update did not fetch everything the sources list,
	// nil when it did.
	outdated error
	// updating is the running Update, which another caller joins; nil without.
	updating *updateRun
	// fetching holds the in-flight update (#fetchPromise,
	// DclCertificateService.ts:387): a slot of one, taken by lockFetch, which
	// a waiter leaves when its context ends.
	fetching chan struct{}
	// saving is the slot of one of saveIndex: the state is read and written
	// within it, so the store ends with the latest one.
	saving chan struct{}

	revocations *revocationCache

	// life carries the values of the context the store was opened with and
	// ends with Close, by end. The timer's updates run under it and a
	// caller's under both (untilClosed), so a shutdown does not wait out a
	// multi-minute update.
	life context.Context //nolint:containedctx // the store's own lifetime
	end  context.CancelFunc

	verifyCDSigner cdSignerCheck
}

// cdSignerCheck is the public key of a CD signer's certificate that verifies
// ([attestation.VerifyCDSignerCertificate]).
type cdSignerCheck func(der, skid []byte) (*ecdsa.PublicKey, error)

var _ attestation.PAAStore = (*CertificateStore)(nil)

// OpenCertificateStore loads the stored trust store, runs the first update
// and starts the periodic one — the service's construction
// (DclCertificateService.ts:405-440). opts with a Client and without a CRLStore
// are refused with [ErrCRLStoreRequired]. A failed update is logged, not
// returned (update :1175-1195); a store that cannot be read is an error, one
// whose content does not parse is logged and read as empty. The first
// update runs on ctx: it fetches up to maxRootsPerUpdate roots and
// maxGitHubFilesPerUpdate files (1024 each), one request of at most
// [DefaultTimeout] each, and gives up after three in a row without an answer. A
// ctx with a deadline bounds the open; the next update then goes on.
func OpenCertificateStore(ctx context.Context, opts CertificateOptions) (*CertificateStore, error) {
	return openCertificateStore(ctx, opts, attestation.VerifyCDSignerCertificate)
}

// ErrCRLStoreRequired is [OpenCertificateStore] with a Client and without a
// CRLStore.
var ErrCRLStoreRequired = errors.New("dcl: CertificateOptions.CRLStore is required with a Client; a dcl.MemoryCRLStore forgets the revocation lists with the process")

// openCertificateStore is [OpenCertificateStore] with the check of the CD
// signers' certificates.
func openCertificateStore(ctx context.Context, opts CertificateOptions, verify cdSignerCheck) (*CertificateStore, error) {
	if opts.Client != nil && opts.CRLStore == nil {
		return nil, ErrCRLStoreRequired
	}
	s := &CertificateStore{
		opts: opts, clock: opts.Clock, log: opts.Logger, store: opts.Store, index: map[string]storedCertificate{},
		verifyCDSigner: verify, fetching: make(chan struct{}, 1), saving: make(chan struct{}, 1),
	}
	s.life, s.end = context.WithCancel(context.WithoutCancel(ctx))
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
	// (DclCertificateService.ts:427-428); a failed first update is logged, and
	// the store opens on what it holds.
	if !s.offline() && opts.UpdateInterval >= 0 {
		s.refresh = dclseam.NewRefresh(s.interval(), nil)
	}
	_ = s.Update(ctx, false)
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
// DclCertificateService.ts:430-436) after one that ended, in place of the one
// that was due: after the interval, or with again sooner
// (BD-Matter-DCL-RefreshRetry). s.mu is held.
func (s *CertificateStore) scheduleUpdate(again bool) {
	if s.refresh == nil || s.isClosed() {
		return
	}
	if s.timer != nil {
		s.timer.Stop()
	}
	s.timer = s.clock.AfterFunc(s.refresh.Next(again), func() {
		_ = s.Update(s.life, false) // logged by Update, which arms the next one
	})
}

// Close stops the periodic update, cancels a running update — a caller's
// too, which ends with [ErrStoreClosed] — and waits for it to return, as close
// (DclCertificateService.ts:1119-1129) waits for #fetchPromise. A lookup that
// still runs asks nothing of the CRLStore once Close returned; a call the
// CRLStore does not return from holds Close for 3 seconds at most.
func (s *CertificateStore) Close() {
	s.end()
	s.mu.Lock()
	if s.timer != nil {
		s.timer.Stop()
		s.timer = nil
	}
	s.mu.Unlock()
	ctx := context.Background()
	_ = s.awaitUpdate(ctx)
	s.revocations.close(ctx)
}

func (s *CertificateStore) isClosed() bool { return s.life.Err() != nil }

// untilClosed is ctx ended by Close as well.
func (s *CertificateStore) untilClosed(ctx context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(s.life, cancel)
	return ctx, func() { stop(); cancel() }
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
// DclCertificateService.ts:1125-1126), or for ctx to end.
func (s *CertificateStore) awaitUpdate(ctx context.Context) error {
	if err := s.lockFetch(ctx); err != nil {
		return err
	}
	s.unlockFetch()
	return nil
}

// AcceptsTestCertificates implements attestation.PAAStore —
// acceptsTestCertificates (DclCertificateService.ts:510-512).
func (s *CertificateStore) AcceptsTestCertificates() bool {
	return s.opts.TestCertificates.or(s.opts.FetchTestCertificates)
}

// isRelevant is #isRelevant (DclCertificateService.ts:472-479). The only
// certificates it can leave out are a test PAA and, unlike there, a withdrawn
// one.
func (s *CertificateStore) isRelevant(m CertificateMetadata, considerTest bool) bool {
	if !m.WithdrawnAt.IsZero() {
		return false
	}
	return m.kind() != KindPAA || m.IsProduction || considerTest
}

// Certificates lists every stored certificate's metadata (certificates,
// DclCertificateService.ts:498-501).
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
// (DeviceAttestationValidator.ts:370, :404), the self-heal of
// [CertificateStore.CertificateDER] included. A root the production ledger has
// withdrawn is the answer with the time of it, so that it is refused in another
// layer too ([attestation.PAA].WithdrawnAt). Without the root the answer says
// whether the last update failed ([attestation.PAA].Outdated).
func (s *CertificateStore) PAA(ctx context.Context, skid []byte) (attestation.PAA, bool) {
	id := hexUpper(skid)
	if e, ok := s.lookup(id); ok && !e.WithdrawnAt.IsZero() {
		return attestation.PAA{DER: e.DER, Production: e.IsProduction, FetchedAt: e.FetchedAt, WithdrawnAt: e.WithdrawnAt}, true
	}
	ctx, cancel := context.WithTimeout(ctx, attestationLookupTimeout)
	defer cancel()
	e, err := s.healed(ctx, id, GetCertificateOptions{TestCertificates: TestCertificatesAccepted})
	if err != nil {
		s.mu.Lock()
		defer s.mu.Unlock()
		return attestation.PAA{Outdated: s.outdated}, false
	}
	return attestation.PAA{DER: e.DER, Production: e.IsProduction, FetchedAt: e.FetchedAt}, true
}

// attestationLookupTimeout bounds PAA's and CDSigner's lookups within the
// caller's context: the ledger request, and the wait for a running update
// in front of PAA's self-heal — an update holds the slot for up to
// maxRootsPerUpdate requests. Past it PAA answers with the stored bytes,
// as when the re-fetch fails; the validator does not take an answer under
// an ended context. The value is revocationLookupTimeout's, this module's
// judgement.
const attestationLookupTimeout = 10 * time.Second

// ErrCertificateNotFound is matter.js's MatterDclError "Certificate not
// found" (DclCertificateService.ts:689-695 at 2fc8945be): no certificate
// with that key identifier, or one the trust policy filters out.
var ErrCertificateNotFound = errors.New("dcl: certificate not found")

// GetCertificateOptions is DclCertificateService.GetCertificateOptions
// (DclCertificateService.ts:2432-2438 at 2fc8945be).
type GetCertificateOptions struct {
	// TestCertificates is whether a test PAA is an answer; by default it is
	// when the store accepts them ([CertificateStore.AcceptsTestCertificates]).
	TestCertificates TestCertificates
}

// considers is #isRelevant's considerTestCertificates — mirrors matter.js
// packages/protocol/src/dcl/DclCertificateService.ts:472-479.
func (s *CertificateStore) considers(o GetCertificateOptions) bool {
	return o.TestCertificates.or(s.AcceptsTestCertificates())
}

// Certificate is a stored certificate's metadata by subject key
// identifier — hex, colons allowed, any case — unless the trust policy
// filters it out. Mirrors matter.js packages/protocol/src/dcl/
// DclCertificateService.ts:485-492 (getCertificate) with :460-465
// (#normalizeSubjectKeyId).
func (s *CertificateStore) Certificate(skid string, o GetCertificateOptions) (CertificateMetadata, bool) {
	e, ok := s.lookup(normalizeKeyID(skid))
	if !ok || !s.isRelevant(e.CertificateMetadata, s.considers(o)) {
		return CertificateMetadata{}, false
	}
	return e.CertificateMetadata, true
}

// storedDER is #getCertificateDer — mirrors matter.js packages/protocol/
// src/dcl/DclCertificateService.ts:689-702.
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
// matter.js packages/protocol/src/dcl/DclCertificateService.ts:518-521
// (getCertificateAsPem).
func (s *CertificateStore) CertificatePEM(skid string, o GetCertificateOptions) (string, error) {
	e, err := s.storedDER(normalizeKeyID(skid), o)
	if err != nil {
		return "", err
	}
	return pemEncode(e.DER), nil
}

// CertificateDER is the certificate's DER, [ErrCertificateNotFound] as
// [CertificateStore.CertificatePEM]. For a stored entry that is damaged the
// ledger is asked once more; without a better answer the caller gets the
// damaged bytes and its own validation fails.
// Mirrors matter.js packages/protocol/src/dcl/DclCertificateService.ts:534-565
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
// (DclCertificateService.ts:864 at 2fc8945be).
type GetOrFetchCertificateOptions struct {
	GetCertificateOptions
	// TestLedger asks the test ledger, not the production one.
	TestLedger bool
}

// GetOrFetchCertificate is a certificate's metadata, fetched from the
// ledger's roots and stored when the store lacks it and is not offline.
// [ErrCertificateNotFound] is an answer — neither has it, or the trust
// policy filters it out; any other error is a failed fetch or the end of
// ctx. Mirrors matter.js packages/protocol/src/dcl/
// DclCertificateService.ts:862-907 (getOrFetchCertificate), which logs
// a failed fetch and answers undefined.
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
		// (DclCertificateService.ts:879-883 at 2fc8945be), unless the caller's
		// context ends first.
		if err := s.awaitUpdate(ctx); err != nil {
			return CertificateMetadata{}, err
		}
		return s.certificate(id, o.GetCertificateOptions)
	}
	defer s.unlockFetch()
	l := s.ledger(!o.TestLedger)
	stored, err := s.fetchAndStoreRootCertificateBySkid(ctx, l, id, fetchMissing)
	if err != nil {
		s.log.DebugContext(ctx, "dcl.certificates.fetch_failed", slog.String("skid", id), slog.Any("err", err))
		return CertificateMetadata{}, err
	}
	if !stored {
		s.log.DebugContext(ctx, "dcl.certificates.not_in_dcl", slog.String("skid", id), slog.Bool("production", l.production))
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

// DeleteCertificate removes a certificate from the store, and with it the CRLs
// stored for the revocations it issued; one it does not hold is no error.
// Mirrors matter.js packages/protocol/src/dcl/DclCertificateService.ts:912-933
// at 2fc8945be (deleteCertificate).
func (s *CertificateStore) DeleteCertificate(ctx context.Context, skid string) {
	id := normalizeKeyID(skid)
	s.mu.Lock()
	delete(s.index, id)
	s.mu.Unlock()
	s.revocations.forget(ctx, id)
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
// (DclCertificateService.ts:616-648): best effort, never an error. It reports
// whether the ledger's certificate was stored.
func (s *CertificateStore) tryRefetchRootCertificate(ctx context.Context, id string, isProduction bool) bool {
	if s.offline() {
		return false
	}
	if s.lockFetch(ctx) != nil {
		return false
	}
	defer s.unlockFetch()
	stored, err := s.fetchAndStoreRootCertificateBySkid(ctx, s.ledger(isProduction), id, fetchAgain)
	if err != nil {
		s.log.WarnContext(ctx, "dcl.certificates.refetch_failed", slog.String("skid", id), slog.Any("err", err))
	}
	return stored && err == nil
}

// fetchAndStoreRootCertificateBySkid is #fetchAndStoreRootCertificateBySkid
// (DclCertificateService.ts:655-686).
func (s *CertificateStore) fetchAndStoreRootCertificateBySkid(ctx context.Context, l ledger, id string, scope fetchScope) (bool, error) {
	refs, err := l.RootCertificates(ctx)
	if err != nil {
		return false, err
	}
	withColons := strings.ToUpper(strings.Join(hexPairs.FindAllString(id, -1), ":"))
	i := slices.IndexFunc(refs, func(r dcl.SubjectReference) bool { return r.SubjectKeyID == withColons })
	if i < 0 {
		return false, nil
	}
	if l.production {
		s.listedAgain(id)
	}
	stored, _ := s.fetchAndStoreCertificate(ctx, l, refs[i], scope) // logged there
	s.saveIndex(ctx)
	return stored, nil
}

// ledger is a DCL network and whether its roots are production roots.
type ledger struct {
	*dcl.Client
	production bool
}

// ledger is the production ledger, or the test-net one.
func (s *CertificateStore) ledger(production bool) ledger {
	switch {
	case production:
		return ledger{s.opts.Client, true}
	case s.opts.TestClient != nil:
		return ledger{s.opts.TestClient, false}
	}
	c := *s.opts.Client
	c.BaseURL = dcl.TestNetURL
	return ledger{&c, false}
}

// fetchScope is which of the certificates a source lists are fetched.
type fetchScope uint8

const (
	// fetchMissing fetches what the store does not hold yet, or holds from a
	// lesser source.
	fetchMissing fetchScope = iota
	// fetchAgain fetches every one.
	fetchAgain
)

// metadataOf is the record of a certificate as its own fields state it.
func metadataOf(c *trustCert, kind Kind, production bool) CertificateMetadata {
	return CertificateMetadata{
		Subject: c.X509.Subject.CommonName, SubjectKeyID: hexUpper(c.X509.SubjectKeyId), SerialNumber: hex.EncodeToString(serialContent(c.X509.SerialNumber)),
		VID: datatype.VendorID(vidOrZero(c)), IsRoot: kind == KindPAA, IsProduction: production, Kind: kind,
	}
}

// CDSigner implements attestation.PAAStore — lookupCdSigner
// (dcl/DclCertificateService.ts:1014-1083 at 2fc8945be): a key identifier of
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
	lctx, cancel := context.WithTimeout(ctx, attestationLookupTimeout)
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
		// A PAA is not replaced (DclCertificateService.ts:1075-1079 at
		// 2fc8945be).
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
// (kinds/CertificationDeclaration.ts:261-266 at 2fc8945be).
const cdSignerKeyIDLength = 20

// putCDSigner is #putCertificate for a verified CD signer
// (dcl/DclCertificateService.ts:975-997 at 2fc8945be): stored as a
// production CD signer, replacing what is stored under its key identifier.
func (s *CertificateStore) putCDSigner(ctx context.Context, id string, der []byte) {
	c, err := parseTrustStoreCertificate(der, KindCDSigner)
	if err != nil {
		return
	}
	s.storeCertificate(id, der, metadataOf(c, KindCDSigner, true), true)
	s.saveIndex(ctx)
	s.log.InfoContext(ctx, "dcl.certificates.added", slog.String("kind", string(KindCDSigner)), slog.String("skid", id), slog.Bool("production", true))
}

// AddCertificate is the way to trust a certificate no ledger serves
// (addCertificate, dcl/DclCertificateService.ts:935-972 at 2fc8945be); false
// means the key identifier was known. A CD signer must pass
// attestation.VerifyCDSignerCertificate or be the Matter test one, as every
// signature it makes is believed.
//
// A production root added here is the host's: the production ledger does not
// withdraw it. One the ledger has withdrawn is not known in this sense and
// takes the place of the withdrawn one.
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
	// a store that kept the other.
	s.mu.Lock()
	existing, exists := s.index[id]
	hostRoot := production && kind == KindPAA
	if hostRoot && exists && !existing.WithdrawnAt.IsZero() {
		delete(s.index, id)
		exists = false
	}
	added := !exists && s.storeCertificateLocked(id, der, metadataOf(c, kind, production), false)
	if added && hostRoot {
		e := s.index[id]
		e.HostAdded = true
		s.index[id] = e
	}
	s.mu.Unlock()
	if !added {
		return false, nil
	}
	s.saveIndex(ctx)
	s.log.InfoContext(ctx, "dcl.certificates.added", slog.String("kind", string(kind)), slog.String("skid", id), slog.Bool("production", production))
	return true, nil
}

// checkCDSigner is addCertificate's CD signer rule
// (DclCertificateService.ts:956-964 at 2fc8945be).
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

// loadIndex is #loadIndex (DclCertificateService.ts:1134-1170): every stored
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
		// A cache of ledger answers: read as empty, refetched.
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

// saveIndex is #saveIndex (DclCertificateService.ts:1270-1279); a failure is
// logged. One save runs at a time, each of the state at its start; one that
// waits for another ends with ctx, as a save that failed.
func (s *CertificateStore) saveIndex(ctx context.Context) {
	if s.isClosed() {
		return
	}
	select {
	case s.saving <- struct{}{}: // free, whatever ctx says
	default:
		select {
		case s.saving <- struct{}{}:
		case <-ctx.Done():
			s.log.WarnContext(ctx, "dcl.certificates.save_failed", slog.Any("err", ctx.Err()))
			return
		}
	}
	defer func() { <-s.saving }()
	s.mu.Lock()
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

// storeCertificate is #storeCertificate (DclCertificateService.ts:1556-1578
// at 2fc8945be): never downgrade a production certificate to test, keep
// the first FetchedAt. A non-production source (the test ledger, GitHub, a
// test AddCertificate) never replaces a production entry: the entry, its
// DER included, stays as the production source stored it, so the bytes
// [CertificateStore.PAA] reports as production are the production
// ledger's — for a store written before this rule, once an update has
// fetched the entry again (storedCertificate.ProductionLedger). matter.js
// keeps the production flag and stores the new bytes under it
// (DclCertificateService.ts:1563-1566, :1574 at 2fc8945be); the promotion
// and this rule are a row of the Ahead of matter.js register. fromLedger
// says the bytes are the production ledger's answer
// (storedCertificate.ProductionLedger). Whether the entry is withdrawn, and
// whether the host added it, stays: judgeRoots and AddCertificate decide that.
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
	m.WithdrawnAt = existing.WithdrawnAt
	s.index[id] = storedCertificate{
		CertificateMetadata: m, DER: bytes.Clone(der), ProductionLedger: fromLedger && m.IsProduction, HostAdded: existing.HostAdded,
	}
	return true
}

// Update fetches the ledger's roots (and, with the options, the test ledger's
// and GitHub's) — update (DclCertificateService.ts:1175-1195); force fetches
// those the store holds as well. A root the production ledger lists no more is
// withdrawn ([CertificateMetadata].WithdrawnAt). One update runs at a time: a call while one
// runs waits for it and returns its result, whatever either's force; an offline
// or closed store does nothing. A failed update is logged and returned, and keeps
// what it fetched before; it ends early when three requests in a row had no
// answer. Every update sets when the next periodic one is due: after
// UpdateInterval, or, when it failed or did not get a certificate for a reason
// that may pass ([dcl.IsTransient]), in a minute, and then after twice as long
// each time up to an hour. One the
// end of ctx cuts short saves what it fetched and returns ctx's error; one
// Close cuts short saves nothing and returns [ErrStoreClosed].
func (s *CertificateStore) Update(ctx context.Context, force bool) error {
	if s.isClosed() || s.offline() {
		return nil
	}
	for {
		s.mu.Lock()
		run := s.updating
		if run == nil {
			run = &updateRun{done: make(chan struct{}), cut: true}
			s.updating = run
			s.mu.Unlock()
			return s.runUpdate(ctx, force, run)
		}
		s.mu.Unlock()
		select {
		case <-run.done:
		case <-s.life.Done():
			return ErrStoreClosed
		case <-ctx.Done():
			return ctx.Err()
		}
		if s.isClosed() {
			return ErrStoreClosed
		}
		// The end of the other caller's context is no result of this one.
		if !run.cut {
			return run.err
		}
	}
}

// runUpdate is the update run, whose result those who joined it get. One that
// does not return leaves run cut short, and they run their own.
func (s *CertificateStore) runUpdate(ctx context.Context, force bool, run *updateRun) error {
	var missed error
	defer func() {
		s.mu.Lock()
		s.updating = nil
		s.outdated = cmp.Or(run.err, missed)
		s.scheduleUpdate(run.cut || isTransient(s.outdated))
		s.mu.Unlock()
		close(run.done)
	}()
	missed, run.err = s.update(ctx, force)
	run.cut = ctx.Err() != nil
	return run.err
}

// updateRun is one running [CertificateStore.Update]: its result, once done is
// closed, and whether the context of its caller cut it short.
type updateRun struct {
	done chan struct{}
	err  error
	cut  bool
}

// update is [CertificateStore.Update] without another running. missed is why an
// update that went well otherwise did not get some of the certificates.
func (s *CertificateStore) update(ctx context.Context, force bool) (missed, err error) {
	run := certificateUpdate{s: s, scope: fetchMissing}
	if force {
		run.scope = fetchAgain
	}
	uctx, done := s.untilClosed(ctx)
	defer done()
	if err = s.lockFetch(uctx); err == nil {
		defer s.unlockFetch()
		s.log.DebugContext(ctx, "dcl.certificates.update", slog.Bool("force", force))
		err = run.fetch(uctx)
	}
	switch {
	case err == nil:
		return run.missed, nil
	case s.isClosed():
		return nil, ErrStoreClosed
	}
	s.log.InfoContext(ctx, "dcl.certificates.update_failed", slog.Any("err", err), slog.String("message", "Certificate update failed"))
	return run.missed, err
}

// count is the number of certificates stored.
func (s *CertificateStore) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.index)
}

// certificateUpdate is one run of [CertificateStore.Update], in the update
// slot and under a context that Close ends.
type certificateUpdate struct {
	s     *CertificateStore
	scope fetchScope
	// gitHubLimited: GitHub answered with a rate limit, and the run asks it
	// for nothing more (#githubRateLimited, DclCertificateService.ts:384,
	// set at DclCertificateService.ts:1390-1393).
	gitHubLimited bool
	// missed is the first failure to fetch a certificate or a directory that did
	// not end the run, one that may pass before one that will not.
	missed error
	// silent counts the requests in a row that nobody answered.
	silent int
}

// maxSilentRequests ends an update once so many requests in a row had no answer:
// each waits for its timeout, there is one for every certificate, and a caller
// waits for the update, the opening of the store among them. The next update
// goes on with what is missing. The value is this module's judgement.
const maxSilentRequests = 3

// fetched takes the outcome of a request for one certificate or directory; the
// error ends the run.
func (u *certificateUpdate) fetched(err error) error {
	switch {
	case err == nil:
		u.silent = 0
		return nil
	case u.missed == nil || isTransient(err) && !isTransient(u.missed):
		u.missed = err
	}
	if !isSilence(err) {
		u.silent = 0
		return nil
	}
	u.silent++
	if u.silent < maxSilentRequests {
		return nil
	}
	return fmt.Errorf("dcl: %d requests in a row had no answer: %w", u.silent, err)
}

// isTransient is [dcl.IsTransient] for the requests of an update, those to
// GitHub included.
func isTransient(err error) bool {
	var he *gitHubHTTPError
	return dcl.IsTransient(err) || isSilence(err) || errors.As(err, &he) && he.status >= http.StatusInternalServerError
}

// isSilence reports whether the request of err ended without an answer.
func isSilence(err error) bool {
	var ue *url.Error
	return errors.As(err, &ue) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, io.ErrUnexpectedEOF)
}

// fetch is #fetchCertificates (DclCertificateService.ts:1200-1247 at
// 2fc8945be).
func (u *certificateUpdate) fetch(ctx context.Context) error {
	s := u.s
	s.revocations.removeUnused(ctx)
	before := s.count()
	if err := u.fetchSources(ctx); err != nil {
		// What one source gave is kept although a later one failed. A
		// certificate replaced alone does not count: the next update fetches it
		// again.
		if s.count() > before {
			s.saveIndex(context.WithoutCancel(ctx))
		}
		return err
	}
	s.saveIndex(ctx)
	total := s.count()
	s.log.InfoContext(ctx, "dcl.certificates.updated", slog.Int("new", total-before), slog.Int("total", total))
	return nil
}

func (u *certificateUpdate) fetchSources(ctx context.Context) error {
	if err := u.fetchLedger(ctx, u.s.ledger(true)); err != nil {
		return err
	}
	if !u.s.opts.FetchTestCertificates {
		return nil
	}
	if err := u.fetchLedger(ctx, u.s.ledger(false)); err != nil {
		return err
	}
	if u.s.github == nil {
		return nil
	}
	for _, d := range u.s.github.certificateDirs() {
		if err := u.fetchGitHub(ctx, d); err != nil {
			return err
		}
	}
	return nil
}

// maxRootsPerUpdate and maxGitHubFilesPerUpdate bound the roots of one
// ledger and the .der files of one GitHub directory an update fetches,
// one request each, while it holds the update slot: past them the rest
// is not fetched, logged once (an Ahead-of-matter.js row: matter.js
// loops every listed root and file, certRefs in
// DclCertificateService.ts:1258-1261,
// :1418-1421, :1449-1452 at 2fc8945be). The value 1024 is this module's
// judgement, not a measured figure: it is meant to sit well above both
// lists; the ledger's current root count was not measured.
const (
	maxRootsPerUpdate       = 1024
	maxGitHubFilesPerUpdate = 1024
)

// maxCertificatesPerRootAnswer bounds the certificates one root's answer
// (the approved certificates of one subject and key identifier) adds to
// the store: an answer is a handful, and the index and the blob saveIndex
// writes at every update otherwise grow with whatever the ledger sends —
// about 2·10⁴ certificates per answer within its body bound, per root.
// Past the bound the rest is not stored, logged once per answer. The value
// 16 is this module's judgement, not a measured figure.
const maxCertificatesPerRootAnswer = 16

// fetchLedger is #fetchDclCertificates
// (DclCertificateService.ts:1250-1267 at 2fc8945be).
func (u *certificateUpdate) fetchLedger(ctx context.Context, l ledger) error {
	refs, err := l.RootCertificates(ctx)
	if err != nil {
		return err
	}
	u.s.log.DebugContext(ctx, "dcl.certificates.roots", slog.Bool("production", l.production), slog.Int("count", len(refs)))
	if l.production {
		u.s.judgeRoots(ctx, refs)
	}
	if len(refs) > maxRootsPerUpdate {
		u.s.log.WarnContext(ctx, "dcl.certificates.too_many_roots", slog.Bool("production", l.production), slog.Int("count", len(refs)),
			slog.Int("max", maxRootsPerUpdate))
		refs = refs[:maxRootsPerUpdate]
	}
	for _, ref := range refs {
		if err := ctx.Err(); err != nil {
			return err
		}
		_, err := u.s.fetchAndStoreCertificate(ctx, l, ref, u.scope)
		if err := u.fetched(err); err != nil {
			return err
		}
	}
	return ctx.Err()
}

// fetchAndStoreCertificate is #fetchAndStoreCertificate
// (DclCertificateService.ts:1285-1372 at 2fc8945be): one root's certificates,
// each stored under its own key identifier once its DER parses as a PAA and
// carries the key identifier the ledger states — at most
// maxCertificatesPerRootAnswer of them, ref's own first. It reports whether
// the store holds a usable certificate for ref; the error is the request's.
func (s *CertificateStore) fetchAndStoreCertificate(ctx context.Context, l ledger, ref dcl.SubjectReference, scope fetchScope) (bool, error) {
	refID := normalizeKeyID(ref.SubjectKeyID)
	if scope == fetchMissing {
		existing, ok := s.lookup(refID)
		// A stored test certificate the production ledger lists is upgraded
		// (DclCertificateService.ts:1300-1306 at 2fc8945be) by the production
		// ledger's own record: it is fetched
		// and stored below, its DER replacing the test source's, and the
		// entry stays a test certificate when that fetch fails. matter.js
		// sets the flag on the stored entry by key identifier alone and
		// returns before the fetch (DclCertificateService.ts:1298-1302,
		// :1313 at 2fc8945be); this is ahead of it. A production entry the
		// production ledger did not answer the bytes of (one a store wrote
		// before that rule) is fetched again too.
		upgrade := l.production && (!existing.IsProduction || !existing.ProductionLedger)
		if ok && !upgrade {
			return true, nil
		}
	}
	certs, err := l.RootCertificateBySubject(ctx, ref)
	if err != nil {
		s.log.InfoContext(ctx, "dcl.certificates.fetch_failed", slog.String("subject", ref.Subject), slog.String("skid", ref.SubjectKeyID), slog.Any("err", err))
		return false, err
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
			VID: cert.VID, IsRoot: cert.IsRoot, IsProduction: l.production, Kind: KindPAA,
		}, l.production)
		taken++
		stored = stored || id == refID
	}
	return stored, nil
}

// parseAndCheckSkid is #parseAndCheckSkid (DclCertificateService.ts:584-608).
// It keeps a certificate from being filed under a key identifier not its own.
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
// (DclCertificateService.ts:1374-1381).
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

// gitHubFailed is #logGithubFetchFailure
// (DclCertificateService.ts:1389-1396): d could not be listed. An operator need
// not know of a rate limit while the store has test certificates of the kind.
func (u *certificateUpdate) gitHubFailed(ctx context.Context, d certificateDir, err error) {
	var he *gitHubHTTPError
	level := slog.LevelInfo
	if errors.As(err, &he) && he.isRateLimit() {
		u.gitHubLimited = true
		if u.s.hasTestCertificatesOfKind(d.kind) {
			level = slog.LevelDebug
		}
	}
	u.s.log.Log(ctx, level, "dcl.certificates.github_failed", slog.String("message", d.failure), slog.Any("err", err))
}

// certificateDir is a directory of the development-certificate repository.
type certificateDir struct {
	path string
	kind Kind
	// accepts is whether a .der file of the directory is fetched, by its name;
	// nil is every one.
	accepts func(name string) bool
	failure string // what is logged when the directory cannot be listed
}

// certificateDirs are the directories an update fetches: the PAAs but the
// dcld_mirror_ ones, which the ledger serves itself (#fetchGitHubCertificates,
// DclCertificateService.ts:1401-1430), and the CD signers
// (#fetchGitHubCdSignerCertificates, DclCertificateService.ts:1436-1461).
func (g *githubClient) certificateDirs() []certificateDir {
	return []certificateDir{
		{
			path: g.cfg.CertPath, kind: KindPAA, failure: "No PAAs from GitHub",
			accepts: func(name string) bool { return !strings.HasPrefix(name, "dcld_mirror_") },
		},
		{path: g.cfg.CDSignerCertPath, kind: KindCDSigner, failure: "No CD signers from GitHub"},
	}
}

// fetchGitHub stores the certificates of d. A failure is logged; the error ends
// the run.
func (u *certificateUpdate) fetchGitHub(ctx context.Context, d certificateDir) error {
	if u.gitHubLimited {
		return nil
	}
	files, err := u.s.github.list(ctx, d.path)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		u.gitHubFailed(ctx, d, err)
		return u.fetched(err)
	}
	for _, file := range u.s.capGitHubFiles(files, d) {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := u.fetched(u.s.fetchGitHubCertificate(ctx, file, d.kind, u.scope)); err != nil {
			return err
		}
	}
	return ctx.Err()
}

// capGitHubFiles is files' .der entries that d accepts, up to
// maxGitHubFilesPerUpdate — the cap counts only files that would be fetched;
// the rest is logged once and dropped.
func (s *CertificateStore) capGitHubFiles(files []githubEntry, d certificateDir) []githubEntry {
	der := make([]githubEntry, 0, min(len(files), maxGitHubFilesPerUpdate))
	skipped := 0
	for _, file := range files {
		if !strings.HasSuffix(file.Path, ".der") || (d.accepts != nil && !d.accepts(file.Path)) {
			continue
		}
		if len(der) == maxGitHubFilesPerUpdate {
			skipped++
			continue
		}
		der = append(der, file)
	}
	if skipped > 0 {
		s.log.Warn("dcl.certificates.too_many_github_files", slog.String("path", d.path), slog.Int("count", len(der)+skipped), slog.Int("max", maxGitHubFilesPerUpdate))
	}
	return der
}

// fetchGitHubCertificate is #fetchGitHubCertificate and
// #fetchGitHubCdSignerCertificate (DclCertificateService.ts:1466-1551): stored
// as a test certificate under its own key identifier, named by its file. The
// error is logged.
func (s *CertificateStore) fetchGitHubCertificate(ctx context.Context, file githubEntry, kind Kind, scope fetchScope) error {
	der, err := s.github.read(ctx, file)
	var c *trustCert
	if err == nil {
		c, err = parseTrustStoreCertificate(der, kind)
	}
	if err != nil {
		s.log.InfoContext(ctx, "dcl.certificates.github_certificate_failed", slog.String("file", file.Path), slog.Any("err", err))
		return err
	}
	id := hexUpper(c.X509.SubjectKeyId)
	if _, ok := s.lookup(id); ok && scope == fetchMissing {
		return nil
	}
	m := metadataOf(c, kind, false)
	m.Subject = strings.Replace(file.Path, ".der", "", 1)
	s.storeCertificate(id, der, m, false)
	return nil
}
