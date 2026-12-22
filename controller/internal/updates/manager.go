// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package updates

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"math/rand/v2"
	"sync"
	"sync/atomic"
	"time"

	"thingfabric.dev/go-fabric/bdx"
	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/client/peer"
	"thingfabric.dev/go-fabric/clock"
	mattercore "thingfabric.dev/go-fabric/cluster/core"
	basicinfo "thingfabric.dev/go-fabric/cluster/spec/basicinformation"
	provdef "thingfabric.dev/go-fabric/cluster/spec/otasoftwareupdateprovider"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/controller/softwareupdate"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/controllerseam"
	"thingfabric.dev/go-fabric/internal/pairsignal"
)

// queueCheckInterval is the period of the stalled-update check
// (#restartQueueTimer, SoftwareUpdateManager.ts:1355-1362 at effbe2151,
// Minutes(5)).
const queueCheckInterval = 5 * time.Minute

// maxApplyDelay is the longest delay an apply is allowed with, a day
// (OtaSoftwareUpdateProviderServer.ts:40 at effbe2151, MAX_DELAYED_ACTION_TIME
// = 86_400 seconds, clamped at OtaSoftwareUpdateProviderServer.ts:353-358 at
// effbe2151).
const maxApplyDelay = 24 * time.Hour

// assertTarget is assertTransferOptions of t's transfer options.
func assertTarget(t softwareupdate.Target) error {
	if t.MaxBDXBlockSize != nil && *t.MaxBDXBlockSize == 0 {
		return fmt.Errorf("%w: maxBdxBlockSize must be a positive integer, got 0", softwareupdate.ErrTransferOptions)
	}
	if t.BDXAdditionalMrpDelay != nil && *t.BDXAdditionalMrpDelay < 0 {
		return fmt.Errorf("%w: bdxAdditionalMrpDelay must be a finite, non-negative duration, got %v", softwareupdate.ErrTransferOptions, *t.BDXAdditionalMrpDelay)
	}
	return nil
}

