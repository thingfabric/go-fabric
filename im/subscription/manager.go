// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2020-2021 Project CHIP Authors, Apache-2.0.

package subscription

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/inflight"
	"thingfabric.dev/go-fabric/schema"
)

// Errors.
var (
	// ErrFabricQuotaExceeded is returned when [Manager.Subscribe]
	// would exceed [Config.MaxSubscriptionsPerFabric] for the
	// requested fabric.
	ErrFabricQuotaExceeded = errors.New("subscription: per-fabric quota exceeded")
	// ErrCadenceOutOfRange is returned for MinInterval > MaxInterval
	// or values outside Matter §10.6.9 caps.
	ErrCadenceOutOfRange = errors.New("subscription: cadence out of range")
	// ErrCadenceInvertedAfterClamp is returned when the post-clamp
	// cadence is inverted: MinIntervalFloor (floored up to the
	// configured minimum) exceeds MaxIntervalCeiling (capped down to
	// the configured ceiling). Example: cfg.MaxIntervalCeilingSeconds=5,
	// request min=10, max=30 → after clamp min=10 > max=5. A silent
	// inversion causes a change report to never fire because the
	// floor can never elapse relative to a ceiling that is below it.
	ErrCadenceInvertedAfterClamp = errors.New("subscription: cadence inverted after clamp")
	// ErrNotFound is returned when a Get / Close hits no subscription.
	ErrNotFound = errors.New("subscription: not found")
	// ErrIDInUse is returned by [Manager.Restore] when the former
	// subscription's id already names a live subscription.
	ErrIDInUse = errors.New("subscription: id already in use")
	// ErrNoReportSender is returned by [Manager.Subscribe] and
	// [Manager.Restore] while the manager has no way to send a report: no
	// [ReportSender] ([Manager.SetReportSender]) and no deprecated hook. A
	// subscription admitted then would never be reported to; the refusal
	// makes the missing wiring visible — the bridge answers the
	// SubscribeRequest with FAILURE — instead of a successful subscribe to a
	// device that never changes (review II, R2-P6-api-0508).
	ErrNoReportSender = errors.New("subscription: no report sender")
)

// EventSource is where the engine reads a subscription's events when its
// report is due: the node's event log, which [im.EventLog] is. A
// subscription keeps only the lowest event number it owes, never the
// events (matter.js packages/node/src/node/server/ServerSubscription.ts
// :391-394, :541-542), so without a source no event report is sent.
type EventSource interface {
	Query(endpoint datatype.EndpointNumber, cluster datatype.ClusterID, eventID datatype.EventID, minNumber datatype.EventNumber) []im.EventRecord
}

// The defaults a zero [Config] field takes.
const (
	// DefaultMaxSubscriptionsPerFabric is the per-fabric subscription
	// cap. The module's own: matter.js keeps no per-fabric quota (see
	// notes/parity/by_design.md, "Subscribe per-fabric quota eviction");
	// 16 is above the Matter floor of 3 (§8.5.4) with room for a home's
	// controllers.
	DefaultMaxSubscriptionsPerFabric = 16
	// DefaultMaxIntervalCeilingSeconds is the publisher's ceiling: one
	// hour. matter.js: MAX_INTERVAL_PUBLISHER_LIMIT = Hours.one
	// (packages/node/src/node/server/ServerSubscription.ts:70 at
	// effbe2151); chip: kSubscriptionMaxIntervalPublisherLimit.
	DefaultMaxIntervalCeilingSeconds = 3600
	// DefaultTickInterval is the report sweeper's period.
	DefaultTickInterval = 250 * time.Millisecond
)

// Config tunes the manager.
type Config struct {
	// MaxSubscriptionsPerFabric caps the number of active
	// subscriptions per fabric. Matter floor is 3 (§8.5.4); 0 is
	// [DefaultMaxSubscriptionsPerFabric].
	MaxSubscriptionsPerFabric int
	// MinIntervalFloorSeconds lifts the MinIntervalFloor a subscriber
	// requests to at least this many seconds. Zero (the default) honours
	// the request as it is, as matter.js does: ServerSubscription holds a
	// report only until lastUpdateTime + the requested minIntervalFloor
	// (packages/node/src/node/server/ServerSubscription.ts
	// #prepareDataUpdate). A floor the subscriber did not ask for delays
	// every report that follows another within it — TC-CC-2.2 read a
	// RemainingTime reported 1.1 s after its command, 12 tenths short.
	// The shared tick (TickInterval) still batches what changes within it.
	MinIntervalFloorSeconds uint16
	// MaxIntervalCeilingSeconds is the upper bound the bridge will
	// accept. The bridge negotiates *down* to this value if the
	// commissioner asked for more. 0 is [DefaultMaxIntervalCeilingSeconds]
	// (1 h) — Apple Home and Google Home both stay well below.
	MaxIntervalCeilingSeconds uint16
	// TickInterval drives the engine's report sweeper. Smaller =
	// finer-grained MinIntervalFloor enforcement; larger = lower
	// goroutine overhead. Default 250 ms.
	TickInterval time.Duration
	// Clock is the engine's time source: the tick and every report
	// timestamp. nil is [clock.System].
	Clock clock.Clock
}

// Manager owns the active subscription set and runs the report
// engine. NewManager + Start + Stop is the lifecycle.
type Manager struct {
	cfg    Config
	logger *slog.Logger
	// sender is the [ReportSender].
	sender      ReportSender
	eventSource EventSource
	// noSenderLogged: the missing sender was logged since the last
	// [Manager.SetReportSender] (guarded by mu).
	noSenderLogged bool
	// inflight counts a tick being walked and every report it started
	// until the report returned (internal/inflight SubscriptionPending):
	// the group the clock carries, nil outside a fabrictest site.
	inflight *inflight.Group

	// icdIdleMax is the IdleModeDuration of a LIT-capable ICD publisher,
	// seconds; zero for a node that is no such ICD.
	icdIdleMax atomic.Uint32

	// mu guards byID, sender, eventSource,
	// nextID, onClosed, onTerminated, perFabric, ticker and idle.
	mu        sync.RWMutex
	byID      map[uint32]*Subscription
	perFabric map[datatype.FabricIndex]int
	nextID    uint32
	// ticker is the running engine's, nil before and after it; idle says it
	// is stopped because no subscription is held.
	ticker clock.Ticker
	idle   bool
	// admissions counts the subscriptions admitted, the source of
	// [Subscription.admitted].
	admissions uint64
	onClosed   func(subID uint32)
	// onSessionChanged observes a change of one session's subscription
	// set: a subscription added to it or closed on it.
	onSessionChanged func(sessionID datatype.SessionID)
	// onTerminated observes the subset of closes that end a subscription
	// for good — see [Manager.SetOnSubscriptionTerminated].
	onTerminated func(subID uint32, fabricIndex datatype.FabricIndex)

	startOnce sync.Once
	stopOnce  sync.Once
	stopCh    chan struct{}
	wg        sync.WaitGroup
}

