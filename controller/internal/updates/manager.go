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
	provdef "thingfabric.dev/go-fabric/cluster/spec/otasoftwareupdateprovider"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/controller/softwareupdate"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/dcl"
	"thingfabric.dev/go-fabric/internal/controllerseam"
	"thingfabric.dev/go-fabric/internal/dclseam"
	"thingfabric.dev/go-fabric/internal/pairsignal"
)

// queueCheckInterval is the period of the stalled-update check
// (#restartQueueTimer, SoftwareUpdateManager.ts:1355-1362 at 2fc8945be,
// Minutes(5)).
const queueCheckInterval = 5 * time.Minute

// maxActiveTime is how long a node's update keeps the queue from starting the
// next one, from its announcement on. A node that moves a byte between two
// checks never stalls, so without it one node holds up the updates of all
// others. Past it the update goes on beside the next one, and is reset when it
// stalls, as any other. The number is this module's judgement: a full image of
// the default size cap in that time is some 14 kB a second. matter.js has no
// such bound (BD-Matter-OTAManager-ActiveTimeBounded).
const maxActiveTime = 2 * time.Hour

// maxApplyDelay is the longest delay an apply is allowed with, a day
// (OtaSoftwareUpdateProviderServer.ts:40 at 2fc8945be, MAX_DELAYED_ACTION_TIME
// = 86_400 seconds, clamped at OtaSoftwareUpdateProviderServer.ts:353-358 at
// 2fc8945be).
const maxApplyDelay = 24 * time.Hour