// Config configures a [Manager]. The controller builds it (controller.Config.OTA).
type Config struct {
	// Values is the parent of the manager's lifetime: only its values
	// count (context.WithoutCancel), [Manager.Close] ends the lifetime;
	// nil is context.Background(). The controller passes its own
	// lifetime, which carries New's values.
	Values context.Context
	// Registry holds the nodes the manager updates (required).
	Registry *client.Registry
	// Images is the image store and the ledger lookups (required).
	Images *softwareupdate.Images
	// FabricIndex, ProviderNodeID and ProviderEndpoint name the provider
	// on our fabric: the DefaultOTAProviders record and the announcement
	// carry them (OtaAnnouncements.ts:34-39 at effbe2151, the record
	// OtaAnnouncements.ts:157-161 at effbe2151, the command
	// OtaAnnouncements.ts:263-270 at effbe2151).
	FabricIndex      datatype.FabricIndex
	ProviderNodeID   datatype.NodeID
	ProviderEndpoint datatype.EndpointNumber
	// VendorID is our fabric's vendor, the announcement's
	// (OtaAnnouncements.ts:263-270 at effbe2151).
	VendorID datatype.VendorID
	// BDX is the provider's BDX responder: the manager reads a transfer's
	// liveness and closes a stale one (#bdxSessionFor,
	// SoftwareUpdateManager.ts:432-438 at effbe2151); nil
	// knows no transfer.
	BDX *bdx.Responder
	// Armer re-subscribes a node that restarts after it applied
	// (#rebootResubscribeArmer, SoftwareUpdateManager.ts:378-386 at
	// effbe2151); nil arms nothing.
	Armer *peer.RebootResubscribeArmer
	// SessionID is the id of the newest session with a peer — the
	// fallback of the startUp suppression's session
	// (SoftwareUpdateManager.ts:1045-1047 at effbe2151); nil knows
	// none.
	SessionID func(p exchange.PeerAddress) (datatype.SessionID, bool)
	// SessionActivity is when the peer last sent on the session of the id,
	// false for one that is gone: the admission of a query compares a
	// running transfer's session with the query's by it
	// (SoftwareUpdateManager.ts:1845, :1863 at effbe2151). Without it, or
	// without either session, the transfer's last block stands in for its
	// session's activity and the query's session is active now. It is
	// called with the manager's lock held.
	SessionActivity func(sessionID datatype.SessionID) (time.Time, bool)

	// AllowTestImages asks the test-net ledger beside the production one
	// and offers stored test-net images, in the check and at QueryImage
	// (State.allowTestOtaImages, SoftwareUpdateManager.ts:2159-2160 at
	// effbe2151, default false). It does not offer stored local images:
	// AllowLocalImages does. matter.js gates both behind
	// allowTestOtaImages ("Stored test-net and local images are only
	// offered while it is true", SoftwareUpdateManager.ts:224-226 at
	// effbe2151); both switches on are matter.js's true
	// (BD-Matter-OTAManager-LocalImagesOwnGate).
	AllowTestImages bool
	// AllowLocalImages offers the stored local images — those the host
	// stored itself ([Images.Store], [Images.StoreFrom] with [ModeLocal]) —
	// in the check and at QueryImage, independent of AllowTestImages;
	// default false. The obsolete-image cleanup leaves local images stored
	// either way.
	AllowLocalImages bool
	// UpdateCheck says when the manager checks for updates on its own: the
	// zero value every 24 hours (State.updateCheckInterval,
	// SoftwareUpdateManager.ts:2162-2163 at effbe2151), [CheckEvery] another
	// period, [CheckOnRequestOnly] never — then nothing purges the stored
	// images no node needs and nothing drops what a node that left without
	// NodeDeleted left behind until the host calls
	// [Manager.CheckForUpdates].
	UpdateCheck softwareupdate.CheckPolicy
	// DelegateConsentToRequestor offers a node whose QueryImage says it can
	// obtain the user's consent itself (RequestorCanConsent) the newest
	// applicable stored image without a consent given to the manager, with
	// UserConsentNeeded, and accepts its apply (State.delegateConsentToRequestor,
	// SoftwareUpdateManager.ts:2174-2187 at effbe2151, default false). Off,
	// such a node is offered only a version the manager holds a consent for.
	DelegateConsentToRequestor bool
	// AnnounceAsDefaultProvider writes the provider as every node's
	// default provider (State.announceAsDefaultProvider, default false).
	AnnounceAsDefaultProvider bool
	// AnnouncementInterval is the period of that write, at least 24 h
	// (State.announcementInterval); 0 is 24 h.
	AnnouncementInterval time.Duration
	// MaxBDXBlockSize and BDXAdditionalMrpDelay are the default transfer
	// options (State.maxBdxBlockSize, bdxAdditionalMrpDelay,
	// SoftwareUpdateManager.ts:2189-2204 at effbe2151).
	MaxBDXBlockSize       uint16
	BDXAdditionalMrpDelay *time.Duration
	// ApplyDelay is how long an allowed apply waits, rounded up to whole
	// seconds and at most a day (the provider's State.applyDelay,
	// OtaSoftwareUpdateProviderServer.ts:434-442 at effbe2151, default 0).
	ApplyDelay time.Duration
	// RequestConsent asks the user for an update a requestor that cannot
	// consent needs consent for (requestUserConsentForUpdate,
	// OtaSoftwareUpdateProviderServer.ts:389-400 at effbe2151); nil answers
	// Unknown,
	// which declines.
	RequestConsent func(ctx context.Context, p exchange.PeerAddress, req provdef.QueryImageRequest, d softwareupdate.AvailableDetails) (mattercore.OTAConsentState, time.Duration)

	// Consents keeps the consents across a restart: [Manager.Start] loads
	// them, and every change of the consents — one given, replaced or
	// removed, a failure that starts the 24-hour retention, its expiry, an
	// update done, a node deleted or gone — saves them all once the change
	// released the manager's lock. nil keeps them in memory only, as
	// matter.js does (BD-Matter-OTAManager-ConsentsPersist). The controller
	// sets it to its own database.
	Consents softwareupdate.ConsentStore
	// AvailableUpdates keeps the updates the checks found
	// ([Manager.AvailableUpdates]) across a restart: [Manager.Start] loads
	// them before the first check, and every change of them saves them all
	// once the change released the manager's lock, as Consents. nil keeps
	// them in memory only, as matter.js does
	// (BD-Matter-OTAManager-KnownUpdatesKept). The controller sets it to
	// its own database.
	AvailableUpdates softwareupdate.AvailableUpdateStore

	// Clock runs the timers; nil is the system clock.
	Clock clock.Clock
	// Rand draws the timers' jitter in [0, 1); nil is math/rand/v2.
	Rand func() float64
	// Logger receives the lines; nil is slog.Default().
	Logger *slog.Logger
}

