// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/protocol/src/dcl/DclVendorInfoService.ts (matter.js) — pin lifts are followed function by function.

package dcl

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/dclseam"
	"thingfabric.dev/go-fabric/internal/observe"
)

// VendorInfo is one vendor — matter.js VendorInfo
// (packages/protocol/src/dcl/DclVendorInfoService.ts:41-48 at 2fc8945be):
// the ledger's vendor record normalised, an unset preferred name or
// landing page "" (#normalizeDclVendor, :391-403).
//
// Every text is the vendor's own, as it wrote it into the ledger, and
// VendorLandingPageURL is an http:// or https:// URL or "": the service clears
// any other, one without a scheme included.
type VendorInfo struct {
	VendorID             datatype.VendorID `json:"vendorId"`
	VendorName           string            `json:"vendorName"`
	CompanyLegalName     string            `json:"companyLegalName"`
	CompanyPreferredName string            `json:"companyPreferredName"`
	VendorLandingPageURL string            `json:"vendorLandingPageUrl"`
	Creator              string            `json:"creator"`
}

// ProductInfo is a product as a commissioning UI shows it — matter.js
// ProductInfo (DclVendorInfoService.ts:54-135): the device model of the
// ledger with its bitmaps kept as the ledger states them (matter.js decodes
// them into flag objects) and the maintenance URL under its ProductInfo
// name. An unset URL is "", an unset revision 0.
//
// Every text is the vendor's own, as it wrote it into the ledger: a host shows
// it as text. Every URL is an http:// or https:// URL or "": the service clears
// any other, one without a scheme included. Where such a URL leads is the
// vendor's choice.
type ProductInfo struct {
	DeviceTypeID                               datatype.DeviceTypeID
	ProductName                                string
	ProductLabel                               string
	PartNumber                                 string
	DiscoveryCapabilities                      uint32
	CommissioningFlow                          uint8
	CommissioningCustomFlowURL                 string
	CommissioningModeInitialStepsHint          uint32
	CommissioningModeInitialStepsInstruction   string
	CommissioningModeSecondaryStepsHint        uint32
	CommissioningModeSecondaryStepsInstruction string
	CommissioningFallbackURL                   string
	UserManualURL                              string
	SupportURL                                 string
	ProductURL                                 string
	LSFURL                                     string
	LSFRevision                                uint32
	EnhancedSetupFlowOptions                   uint32
	EnhancedSetupFlowTCURL                     string
	EnhancedSetupFlowTCRevision                uint32
	EnhancedSetupFlowMaintenanceURL            string
}

// VendorSeed is a vendor list bundled with the program — matter.js
// SeedSource of VendorEntry (packages/protocol/src/dcl/SeedTypes.ts):
// controller/dcl/snapshot's vendor file (Snapshot.VendorSeed).
type VendorSeed struct {
	BuiltAt       string
	ExpectedCount int
	Vendors       []VendorInfo
}

// StaticVendors are the vendors known without the ledger (staticVendors),
// the one list the service's vendor list and controller/dcl/snapshot's
// read; each call returns a new slice.
func StaticVendors() []VendorInfo { return staticVendors() }

// staticVendors are the vendors known without the ledger — matter.js
// STATIC_VENDORS (DclVendorInfoService.ts:138-159 at 2fc8945be): the
// specification's test vendor ids 0xFFF1–0xFFF4 and Nabu Casa. A ledger
// record of the same id takes precedence.
func staticVendors() []VendorInfo {
	out := make([]VendorInfo, 0, 5)
	for _, id := range []datatype.VendorID{0xFFF1, 0xFFF2, 0xFFF3, 0xFFF4} {
		out = append(out, VendorInfo{
			VendorID: id, VendorName: "Test Vendor", CompanyLegalName: "Test Vendor Inc.", CompanyPreferredName: "Test Vendor",
			VendorLandingPageURL: "https://test.example.com", Creator: "System",
		})
	}
	return append(out, VendorInfo{
		VendorID: 4939, VendorName: "Nabu Casa", CompanyLegalName: "Nabu Casa, Inc.", CompanyPreferredName: "Nabu Casa",
		VendorLandingPageURL: "https://www.nabucasa.com", Creator: "System",
	})
}