// assertTarget is assertTransferOptions of t's transfer options.
func assertTarget(t softwareupdate.Target) error {
	if t.MaxBDXBlockSize != nil && *t.MaxBDXBlockSize == 0 {
		return fmt.Errorf("%w: a MaxBDXBlockSize of 0 leaves no room for data", softwareupdate.ErrTransferOptions)
	}
	if t.BDXAdditionalMrpDelay != nil && *t.BDXAdditionalMrpDelay < 0 {
		return fmt.Errorf("%w: BDXAdditionalMrpDelay is negative (%v)", softwareupdate.ErrTransferOptions, *t.BDXAdditionalMrpDelay)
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
	// carry them (OtaAnnouncements.ts:34-39 at 2fc8945be, the record
	// OtaAnnouncements.ts:157-161 at 2fc8945be, the command
	// OtaAnnouncements.ts:263-270 at 2fc8945be).
	FabricIndex      datatype.FabricIndex
	ProviderNodeID   datatype.NodeID
	ProviderEndpoint datatype.EndpointNumber
	// VendorID is our fabric's vendor, the announcement's
	// (OtaAnnouncements.ts:263-270 at 2fc8945be).
	VendorID datatype.VendorID
	// BDX is the provider's BDX responder: the manager reads a transfer's
	// liveness and closes a stale one (#bdxSessionFor,
	// SoftwareUpdateManager.ts:432-438 at 2fc8945be); nil
	// knows no transfer.
	BDX *bdx.Responder
	// Armer re-subscribes a node that restarts after it applied
	// (#rebootResubscribeArmer, SoftwareUpdateManager.ts:378-386 at
	// 2fc8945be); nil arms nothing.
	Armer *peer.RebootResubscribeArmer
	// SessionID is the id of the newest session with a peer — the
	// fallback of the startUp suppression's session
	// (SoftwareUpdateManager.ts:1045-1047 at 2fc8945be); nil knows
	// none.
	SessionID func(p exchange.PeerAddress) (datatype.SessionID, bool)
	// SessionActivity is when the peer last sent on the session of the id,
	// false for one that is gone: the admission of a query compares a
	// running transfer's session with the query's by it
	// (SoftwareUpdateManager.ts:1845, :1863 at 2fc8945be). Without it, or
	// without either session, the transfer's last block stands in for its
	// session's activity and the query's session is active now. It is
	// called with the manager's lock held.
	SessionActivity func(sessionID datatype.SessionID) (time.Time, bool)

	// AllowTestImages asks the test-net ledger beside the production one
	// and offers stored test-net images, in the check and at QueryImage
	// (State.allowTestOtaImages, SoftwareUpdateManager.ts:2159-2160 at
	// 2fc8945be, default false). It does not offer stored local images:
	// AllowLocalImages does. matter.js gates both behind
	// allowTestOtaImages (SoftwareUpdateManager.ts:224-226 at 2fc8945be); both
	// switches on are matter.js's true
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
	// SoftwareUpdateManager.ts:2162-2163 at 2fc8945be), [CheckEvery] another
	// period, [CheckOnRequestOnly] never — then nothing purges the stored
	// images no node needs and nothing drops what a node that left without
	// NodeDeleted left behind until the host calls
	// [Manager.CheckForUpdates].
	UpdateCheck softwareupdate.CheckPolicy
	// DelegateConsentToRequestor is [controller.OTAConfig]'s switch
	// (State.delegateConsentToRequestor, SoftwareUpdateManager.ts:2174-2187 at
	// 2fc8945be): the consent this manager would ask for is left to a node
	// with RequestorCanConsent.
	DelegateConsentToRequestor bool
	// AnnounceAsDefaultProvider writes the provider as every node's
	// default provider (State.announceAsDefaultProvider, default false).
	AnnounceAsDefaultProvider bool
	// AnnouncementInterval is the period of that write, at least 24 h
	// (State.announcementInterval); 0 is 24 h.
	AnnouncementInterval time.Duration
	// MaxBDXBlockSize and BDXAdditionalMrpDelay are the default transfer
	// options (State.maxBdxBlockSize, bdxAdditionalMrpDelay,
	// SoftwareUpdateManager.ts:2189-2204 at 2fc8945be).
	MaxBDXBlockSize       uint16
	BDXAdditionalMrpDelay *time.Duration
	// ApplyDelay is how long an allowed apply waits, rounded up to whole
	// seconds and at most a day (the provider's State.applyDelay,
	// OtaSoftwareUpdateProviderServer.ts:434-442 at 2fc8945be, default 0).
	ApplyDelay time.Duration
	// RequestConsent asks the user for an update a requestor that cannot
	// consent needs consent for (requestUserConsentForUpdate,
	// OtaSoftwareUpdateProviderServer.ts:389-400 at 2fc8945be); nil answers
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

// consent is the application's yes for one peer, kept by peer address
// (UpdateConsent, SoftwareUpdateManager.ts:78-85 at 2fc8945be).
type consent struct {
	softwareupdate.Target
	peer exchange.PeerAddress
	// failedAt is when the update to the consent's version failed since
	// the consent was given; zero while it did not.
	failedAt time.Time
}

// failedUpdateRetention gives a node that needs several attempts the time to
// make them by itself (FAILED_UPDATE_RETENTION,
// SoftwareUpdateManager.ts:120-124 at 2fc8945be).
const failedUpdateRetention = 24 * time.Hour

// phaseState is where a queued update stands — UpdatePhase's state
// (SoftwareUpdateManager.ts:87-118 at 2fc8945be).
type phaseState uint8

const (
	// phaseQueued: it is the manager's turn to announce; resetAt orders the
	// entries that had their turn already.
	phaseQueued phaseState = iota
	// phaseAnnouncing: the announcement runs.
	phaseAnnouncing
	// phaseAnnounced: it is the node's turn to query, since the time in since.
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
// 2fc8945be). A phase is replaced, never changed in place, except for the
// liveness of progress: an announcement compares the phase it started with
// by identity (#runAnnouncement, SoftwareUpdateManager.ts:1399-1415 at
// 2fc8945be).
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

// underway tells whether the node knows of this update, so that the target
// must stay (isUnderway, SoftwareUpdateManager.ts:126-132 at 2fc8945be).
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
// Mirrors matter.js packages/node/src/behavior/system/software-update/SoftwareUpdateManager.ts:464-473 at 2fc8945be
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
// announcement, SoftwareUpdateManager.ts:142-143 at 2fc8945be): it aborts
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
// a success nothing kept. The facade answers it with the controller's
// closed error.
var ErrClosed = errors.New("updates: the update manager is closed")

// queueEntry is UpdateQueueEntry (SoftwareUpdateManager.ts:134-144 at
// 2fc8945be).
type queueEntry struct {
	// Target is the update: vendor, product and target version are the
	// entry's; outside progress the version is the consent's (#retarget).
	// The transfer options are the consent's when the entry took it, for
	// the events only: a transfer takes the consent's ([TransferOptionsFor]).
	softwareupdate.Target
	peer     exchange.PeerAddress
	endpoint datatype.EndpointNumber
	phase    *updatePhase
	// announcement cancels the send in progress, whichever phase the entry is
	// in by then.
	announcement *announcement
	// activeSince is when the entry's turn began: its last announcement, or the
	// first queue check that saw it underway without one. A reset leaves it, so
	// a node cannot have its turn over again by querying anew (maxActiveTime).
	activeSince time.Time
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
	// at 2fc8945be): set until Start and again from Close.
	suppress bool
	// consents are internal.consents, one per peer.
	consents map[exchange.PeerAddress]*consent
	// consentsKept and knownKept keep the consents and the updates found in
	// the host's stores ([Config].Consents, [Config].AvailableUpdates).
	consentsKept kept[softwareupdate.StoredConsent]
	knownKept    kept[softwareupdate.AvailableUpdate]
	// removedUnread are the consents removed or replaced before the stored ones
	// were read, by peer: the versions, 0 for all. They are not restored.
	removedUnread map[exchange.PeerAddress][]uint32
	// knownGone are the peers whose stored update no longer applies, found out
	// before the stored ones were read.
	knownGone map[exchange.PeerAddress]bool
	// saveMu serialises the saves, saved tells that one was begun; saves are
	// those under way, which Close waits for.
	saveMu sync.Mutex
	saved  *sync.Cond
	saves  sync.WaitGroup
	// saveCtx is the saves' context: life's values, not cancelled by
	// Close, which waits for the saves instead, so a change that took
	// effect before Close is saved.
	saveCtx context.Context
	queue   []*queueEntry
	// known is internal.knownUpdates (SoftwareUpdateManager.ts:2272 at
	// 2fc8945be): the update a check found per peer, readable here
	// ([Manager.AvailableUpdates], available.go).
	known map[exchange.PeerAddress]softwareupdate.AvailableUpdate
	// startUpSuppress is internal.pendingStartUpSuppress
	// (SoftwareUpdateManager.ts:2282 at 2fc8945be).
	startUpSuppress map[exchange.PeerAddress]datatype.SessionID
	// observed are the nodes [Manager.observe] follows, with the
	// software version last seen (the versionUpdateObservers,
	// SoftwareUpdateManager.ts:2269-2270 at 2fc8945be).
	observed map[exchange.PeerAddress]uint32
	// attempts are the nodes' update attempts — internal.attempts
	// (SoftwareUpdateManager.ts:2289-2290 at 2fc8945be) — under m.mu with
	// the queue, as matter.js changes both in one synchronous change
	// (#mutate, SoftwareUpdateManager.ts:539-561 at 2fc8945be).
	attempts *mattercore.OTAUpdateAttempts
	// events are the events a change under m.mu emitted —
	// #mutate's queued events (SoftwareUpdateManager.ts:563-583 at
	// 2fc8945be); unlock hands them to the observers' queue before it
	// releases m.mu, so they are queued in the order the changes held
	// m.mu. post is the other work a change leaves to run once m.mu is
	// released (an armer's Disarm); unlock runs it.
	events []softwareupdate.UpdateEvent
	post   []func()

	checkTimer, queueTimer clock.Timer
	// checks says when the next periodic check is due; nil without one.
	checks *dclseam.Refresh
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
	// began, as matter.js reads #peerOf inside the change.
	seq     uint64
	touched map[exchange.PeerAddress]uint64
	// running are internal.runningAnnouncements: the aborts of the
	// announcements that run; Close aborts them and waits for them.
	running       map[*announcement]struct{}
	announcements *announcements
	closed        bool
	work          sync.WaitGroup
	// life is the context of the update checks the timers run, cancelled
	// by Close, which also waits for them.
	life     context.Context
	stopLife context.CancelFunc
	// deps is what the manager reaches outside its own state ([deps]):
	// liveDeps in production, a test's replacement set before the manager
	// runs.
	deps deps
	// obs are the observers of [Manager.Observe], with their own lock.
	obs events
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

// bdxTransfer is what the manager reads of a node's running BDX transfer,
// a *bdx.ServerSession: matter.js reads the session's transferredBytes
// and dataLength (#isTransferring, queuedUpdates,
// SoftwareUpdateManager.ts:392-447 at 2fc8945be), and the admission of a query
// its peer and last activity.
type bdxTransfer interface {
	mattercore.OTATransfer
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
	m := &Manager{
		cfg: cfg, clock: clock.Or(cfg.Clock), rand: cfg.Rand, log: cfg.Logger,
		suppress: true, known: map[exchange.PeerAddress]softwareupdate.AvailableUpdate{}, startUpSuppress: map[exchange.PeerAddress]datatype.SessionID{},
		observed: map[exchange.PeerAddress]uint32{}, consents: map[exchange.PeerAddress]*consent{}, running: map[*announcement]struct{}{},
		touched:  map[exchange.PeerAddress]uint64{},
		attempts: mattercore.NewOTAUpdateAttempts(mattercore.OTAUpdateAttemptsConfig{Clock: cfg.Clock}),
	}
	m.deps = liveDeps{m}
	m.consentsKept = kept[softwareupdate.StoredConsent]{m: m, name: "consents", set: m.storedConsentsLocked, read: m.readConsents, report: func(err error) {
		kind := softwareupdate.UpdateConsentStoreFailed
		if err == nil {
			kind = softwareupdate.UpdateConsentStoreWorks
		}
		m.postEventLocked(softwareupdate.UpdateEvent{Kind: kind, Err: err})
	}}
	m.saved = sync.NewCond(&m.saveMu)
	if cfg.Consents != nil {
		m.consentsKept.save = cfg.Consents.Save
	}
	m.knownKept = kept[softwareupdate.AvailableUpdate]{m: m, name: "available", set: func() []softwareupdate.AvailableUpdate { return sortedAvailableLocked(m.known) }, read: m.readAvailable}
	if cfg.AvailableUpdates != nil {
		m.knownKept.save = cfg.AvailableUpdates.Save
	}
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
	if every, periodic := checkInterval(cfg.UpdateCheck); periodic {
		m.checks = dclseam.NewRefresh(every, m.rand)
	}
	m.obs = &observers{log: m.log}
	m.progress.follow(cfg.BDX, m.bdxSessionStarted, nil)
	if m.cfg.AnnouncementInterval == 0 {
		m.cfg.AnnouncementInterval = 24 * time.Hour
	}
	return m, nil
}

// Start brings the manager online — #nodeOnline
// (SoftwareUpdateManager.ts:264-294 at 2fc8945be): the
// announcements start per [Config].AnnounceAsDefaultProvider and the first
// update check is scheduled 5 to 10 minutes later, then periodically, as
// [Config].UpdateCheck says, and sooner after one that failed for a reason that may
// pass; under [CheckOnRequestOnly] no check is
// scheduled. With [Config].Consents the stored consents are restored
// first ([ConsentStore]), with [Config].AvailableUpdates the stored
// updates found ([AvailableUpdateStore]).
func (m *Manager) Start() {
	restored, consentsErr := m.confirmedConsents()
	available, availableErr := m.loadAvailable()
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	m.suppress = false
	m.announcements = newAnnouncements(m)
	if m.cfg.AnnounceAsDefaultProvider {
		m.announcements.start(m.cfg.AnnouncementInterval)
	}
	if m.checkTimer != nil {
		m.checkTimer.Stop()
		m.checkTimer = nil
	}
	if m.checks == nil {
		m.log.Info("ota.manager.check_on_request_only")
	} else {
		delay := 5*time.Minute + time.Duration(math.Floor(m.rand()*300))*time.Second
		m.log.Info("ota.manager.first_check", slog.Duration("in", delay))
		m.checkTimer = m.clock.AfterFunc(delay, func() { m.goWork(m.initializeUpdateCheck) })
	}
	m.takeConsentsLocked(restored, consentsErr)
	m.takeAvailableLocked(available, availableErr)
	m.unlock()
}

// initializeUpdateCheck is #initializeUpdateCheck
// (SoftwareUpdateManager.ts:359-372 at 2fc8945be). It runs, as
// every timer's check, on a goroutine Close cancels and waits for.
func (m *Manager) initializeUpdateCheck() {
	err := m.runCheck()
	if err != nil {
		m.log.Info("ota.manager.initial_check_failed", slog.Any("err", err))
	}
	m.scheduleCheck(err)
}

// runCheck is a timer's update check under the manager's life: the
// failures of the products whose check failed.
func (m *Manager) runCheck() error {
	return m.checkForUpdates(m.life)
}

// scheduleCheck arms the check after one that ended with failed: after the
// period, or sooner when failed may pass ([dcl.IsTransient]), a server that was
// not reached for one (BD-Matter-DCL-RefreshRetry).
func (m *Manager) scheduleCheck(failed error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed || m.checks == nil {
		return
	}
	m.checkTimer = m.clock.AfterFunc(m.checks.Next(dcl.IsTransient(failed)), func() {
		m.goWork(func() {
			err := m.runCheck()
			if err != nil {
				m.log.Info("ota.manager.check_failed_products", slog.Any("err", err))
			}
			m.scheduleCheck(err)
		})
	})
}

// Close takes the manager offline — #nodeGoingOffline and the disposal
// (SoftwareUpdateManager.ts:296-310, :2143-2154 at 2fc8945be): no update
// work starts any more; the timers stop; every running announcement is
// aborted and waited for (#stopAnnouncements,
// SoftwareUpdateManager.ts:1446-1453 at 2fc8945be), so an entry
// whose announcement it ended waits as queued; the announcements stop and
// the attempts end, an entry that followed one keeps following it
// (#endAllAttempts, SoftwareUpdateManager.ts:1229-1237 at 2fc8945be). A
// running update check a timer started is
// cancelled — its download included — and waited for, so nothing is
// stored after Close returns.
//
// A store that failed is tried once more before anything stops, and what it has not
// taken is saved once everything has stopped: a removed consent it still holds would
// come back with the next start.
func (m *Manager) Close() {
	m.consentsKept.tryAgain()
	m.knownKept.tryAgain()
	m.mu.Lock()
	m.consentsKept.stopLocked()
	m.knownKept.stopLocked()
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
	m.attempts.EndAll()
	m.unlock()
	m.progress.stop()
	m.stopLife()
	if a != nil {
		a.close()
	}
	m.work.Wait()
	m.saves.Wait()
	// Deferred, so that a store that panics in one save keeps neither the other set
	// from its last save nor the observers from their end.
	defer m.obs.close()
	defer m.knownKept.saveLast()
	m.consentsKept.saveLast()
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