// consent is the consent the application gave for a peer, one per peer —
// UpdateConsent (SoftwareUpdateManager.ts:78-85 at effbe2151).
type consent struct {
	softwareupdate.Target
	peer exchange.PeerAddress
	// failedAt is when the update to the consent's version failed since
	// the consent was given; zero while it did not.
	failedAt time.Time
}

// failedUpdateRetention is how long a failed update keeps its consent and
// queue entry: meanwhile the node may query and apply the update on its
// own, but it is not announced again — FAILED_UPDATE_RETENTION
// (SoftwareUpdateManager.ts:120-124 at effbe2151).
const failedUpdateRetention = 24 * time.Hour

// phaseState is where a queued update stands — UpdatePhase's state
// (SoftwareUpdateManager.ts:87-118 at effbe2151).
type phaseState uint8

const (
	// phaseQueued waits for an announcement; resetAt when it was reset.
	// Not announced while its consent failed.
	phaseQueued phaseState = iota
	// phaseAnnouncing: the announcement runs.
	phaseAnnouncing
	// phaseAnnounced: the node was announced and made no answered attempt
	// since since.
	phaseAnnounced
	// phaseProgress: the node follows attempt.
	phaseProgress
)

func (s phaseState) String() string {
	switch s {
	case phaseQueued:
		return "queued"
	case phaseAnnouncing:
		return "announcing"
	case phaseAnnounced:
		return "announced"
	case phaseProgress:
		return "progress"
	}
	return "unknown"
}

// updatePhase is UpdatePhase (SoftwareUpdateManager.ts:87-118 at
// effbe2151). A phase is replaced, never changed in place, except for the
// liveness of progress: an announcement compares the phase it started with
// by identity (#runAnnouncement, SoftwareUpdateManager.ts:1399-1415 at
// effbe2151).
type updatePhase struct {
	state phaseState
	// resetAt is when a queued entry was reset; zero while it never was.
	resetAt time.Time
	// since is when an announced entry was announced.
	since time.Time
	// attempt is the update attempt an entry in progress follows.
	attempt *mattercore.OTAUpdateAttempt
	// bdxTransferred is the transfer counter last seen in progress.
	bdxTransferred *uint64
}

// underway reports an entry the node was announced for or follows an
// attempt for; an announcing entry is not underway yet, so its target may
// still be replaced (isUnderway, SoftwareUpdateManager.ts:126-132 at
// effbe2151).
func (p *updatePhase) underway() bool {
	return p.state == phaseAnnounced || p.state == phaseProgress
}

// status is the status of an entry in progress, its attempt's; nil in any
// other phase.
func (p *updatePhase) status() *mattercore.OTAUpdateStatus {
	if p.state != phaseProgress || p.attempt == nil {
		return nil
	}
	s := p.attempt.Status()
	return &s
}

// applying reports an entry in progress whose status is Applying.
func (p *updatePhase) applying() bool {
	s := p.status()
	return s != nil && *s == mattercore.OTAUpdateApplying
}