// SetICDIdleModeDuration makes the manager a LIT-capable ICD publisher:
// every subscription from now on is granted the ICD's IdleModeDuration as
// its MaxInterval — its full idle cycle — floored at the subscriber's
// MinIntervalFloor, whatever ceiling the subscriber requested and without
// the publisher limit (IdleModeDuration is always within the §2.11 ICD
// publisher limit MAX(IdleModeDuration, 60 min)). Zero restores the
// generic negotiation. Mirrors matter.js
// packages/node/src/node/server/ServerSubscription.ts:302-312
// (#icdIdleMaxInterval) and chip's ReadHandler.
func (m *Manager) SetICDIdleModeDuration(seconds uint16) { m.icdIdleMax.Store(uint32(seconds)) }

// SetEventSource wires the log the engine reads a subscription's owed
// events from when its report is due. Pass nil to detach; without a
// source the owed events are dropped at drain. Safe to call at any time.
func (m *Manager) SetEventSource(src EventSource) {
	m.mu.Lock()
	m.eventSource = src
	m.mu.Unlock()
}

func (m *Manager) eventSourceOf() EventSource {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.eventSource
}

// SetOnSubscriptionClosed registers a callback fired once per
// subscription the manager terminates, whichever close path got there.
// The transport side keeps its own per-subscription routing state that
// only a fresh SubscribeRequest recreates, so without this hook a
// cleanly closed subscription leaks that state for the daemon's
// lifetime. Pass nil to detach.
func (m *Manager) SetOnSubscriptionClosed(fn func(subID uint32)) {
	m.mu.Lock()
	m.onClosed = fn
	m.mu.Unlock()
}

// SetOnSubscriptionTerminated registers a callback fired once per
// subscription that is closed *for good*: the peer replaced it
// (KeepSubscriptions=false, [Manager.ClosePeer], a same-session
// re-subscribe), the peer rejected or stopped acknowledging its reports
// ([Manager.Close]), its endpoint or fabric went away
// ([Manager.CloseFabric]).
//
// A subscription that ends because its session closed
// ([Manager.CloseSession], [Manager.CloseFabricExcept]) or that the
// transport released without the peer having said anything
// ([Manager.Release]) is closed but NOT terminated, and this hook stays
// silent. That is the line matter.js draws between
// `ServerSubscription.isTerminated` and a plain close
// (packages/node/src/node/server/ServerSubscription.ts:handlePeerCancel,
// #sendUpdate, #sendUpdateMessage), and the one
// SubscriptionsServer.#subscriptionCancelled
// (packages/node/src/behavior/system/subscriptions/SubscriptionsServer.ts)
// keys persistence on: a terminated subscription is forgotten, a closed
// one is re-established after a restart.
//
// The second argument is the subscription's accessing fabric
// ([Subscription.FabricIndex]). The host starts that fabric's
// "reconnect" broadcast with it, as matter.js's subscriptionsChanged
// observer does when the subscription isTerminated
// (packages/protocol/src/protocol/DeviceAdvertiser.ts:174-179 at
// effbe2151). Pass nil to detach.
func (m *Manager) SetOnSubscriptionTerminated(fn func(subID uint32, fabricIndex datatype.FabricIndex)) {
	m.mu.Lock()
	m.onTerminated = fn
	m.mu.Unlock()
}

// SetOnSessionSubscriptionsChanged registers a callback fired after a
// session's set of subscriptions changed — a subscription added on it, or
// one closed on it by any close path — with the session's id, outside the
// manager's lock. matter.js's SessionManager raises subscriptionsChanged
// for both (packages/protocol/src/session/SessionManager.ts:315-325 at
// effbe2151), which SessionsBehavior observes
// (packages/node/src/behavior/system/sessions/SessionsBehavior.ts:55,
// :76-95). Pass nil to detach.
func (m *Manager) SetOnSessionSubscriptionsChanged(fn func(sessionID datatype.SessionID)) {
	m.mu.Lock()
	m.onSessionChanged = fn
	m.mu.Unlock()
}

// finishClose runs the per-subscription teardown for every victim a
// close path removed from the tables. Callers must have released m.mu:
// the observer reaches back into the transport layer. terminated says
// whether the close ends the subscription for good (see
// [Manager.SetOnSubscriptionTerminated]).
func (m *Manager) finishClose(victims []*Subscription, terminated bool) {
	m.mu.RLock()
	hook := m.onClosed
	termHook := m.onTerminated
	changed := m.onSessionChanged
	m.mu.RUnlock()
	for _, sub := range victims {
		sub.close()
		if hook != nil {
			hook(sub.ID)
		}
		if terminated && termHook != nil {
			termHook(sub.ID, sub.FabricIndex)
		}
		if changed != nil {
			changed(sub.sessionID)
		}
	}
}

// MaxSubscriptionsPerFabric is the number of subscriptions a fabric may
// hold at once: [Config.MaxSubscriptionsPerFabric], or
// [DefaultMaxSubscriptionsPerFabric] when the configuration left it zero.
// The bridge bounds a fabric's persisted subscription rows by it (review
// II, R2-P6-bound-0502, owner decision 175).
func (m *Manager) MaxSubscriptionsPerFabric() int { return m.cfg.MaxSubscriptionsPerFabric }

// NewManager constructs a manager. logger may be nil. Every report goes
// through the [ReportSender] set with [Manager.SetReportSender] (the
// bridge's attach sets it), and a manager without one refuses
// subscriptions ([ErrNoReportSender]).
func NewManager(cfg Config, logger *slog.Logger) *Manager {
	if cfg.MaxSubscriptionsPerFabric == 0 {
		cfg.MaxSubscriptionsPerFabric = DefaultMaxSubscriptionsPerFabric
	}
	if cfg.MaxIntervalCeilingSeconds == 0 {
		cfg.MaxIntervalCeilingSeconds = DefaultMaxIntervalCeilingSeconds
	}
	if cfg.TickInterval == 0 {
		cfg.TickInterval = DefaultTickInterval
	}
	cfg.Clock = clock.Or(cfg.Clock)
	if logger == nil {
		logger = slog.Default()
	}
	return &Manager{
		cfg:       cfg,
		logger:    logger,
		inflight:  inflight.Of(cfg.Clock),
		byID:      make(map[uint32]*Subscription),
		perFabric: make(map[datatype.FabricIndex]int),
		// SubscriptionId is a uint32 carried on every ReportData chunk
		// and on the SubscribeResponse. matter.js Sample uses a random
		// uint32 (observed: 1561508961 / 5f7d1e3c hex) — Apple's
		// ReadClient (`src/app/ReadClient.cpp:676`) reads the id from
		// the first priming report, stores it, and matches every
		// follow-up. A uniform low value `1` across every Subscribe
		// looks like a placeholder / uninitialised state; randomising
		// the seed avoids that pattern.
		nextID: randomSubscriptionIDStart(),
		stopCh: make(chan struct{}),
	}
}