// DefaultVendorUpdateInterval is the period of the vendor refresh —
// matter.js's Days.one (DclVendorInfoService.ts:199-205).
const DefaultVendorUpdateInterval = 24 * time.Hour

// VendorInfoOptions configure a [VendorInfoService] — matter.js
// DclVendorInfoService.Options (DclVendorInfoService.ts:470-496).
type VendorInfoOptions struct {
	// Client is the ledger; nil is the production ledger (DclConfig.production).
	Client *Client
	// Store keeps the fetched vendors across runs — matter.js's "vendors"
	// storage context "info" (DclVendorInfoService.ts:190-191); nil is a [MemoryStore].
	Store Store
	// UpdateInterval is the period of the refresh; 0 is
	// [DefaultVendorUpdateInterval], negative disables it (matter.js's null),
	// the early one after a failure included.
	UpdateInterval time.Duration
	// Offline never asks the ledger: the service serves the stored, seeded
	// and static vendors and answers every product as absent (DclVendorInfoService.ts:214-216,
	// :238-241, :264-267).
	Offline bool
	// Seed, when set, replaces a store holding fewer vendors than its
	// ExpectedCount (#consumeVendorSeed, DclVendorInfoService.ts:405-456).
	Seed *VendorSeed
	// Clock paces the refresh; nil is the system clock.
	Clock clock.Clock
	// Logger receives the diagnostics; nil discards.
	Logger *slog.Logger
}

// VendorUpdate is what an observer of a [VendorInfoService] learns after a
// refresh: the vendors the ledger answered, or the refresh's error.
type VendorUpdate struct {
	Vendors int
	Err     error
}

// VendorInfoService resolves vendor ids to vendor information and vendor
// and product ids to product information — matter.js DclVendorInfoService
// (DclVendorInfoService.ts:166-468). Its vendors are, in order of
// precedence, the ledger's last answer (kept in its Store), a seed for an
// emptier store, and the static vendors; it refreshes from the ledger at
// once and every UpdateInterval unless offline, and sooner after a failure that
// may pass ([VendorInfoService.Update]). It is safe for concurrent use.
type VendorInfoService struct {
	opts   VendorInfoOptions
	client *Client
	store  Store
	log    *slog.Logger

	// mu guards the fields below.
	mu    sync.Mutex
	index map[datatype.VendorID]VendorInfo
	// kept is the number of vendors the store holds.
	kept int
	// refresh says when the next periodic refresh is due, and timer starts it;
	// both are nil without one.
	refresh *dclseam.Refresh
	timer   clock.Timer

	// life ends with Close, by end. The periodic refresh runs under it, so
	// that a shutdown waits for the request in flight, not for every page a
	// ledger keeps answering. running counts the periodic refreshes under way; one
	// is added with mu held and life not ended.
	life    context.Context //nolint:containedctx // the service's own lifetime
	end     context.CancelFunc
	running sync.WaitGroup

	fetchMu  sync.Mutex // one fetch at a time (#fetchPromise, DclVendorInfoService.ts:243-256)
	fetching *vendorFetch

	observers observe.Listeners[observedUpdate]
}

// vendorFetch is a refresh in flight: err is its outcome, set before done
// closes.
type vendorFetch struct {
	done chan struct{}
	err  error
}

// observedUpdate is a [VendorUpdate] with the context its observers get.
type observedUpdate struct {
	ctx context.Context
	VendorUpdate
}