// stalled reports an announced or progressing update that shows no
// activity for its timeout: since plus [ProgressTimeout] for an announced
// one, the attempt's staleness for one in progress.
//
// Mirrors matter.js packages/node/src/behavior/system/software-update/SoftwareUpdateManager.ts:464-473 at effbe2151
// (#isStalled).
func (p *updatePhase) stalled(now time.Time) bool {
	switch p.state {
	case phaseAnnounced:
		return p.since.Add(softwareupdate.ProgressTimeout).Before(now)
	case phaseProgress:
		if p.attempt != nil {
			return p.attempt.IsStale(now)
		}
	default:
	}
	return false
}

// announcement is the abort of a running announcement (the entry's
// announcement, SoftwareUpdateManager.ts:142-143 at effbe2151): it aborts
// on its own after [ProgressTimeout]. An abort before the announcement's
// goroutine bound its context ends that context as soon as it is bound.
type announcement struct {
	timer clock.Timer

	mu     sync.Mutex
	cause  error
	cancel context.CancelCauseFunc
}

// abort ends the announcement with cause; the first cause holds.
func (a *announcement) abort(cause error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.cause != nil {
		return
	}
	a.cause = cause
	if a.cancel != nil {
		a.cancel(cause)
	}
}

// bind gives the announcement the cancel of its context.
func (a *announcement) bind(cancel context.CancelCauseFunc) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.cancel = cancel
	if a.cause != nil {
		cancel(a.cause)
	}
}

var (
	// errAnnouncementTimeout aborts an announcement the node did not
	// answer within [ProgressTimeout].
	errAnnouncementTimeout = errors.New("updates: the announcement got no answer within the progress timeout")
	// errAnnouncementAborted aborts an announcement whose entry moved on
	// or whose manager went offline.
	errAnnouncementAborted = errors.New("updates: the announcement was aborted")
)

// ErrClosed is the error of a consent change or an update check asked of
// a manager after [Manager.Close] began: the closed manager stores and
// announces nothing more, so the call fails where it would have reported
// a success nothing kept (decision A9). The facade answers it with the
// controller's closed error.
var ErrClosed = errors.New("updates: the update manager is closed")

// queueEntry is UpdateQueueEntry (SoftwareUpdateManager.ts:134-144 at
// effbe2151).
type queueEntry struct {
	// Target is the update: vendor, product and target version are the
	// entry's; outside progress the version is the consent's (#retarget).
	// The transfer options are the consent's when the entry took it, for
	// the events only: a transfer takes the consent's ([TransferOptionsFor]).
	softwareupdate.Target
	peer     exchange.PeerAddress
	endpoint datatype.EndpointNumber
	phase    *updatePhase
	// announcement aborts the announcement still running for the entry,
	// also after an attempt moved it past announcing.
	announcement *announcement
	// transferStarted is whether [UpdateTransferStarted] was emitted for
	// the entry's update; a reset leaves it, so a retry of the same update
	// does not emit it again. A new update clears it with the other marks
	// (newUpdateLocked): a target the entry takes (#retarget), or a new
	// consent to its failed update. Go-only: matter.js keeps no such mark.
	transferStarted bool
	// progressAt is when [UpdateTransferProgress] was last emitted for the
	// entry, zero before the first, and progressLast the value it
	// reported: the throttle's marks (progress.go).
	progressAt   time.Time
	progressLast uint64
	// progressEnded is set once the entry reported [UpdateApplying] or
	// [UpdateFailed]: no [UpdateTransferProgress] follows. A new update
	// clears it (newUpdateLocked).
	progressEnded bool
}