// randomSubscriptionIDStart returns a uniformly-random uint32 seed for
// the subscription-id allocator. Zero is reserved by the IM layer for
// "absent"; we re-roll until non-zero.
func randomSubscriptionIDStart() uint32 {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		// invariant: crypto/rand failure at process start is a host-level
		// entropy-source fault, not reachable via any remote input —
		// surface as panic so the operator notices, rather than
		// silently regressing to the predictable starting id that
		// reproduces the Apple cache-drop symptom.
		panic("matter/subscription: crypto/rand.Read failed: " + err.Error())
	}
	id := binary.BigEndian.Uint32(b[:])
	if id == 0 {
		id = 1
	}
	return id
}

// Start launches the engine tick goroutine. Idempotent.
func (m *Manager) Start(ctx context.Context) {
	m.startOnce.Do(func() {
		m.wg.Add(1)
		go m.run(ctx)
	})
}

// Stop terminates the engine and waits for it to drain: the tick loop and
// every report it started. The context those reports' reporters hold is
// cancelled first, so a reporter that honours it does not hold Stop.
// Idempotent.
func (m *Manager) Stop() {
	m.stopOnce.Do(func() {
		close(m.stopCh)
	})
	m.wg.Wait()
}

// Subscribe accepts a SubscribeRequest and returns the live record.
// The caller wires the [Subscription.ID] into the SubscribeResponse.
// It refuses with [ErrNoReportSender] while the manager cannot send a
// report ([Manager.SetReportSender]).
func (m *Manager) Subscribe(req SubscribeArgs) (*Subscription, error) {
	if err := m.validateCadence(req.MinIntervalFloor, req.MaxIntervalCeiling); err != nil {
		return nil, err
	}
	if m.reportSender() == nil {
		return nil, ErrNoReportSender
	}

	// When the caller flags that this request is a replacement (same session
	// re-subscribing), evict any prior subscription on the same session before
	// the quota check so that the new one fits even when the old entry still
	// holds a slot.
	if req.ReplaceSessionDuplicate && req.SessionID != 0 {
		// The peer replaced these — terminated, not merely closed. One
		// still priming is not the peer's yet (ClosePeer).
		m.closeSessionEstablished(req.SessionID)
	}

	m.mu.Lock()
	var evicted []*Subscription
	if m.perFabric[req.FabricIndex] >= m.cfg.MaxSubscriptionsPerFabric {
		if !req.EvictAtQuota {
			m.mu.Unlock()
			return nil, fmt.Errorf("%w: fabric=%d quota=%d", ErrFabricQuotaExceeded, req.FabricIndex, m.cfg.MaxSubscriptionsPerFabric)
		}
		evicted = m.evictOldestLocked(req.FabricIndex)
	}
	id := m.allocateIDLocked()
	// MaxInterval publisher selection semantics (chip alignment):
	// Matter §10.6.3.2 requires the publisher's MaxInterval in SubscribeResponse
	// to be ≤ the subscriber's requested MaxInterval. chip takes the
	// subscriber's MaxInterval as it is and refuses only min > max
	// (`src/app/ReadHandler.cpp:761-765` at 043d5633);
	// `kSubscriptionMaxIntervalPublisherLimit` enters only through
	// `GetPublisherSelectedIntervalLimit` (:42-52), inside the
	// `CHIP_CONFIG_ENABLE_ICD_SERVER` block (:767-803, :780), and as the
	// bound of an application's `SetMaxReportingInterval`
	// (`src/app/ReadHandler.h:325`) — the non-ICD path has no cap on the
	// request (review II, R2-P6-par-0705). matter.js (`packages/node/src/node/server/ServerSubscription.ts:317-347` at effbe2151)
	// further clamps to min(subscriptionMaxInterval, maxIntervalCeiling) and
	// also lifts by minIntervalFloor. go-fabric clamps maxCeil down to
	// cfg.MaxIntervalCeilingSeconds (default 3600 s, the value of chip's
	// ICD-path limit, a cap of this module's own on the non-ICD path) and
	// minFloor up to cfg.MinIntervalFloorSeconds (default 0: the request
	// as it is). The post-clamp inversion
	// check (ErrCadenceInvertedAfterClamp) rejects requests where the floored
	// minimum exceeds the capped ceiling — equivalent to matter.js's lower-bound
	// guarantee. The negotiated MaxIntervalCeiling stored on the Subscription is
	// what the bridge advertises in SubscribeResponse, satisfying §10.6.3.2.
	// The cap never takes the ceiling below the subscriber's own floor:
	// MaxInterval stays >= MinIntervalFloor even when the floor exceeds
	// the publisher limit (Matter §8.5.3.2). Mirrors matter.js
	// packages/node/src/node/server/ServerSubscription.ts:327-346 at
	// effbe2151 (Duration.max(minIntervalFloor, …) around the
	// MAX_INTERVAL_PUBLISHER_LIMIT cap) and chip ReadHandler.cpp, which
	// accepts the requested MaxInterval; such a request was refused as
	// inverted after the clamp.
	maxCeil := max(min(req.MaxIntervalCeiling, m.cfg.MaxIntervalCeilingSeconds), req.MinIntervalFloor)
	// Never below matter.js's minimum interval of 2 s, whatever the
	// subscriber's ceiling (review II, R2-P4-imread-11): matter.js
	// packages/node/src/node/server/ServerSubscription.ts at effbe2151,
	// #genericMaxInterval (:329-346) raises the granted MaxInterval to
	// subscriptionMinInterval, which is MIN_INTERVAL = Seconds(2) (:72) or a
	// configured value never below it (:110). The ICD branch below keeps
	// matter.js's #icdIdleMaxInterval, which has no such bound.
	maxCeil = max(maxCeil, minGrantedIntervalSeconds)
	if idle := uint16(m.icdIdleMax.Load()); idle > 0 { //nolint:gosec // G115: SetICDIdleModeDuration stores a uint16
		maxCeil = max(req.MinIntervalFloor, idle)
	}
	minFloor := max(req.MinIntervalFloor, m.cfg.MinIntervalFloorSeconds)
	// Re-validate AFTER clamp: the configured ceiling may be below the
	// floored minimum, producing a silent inversion that permanently
	// blocks the change report. Reject early so callers can surface
	// a SubscribeResponse.Status = CONSTRAINT_ERROR rather than silently
	// delivering a subscription that never reports dirty changes.
	// matter.js ref: packages/node/src/node/server/ServerSubscription.ts
	// — cadence validation runs on negotiated values.
	if minFloor > maxCeil {
		m.mu.Unlock()
		return nil, fmt.Errorf("%w: min=%d > max=%d (after clamp)", ErrCadenceInvertedAfterClamp, minFloor, maxCeil)
	}
	sub := &Subscription{
		ID:                 id,
		FabricIndex:        req.FabricIndex,
		PeerNodeID:         req.PeerNodeID,
		sessionID:          req.SessionID,
		MinIntervalFloor:   minFloor,
		MaxIntervalCeiling: maxCeil,
		KeepSubscriptions:  req.KeepSubscriptions,
		AttributePaths:     append([]im.ConcreteAttributePath(nil), req.AttributePaths...),
		EventPaths:         append([]im.ConcreteEventPath(nil), req.EventPaths...),
		// Stamp lastReport=now at admission so the very first engine tick
		// after Subscribe() does not see [Subscription.lastReport.IsZero]
		// and fire an immediate keep-alive. The bridge follows up with
		// TouchLastReport after the initial-report-stream + SubscribeResponse
		// has shipped, but the 250 ms engine tick can fire BETWEEN
		// Subscribe() and that TouchLastReport call — the bridge takes
		// ~100 ms to chunk + send + per-chunk-wait + dispatch the
		// SubscribeResponse. The empty 52-byte keep-alive ReportData the
		// engine emits in that window arrives at the controller before
		// it has piggyback-acked the initial report, and chip-tool's
		// MRP layer drops it with `Dropping message without piggyback
		// ack when we are waiting for an ack`, eventually timing out
		// the entire subscription (chip-tool-test-brief T7/T8). Stamping
		// here closes the race; TouchLastReport remains a no-op refresh.
		lastReport: m.cfg.Clock.Now(),
		priming:    req.Priming,
	}
	m.admitLocked(sub)
	changed := m.onSessionChanged
	m.mu.Unlock()
	m.finishClose(evicted, true)
	if changed != nil {
		changed(req.SessionID)
	}

	m.logger.Debug(
		"im.subscription.added",
		slog.Uint64("subscription_id", uint64(id)),
		slog.Int("fabric_index", int(req.FabricIndex)),
		slog.Int("min", int(minFloor)),
		slog.Int("max", int(maxCeil)),
		slog.Int("paths", len(req.AttributePaths)),
	)
	return sub, nil
}