// NewVendorInfoService builds the service — the construction of
// DclVendorInfoService (DclVendorInfoService.ts:176-212): the stored vendors, then the seed when
// the store holds fewer than its ExpectedCount, then the static vendors
// for every id still unknown, then a refresh (unless offline) and, unless
// offline or disabled, the periodic refresh. A failed refresh is logged;
// a store that does not load is the error, one whose content does not
// parse is logged and read as empty.
func NewVendorInfoService(ctx context.Context, opts VendorInfoOptions) (*VendorInfoService, error) {
	s := &VendorInfoService{opts: opts, client: opts.Client, store: opts.Store, log: opts.Logger, index: map[datatype.VendorID]VendorInfo{}}
	s.life, s.end = context.WithCancel(context.Background())
	if s.client == nil {
		s.client = NewClient(ProductionURL)
	}
	if s.store == nil {
		s.store = &MemoryStore{}
	}
	if s.log == nil {
		s.log = slog.New(slog.DiscardHandler)
	}
	if s.opts.Clock == nil {
		s.opts.Clock = clock.System{}
	}
	interval := opts.UpdateInterval
	if interval == 0 {
		interval = DefaultVendorUpdateInterval
	}
	s.log.Info("matter.controller.dcl.vendor_info.initialize", slog.String("source", s.client.baseURL()),
		slog.String("interval", intervalString(interval)), slog.Bool("offline", opts.Offline))
	if err := s.loadVendors(ctx); err != nil {
		return nil, err
	}
	if opts.Seed != nil {
		if err := s.consumeSeed(ctx, *opts.Seed); err != nil {
			return nil, err
		}
	}
	s.addStaticVendors()
	if !opts.Offline && interval > 0 {
		s.refresh = dclseam.NewRefresh(interval, nil)
	}
	_ = s.Update(ctx)
	return s, nil
}

func intervalString(d time.Duration) string {
	if d < 0 {
		return "disabled"
	}
	return d.String()
}

// schedule arms the periodic refresh after one that ended, in place of the one
// that was due: after the interval, or with again sooner.
func (s *VendorInfoService) schedule(again bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.refresh == nil || s.isClosed() {
		return
	}
	if s.timer != nil {
		s.timer.Stop()
	}
	s.timer = s.opts.Clock.AfterFunc(s.refresh.Next(again), func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if !s.isClosed() {
			s.running.Go(func() { _ = s.Update(s.life) }) // logged by Update, which arms the next one
		}
	})
}

func (s *VendorInfoService) isClosed() bool { return s.life.Err() != nil }

// Offline reports whether the service never asks the ledger (DclVendorInfoService.ts:214-216).
func (s *VendorInfoService) Offline() bool { return s.opts.Offline }

// InfoFor is the vendor of id; false when the service knows none
// (infoFor, DclVendorInfoService.ts:221-224).
func (s *VendorInfoService) InfoFor(id datatype.VendorID) (VendorInfo, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.index[id]
	return v, ok
}

// Vendors is every vendor the service knows, in id order (the vendors
// getter, DclVendorInfoService.ts:229-231).
func (s *VendorInfoService) Vendors() []VendorInfo {
	s.mu.Lock()
	out := make([]VendorInfo, 0, len(s.index))
	for _, v := range s.index {
		out = append(out, v)
	}
	s.mu.Unlock()
	slices.SortFunc(out, func(a, b VendorInfo) int { return int(a.VendorID) - int(b.VendorID) })
	return out
}