// Manager is the controller's SoftwareUpdateManager. Safe for concurrent use.
type Manager struct {
	cfg   Config
	clock clock.Clock
	rand  func() float64
	log   *slog.Logger

	mu sync.Mutex
	// suppress is internal.suppressUpdates (SoftwareUpdateManager.ts:2286-2287
	// at effbe2151): set until Start
	// and again from Close.
	suppress bool
	// consents are internal.consents, one per peer.
	consents map[exchange.PeerAddress]*consent
	// consentsDirty marks a change of the consents that is not saved yet;
	// consentsLoaded is set once Start loaded the stored ones — nothing is
	// saved before, so a consent given before Start does not overwrite
	// them. consentSeq numbers the snapshots unlock takes for a save.
	consentsDirty, consentsLoaded bool
	consentSeq                    uint64
	// removedBeforeStart are the consents RemoveConsent and NodeDeleted
	// removed before Start restored the stored ones, by peer: the versions
	// removed, 0 for all. Start does not restore them and drops the set.
	removedBeforeStart map[exchange.PeerAddress][]uint32
	// knownDirty, knownLoaded and knownSeq are consentsDirty,
	// consentsLoaded and consentSeq for known ([Config].AvailableUpdates).
	knownDirty, knownLoaded bool
	knownSeq                uint64
	// saveMu serialises the saves; savedSeq and savedKnownSeq are the
	// newest snapshots of the consents and of known a save was attempted
	// for, so an older one never overwrites it. saves are
	// the saves under way, which Close waits for. saveMu is taken before
	// m.mu, never with m.mu held.
	saveMu        sync.Mutex
	savedSeq      uint64
	savedKnownSeq uint64
	saves         sync.WaitGroup
	// saveCtx is the saves' context: life's values, not cancelled by
	// Close, which waits for the saves instead, so a change that took
	// effect before Close is saved.
	saveCtx context.Context
	queue   []*queueEntry
	// known is internal.knownUpdates (SoftwareUpdateManager.ts:2272 at
	// effbe2151): the update a check found per peer, readable here
	// ([Manager.AvailableUpdates], available.go).
	known map[exchange.PeerAddress]softwareupdate.AvailableUpdate
	// startUpSuppress is internal.pendingStartUpSuppress
	// (SoftwareUpdateManager.ts:2282 at effbe2151).
	startUpSuppress map[exchange.PeerAddress]datatype.SessionID
	// observed are the nodes preparePeerForUpdate registered on, with the
	// software version last seen (the versionUpdateObservers,
	// SoftwareUpdateManager.ts:2269-2270 at effbe2151).
	observed map[exchange.PeerAddress]uint32
	// attempts are the nodes' update attempts — internal.attempts
	// (SoftwareUpdateManager.ts:2289-2290 at effbe2151) — under m.mu with
	// the queue, as matter.js changes both in one synchronous change
	// (#mutate, SoftwareUpdateManager.ts:539-561 at effbe2151).
	attempts *mattercore.OTAUpdateAttempts
	// events are the events a change under m.mu emitted —
	// #mutate's queued events (SoftwareUpdateManager.ts:563-583 at
	// effbe2151); unlock hands them to the observers' queue before it
	// releases m.mu, so they are queued in the order the changes held
	// m.mu. post is the other work a change leaves to run once m.mu is
	// released (an armer's Disarm); unlock runs it.
	events []softwareupdate.UpdateEvent
	post   []func()

	checkTimer, queueTimer clock.Timer
	// queueGen tells the queue timer's tick apart from a stopped one's.
	queueGen uint64
	// expiryTimer is internal.expiryTimer (#scheduleExpiry), expiryGen
	// tells its tick apart from a stopped one's.
	expiryTimer clock.Timer
	expiryGen   uint64
	// queueRunPending asks the end of the running change (unlock) for a
	// queue run (#triggerQueuedUpdate): the run reads the registry, which
	// the manager does not read with m.mu held.
	queueRunPending bool
	// seq counts the changes that give a peer state; touched is, per peer,
	// the seq of the last one. A peer is judged gone only when its node was
	// absent from a registry read and it gained no state after the read
	// began, as matter.js reads #peerOf inside the change (review-a M1).
	seq     uint64
	touched map[exchange.PeerAddress]uint64
	// running are internal.runningAnnouncements: the aborts of the
	// announcements that run; Close aborts them and waits for them.
	running       map[*announcement]struct{}
	announcements *announcements
	closed        bool
	work          sync.WaitGroup
	// life is the context of the update checks the timers run, cancelled
	// by Close, which also waits for them (review II, R2-P6-conc-1907).
	life     context.Context
	stopLife context.CancelFunc
	// deps is what the manager reaches outside its own state ([deps]):
	// liveDeps in production, a test's replacement set before the manager
	// runs.
	deps deps
	// obs are the observers of [Manager.Observe], with their own lock.
	obs observers
	// progress follows the BDX responder's "ota" transfers for
	// [softwareupdate.UpdateTransferProgress], with its own lock.
	progress progressFollower
	// script is the provider's script and exchange observer; nil runs the
	// provider unwrapped (SetScript).
	script atomic.Pointer[controllerseam.OTAScript]
	// signals is the controller's ota recorder (SetSignals); nil records
	// nothing.
	signals atomic.Pointer[pairsignal.Sink]
}