// admitLocked enters sub in the tables as the latest admitted and starts
// an idle engine's ticker, whose first tick is one TickInterval later.
// Callers hold m.mu.
func (m *Manager) admitLocked(sub *Subscription) {
	m.admissions++
	sub.admitted = m.admissions
	m.byID[sub.ID] = sub
	m.perFabric[sub.FabricIndex]++
	if m.idle {
		m.idle = false
		m.ticker.Reset(m.cfg.TickInterval)
	}
}

// evictOldestLocked removes the oldest subscription of fabricIndex from
// the tables and returns it for [Manager.finishClose] — connectedhomeip's
// eviction of the requesting fabric's subscription when its own share is
// what the new one needs (src/app/InteractionModelEngine.cpp:1358-1367 at
// 043d5633, TrimFabricForSubscriptions with aForceEvict, :1190-1264): the
// candidate is the fabric's oldest (:1240-1247), one using more than the
// fabric's share of the path pool first (:1232-1239) — a pool this module
// does not keep, so no subscription here is over it. A subscription still
// priming is a candidate as there: connectedhomeip walks every
// subscribe-type handler of the fabric (:1215-1219). Callers hold m.mu.
func (m *Manager) evictOldestLocked(fabricIndex datatype.FabricIndex) []*Subscription {
	var oldest *Subscription
	for _, sub := range m.byID {
		if sub.FabricIndex != fabricIndex {
			continue
		}
		if oldest == nil || sub.admitted < oldest.admitted {
			oldest = sub
		}
	}
	if oldest == nil {
		return nil
	}
	delete(m.byID, oldest.ID)
	m.perFabric[fabricIndex]--
	if m.perFabric[fabricIndex] <= 0 {
		delete(m.perFabric, fabricIndex)
	}
	m.logger.Debug("im.subscription.evicted",
		slog.Uint64("subscription_id", uint64(oldest.ID)),
		slog.Int("fabric_index", int(fabricIndex)))
	return []*Subscription{oldest}
}

// Get returns the subscription for id.
func (m *Manager) Get(id uint32) (*Subscription, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	sub, ok := m.byID[id]
	if !ok {
		return nil, ErrNotFound
	}
	return sub, nil
}

// Close terminates a single subscription: the peer rejected it, or stopped
// acknowledging its reports. Fires [Manager.SetOnSubscriptionTerminated].
func (m *Manager) Close(id uint32) error {
	return m.closeOne(id, true)
}

// Release closes a single subscription without terminating it: one that
// never became active — a Subscribe whose priming report or
// SubscribeResponse did not go out, a re-establishment attempt unwound —
// whose end has nothing persisted to forget and nothing to re-announce.
// The terminated hook stays silent. A subscription the peer refused or
// the transport gave up on is terminated ([Manager.Close]): at effbe2151
// matter.js marks every refused report terminated
// (packages/node/src/node/server/ServerSubscription.ts:976-988) and so
// the third failed update (#closeFromUpdate, :603, :811-813) — review
// II, R2-P6-doc-0514, R2-P6-sec-0509.
func (m *Manager) Release(id uint32) error {
	return m.closeOne(id, false)
}

func (m *Manager) closeOne(id uint32, terminated bool) error {
	m.mu.Lock()
	sub, ok := m.byID[id]
	if !ok {
		m.mu.Unlock()
		return ErrNotFound
	}
	delete(m.byID, id)
	m.perFabric[sub.FabricIndex]--
	if m.perFabric[sub.FabricIndex] <= 0 {
		delete(m.perFabric, sub.FabricIndex)
	}
	m.mu.Unlock()
	m.finishClose([]*Subscription{sub}, terminated)
	return nil
}

// CloseSession closes every subscription tied to sessionID. Used when an
// operational session disappears. The subscriptions are closed, not
// terminated: a session that went away (peer close, idle reap, shutdown)
// says nothing about whether the peer still wants them, so a persisted
// record survives (matter.js SubscriptionsServer keeps a cancelled but
// not terminated subscription).
func (m *Manager) CloseSession(sessionID datatype.SessionID) {
	m.closeSession(sessionID, false)
}