// Update refreshes the vendors from the ledger and stores what it answered
// — update with #fetchVendorsFromDcl (DclVendorInfoService.ts:238-262, :369-388): nothing on a
// closed or offline service; a refresh already running is waited for
// instead of a second, and its outcome is this call's; a failure is logged
// and returned, the vendors known stay. An answer without a vendor is a failure
// while the store holds some: it replaces nothing, where matter.js stores it
// (vendorsToStore, DclVendorInfoService.ts:373-386 at 2fc8945be; BD-Matter-DCL-EmptyVendorList).
// Each refresh is reported to the observers ([Observe]), and sets when the next
// periodic one is due: after UpdateInterval, or after a transient failure
// ([IsTransient]) in a minute, and then after twice as long each time up to an
// hour (BD-Matter-DCL-RefreshRetry).
func (s *VendorInfoService) Update(ctx context.Context) error {
	if s.isClosed() || s.opts.Offline {
		return nil
	}
	s.fetchMu.Lock()
	if wait := s.fetching; wait != nil {
		s.fetchMu.Unlock()
		select {
		case <-wait.done:
			return wait.err
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	fetch := &vendorFetch{done: make(chan struct{})}
	s.fetching = fetch
	s.fetchMu.Unlock()
	n, err := s.fetchVendors(ctx)
	s.schedule(IsTransient(err) || ctx.Err() != nil)
	s.fetchMu.Lock()
	s.fetching = nil
	fetch.err = err
	close(fetch.done)
	s.fetchMu.Unlock()
	if err != nil {
		s.log.Info("matter.controller.dcl.vendor_info.update_failed", slog.Any("err", err))
	}
	s.notify(ctx, VendorUpdate{Vendors: n, Err: err})
	return err
}

func (s *VendorInfoService) fetchVendors(ctx context.Context) (int, error) {
	s.log.Info("matter.controller.dcl.vendor_info.fetching")
	vendors, err := s.client.Vendors(ctx)
	if err != nil {
		return 0, err
	}
	stored := make([]VendorInfo, 0, len(vendors))
	s.mu.Lock()
	if len(vendors) == 0 && s.kept > 0 {
		kept := s.kept
		s.mu.Unlock()
		return 0, dclErrorf("the ledger lists no vendor this client can read; the %d stored ones stay", kept)
	}
	for _, v := range vendors {
		info := VendorInfo{
			VendorID: v.VendorID, VendorName: v.VendorName, CompanyLegalName: v.CompanyLegalName,
			CompanyPreferredName: v.CompanyPreferredName, VendorLandingPageURL: dclseam.WebURL(v.VendorLandingPageURL), Creator: v.Creator,
		}
		s.index[info.VendorID] = info
		stored = append(stored, info)
	}
	s.mu.Unlock()
	if err := s.save(ctx, stored); err != nil {
		return len(vendors), err
	}
	s.log.Info("matter.controller.dcl.vendor_info.stored", slog.Int("vendors", len(stored)))
	return len(vendors), nil
}

// ProductInfoFor is the product vid/pid from the ledger — productInfoFor
// (DclVendorInfoService.ts:264-279) with #normalizeProductModel (:281-342): false on a closed or
// offline service and for a product the ledger does not have (NOT_FOUND);
// another error of the ledger is returned.
func (s *VendorInfoService) ProductInfoFor(ctx context.Context, vid datatype.VendorID, pid uint16) (ProductInfo, bool, error) {
	if s.isClosed() || s.opts.Offline {
		return ProductInfo{}, false, nil
	}
	m, err := s.client.Model(ctx, vid, pid)
	if IsNotFound(err) {
		s.log.Debug("matter.controller.dcl.vendor_info.product_not_found", slog.Int("vendor_id", int(vid)), slog.Int("product_id", int(pid)))
		return ProductInfo{}, false, nil
	}
	if err != nil {
		return ProductInfo{}, false, err
	}
	return ProductInfo{
		DeviceTypeID: m.DeviceTypeID, ProductName: m.ProductName, ProductLabel: m.ProductLabel, PartNumber: m.PartNumber,
		DiscoveryCapabilities: m.DiscoveryCapabilitiesBitmask, CommissioningFlow: m.CommissioningCustomFlow,
		CommissioningCustomFlowURL:                 dclseam.WebURL(m.CommissioningCustomFlowURL),
		CommissioningModeInitialStepsHint:          m.CommissioningModeInitialStepsHint,
		CommissioningModeInitialStepsInstruction:   m.CommissioningModeInitialStepsInstruction,
		CommissioningModeSecondaryStepsHint:        m.CommissioningModeSecondaryStepsHint,
		CommissioningModeSecondaryStepsInstruction: m.CommissioningModeSecondaryStepsInstruction,
		CommissioningFallbackURL:                   dclseam.WebURL(m.CommissioningFallbackURL), UserManualURL: dclseam.WebURL(m.UserManualURL), SupportURL: dclseam.WebURL(m.SupportURL),
		ProductURL: dclseam.WebURL(m.ProductURL), LSFURL: dclseam.WebURL(m.LSFURL), LSFRevision: m.LSFRevision,
		EnhancedSetupFlowOptions: m.EnhancedSetupFlowOptions, EnhancedSetupFlowTCURL: dclseam.WebURL(m.EnhancedSetupFlowTCURL),
		EnhancedSetupFlowTCRevision: m.EnhancedSetupFlowTCRevision, EnhancedSetupFlowMaintenanceURL: dclseam.WebURL(m.MaintenanceURL),
	}, true, nil
}

// loadVendors is #loadVendors (DclVendorInfoService.ts:344-352).
func (s *VendorInfoService) loadVendors(ctx context.Context) error {
	b, err := s.store.Load(ctx)
	if err != nil {
		return fmt.Errorf("dcl: vendor store: %w", err)
	}
	if len(b) == 0 {
		return nil
	}
	var stored []VendorInfo
	if err := json.Unmarshal(b, &stored); err != nil {
		// A cache of ledger answers: read as empty, refetched.
		s.log.Warn("matter.controller.dcl.vendor_info.store_unreadable", slog.Any("err", err))
		return nil
	}
	for _, v := range stored {
		v.VendorLandingPageURL = dclseam.WebURL(v.VendorLandingPageURL)
		s.index[v.VendorID] = v
	}
	s.kept = len(stored)
	s.log.Info("matter.controller.dcl.vendor_info.loaded", slog.Int("vendors", len(s.index)))
	return nil
}

// consumeSeed is #consumeVendorSeed (DclVendorInfoService.ts:405-456): skipped when the store
// already holds ExpectedCount vendors; otherwise the seed replaces the
// index and is stored. The snapshot validated its entries when it loaded.
func (s *VendorInfoService) consumeSeed(ctx context.Context, seed VendorSeed) error {
	if len(s.index) >= seed.ExpectedCount {
		s.log.Info("matter.controller.dcl.vendor_info.seed_skipped", slog.Int("stored", len(s.index)), slog.Int("expected", seed.ExpectedCount))
		return nil
	}
	if len(seed.Vendors) == 0 {
		return nil
	}
	s.index = map[datatype.VendorID]VendorInfo{}
	vendors := slices.Clone(seed.Vendors)
	for i := range vendors {
		vendors[i].VendorLandingPageURL = dclseam.WebURL(vendors[i].VendorLandingPageURL)
		s.index[vendors[i].VendorID] = vendors[i]
	}
	if err := s.save(ctx, vendors); err != nil {
		return err
	}
	s.log.Info("matter.controller.dcl.vendor_info.seeded", slog.Int("vendors", len(seed.Vendors)), slog.String("built_at", seed.BuiltAt))
	return nil
}

// addStaticVendors is #addStaticVendors (DclVendorInfoService.ts:358-364): a static vendor only
// for an id no record names. The static vendors are never stored.
func (s *VendorInfoService) addStaticVendors() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, v := range staticVendors() {
		if _, ok := s.index[v.VendorID]; !ok {
			s.index[v.VendorID] = v
		}
	}
}

func (s *VendorInfoService) save(ctx context.Context, vendors []VendorInfo) error {
	b, err := json.Marshal(vendors)
	if err != nil {
		return err
	}
	if err := s.store.Save(ctx, b); err != nil {
		return fmt.Errorf("dcl: vendor store: %w", err)
	}
	s.mu.Lock()
	s.kept = len(vendors)
	s.mu.Unlock()
	return nil
}

// Observe calls fn after every refresh from the ledger, until the returned
// function is called. matter.js's service has no observable (its users
// read it); the hook is this module's, for a UI that shows the vendors.
// The observers run in the order they were added, on the refresh's goroutine,
// and must not block; a panic in one is logged and the others still run. ctx is the
// refresh's context without its cancellation: the caller's of [VendorInfoService.Update],
// the service's own for a periodic refresh.
func (s *VendorInfoService) Observe(fn func(ctx context.Context, u VendorUpdate)) (unsubscribe func()) {
	if fn == nil {
		return func() {}
	}
	return s.observers.Add(func(u observedUpdate) { fn(u.ctx, u.VendorUpdate) })
}

func (s *VendorInfoService) notify(ctx context.Context, u VendorUpdate) {
	s.observers.Emit(s.log, "matter.controller.dcl.vendor_info.observer_panic", "refresh", observedUpdate{context.WithoutCancel(ctx), u})
}

// Close stops the periodic refresh and waits for a running one — close
// (DclVendorInfoService.ts:458-468). A running periodic refresh is cancelled first, so Close
// waits for its request in flight; a refresh a caller started runs under
// the caller's context. Idempotent; a concurrent Close returns once the
// first has cleaned up.
func (s *VendorInfoService) Close() {
	s.end()
	s.mu.Lock()
	if s.timer != nil {
		s.timer.Stop()
		s.timer = nil
	}
	s.mu.Unlock()
	s.running.Wait()
	s.fetchMu.Lock()
	wait := s.fetching
	s.fetchMu.Unlock()
	if wait != nil {
		<-wait.done
	}
}