// nodeView is what a test's registry says of a peer's node: its cached
// Basic Information (nil without) and the endpoint of its OTA requestor
// while the node is applicable for updates (nil while it is not).
type nodeView struct {
	basic    *basicinfo.State
	endpoint *datatype.EndpointNumber
}

// admissionTransfer is what the admission of a query reads of a node's
// running transfer, a *bdx.ServerSession.
type admissionTransfer interface {
	Peer() bdx.Peer
	LastActivity() time.Time
}

// bdxTransfer is what the manager reads of a node's running BDX transfer,
// a *bdx.ServerSession: matter.js reads the session's transferredBytes
// and dataLength (#isTransferring, queuedUpdates,
// SoftwareUpdateManager.ts:392-447 at effbe2151).
type bdxTransfer interface {
	Transferred() uint64
	Negotiated() (bdx.Result, bool)
}

// New returns the manager over cfg; [Manager.Start] starts it.
func New(cfg Config) (*Manager, error) {
	if cfg.Registry == nil || cfg.Images == nil {
		return nil, errors.New("updates: a Manager needs Registry and Images")
	}
	if err := validateCheck(cfg.UpdateCheck); err != nil {
		return nil, err
	}
	attempts, err := mattercore.NewOTAUpdateAttempts(mattercore.OTAUpdateAttemptsConfig{Clock: cfg.Clock})
	if err != nil {
		return nil, err
	}
	m := &Manager{
		cfg: cfg, clock: clock.Or(cfg.Clock), rand: cfg.Rand, log: cfg.Logger,
		suppress: true, known: map[exchange.PeerAddress]softwareupdate.AvailableUpdate{}, startUpSuppress: map[exchange.PeerAddress]datatype.SessionID{},
		observed: map[exchange.PeerAddress]uint32{}, consents: map[exchange.PeerAddress]*consent{}, running: map[*announcement]struct{}{},
		touched:  map[exchange.PeerAddress]uint64{},
		attempts: attempts,
	}
	m.deps = liveDeps{m}
	parent := cfg.Values
	if parent == nil {
		parent = context.Background()
	}
	m.life, m.stopLife = context.WithCancel(context.WithoutCancel(parent))
	m.saveCtx = context.WithoutCancel(m.life)
	if m.rand == nil {
		m.rand = rand.Float64
	}
	if m.log == nil {
		m.log = slog.Default()
	}
	m.obs.log = m.log
	m.progress.follow(cfg.BDX, m.bdxSessionStarted, nil)
	if m.cfg.AnnouncementInterval == 0 {
		m.cfg.AnnouncementInterval = 24 * time.Hour
	}
	return m, nil
}