// MoveSession moves every subscription that reports on olderID onto
// newerID, a session of the same subscriber that supersedes it
// (operational.Manager.SetOnSessionSuperseded), and returns the moved
// subscriptions' ids in ascending order. A moved subscription keeps its
// id, its request and its intervals, and reports on newerID from its next
// report on; one still priming moves too, and reports on newerID once
// established. Nothing is sent and nothing closes: the older session's
// close no longer reaches the moved subscriptions. Both sessions' change
// hook fires ([Manager.SetOnSessionSubscriptionsChanged]) when anything
// moved, outside the manager's lock.
//
// Mirrors matter.js packages/node/src/node/server/ServerSubscription.ts
// :819-834 at effbe2151 (#follow: the subscription leaves the former
// session's set and joins the newer one's, no new SubscribeRequest) and
// packages/protocol/src/session/NodeSession.ts:258-268 (each subscription
// continues on the newer session, which stays open). The failure count
// #follow resets is the reporter's (bridge.Bridge.SessionSuperseded).
// matter.js counts a subscription in its session's set only once
// activated, so it announces the change for an established one only;
// this manager counts a priming one too ([Manager.CountBySession]) and
// announces its move.
func (m *Manager) MoveSession(olderID, newerID datatype.SessionID) []uint32 {
	if olderID == newerID {
		return nil
	}
	m.mu.Lock()
	var moved []uint32
	for id, sub := range m.byID {
		if sub.sessionID == olderID {
			sub.moveTo(newerID)
			moved = append(moved, id)
		}
	}
	changed := m.onSessionChanged
	m.mu.Unlock()
	if len(moved) == 0 {
		return nil
	}
	slices.Sort(moved)
	if changed != nil {
		changed(olderID)
		changed(newerID)
	}
	m.logger.Debug("im.subscription.session_moved",
		slog.Int("from_session_id", int(olderID)),
		slog.Int("to_session_id", int(newerID)),
		slog.Int("subscription_count", len(moved)))
	return moved
}

// closeSessionEstablished terminates the subscriptions of sessionID that
// are no longer priming — the replacement [SubscribeArgs.ReplaceSessionDuplicate]
// asks for, which leaves one still priming as [Manager.ClosePeer] does.
func (m *Manager) closeSessionEstablished(sessionID datatype.SessionID) {
	m.mu.Lock()
	victims := make([]*Subscription, 0)
	for id, sub := range m.byID {
		if sub.sessionID == sessionID && !sub.isPriming() {
			victims = append(victims, sub)
			delete(m.byID, id)
			m.perFabric[sub.FabricIndex]--
			if m.perFabric[sub.FabricIndex] <= 0 {
				delete(m.perFabric, sub.FabricIndex)
			}
		}
	}
	m.mu.Unlock()
	m.finishClose(victims, true)
}

func (m *Manager) closeSession(sessionID datatype.SessionID, terminated bool) {
	m.mu.Lock()
	victims := make([]*Subscription, 0)
	for id, sub := range m.byID {
		if sub.sessionID == sessionID {
			victims = append(victims, sub)
			delete(m.byID, id)
			m.perFabric[sub.FabricIndex]--
			if m.perFabric[sub.FabricIndex] <= 0 {
				delete(m.perFabric, sub.FabricIndex)
			}
		}
	}
	m.mu.Unlock()
	m.finishClose(victims, terminated)
}

// ClosePeer terminates every subscription owned by the (fabric, peer)
// tuple. Returns the number of subscriptions cleared, so callers can
// log a meaningful diagnostic.
//
// Mirrors matter.js packages/node/src/node/server/InteractionServer.ts:
// 647-665 at db91886c — when a SubscribeRequest on a session with a
// fabric carries `KeepSubscriptions=false`, every existing subscription
// from the same peer (matched on PeerAddress = (fabric, peerNodeId)) is
// cancelled before the new subscription is admitted.
//
// A subscription still priming is left alone: it is not the peer's yet.
// matter.js adds a subscription to its session only when it activates,
// after its SubscribeResponse (ServerSubscription.ts:414-425 at effbe2151),
// and the teardown walks the sessions' subscriptions
// (InteractionServer.ts:657-672), so a controller that subscribes twice
// at once keeps the first; closing it here ended its priming report
// under it (review II, R2-P1-req2-01 follow-on).
func (m *Manager) ClosePeer(fabricIndex datatype.FabricIndex, peerNodeID datatype.NodeID) int {
	m.mu.Lock()
	victims := make([]*Subscription, 0)
	for id, sub := range m.byID {
		if sub.FabricIndex == fabricIndex && sub.PeerNodeID == peerNodeID && !sub.isPriming() {
			victims = append(victims, sub)
			delete(m.byID, id)
			m.perFabric[fabricIndex]--
			if m.perFabric[fabricIndex] <= 0 {
				delete(m.perFabric, fabricIndex)
			}
		}
	}
	m.mu.Unlock()
	m.finishClose(victims, true)
	return len(victims)
}

// CloseFabric terminates every subscription on fabricIndex. Used
// when OperationalCredentials.RemoveFabric fires.
func (m *Manager) CloseFabric(fabricIndex datatype.FabricIndex) {
	m.mu.Lock()
	victims := make([]*Subscription, 0)
	for id, sub := range m.byID {
		if sub.FabricIndex == fabricIndex {
			victims = append(victims, sub)
			delete(m.byID, id)
		}
	}
	delete(m.perFabric, fabricIndex)
	m.mu.Unlock()
	m.finishClose(victims, true)
}

// FlushFabric reports what the fabric's subscriptions owe — the pending
// events and the dirty attributes, together in one report per
// subscription — now, the min interval and a deferral notwithstanding,
// and returns once the reports are handed to the wire and answered or
// given up; the subscriptions of exceptSessionID are left out (0 excepts
// none — what the bridge passes, the session carrying RemoveFabric
// included, R2-P1-req2-04). It is
// the flush of matter.js's Fabric.leave before the fabric goes
// (packages/protocol/src/fabric/Fabric.ts:456-466 at effbe2151): every
// session of the fabric runs `closeSubscriptions(true)`
// (packages/protocol/src/session/NodeSession.ts:383-395 at effbe2151),
// each subscription closing with a flush through its own session
// (packages/node/src/node/server/ServerSubscription.ts:773-783 at
// effbe2151, #flush: one #triggerSendUpdate), so the Leave event the node emitted a moment
// before reaches the subscribers while the fabric still admits them. A
// subscription whose report is in flight is waited for, not skipped
// ([Manager.claimReport]): the flush takes it once that report ended —
// its reporter returned, which the bridge's does once the peer answered
// the report's last message or the wait for that answer gave up — or the
// subscription closed or ctx ended, and then reports what arrived after
// that report drained the queues. The flush so lasts as long as that
// wait, within ctx. A priming subscription owes nothing yet. Without a
// [ReportSender] nothing is drained or sent (nor, on a manager wired
// through the deprecated hooks, without a [FlushReporter]).
//
// Unlike matter.js, whose subscription is marked closed before its flush
// (ServerSubscription.ts:796-808 at effbe2151, #close;
// :837-846, #markClosed),
// FlushFabric leaves the subscriptions open; they close with their
// sessions right after, when the fabric is removed. In that window only
// an ongoing report can go out, and none waits for its answer.
func (m *Manager) FlushFabric(ctx context.Context, fabricIndex datatype.FabricIndex, exceptSessionID datatype.SessionID) {
	m.flush(ctx, func(sub *Subscription) bool {
		return sub.FabricIndex == fabricIndex && sub.CurrentSessionID() != exceptSessionID
	})
}

