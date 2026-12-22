// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package core

import (
	"context"
	"log/slog"
	"slices"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/bdx"
	"thingfabric.dev/go-fabric/clock"
	provdef "thingfabric.dev/go-fabric/cluster/spec/otasoftwareupdateprovider"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

// OTAUpdateManager is what the [OTAProvider] asks of the update manager
// that owns its requestors' [OTAUpdateAttempt]s: exactly the calls
// matter.js's OtaSoftwareUpdateProviderServer makes of its
// SoftwareUpdateManager (beginQuery :154, endQuery :158, admitQuery :190,
// mayDelegateConsentTo :202, reportAttemptStatus :204, :227, :250, :426,
// offerUpdate :247, bdxTransferOptionsFor :263, offerAnswered :312,
// attemptFor :339, applyUpdate :359, updateApplied :386 — packages/node/src/behaviors/
// ota-software-update-provider/OtaSoftwareUpdateProviderServer.ts at effbe2151).
//
// The manager decides; the provider asks. Each method takes the manager's
// own lock, and a manager may change its own state — a queued update —
// in the same step as the attempt. [NewOTAStandaloneManager] is the
// manager without a queue a provider runs with by default;
// controller/softwareupdate's Manager is the one with a queue. A manager
// that also implements [contract.FabricScopedState] is handed the
// provider's fabric removal.
//
// ctx of every method is the provider's command's — QueryImage,
// ApplyUpdateRequest, NotifyUpdateApplied — with its cancellation, or,
// for a status a transfer reports, the values of the query that offered
// it.
type OTAUpdateManager interface {
	// BeginQuery starts the attempt of a QueryImage that just arrived
	// (SoftwareUpdateManager.ts:1733-1741 at effbe2151, as the lines below).
	BeginQuery(ctx context.Context, peer OTAPeer) *OTAUpdateAttempt
	// EndQuery ends the query: its attempt ends too, unless the provider
	// answered the query with its offer (:1782-1791).
	EndQuery(ctx context.Context, a *OTAUpdateAttempt)
	// AdmitQuery decides whether the query that arrived on the session of
	// sessionID, from a requestor that reports reportedVersion, may get an
	// offer while the requestor has an attempt with one; false answers
	// Busy (:1802-1897).
	AdmitQuery(ctx context.Context, peer OTAPeer, sessionID datatype.SessionID, reportedVersion uint32) bool
	// MayDelegateConsentTo reports whether the requestor may obtain the
	// user's consent itself (:631-647).
	MayDelegateConsentTo(ctx context.Context, peer OTAPeer, req provdef.QueryImageRequest) bool
	// ReportAttemptStatus records a status of the attempt, other than
	// Done (:2022-2035), and reports whether it did: an ended attempt
	// takes none, and a status in unless leaves the attempt as it is. The
	// check and the report are one step under the manager's lock — the
	// transfer's closed listener checks the status
	// (OtaSoftwareUpdateProviderServer.ts:288-297) and reports through
	// endpoint.act (:424-430). The provider's [OTAProviderConfig].OnAttemptStatus
	// learns a status that was recorded.
	ReportAttemptStatus(ctx context.Context, a *OTAUpdateAttempt, status OTAUpdateStatus, unless ...OTAUpdateStatus) bool
	// OfferUpdate records the offer of the query, after the provider's
	// last wait; false when the attempt ended meanwhile, which the
	// provider answers NotAvailable (:1743-1761).
	OfferUpdate(ctx context.Context, a *OTAUpdateAttempt, token []byte, version uint32) bool
	// OfferAnswered records that the provider answered the query with its
	// offer (:1763-1780).
	OfferAnswered(ctx context.Context, a *OTAUpdateAttempt)
	// AttemptFor is the requestor's running attempt with an offer under
	// token, nil when none (:1793-1800).
	AttemptFor(ctx context.Context, peer OTAPeer, token []byte) *OTAUpdateAttempt
	// ApplyUpdate decides an ApplyUpdateRequest by the apply table and
	// records the outcome, Applying with applyDelay or Cancelled; true
	// answers Proceed, false Discontinue (:1913-1959).
	ApplyUpdate(ctx context.Context, peer OTAPeer, token []byte, newVersion uint32, applyDelay time.Duration) bool
	// UpdateApplied records the requestor's NotifyUpdateApplied
	// (:1974-2020).
	UpdateApplied(ctx context.Context, peer OTAPeer, token []byte, softwareVersion uint32)
	// BDXTransferOptionsFor is how BDX carries the requestor's image: the
	// block size and MRP margin of its scope
	// (SoftwareUpdateManager.ts:1530-1536).
	BDXTransferOptionsFor(ctx context.Context, peer OTAPeer) bdx.ScopeConfig
}

// otaStandaloneManager is the [OTAUpdateManager] without a queue.
type otaStandaloneManager struct {
	mu  sync.Mutex
	set *OTAUpdateAttempts

	bdx      *bdx.Responder
	maxBlock uint16
	delegate bool
	activity func(datatype.SessionID) (time.Time, bool)
	clock    clock.Clock
	logger   *slog.Logger

	// restartedForTests, nil in production, learns the session of each
	// query admitted for the requestor's restart.
	restartedForTests func(sessionID datatype.SessionID)
}

var (
	_ OTAUpdateManager           = (*otaStandaloneManager)(nil)
	_ contract.FabricScopedState = (*otaStandaloneManager)(nil)
)

// NewOTAStandaloneManager returns the manager a provider without an update
// queue runs with — [OTAProviderConfig].Manager left nil: the attempts of
// the requestors and the rules matter.js decides on them alone
// ([OTAUpdateAttempts]), with no update queued for any requestor. So a host
// with its own [OTAImageSource] and no manager still answers by the Matter
// rules: one answered offer per requestor, the admission of a new query,
// the apply table and the end of an attempt at NotifyUpdateApplied.
// matter.js has no provider without its SoftwareUpdateManager
// (OtaSoftwareUpdateProviderServer.ts:82-83 at effbe2151).
//
// It also implements [contract.FabricScopedState]: a removed fabric's
// attempts end and its requestors lose their transfer scope.
func NewOTAStandaloneManager(cfg OTAStandaloneManagerConfig) OTAUpdateManager {
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	clk := clock.Or(cfg.Clock)
	return &otaStandaloneManager{
		set: &OTAUpdateAttempts{clock: clk}, bdx: cfg.BDX, maxBlock: cfg.BDXMaxBlockSize,
		delegate: cfg.DelegateConsentToRequestor, activity: cfg.SessionActivity, clock: clk, logger: logger,
	}
}

// OTAStandaloneManagerConfig configures [NewOTAStandaloneManager]. A
// provider without a Manager builds it from its own configuration
// ([OTAProviderConfig]: BDX, BDXMaxBlockSize, DelegateConsentToRequestor,
// Clock, Logger); a host that knows its sessions' activity builds it
// itself and hands it over as [OTAProviderConfig].Manager.
type OTAStandaloneManagerConfig struct {
	// BDX is the node's BDX responder the images are served through: the
	// manager reads a requestor's running transfer from it and cancels it
	// for a restarted requestor. nil knows no transfer.
	BDX *bdx.Responder
	// BDXMaxBlockSize, when set, caps the block size of the image
	// transfers the manager offers (bdxTransferOptionsFor maxBlockSize,
	// SoftwareUpdateManager.ts:1530-1536 at effbe2151).
	BDXMaxBlockSize uint16
	// DelegateConsentToRequestor lets the manager delegate the consent of
	// an image that needs one to a requestor whose QueryImage says it can
	// consent ([OTAProviderConfig].DelegateConsentToRequestor).
	//
	// Mirrors matter.js packages/node/src/behavior/system/software-update/SoftwareUpdateManager.ts:2174-2187 at effbe2151
	// (State.delegateConsentToRequestor, default false).
	DelegateConsentToRequestor bool
	// SessionActivity, when set, reports when the peer last sent on the
	// secure session of the id, false for a session it does not know. The
	// manager's admission compares a running transfer's session with the
	// query's by it (SoftwareUpdateManager.ts:1863 at effbe2151 compares
	// their activeTimestamp); without it, or when it knows either session
	// not, the transfer's last block stands in for its session's activity
	// and the query's session is active now.
	SessionActivity func(sessionID datatype.SessionID) (time.Time, bool)
	// Clock is the manager's clock. Nil is [clock.System].
	Clock clock.Clock
	// Logger is the manager's logger; nil is slog.Default().
	Logger *slog.Logger
}

// unlock releases m.mu and then tells the status observer of each status
// the step recorded. The ended attempts have no queue to reset.
func (m *otaStandaloneManager) unlock(reports []otaStatusReport) {
	m.set.TakeEnded()
	m.mu.Unlock()
	for _, r := range reports {
		m.logger.Info("ota.provider.status", slog.Uint64("node_id", uint64(r.peer.NodeID)), slog.String("state", r.status.String()),
			slog.String("previous", r.previous.String()))
	}
}

// otaStatusReport is a status an attempt took, told after the lock.
type otaStatusReport struct {
	peer             OTAPeer
	status, previous OTAUpdateStatus
	version          uint32
}

func reportOf(a *OTAUpdateAttempt, previous OTAUpdateStatus) otaStatusReport {
	v, _ := a.Version()
	return otaStatusReport{peer: a.Peer(), status: a.Status(), previous: previous, version: v}
}

func (m *otaStandaloneManager) setStatus(a *OTAUpdateAttempt, status OTAUpdateStatus, delay time.Duration) otaStatusReport {
	previous := a.Status()
	m.set.SetStatus(a, status, delay)
	return reportOf(a, previous)
}

// BeginQuery implements [OTAUpdateManager].
func (m *otaStandaloneManager) BeginQuery(_ context.Context, peer OTAPeer) *OTAUpdateAttempt {
	m.mu.Lock()
	defer m.unlock(nil)
	return m.set.Begin(peer)
}

// EndQuery implements [OTAUpdateManager].
func (m *otaStandaloneManager) EndQuery(_ context.Context, a *OTAUpdateAttempt) {
	m.mu.Lock()
	defer m.unlock(nil)
	m.set.EndQuery(a)
}

// AdmitQuery implements [OTAUpdateManager]: matter.js's admission table
// without row 2 and the startUp suppression, which need a queued update.
//
// Mirrors matter.js packages/node/src/behavior/system/software-update/SoftwareUpdateManager.ts:1801-1897 at effbe2151
// (admitQuery).
//
// The sessions' activity the admission compares is
// [OTAStandaloneManagerConfig].SessionActivity ([OTAUpdateAttempts.AdmitQuery];
// nil: the transfer's last block stands in for its session's activity and
// the query's session is active now). A query admitted for the
// requestor's restart, or one whose requestor has a transfer but no
// attempt any more, cancels that transfer.
func (m *otaStandaloneManager) AdmitQuery(ctx context.Context, peer OTAPeer, sessionID datatype.SessionID, _ uint32) bool {
	m.mu.Lock()
	ad := m.set.AdmitQuery(peer, sessionID, transferOf(m.bdx, peer), m.activity, m.clock.Now())
	if ad.Running != nil && !ad.CancelTransfer && !ad.Admitted {
		m.logger.InfoContext(ctx, "ota.provider.busy", slog.Uint64("node_id", uint64(peer.NodeID)), slog.String("attempt", ad.Running.String()))
	}
	m.unlock(nil)
	if !ad.CancelTransfer {
		return ad.Admitted
	}
	if err := m.bdx.DisablePeerForScope(peer.bdx(), otaScope, true); err != nil {
		m.logger.WarnContext(ctx, "ota.provider.reboot_cancel_failed", slog.Any("err", err))
		return false
	}
	m.logger.InfoContext(ctx, "ota.provider.transfer_cancelled", slog.Uint64("node_id", uint64(peer.NodeID)), slog.Bool("orphaned", ad.Running == nil))
	if ad.Running == nil {
		return true
	}
	m.mu.Lock()
	m.set.EndAttempt(ad.Running)
	m.unlock(nil)
	if m.restartedForTests != nil {
		m.restartedForTests(sessionID)
	}
	return true
}

// transferOf is the requestor's running "ota" transfer, as an untyped nil
// when none runs.
func transferOf(r *bdx.Responder, peer OTAPeer) interface {
	Peer() bdx.Peer
	LastActivity() time.Time
} {
	if r == nil {
		return nil
	}
	s := r.SessionFor(peer.bdx(), otaScope)
	if s == nil {
		return nil // no typed nil in the interface
	}
	return s
}

// MayDelegateConsentTo implements [OTAUpdateManager]: with
// [OTAProviderConfig].DelegateConsentToRequestor on, a requestor that says
// it can consent may; off, none may. matter.js also refuses a node whose
// Basic Information it has not cached or that has LocalConfigDisabled set
// (:645-646); this manager holds no Basic Information of a requestor and
// delegates on the switch and RequestorCanConsent alone
// (BD-Matter-OTAProvider-StandaloneManager, F-b25ed960-21).
//
// Mirrors matter.js packages/node/src/behavior/system/software-update/SoftwareUpdateManager.ts:638-647 at effbe2151
// (mayDelegateConsentTo).
func (m *otaStandaloneManager) MayDelegateConsentTo(_ context.Context, _ OTAPeer, req provdef.QueryImageRequest) bool {
	return m.delegate && req.RequestorCanConsent != nil && *req.RequestorCanConsent
}

// ReportAttemptStatus implements [OTAUpdateManager].
func (m *otaStandaloneManager) ReportAttemptStatus(_ context.Context, a *OTAUpdateAttempt, status OTAUpdateStatus, unless ...OTAUpdateStatus) bool {
	m.mu.Lock()
	if a.Ended() || slices.Contains(unless, a.Status()) {
		m.unlock(nil)
		return false
	}
	m.unlock([]otaStatusReport{m.setStatus(a, status, 0)})
	return true
}

// OfferUpdate implements [OTAUpdateManager].
func (m *otaStandaloneManager) OfferUpdate(_ context.Context, a *OTAUpdateAttempt, token []byte, version uint32) bool {
	m.mu.Lock()
	defer m.unlock(nil)
	return m.set.OfferUpdate(a, token, version)
}

// OfferAnswered implements [OTAUpdateManager].
func (m *otaStandaloneManager) OfferAnswered(_ context.Context, a *OTAUpdateAttempt) {
	m.mu.Lock()
	defer m.unlock(nil)
	if !a.Ended() {
		m.set.AnswerAttempt(a)
	}
}

// AttemptFor implements [OTAUpdateManager].
func (m *otaStandaloneManager) AttemptFor(_ context.Context, peer OTAPeer, token []byte) *OTAUpdateAttempt {
	m.mu.Lock()
	defer m.unlock(nil)
	return m.set.Find(peer, token)
}

// ApplyUpdate implements [OTAUpdateManager].
func (m *otaStandaloneManager) ApplyUpdate(ctx context.Context, peer OTAPeer, token []byte, newVersion uint32, applyDelay time.Duration) bool {
	m.mu.Lock()
	a, allowed := m.set.ApplyUpdate(peer, token, newVersion)
	var reports []otaStatusReport
	switch {
	case allowed:
		reports = append(reports, m.setStatus(a, OTAUpdateApplying, applyDelay))
	case a != nil:
		reports = append(reports, m.setStatus(a, OTAUpdateCancelled, 0))
	default:
		m.logger.InfoContext(ctx, "ota.provider.apply_version_zero_unknown_token", slog.Uint64("node_id", uint64(peer.NodeID)))
	}
	m.unlock(reports)
	return allowed
}

// UpdateApplied implements [OTAUpdateManager]: the attempt of the token
// ends Done. The status observer learns Done with the reported version for
// every NotifyUpdateApplied, as it did before the attempts.
func (m *otaStandaloneManager) UpdateApplied(_ context.Context, peer OTAPeer, token []byte, softwareVersion uint32) {
	m.mu.Lock()
	previous := OTAUpdateUnknown
	if a := m.set.Find(peer, token); a != nil {
		previous = a.Status()
	}
	m.set.UpdateApplied(peer, token)
	m.unlock([]otaStatusReport{{peer: peer, status: OTAUpdateDone, previous: previous, version: softwareVersion}})
}

// BDXTransferOptionsFor implements [OTAUpdateManager].
func (m *otaStandaloneManager) BDXTransferOptionsFor(_ context.Context, _ OTAPeer) bdx.ScopeConfig {
	return bdx.ScopeConfig{MaxBlockSize: m.maxBlock}
}

// MatterDropFabric implements [contract.FabricScopedState]: the fabric's
// attempts end (their transfer listeners with them) and each of its
// requestors loses the BDX scope its query enabled — a transfer of it that
// still runs is closed (owner decision 167).
func (m *otaStandaloneManager) MatterDropFabric(ctx context.Context, fabricIndex datatype.FabricIndex) error {
	m.mu.Lock()
	peers := m.set.DropFabric(fabricIndex)
	m.unlock(nil)
	if m.bdx != nil {
		for _, peer := range peers {
			if err := m.bdx.DisablePeerForScope(peer.bdx(), otaScope, true); err != nil {
				m.logger.InfoContext(ctx, "ota.provider.bdx_close_failed", slog.Any("err", err))
			}
		}
	}
	return nil
}

// MatterHeldFabrics implements [contract.FabricScopedState]: the fabrics
// of the running attempts.
func (m *otaStandaloneManager) MatterHeldFabrics() []datatype.FabricIndex {
	m.mu.Lock()
	defer m.unlock(nil)
	return m.set.Fabrics()
}