// Start brings the manager online — #nodeOnline
// (SoftwareUpdateManager.ts:264-294 at effbe2151): the
// announcements start per [Config].AnnounceAsDefaultProvider and the first
// update check is scheduled 5 to 10 minutes later, then periodically, as
// [Config].UpdateCheck says; under [CheckOnRequestOnly] no check is
// scheduled. With [Config].Consents the stored consents are restored
// first ([ConsentStore]), with [Config].AvailableUpdates the stored
// updates found ([AvailableUpdateStore]).
func (m *Manager) Start() {
	restored, loaded := m.loadConsents()
	available, availableLoaded := m.loadAvailable()
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	m.suppress = false
	m.announcements = newAnnouncements(m)
	if m.cfg.AnnounceAsDefaultProvider {
		m.announcements.setInterval(m.cfg.AnnouncementInterval)
	}
	if m.checkTimer != nil {
		m.checkTimer.Stop()
		m.checkTimer = nil
	}
	if _, periodic := checkInterval(m.cfg.UpdateCheck); !periodic {
		m.log.Info("ota.manager.check_on_request_only")
	} else {
		delay := 5*time.Minute + time.Duration(math.Floor(m.rand()*300))*time.Second
		m.log.Info("ota.manager.first_check", slog.Duration("in", delay))
		m.checkTimer = m.clock.AfterFunc(delay, func() { m.goWork(m.initializeUpdateCheck) })
	}
	if loaded {
		m.restoreConsentsLocked(restored)
	}
	if availableLoaded {
		m.restoreAvailableLocked(available)
	}
	m.removedBeforeStart = nil
	m.unlock()
}

// initializeUpdateCheck is #initializeUpdateCheck
// (SoftwareUpdateManager.ts:359-372 at effbe2151). It runs, as
// every timer's check, on a goroutine Close cancels and waits for.
func (m *Manager) initializeUpdateCheck() {
	if err := m.runCheck(); err != nil {
		m.log.Info("ota.manager.initial_check_failed", slog.Any("err", err))
	}
	m.scheduleCheck()
}

// runCheck is a timer's update check under the manager's life: the
// failures of the products whose check failed (review II,
// R2-P6-err-1912).
func (m *Manager) runCheck() error {
	return m.deps.checkUpdates(m.life)
}

func (m *Manager) scheduleCheck() {
	m.mu.Lock()
	defer m.mu.Unlock()
	every, periodic := checkInterval(m.cfg.UpdateCheck)
	if m.closed || !periodic {
		return
	}
	m.checkTimer = m.clock.AfterFunc(every, func() {
		m.goWork(func() {
			if err := m.runCheck(); err != nil {
				m.log.Info("ota.manager.check_failed_products", slog.Any("err", err))
			}
			m.scheduleCheck()
		})
	})
}

// Close takes the manager offline — #nodeGoingOffline and the disposal
// (SoftwareUpdateManager.ts:296-310, :2143-2154 at effbe2151): no update
// work starts any more; the timers stop; every running announcement is
// aborted and waited for (#stopAnnouncements,
// SoftwareUpdateManager.ts:1446-1453 at effbe2151), so an entry
// whose announcement it ended waits as queued; the announcements stop and
// the attempts end, an entry that followed one keeps following it
// (#endAllAttempts, SoftwareUpdateManager.ts:1229-1237 at effbe2151). A
// running update check a timer started is
// cancelled — its download included — and waited for, so nothing is
// stored after Close returns (review II, R2-P6-conc-1907).
func (m *Manager) Close() {
	m.mu.Lock()
	m.suppress = true
	m.closed = true
	for _, t := range []clock.Timer{m.checkTimer, m.queueTimer, m.expiryTimer} {
		if t != nil {
			t.Stop()
		}
	}
	m.queueTimer, m.expiryTimer = nil, nil
	m.queueGen++
	m.expiryGen++
	for run := range m.running {
		run.abort(errAnnouncementAborted)
	}
	a := m.announcements
	m.announcements = nil
	for _, at := range m.attempts.All() {
		m.attempts.End(at)
	}
	m.unlock()
	m.progress.stop()
	m.stopLife()
	if a != nil {
		a.close()
	}
	m.work.Wait()
	m.saves.Wait()
	m.obs.close()
}

// closedErr is [ErrClosed] when Close has begun, nil otherwise.
func (m *Manager) closedErr() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return ErrClosed
	}
	return nil
}

// goWork runs fn on a goroutine Close waits for, unless closed.
func (m *Manager) goWork(fn func()) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return
	}
	m.work.Go(fn)
}

// nodeAt is the registry's node of p, nil for none.
func (m *Manager) nodeAt(p exchange.PeerAddress) *client.Node { return m.cfg.Registry.GetByAddress(p) }