// FlushSession is [Manager.FlushFabric] for the subscriptions of one
// session: it reports what they owe and returns once the reports are
// answered or given up, leaving the subscriptions open to close with
// their session. It is the flush of matter.js's rollover close
// (packages/protocol/src/session/NodeSession.ts:476-481 at effbe2151,
// `closeSubscriptions(true)` before the session closes;
// NodeSession.ts:383-395, closeSubscriptions, which hands every
// subscription of the session that very session, :386) (review II,
// R2-P2-dr-req-07). The selection is by the subscription's current
// session ([Subscription.CurrentSessionID]): a subscription moved to a
// newer session is flushed with that one, as matter.js's #follow moves
// it into the newer session's set (ServerSubscription.ts:820-834 at
// effbe2151).
func (m *Manager) FlushSession(ctx context.Context, sessionID datatype.SessionID) {
	m.flush(ctx, func(sub *Subscription) bool { return sub.CurrentSessionID() == sessionID })
}

// flush reports what every open, primed subscription selected by match
// owes, one report each, and waits for the reports.
func (m *Manager) flush(ctx context.Context, match func(*Subscription) bool) {
	send := m.reportSender()
	if send == nil {
		m.logNoSenderOnce("flush")
		return
	}
	now := m.cfg.Clock.Now()
	var wg sync.WaitGroup
	for _, sub := range m.snapshot() {
		if !match(sub) || sub.IsClosed() || sub.isPriming() {
			continue
		}
		failed := sub.failedUpdateCount()
		claimed, waited := m.claimReport(ctx, sub)
		if !claimed {
			continue
		}
		if waited && sub.failedUpdateCount() != failed {
			// The report the flush waited for failed: nothing more is
			// sent, as matter.js returns from a closed subscription's
			// failed update without a further report
			// (packages/node/src/node/server/ServerSubscription.ts:564-567
			// at effbe2151; its #flush, :773-783, from #cancel only, :863,
			// only notes the next update while one is in flight,
			// :525-528). Review II, R2-P6-par-0702.
			sub.endReport()
			continue
		}
		work, due := sub.drainDue(now, m.eventSourceOf(), true)
		if !due {
			sub.endReport()
			continue
		}
		events, dirty, links := work.events, work.paths, work.links
		wg.Add(1)
		m.inflight.Enter(inflight.SubscriptionPending)
		go func() {
			defer wg.Done()
			defer m.inflight.Leave(inflight.SubscriptionPending)
			defer sub.endReport()
			defer m.recoverReport(sub)
			send(ctx, sub, Report{Events: events, Paths: dirty, Flush: true, Links: links})
		}()
	}
	wg.Wait()
}

// claimReport takes sub's reporting flag for a flush. A report the
// engine is sending at that moment drained the queues before the data
// the flush owes arrived, so the flush waits for it to finish instead of
// skipping the subscription; it gives up when sub closes or ctx ends.
// It wakes when the report ends ([Subscription.endReport]) — it polled
// the flag every millisecond, some ten thousand wake-ups for a report
// that waits out its answer (review II, R2-P6-bound-0517).
//
// waited reports whether a report was in flight when the claim began.
func (m *Manager) claimReport(ctx context.Context, sub *Subscription) (claimed, waited bool) {
	for {
		if sub.reporting.CompareAndSwap(false, true) {
			return true, waited
		}
		waited = true
		ended := sub.reportEndedCh()
		// Taken after the channel: an end between the first attempt and
		// the channel's creation is not missed.
		if sub.reporting.CompareAndSwap(false, true) {
			return true, waited
		}
		if sub.IsClosed() {
			return false, waited
		}
		select {
		case <-ctx.Done():
			return false, waited
		case <-ended:
		}
	}
}

// CloseFabricExcept closes every subscription on fabricIndex except those
// bound to exceptSessionID. They are closed with their sessions, not
// terminated (see [Manager.SetOnSubscriptionTerminated]). UpdateNOC tears down the rotated fabric's other
// CASE sessions but must preserve the invoking session (and the subscriptions
// it carries) so its NOCResponse reaches the wire and it can re-CASE. Mirrors
// chip FabricTable::AbortAllOtherCommunicationOnFabric pinning the invoking
// session. exceptSessionID==0 terminates every subscription on the fabric.
func (m *Manager) CloseFabricExcept(fabricIndex datatype.FabricIndex, exceptSessionID datatype.SessionID) {
	m.mu.Lock()
	victims := make([]*Subscription, 0)
	for id, sub := range m.byID {
		if sub.FabricIndex == fabricIndex && sub.sessionID != exceptSessionID {
			victims = append(victims, sub)
			delete(m.byID, id)
			m.perFabric[fabricIndex]--
		}
	}
	if m.perFabric[fabricIndex] <= 0 {
		delete(m.perFabric, fabricIndex)
	}
	m.mu.Unlock()
	m.finishClose(victims, false)
}

// Active returns the count of live subscriptions.
func (m *Manager) Active() int {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return len(m.byID)
}

// CountByFabric returns how many live subscriptions each fabric holds,
// keyed by fabric index; a fabric without one is absent. The
// subscriptions.active gauge of the metrics port reads it
// (contract.MetricSubscriptionsActive). Read-only snapshot; the returned
// map is the caller's.
func (m *Manager) CountByFabric() map[datatype.FabricIndex]int {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make(map[datatype.FabricIndex]int, len(m.perFabric))
	for _, sub := range m.byID {
		if sub == nil {
			continue
		}
		out[sub.FabricIndex]++
	}
	return out
}

// SubjectHasActiveSubscription reports whether the given (fabricIndex,
// peerNodeID) pair holds at least one active subscription. A "subject"
// in the Matter sense is the (fabric, subject/peer) identity — the same
// concept used by the AccessControl cluster's SubjectID field.
//
// This is a diagnostic helper that mirrors chip's
// src/app/ReadHandler.cpp SubjectHasActiveSubscription semantics, used
// by the IM engine to decide whether to emit a Busy status when a
// subscription request arrives from a peer that is already subscribed
// at quota.
func (m *Manager) SubjectHasActiveSubscription(fabricIndex datatype.FabricIndex, peerNodeID datatype.NodeID) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, sub := range m.byID {
		if sub.FabricIndex == fabricIndex && sub.PeerNodeID == peerNodeID {
			return true
		}
	}
	return false
}

// FabricHasAtLeastOneActiveSubscription reports whether fabricIndex
// holds any active subscription. Mirrors chip's
// src/app/ReadHandler.cpp FabricHasAtLeastOneActiveSubscription, used
// by the IM engine to determine whether a fabric is still "in use"
// before accepting a KeepSubscriptions=false request that would evict
// all subscriptions for that fabric.
func (m *Manager) FabricHasAtLeastOneActiveSubscription(fabricIndex datatype.FabricIndex) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.perFabric[fabricIndex] > 0
}

// OnAttributeChanged notifies every subscription whose path-set
// covers `path` that a new value is available. The engine emits the
// report on the next tick once MinInterval has elapsed; the events the
// subscription owes go out in it.
func (m *Manager) OnAttributeChanged(path im.ConcreteAttributePath) {
	// A changesOmitted ("C") attribute is never reported on change, however
	// the change was made — a write, a command, the server itself (matter.js
	// ProtocolService.addCluster leaves it out of the changed set). It still
	// appears in priming reports and reads. TC-ACE-1.6 counts the
	// GroupKeyMap reports a subscription receives and expects none.
	if path.HasCluster && path.HasAttribute && schema.AttributeChangesOmitted(path.Cluster, path.Attribute) {
		return
	}
	m.mu.RLock()
	matches := make([]*Subscription, 0)
	for _, sub := range m.byID {
		for _, p := range sub.AttributePaths {
			if pathMatches(p, path) {
				matches = append(matches, sub)
				break
			}
		}
	}
	m.mu.RUnlock()
	for _, sub := range matches {
		sub.markDirty(path)
	}
}

// OnAttributesChangedLinked is [Manager.OnAttributeChanged] for every path
// of one change made under link — the context the change was told with:
// each subscription it marks dirty keeps link for its next report
// ([Report.Links]), once per change however many of its paths it covers,
// up to eight per report. A caller with no use for the links (no tracer
// attached) calls OnAttributeChanged per path; the dirty marks are the
// same.
func (m *Manager) OnAttributesChangedLinked(link context.Context, paths []im.ConcreteAttributePath) {
	// A changesOmitted attribute is never reported on change
	// ([Manager.OnAttributeChanged]).
	reported := make([]im.ConcreteAttributePath, 0, len(paths))
	for _, path := range paths {
		if path.HasCluster && path.HasAttribute && schema.AttributeChangesOmitted(path.Cluster, path.Attribute) {
			continue
		}
		reported = append(reported, path)
	}
	if len(reported) == 0 {
		return
	}
	type match struct {
		sub   *Subscription
		paths []im.ConcreteAttributePath
	}
	m.mu.RLock()
	var matches []match
	for _, sub := range m.byID {
		var covered []im.ConcreteAttributePath
		for _, path := range reported {
			for _, p := range sub.AttributePaths {
				if pathMatches(p, path) {
					covered = append(covered, path)
					break
				}
			}
		}
		if len(covered) > 0 {
			matches = append(matches, match{sub: sub, paths: covered})
		}
	}
	m.mu.RUnlock()
	for _, mt := range matches {
		mt.sub.markDirtyLinked(link, mt.paths)
	}
}

// DeferReports holds off the next report of every subscription, of any
// session or fabric, that selects one of endpoints, by delay: matter.js
// InteractionServer #deferReports for an InvokeRequest's DelayReportData
// (DelayMinMs plus the jitter the caller picked), run before the invoke
// dispatches, whether or not its commands succeed.
func (m *Manager) DeferReports(endpoints map[datatype.EndpointNumber]bool, delay time.Duration) {
	if len(endpoints) == 0 {
		return
	}
	now := m.cfg.Clock.Now()
	for _, sub := range m.snapshot() {
		if sub.selectsAnyEndpoint(endpoints) {
			sub.DeferReports(now, delay)
		}
	}
}

// SubscribeArgs is the input to [Manager.Subscribe].
type SubscribeArgs struct {
	FabricIndex        datatype.FabricIndex
	PeerNodeID         datatype.NodeID
	SessionID          datatype.SessionID
	MinIntervalFloor   uint16
	MaxIntervalCeiling uint16
	KeepSubscriptions  bool
	AttributePaths     []im.ConcreteAttributePath
	EventPaths         []im.ConcreteEventPath
	// Priming admits the subscription in its priming state: the engine
	// sends it nothing — no change report, no keep-alive — until the
	// caller has sent the priming report and the SubscribeResponse and
	// calls [Subscription.EndPriming]. A report on a subscription the
	// controller has not seen established yet is answered
	// INVALID_SUBSCRIPTION and ends it; a priming report long enough to
	// outlast the keep-alive interval used to provoke exactly that (the
	// CHIP harness's TC-IDM-4.3 wildcard subscription runs 37 chunks).
	Priming bool
	// ReplaceSessionDuplicate instructs Subscribe to close any
	// existing subscriptions tied to the same SessionID before
	// admitting the new one. Set this when a CASE session sends a
	// second SubscribeRequest while a subscription from its previous
	// attempt on the same session is still live — keeping the old
	// entry would accumulate stale subscriptions and waste per-fabric
	// quota. When false (the default) existing subscriptions on the
	// session are left untouched, which is the correct behaviour for
	// a peer that genuinely intends to hold multiple simultaneous
	// subscriptions with different path sets.
	ReplaceSessionDuplicate bool
	// EvictAtQuota admits the subscription when its fabric holds
	// [Config.MaxSubscriptionsPerFabric] subscriptions already, by ending
	// the fabric's oldest — terminated, as [Manager.Close] ends one —
	// instead of refusing it with [ErrFabricQuotaExceeded]. It is
	// connectedhomeip's rule for a SubscribeRequest at the limit
	// (src/app/InteractionModelEngine.cpp:1266-1377 at 043d5633,
	// EnsureResourceForSubscription): a request is not refused for want of
	// room, the requesting fabric's own subscriptions make it
	// (:1358-1367) — except one that asks for more paths than
	// kMinSupportedPathsPerSubscription when the path pool lacks them
	// (:1319-1325), a pool this module does not keep. connectedhomeip
	// applies it only to a subject that may read one of the paths it asks
	// for — the access check precedes the resource check (:890-904) — so
	// the caller sets it only for such a request.
	EvictAtQuota bool
}

// EventFiring is the payload of an [Manager.OnEventFired] call. The
// caller (typically a cluster server when its emit-API fires)
// supplies the cluster-native event Data; the manager fans it out to
// every subscription whose EventPaths cover the (endpoint, cluster,
// event) triple.
type EventFiring struct {
	// Path identifies the concrete event. HasEndpoint / HasCluster /
	// HasEvent must all be true on this side — this is a firing, not
	// a subscription.
	Path im.ConcreteEventPath
	// Number is the monotonic event number per cluster instance.
	Number datatype.EventNumber
	// Priority is the event's priority. It does not decide when the
	// event is reported — the subscriber's urgent paths do — and the
	// report reads the priority it carries from the event log's record.
	Priority im.EventPriority
	// The timestamp and the payload are not carried: the report reads
	// the event log's record for Number (see [EventSource]).
}

// OnEventFired notifies every subscription whose EventPaths cover the
// event path. Each matching subscription records only that it owes
// events from Number on; the engine reads them from the [EventSource]
// when the subscription's next report is due, so the event must already
// be in the source when this is called. The event asks for a report only
// of a subscription one of whose urgent paths (IsUrgent) covers it, and
// that report honours MinIntervalFloor; for any other subscription it
// waits for the next report — an attribute change's, an urgent event's or
// the send interval's. Mirrors matter.js
// packages/node/src/node/server/ServerSubscription.ts:388-412 at effbe2151.
func (m *Manager) OnEventFired(ev EventFiring) {
	if !ev.Path.HasEndpoint || !ev.Path.HasCluster || !ev.Path.HasEvent {
		return
	}
	type match struct {
		sub    *Subscription
		urgent bool
	}
	m.mu.RLock()
	matches := make([]match, 0)
	for _, sub := range m.byID {
		if selected, urgent := sub.eventUrgency(ev.Path); selected {
			matches = append(matches, match{sub: sub, urgent: urgent})
		}
	}
	m.mu.RUnlock()
	for _, hit := range matches {
		hit.sub.queueEvent(ev.Number, hit.urgent)
	}
}

func (m *Manager) validateCadence(minFloor, maxCeil uint16) error {
	if minFloor > maxCeil {
		return fmt.Errorf("%w: min=%d > max=%d", ErrCadenceOutOfRange, minFloor, maxCeil)
	}
	return nil
}

func (m *Manager) allocateIDLocked() uint32 {
	for {
		id := m.nextID
		m.nextID++
		if m.nextID == 0 {
			m.nextID = 1
		}
		if _, in := m.byID[id]; !in {
			return id
		}
	}
}

// pathMatches reports whether `concrete` falls within the path set
// described by `subscribed`. Wildcards on Endpoint / Cluster /
// Attribute / Node propagate; ListIndex is ignored (the engine emits
// whole-attribute reports, not list-element reports).
func pathMatches(subscribed, concrete im.ConcreteAttributePath) bool {
	if subscribed.HasNode && subscribed.Node != concrete.Node {
		return false
	}
	if subscribed.HasEndpoint && subscribed.Endpoint != concrete.Endpoint {
		return false
	}
	if subscribed.HasCluster && subscribed.Cluster != concrete.Cluster {
		return false
	}
	if subscribed.HasAttribute && subscribed.Attribute != concrete.Attribute {
		return false
	}
	return true
}

// snapshot returns a defensive copy of the live subscription list
// for the engine tick.
//
// Concurrency note: this function acquires RLock, copies the map into a
// slice, and releases the lock before the caller iterates. A concurrent Subscribe or Close
// that races the copy is fine — the caller receives a snapshot of the
// map at that instant; new subscriptions added after the snapshot are
// picked up on the next tick, and removed subscriptions are guarded by
// [Subscription.IsClosed] inside the engine loop. Per-subscription
// mutations (markDirty, drainDue) are
// each protected by [Subscription.mu], so no data race exists. This
// pattern mirrors matter.js's per-subscription timer model where each
// ServerSubscription owns its own timer and there is no shared-map
// iteration (packages/node/src/node/server/ServerSubscription.ts).
func (m *Manager) snapshot() []*Subscription {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]*Subscription, 0, len(m.byID))
	for _, sub := range m.byID {
		out = append(out, sub)
	}
	return out
}

// Info is one active subscription as [Manager.Snapshot]
// lists it: a copy of the [Subscription]'s request and identity, which a
// host reads without reaching the subscription itself (it cannot close
// it). matter.js builds the same record per subscription in
// SubscriptionsServer (packages/node/src/behavior/system/subscriptions/SubscriptionsServer.ts:148-158
// at effbe2151: subscriptionId, peerAddress, minIntervalFloor,
// maxIntervalCeiling, attributeRequests, eventRequests, sendInterval),
// keeps it in internal.subscriptions (:161) and persists it through
// SubscriptionStore.save (:212).
type Info struct {
	ID          uint32
	FabricIndex datatype.FabricIndex
	PeerNodeID  datatype.NodeID
	SessionID   datatype.SessionID
	// MinIntervalFloor and MaxIntervalCeiling are the request's, in
	// seconds.
	MinIntervalFloor, MaxIntervalCeiling uint16
	KeepSubscriptions                    bool
	// AttributePaths and EventPaths are the request's paths, wildcards
	// as requested; copies.
	AttributePaths []im.ConcreteAttributePath
	EventPaths     []im.ConcreteEventPath
	// SendInterval is the heartbeat cadence the engine reports at
	// ([Subscription.SendInterval]).
	SendInterval time.Duration
}

// Snapshot lists every subscription the manager holds and has not seen
// closed, by ID: a read-only view for a host's diagnostics. matter.js
// keeps the list in SubscriptionsServer's internal.subscriptions
// (SubscriptionsServer.ts:161 at effbe2151; State.subscriptions,
// :384-390, is deprecated and no longer written) and exposes no live
// list of these records — its live subscriptions are per session
// (NodeSession.ts:201-203).
func (m *Manager) Snapshot() []Info {
	subs := m.snapshot()
	out := make([]Info, 0, len(subs))
	for _, sub := range subs {
		if sub == nil || sub.IsClosed() {
			continue
		}
		out = append(out, Info{
			ID: sub.ID, FabricIndex: sub.FabricIndex, PeerNodeID: sub.PeerNodeID, SessionID: sub.CurrentSessionID(),
			MinIntervalFloor: sub.MinIntervalFloor, MaxIntervalCeiling: sub.MaxIntervalCeiling,
			KeepSubscriptions: sub.KeepSubscriptions,
			AttributePaths:    slices.Clone(sub.AttributePaths), EventPaths: slices.Clone(sub.EventPaths),
			SendInterval: sub.SendInterval(),
		})
	}
	slices.SortFunc(out, func(a, b Info) int { return cmp.Compare(a.ID, b.ID) })
	return out
}

// CountBySession returns how many active subscriptions each session
// holds, keyed by session id.
//
// A session with no subscriptions and a controller with several are
// operationally very different states, and neither was visible from
// outside: the manager counted subscriptions only to enforce its
// per-fabric quota. Read-only snapshot; the returned map is the
// caller's.
func (m *Manager) CountBySession() map[datatype.SessionID]int {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make(map[datatype.SessionID]int, len(m.byID))
	for _, sub := range m.byID {
		if sub == nil {
			continue
		}
		out[sub.sessionID]++
	}
	return out
}
