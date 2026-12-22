// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package operational

import (
	"cmp"
	"context"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/clockvar"
	"thingfabric.dev/go-fabric/internal/observe"
	"thingfabric.dev/go-fabric/secure/channel"
	"thingfabric.dev/go-fabric/secure/sessionparams"
	"thingfabric.dev/go-fabric/secure/sigma"
	"thingfabric.dev/go-fabric/store"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// Manager maintains the live set of operational (CASE) sessions and
// brokers resumption-id persistence.
//
// Concurrency: every method is safe for concurrent use. Sessions are
// keyed by Matter session-id (uint16); the manager picks fresh IDs
// from the unused space of [1, 0xFFFE] and reuses the slot when a
// session closes. ID 0 is reserved by Matter for unsecured traffic.
type Manager struct {
	store ResumptionStore

	// clock is the session table's time source (see [Manager.SetClock]);
	// unset is clock.System.
	clock clockvar.Var

	// reaperMu guards reaperStop: the cancel of the running idle reaper
	// ([Manager.StartReaper]), nil when none runs. reaperWG is the
	// reaper goroutine, waited for by [Manager.StopReaper].
	reaperMu   sync.Mutex
	reaperStop context.CancelFunc
	reaperWG   sync.WaitGroup

	// establishMu orders the establishments of CASE sessions: held from
	// before the computation under mu until the supersession hooks of that
	// establishment ran, so the hooks of one establishment all run before
	// those of the next, as matter.js emits them synchronously on one
	// thread (packages/protocol/src/session/SessionManager.ts:750-769 at
	// effbe2151, #sessionEstablished; F-b25ed960-40). Released before the
	// per-peer eviction closes anything — matter.js queues that eviction
	// (:764-768). Lock order: establishMu, then mu; never the reverse.
	establishMu sync.Mutex

	// closeObservers are the [Manager.OnSessionClose] observers, run in
	// registration order once per closed session. Guarded by its own
	// mutex, not by mu: they run outside every manager lock.
	closeObservers observe.Listeners[datatype.SessionID]

	// mu guards the session table (sessions, nextID) and the hooks below.
	mu       sync.RWMutex
	sessions map[datatype.SessionID]*Entry
	nextID   datatype.SessionID
	// placeholders are the ids [Manager.AllocateStake] staked, oldest first,
	// each with the entry it staked: at a full table the allocator takes
	// the oldest that still stakes its id from the front instead of
	// walking the table ([Manager.allocateIDLocked]). An id that left the
	// table, or holds another entry now, is skipped there and dropped by
	// [Manager.compactPlaceholdersLocked].
	placeholders []placeholderRef
	// onPaseSessionClose fires after the close observers for a session
	// established via PASE (SetOnPaseSessionClose).
	onPaseSessionClose func(sessionID datatype.SessionID)
	// onSessionSuperseded fires once per older session a newly
	// established one supersedes (SetOnSessionSuperseded).
	onSessionSuperseded func(olderID, newerID datatype.SessionID)
	// testBeforeSupersede, set by tests only, runs at every establishment
	// between the table's unlock and the supersession hooks.
	testBeforeSupersede func(newer *Entry)
	// byPeer indexes the CASE sessions installed by their peer node id, so
	// the supersession check at an establishment reads the peer's sessions
	// rather than the whole table. Entries are added at the install and
	// removed with the entry ([Manager.removeLocked], and for an occupant
	// replaced in place [Manager.installEntryLocked]); a read of a bucket
	// (livePeerBucketLocked) still filters on the table as the invariant's
	// check. Guarded by mu.
	byPeer map[datatype.NodeID][]*Entry
	// registrations counts the keyed sessions installed so far: the next
	// one's registration position ([Entry].registration). Incremented
	// under mu at the install, read without it by
	// [Manager.RegistrationCount]. Mirrors matter.js
	// packages/protocol/src/session/SessionManager.ts:1266-1284 at effbe2151
	// (RegisteredSessions.add: #positions.set(session, this.#count++)).
	registrations atomic.Uint64

	// onGracefulClose, when non-nil, fires once per session BEFORE its
	// key material is zeroised on every locally-initiated ("graceful")
	// teardown: idle reap, same-peer stale-CASE eviction, the eviction
	// of [Manager.AllocateStake], and shutdown via [Manager.CloseAllGraceful]. The wire
	// layer wires a best-effort Secure-Channel CloseSession
	// StatusReport sender here so the peer learns the session is gone
	// instead of retransmitting into a void. Mirrors matter.js
	// packages/protocol/src/protocol/ExchangeManager.ts:767
	// (`observers.on(session.gracefulClose, () =>
	// this.#sendCloseSession(session))`) — the session emits
	// gracefulClose while its keys are still live
	// (packages/protocol/src/session/NodeSession.ts:490-496, close(), both
	// at effbe2151) and the exchange layer ships the CloseSession report.
	// Deliberately NOT fired for peer-initiated closes ([Manager.Close] — the
	// peer already knows; NodeSession.ts:406 handlePeerClose marks the peer
	// lost so close() skips the gracefulClose emit) nor for the fabric
	// teardown paths (CloseFabric / CloseFabricExcept /
	// ClosePASESessions), where the close is the protocol-visible
	// consequence of a command the peer itself issued.
	onGracefulClose func(sessionID datatype.SessionID, sess *channel.Session)

	// onReannounce, when non-nil, fires once per distinct (fabric, peer)
	// pair of a teardown sweep that has no remaining live session, with
	// that pair's fabric index — the peer is fully disconnected and the
	// fabric's operational mDNS broadcast should resume so the controller
	// can rediscover + re-CASE the bridge instead of showing it
	// unresponsive. A PASE victim has no fabric and fires index 0: the
	// receiver advertises no operational service for it (matter.js
	// resumes the commissionable advertisement there instead,
	// DeviceAdvertiser.ts:152-161). Mirrors matter.js
	// packages/protocol/src/protocol/DeviceAdvertiser.ts:131-150 at
	// effbe2151 (sessions.deleted, per deleted session: skip when
	// `fabric.hasSessionForPeer(...)`, Fabric.ts:422-429, otherwise
	// `advertisementForFabric(fabric).serviceDisconnected()` for that
	// fabric only, Advertiser.ts:69-75). Not
	// fired by [Manager.CloseAllGraceful]: matter.js kicks off the
	// advertiser shutdown before removing sessions precisely to prevent
	// re-announces during teardown (packages/node/src/behavior/system/
	// network/ServerNetworkRuntime.ts:450-453 at effbe2151).
	onReannounce func(fabricIndex datatype.FabricIndex)

	// onPeerGone, when non-nil, fires once per distinct (fabric, peer)
	// pair of the same sweeps that has no remaining live session, with the
	// pair and the close's cause ([Manager.SetOnPeerGone]).
	onPeerGone func(fabricIndex datatype.FabricIndex, peerNodeID datatype.NodeID, cause PeerGoneCause)

	// evictObservers are the [Manager.OnSessionEvicted] observers, run
	// once per session this manager closes on its own initiative — the
	// per-peer cap, the full table, the idle reaper — before that
	// session's close observers.
	evictObservers observe.Listeners[eviction]

	// reapExempt, when non-nil, is asked by the idle reaper for every
	// session it found idle; true spares the session
	// ([Manager.SetReapExemption]).
	reapExempt func(sessionID datatype.SessionID) bool
}

// SetGracefulCloseNotifier registers the wire-layer callback invoked
// once per session before a graceful local teardown zeroises its keys
// — see the [Manager.onGracefulClose] field docs for the exact firing
// matrix and the matter.js provenance. Passing nil clears the hook.
// The callback runs outside the manager's lock and must be fast
// (single best-effort datagram); it MUST NOT call back into APIs that
// mutate the session table.
func (m *Manager) SetGracefulCloseNotifier(fn func(sessionID datatype.SessionID, sess *channel.Session)) {
	m.mu.Lock()
	m.onGracefulClose = fn
	m.mu.Unlock()
}

// SetReannounceTrigger registers the callback fired, with the fabric
// index, after a teardown sweep leaves a (fabric, peer) pair with zero
// live sessions — see the [Manager.onReannounce] field docs. Passing
// nil clears the hook. The callback runs outside the manager's lock;
// implementations should be non-blocking (fire-and-forget into the
// mDNS layer).
func (m *Manager) SetReannounceTrigger(fn func(fabricIndex datatype.FabricIndex)) {
	m.mu.Lock()
	m.onReannounce = fn
	m.mu.Unlock()
}

// PeerGoneCause is why a close sweep left a (fabric, peer) pair without a
// live session ([Manager.SetOnPeerGone]).
type PeerGoneCause uint8

const (
	// PeerGoneClosed is every close that is not proven peer loss: the
	// peer's CloseSession and a closed TCP connection ([Manager.Close]),
	// the idle reaper and the eviction of [Manager.AllocateStake]. The
	// peer may well be reachable.
	PeerGoneClosed PeerGoneCause = iota
	// PeerGoneLost is the peer-loss sweep ([Manager.ClosePeerLostBefore]
	// and its time forms): an exchange this node opened went unanswered.
	PeerGoneLost
)

// String names the cause for logs.
func (c PeerGoneCause) String() string {
	switch c {
	case PeerGoneClosed:
		return "closed"
	case PeerGoneLost:
		return "lost"
	default:
		return fmt.Sprintf("PeerGoneCause(%d)", uint8(c))
	}
}

// SetOnPeerGone registers the callback fired once per distinct (fabric,
// peer) pair a close sweep leaves without a live session — the pairs the
// re-announce trigger computes ([Manager.SetReannounceTrigger]), with the
// peer's node id and the sweep's cause. Only the peer-loss sweep reports
// [PeerGoneLost]; every other sweep that computes the pairs reports
// [PeerGoneClosed]. A fabric's removal, [Manager.CloseAllGraceful] and the
// per-peer cap's eviction of a peer's oldest session fire nothing; a
// session superseded by a newer one leaves the newer, so its pair is not
// gone; a session without a fabric or a peer node id (PASE) is never
// reported. The node
// ends a camera's WebRTC sessions of a lost peer on it (#590 item 2,
// owner decisions 611, 612). The callback runs outside the manager's
// lock and may call back into the manager; passing nil clears it.
func (m *Manager) SetOnPeerGone(fn func(fabricIndex datatype.FabricIndex, peerNodeID datatype.NodeID, cause PeerGoneCause)) {
	m.mu.Lock()
	m.onPeerGone = fn
	m.mu.Unlock()
}

// EvictionCause is why the manager closed a session on its own initiative
// ([Manager.OnSessionEvicted]).
type EvictionCause uint8

const (
	// EvictedPerPeer is the per-peer cap: a peer established more than
	// [MaxSessionsPerPeer] sessions and its least recently active one is
	// force-closed without CloseSession (matter.js
	// packages/protocol/src/session/SessionManager.ts:779-808 at
	// effbe2151, "Closing least recently used session").
	EvictedPerPeer EvictionCause = iota
	// EvictedTableFull is the full session table: [Manager.AllocateStake]
	// took the id of the least recently used session.
	EvictedTableFull
	// EvictedIdle is the idle reaper ([Manager.StartReaper]).
	EvictedIdle
)

// String names the cause for logs and reports.
func (c EvictionCause) String() string {
	switch c {
	case EvictedPerPeer:
		return "evicted-per-peer"
	case EvictedTableFull:
		return "evicted-table-full"
	case EvictedIdle:
		return "idle"
	default:
		return fmt.Sprintf("EvictionCause(%d)", uint8(c))
	}
}

// eviction is one [Manager.OnSessionEvicted] emission.
type eviction struct {
	id    datatype.SessionID
	cause EvictionCause
}

// OnSessionEvicted registers fn, called once per session the manager
// closes on its own initiative, with the cause: the per-peer cap
// ([EvictedPerPeer]), the full table ([EvictedTableFull]) and the idle
// reaper ([EvictedIdle]); it returns the function that removes it.
// Observers run in registration order, after the session left the table
// and before its [Manager.OnSessionClose] observers, so an observer that
// records why a session closed has the cause before the close. Every
// other close — the peer's CloseSession, a fabric's removal, a NOC
// rotation, the peer-loss sweep, the shutdown — calls nothing here. They
// run outside the manager's lock and must not block; one that panics is
// logged and contained, and the observers after it still run. A nil fn
// registers nothing; calling stop more than once is safe. The node's
// reachability recorder is one user
// (notes/reads/2026-12-14-fact-reachability-report.md §1.3, "Eviction").
func (m *Manager) OnSessionEvicted(fn func(sessionID datatype.SessionID, cause EvictionCause)) (stop func()) {
	if fn == nil {
		return func() {}
	}
	return m.evictObservers.Add(func(e eviction) { fn(e.id, e.cause) })
}

// fireEvicted hands the eviction observers each established entry with
// cause. Caller holds no manager lock.
func (m *Manager) fireEvicted(entries []*Entry, cause EvictionCause) {
	for _, e := range entries {
		if e == nil || e.session == nil {
			continue
		}
		m.evictObservers.Emit(nil, "operational.session_evicted.observer_panic", "session_evicted", eviction{id: e.sessionID, cause: cause})
	}
}

// SetReapExemption registers the callback the idle reaper
// ([Manager.StartReaper]) asks before it closes a session it found idle:
// true spares the session for this sweep. The bridge wires it to its
// subscription manager, so a session that carries a live subscription is
// never reaped for idleness — the subscriber's MinIntervalFloor can hold
// its reports, and with them the session's only traffic, beyond
// [SessionIdleTimeout] (review II, R2-P2-sess-02, owner decision 43).
// matter.js has no idle reaper (BD-Matter-IdleSessionReaper). The
// callback runs outside the manager's lock; passing nil clears it.
func (m *Manager) SetReapExemption(fn func(sessionID datatype.SessionID) bool) {
	m.mu.Lock()
	m.reapExempt = fn
	m.mu.Unlock()
}

// notifyGracefulClose dispatches the graceful-close hook for every
// live entry in entries. Caller MUST hold no manager locks and MUST
// invoke this BEFORE closeStaleEntries — the hook encrypts the
// CloseSession StatusReport under the session's still-live keys, the
// same ordering matter.js guarantees by emitting gracefulClose from
// NodeSession.ts:490-496 (close(), at effbe2151) before the key state is
// dropped.
//
// A non-zero deadline bounds the sweep: once passed, the remaining
// notifications are skipped so a shutdown never blocks on a slow or
// wedged wire path.
func (m *Manager) notifyGracefulClose(entries []*Entry, deadline time.Time) {
	m.mu.RLock()
	hook := m.onGracefulClose
	m.mu.RUnlock()
	if hook == nil {
		return
	}
	for _, e := range entries {
		if e == nil || e.session == nil {
			continue
		}
		if !deadline.IsZero() && m.clk().Now().After(deadline) {
			return
		}
		hook(e.sessionID, e.session)
	}
}

// hasSessionForPeer reports whether any live established session matches
// the (fabricIndex, peerNodeID) pair. Mirrors the guard matter.js applies
// before resuming operational broadcast on session deletion
// (DeviceAdvertiser.ts:138 `fabric.hasSessionForPeer(...)`), which skips a
// session still establishing (packages/protocol/src/fabric/Fabric.ts:422-429
// at effbe2151).
func (m *Manager) hasSessionForPeer(fabricIndex datatype.FabricIndex, peerNodeID datatype.NodeID) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, e := range m.sessions {
		if e == nil || e.session == nil || e.establishing {
			continue
		}
		if e.FabricIndex() == fabricIndex && e.session.PeerNodeID() == peerNodeID {
			return true
		}
	}
	return false
}

// fireReannounceIfPeerGone fires the reannounce trigger once per
// distinct (fabric, peer) pair among the victims that has no remaining
// live session, passing the pair's fabric index (0 for a PASE victim,
// which has no fabric). Called after the victims are removed from the
// table, so a same-peer replacement session installed by a CASE
// re-establishment naturally suppresses the trigger. Mirrors
// matter.js packages/protocol/src/protocol/DeviceAdvertiser.ts:131-150
// at effbe2151, which runs the check per session deleted from the
// established set (`sessions.sessions.deleted`, :132): a victim that was
// still establishing never joined it and triggers nothing.
//
// The same pairs, without a PASE one, go to the peer-gone hook
// ([Manager.SetOnPeerGone]) with cause, after the re-announce.
func (m *Manager) fireReannounceIfPeerGone(victims []*Entry, cause PeerGoneCause) {
	m.mu.RLock()
	hook := m.onReannounce
	gone := m.onPeerGone
	established := make([]*Entry, 0, len(victims))
	for _, e := range victims {
		if e != nil && e.session != nil && !e.establishing {
			established = append(established, e)
		}
	}
	m.mu.RUnlock()
	if hook == nil && gone == nil {
		return
	}
	type fabricPeer struct {
		fabricIndex datatype.FabricIndex
		peerNodeID  datatype.NodeID
	}
	var left []fabricPeer
	for _, e := range established {
		p := fabricPeer{e.FabricIndex(), e.session.PeerNodeID()}
		if slices.Contains(left, p) {
			continue
		}
		if !m.hasSessionForPeer(p.fabricIndex, p.peerNodeID) {
			left = append(left, p)
		}
	}
	for _, p := range left {
		if hook != nil {
			hook(p.fabricIndex)
		}
	}
	if gone == nil {
		return
	}
	for _, p := range left {
		if p.fabricIndex != 0 && p.peerNodeID != 0 {
			gone(p.fabricIndex, p.peerNodeID, cause)
		}
	}
}

// OnSessionClose registers fn as an observer of every closed session and
// returns the function that removes it. fn runs once per session after its
// slot is removed from the manager, whatever closed it: an inbound
// CloseSession ([Manager.Close]), a fabric's removal, a NOC rotation, the
// idle reaper, a per-peer or table-full eviction, the shutdown
// ([Manager.CloseAllGraceful]). The subscription manager observes it to
// end a session's subscriptions with the session, and the bridge to drop
// its route and per-session state (the bridge's AttachSessionRegistry
// registers it).
//
// Every observer sees every close, in the order the observers were
// registered; for a session established via PASE they all run before the
// [Manager.SetOnPaseSessionClose] hook. They run outside the manager's
// session-table lock, so an observer may call back into the manager —
// with one exception: when an established install replaces a live
// session that still holds its id (an install without a stake, which only
// internal/sessionseam.OpenAt makes), the occupant's observers run inside
// the establishment order (establishMu), before the new session's
// supersession, so an observer of that close must not establish a CASE
// session on this manager (OpenFromSigmaAsInitiator, CompleteEstablishment). An
// observer that panics is logged and contained: the session is already
// closed, and the observers after it, and the closes after it, still run.
// A nil fn
// registers nothing; calling stop more than once is safe.
func (m *Manager) OnSessionClose(fn func(sessionID datatype.SessionID)) (stop func()) {
	return m.closeObservers.Add(fn)
}

// SetOnPaseSessionClose installs a hook that fires once per closed
// session that was established via PASE — after the [Manager.OnSessionClose]
// observers, with the same session id — whatever closed it: the peer's
// CloseSession, the fail-safe expiry and CommissioningComplete
// ([Manager.ClosePASESessions]), a revoked window, an eviction. A session
// adopted onto a fabric by [Manager.AdoptFabricIndex] stays a PASE
// session here. The node resumes its commissionable advertisement on it,
// as matter.js's DeviceAdvertiser does on `sessions.deleted` for a
// session with `isPase` (packages/protocol/src/protocol/DeviceAdvertiser.ts:131-162
// at effbe2151). Passing nil clears any prior hook; the callback fires
// outside the manager's lock.
func (m *Manager) SetOnPaseSessionClose(fn func(sessionID datatype.SessionID)) {
	m.mu.Lock()
	m.onPaseSessionClose = fn
	m.mu.Unlock()
}

// SetOnSessionSuperseded registers a callback invoked once per older
// session a newly established CASE session supersedes, with the older and
// the newer session's ids, outside the manager's lock. It fires when the
// newer session is established — at its install for one installed
// established, at the end of its handshake for a responder session
// installed establishing — and before the sessions that establishment
// evicts from the per-peer cap are closed, so a subscription moved by the
// callback has left a session before the eviction closes it. Supersession
// closes nothing: the older session stays open until it is evicted, its
// peer is lost or it is closed.
//
// A newer session supersedes an older one when both are CASE sessions on
// the same fabric with the same peer node id and the same set of CASE
// Authenticated Tags (order and repetition free), whoever initiated
// either; an older session still establishing, or no longer in the table
// (closed), is not superseded. Older sessions are reported in the order
// they were created.
//
// The hooks of one establishment all run before those of the next
// ([Manager.establishMu]), as matter.js emits them synchronously on one
// thread: a subscription moved off a session another establishment just
// evicted is not left behind on a superseded one (F-b25ed960-40). The hook
// therefore must not open or complete a session on this Manager, and a
// caller must not establish one while holding a lock the hook takes; a
// hook that blocks holds up every establishment of the Manager.
//
// Mirrors matter.js packages/protocol/src/session/SessionManager.ts:750-769
// at effbe2151 (#sessionEstablished: supersession first and synchronous,
// then the per-peer eviction) and :1233-1250 (supersedes, hasEqualCats),
// chip src/transport/SecureSessionTable.h:100-120 at 043d5633
// (NewerSessionAvailable). Passing nil clears any prior hook.
func (m *Manager) SetOnSessionSuperseded(fn func(olderID, newerID datatype.SessionID)) {
	m.mu.Lock()
	m.onSessionSuperseded = fn
	m.mu.Unlock()
}

// supersededByLocked returns the established sessions newer supersedes,
// oldest first. Caller MUST hold m.mu for writing and MUST call it only once newer, a
// CASE session, is installed and established. Mirrors matter.js
// packages/protocol/src/session/SessionManager.ts:757-763 at effbe2151
// (the loop over the established sessions) and :1242-1250 (supersedes).
// Unlike matter.js the PASE check covers older too: this table does not
// guarantee a PASE session's unspecified peer node id, which matter.js
// relies on for older (:1239-1241).
func (m *Manager) supersededByLocked(newer *Entry) []*Entry {
	subject, ok := newer.caseSubject()
	if !ok {
		return nil
	}
	bucket := m.livePeerBucketLocked(subject.PeerNodeID)
	var older []*Entry
	for _, e := range bucket {
		if e == newer || e.establishing || e.isPase {
			continue
		}
		former, ok := e.caseSubject()
		if !ok || former.FabricIndex != subject.FabricIndex || former.PeerNodeID != subject.PeerNodeID || !equalCATSets(subject.PeerCATs, former.PeerCATs) {
			continue
		}
		older = append(older, e)
	}
	sort.Slice(older, func(i, j int) bool {
		a, b := older[i], older[j]
		if a.createdAtMono != b.createdAtMono {
			return a.createdAtMono < b.createdAtMono
		}
		return a.sessionID < b.sessionID
	})
	return older
}

// indexPeerLocked adds e, a CASE session just installed or a held one just
// established ([Manager.EstablishHeld]), to the peer index. Caller holds
// m.mu.
func (m *Manager) indexPeerLocked(e *Entry) {
	if m.byPeer == nil {
		m.byPeer = map[datatype.NodeID][]*Entry{}
	}
	subject, ok := e.caseSubject()
	if !ok {
		return
	}
	m.byPeer[subject.PeerNodeID] = append(m.byPeer[subject.PeerNodeID], e)
}

// livePeerBucketLocked returns the indexed sessions of peerNodeID that
// still hold their id, pruning the others. Caller holds m.mu for writing.
func (m *Manager) livePeerBucketLocked(peerNodeID datatype.NodeID) []*Entry {
	bucket := m.byPeer[peerNodeID]
	live := bucket[:0]
	for _, e := range bucket {
		if m.sessions[e.sessionID] == e {
			live = append(live, e)
		}
	}
	clear(bucket[len(live):])
	if len(live) == 0 {
		delete(m.byPeer, peerNodeID)
		return nil
	}
	m.byPeer[peerNodeID] = live
	return live
}

// unindexPeerLocked removes e, a session leaving the table, from the peer
// index: by identity, freeing its slot, and the peer's bucket with its
// last session. A placeholder (no session) was never indexed. Caller holds
// m.mu for writing.
func (m *Manager) unindexPeerLocked(e *Entry) {
	if e == nil {
		return
	}
	subject, ok := e.caseSubject()
	if !ok {
		return
	}
	peer := subject.PeerNodeID
	bucket := m.byPeer[peer]
	i := slices.Index(bucket, e)
	if i < 0 {
		return
	}
	bucket = slices.Delete(bucket, i, i+1)
	if len(bucket) == 0 {
		delete(m.byPeer, peer)
		return
	}
	m.byPeer[peer] = bucket
}

// removeLocked takes e, the entry under id, out of the table and out of
// the peer index in one step, so no removal leaves the index behind
// (F-b25ed960-41). A keyed session leaves at once, as matter.js drops a
// closed session from its sets at the end of its close
// (packages/protocol/src/session/NodeSession.ts:485-504 at effbe2151,
// registeredSessions.delete :503; SessionManager.ts:333-335). A
// placeholder's removal ([Manager.ReleaseStake], the reaper's and the
// allocator's) may delete the id directly: it was never indexed. Caller
// holds m.mu for writing.
func (m *Manager) removeLocked(id datatype.SessionID, e *Entry) {
	delete(m.sessions, id)
	m.unindexPeerLocked(e)
}

// equalCATSets reports whether a and b hold the same tags as sets.
// Mirrors matter.js packages/protocol/src/session/SessionManager.ts:1246-1250
// at effbe2151 (hasEqualCats).
func equalCATSets(a, b []uint32) bool {
	for _, x := range a {
		if !slices.Contains(b, x) {
			return false
		}
	}
	for _, x := range b {
		if !slices.Contains(a, x) {
			return false
		}
	}
	return true
}

// fireOnSessionSuperseded dispatches the supersession hook for every
// entry of older, superseded by newer. Caller MUST hold no manager locks.
func (m *Manager) fireOnSessionSuperseded(older []*Entry, newer *Entry) {
	if len(older) == 0 {
		return
	}
	m.mu.RLock()
	hook := m.onSessionSuperseded
	m.mu.RUnlock()
	if hook == nil {
		return
	}
	for _, e := range older {
		hook(e.sessionID, newer.sessionID)
	}
}

// fireOnSessionClose dispatches the close observers for every entry in
// entries, in order: for each entry every [Manager.OnSessionClose]
// observer in registration order, then the PASE close hook for a PASE
// session. Caller MUST hold no manager locks. A panic in one observer or
// in the PASE hook is contained ([observe.Contain]), so it neither stops
// the observers after it nor the entries after it. nil entries are
// skipped.
func (m *Manager) fireOnSessionClose(entries []*Entry) {
	m.mu.RLock()
	paseHook := m.onPaseSessionClose
	m.mu.RUnlock()
	for _, e := range entries {
		if e == nil {
			continue
		}
		m.closeObservers.Emit(nil, "operational.session_close.observer_panic", "session_closed", e.sessionID)
		if paseHook != nil && e.IsPASE() {
			id := e.sessionID
			observe.Contain(nil, "operational.session_close.observer_panic", "pase_session_closed", func() { paseHook(id) })
		}
	}
}

// ResumptionStore is the subset of [store.Store] the manager
// consumes. Defined as an interface so tests pass an in-memory fake.
type ResumptionStore interface {
	UpsertResumption(ctx context.Context, rec store.ResumptionRecord) error
	GetResumptionByID(ctx context.Context, resumptionID []byte) (store.ResumptionRecord, error)
	GetResumptionByPeer(ctx context.Context, fabricIndex datatype.FabricIndex, peerNodeID datatype.NodeID) (store.ResumptionRecord, error)
	RemoveResumption(ctx context.Context, fabricIndex datatype.FabricIndex, peerNodeID datatype.NodeID) error
}

// SessionIdleTimeout is the inactivity after which the idle reaper
// ([Manager.StartReaper]) closes an operational session. The reaper is
// this module's own: matter.js has no idle reaper
// (BD-Matter-IdleSessionReaper, notes/parity/by_design.md). It is not
// matter.js's idleInterval, which is the MRP retry interval towards an
// idle peer (packages/protocol/src/session/SessionIntervals.ts:12-18 at
// effbe2151). Five minutes sits above the subscription heartbeat cap
// (maxSendInterval, im/subscription/subscription.go), so a subscribed
// session stays active.
const SessionIdleTimeout = 5 * time.Minute

// PlaceholderIDTTL is how long a session id staked by
// [Manager.AllocateStake] survives without the handshake that reserved it
// reaching its install ([Manager.OpenEstablishing] or a sibling). Past it the reaper hands the
// slot back.
//
// matter.js has no equivalent because it stakes nothing:
// `getNextAvailableSessionId`
// (packages/protocol/src/session/SessionManager.ts:627-645 at effbe2151)
// returns the next id no session holds and moves its cursor on
// (#takeSessionId, :648-652); a handshake takes its id before its
// session exists (the CASE responder for Sigma2, case/CaseServer.ts:274,
// the session created at :324) and nothing records the id until then.
// Our CASE responder stakes the id it announces in Sigma2, so an aborted
// handshake leaves an id behind and something has to reclaim it —
// otherwise a peer that opens exchanges and never answers Sigma2 walks
// the daemon through all 65534 slots and every later CASE handshake,
// legitimate ones included, is refused until a restart.
//
// The value must outlive every window in which the staked id can still
// be claimed, because reclaiming one early would hand a live handshake
// an id another session already owns. Both stakes live in a per-exchange
// handshake adapter: the CASE responder's, and the PASE responder's,
// which node stakes when it builds the exchange's adapter
// (buildPaseAdapter / buildPaseAdapterFromContext in node/security.go),
// not when a commissioning window opens. Past the adapter TTL
// (handshakeAdapterTTL, 60 s) the handshake can never complete, so the
// 20 minutes leave a wide margin (review II, R2-P7-sec-05).
const PlaceholderIDTTL = 20 * time.Minute

// SessionIDSpace is the number of session ids the allocator can hand
// out: [1, 0xFFFE]. Id 0 is reserved by Matter for unsecured traffic and
// the allocator never issues 0xFFFF.
const SessionIDSpace = 0xFFFE

// Entry pairs a [channel.Session] with its operational metadata.
type Entry struct {
	// sessionID is the local 16-bit session identifier carried in
	// every encrypted Message Header. Written before the entry is
	// published, never rewritten; read via [Entry.SessionID].
	sessionID datatype.SessionID
	// fabricIndex is the fabric this session belongs to. The bridge
	// uses it to scope Read / Write / Invoke against fabric-scoped
	// attributes (e.g. ACL). Guarded by mu — [Manager.AdoptFabricIndex]
	// rewrites it after the entry has already been handed out to
	// callers (e.g. a fabric-resolver closure captured via
	// [Manager.Get]), so an unguarded field would race against that
	// rewrite. Read via [Entry.FabricIndex].
	fabricIndex datatype.FabricIndex
	// session encrypts/decrypts messages for this peer. Written before
	// the entry is published, never rewritten; read via [Entry.Session].
	session *channel.Session
	// attestationChallenge is the 16-byte HKDF-derived challenge
	// chip-tool's commissioning flow signs over together with the
	// AttestationElements (Matter §11.18.4.7) and NOCSRElements
	// (§11.18.4.8). For PASE it's the third 16-byte slice of the
	// HKDF-SHA256(IKM=Ke, info="SessionKeys") output; for CASE it
	// comes from the Sigma key schedule. Written before the entry is
	// published, never rewritten; read as a copy via
	// [Entry.AttestationChallenge].
	attestationChallenge []byte
	// allocatedAtMono is the clock's monotonic reading
	// ([clock.MonotonicOf]) when [Manager.AllocateStake] staked this entry
	// as a placeholder for an in-flight handshake; meaningless for an entry
	// opened with a session. Guarded by the manager's mu (not the entry's)
	// — written once at allocation and read by the reaper, which holds that
	// lock.
	allocatedAtMono time.Duration
	// lastActivity is updated on every inbound Decrypt and outbound
	// Encrypt call so the reaper can evict long-idle entries.
	// Mirrors chip src/transport/SecureSession.h:240-248 MarkActive /
	// MarkActiveRx.
	lastActivity time.Time
	// lastPeerActivity is set when the session is created and then
	// updated only on inbound decrypts — the peer-active determination
	// for MRP interval selection needs the time the PEER last sent, not
	// our own transmissions. Mirrors chip GetLastPeerActivityTime and
	// matter.js NodeSession.ts:130 at effbe2151.
	lastPeerActivity time.Time
	// peerIdleIntervalMs / peerActiveIntervalMs / peerActiveThresholdMs
	// carry the peer's advertised MRP session parameters (Sigma1 /
	// PBKDFParamRequest tag 5). Zero means "not advertised" — readers
	// fall back to the spec defaults (matter.js SessionIntervals.ts:45-49).
	// These and the two transport fields below are written by
	// [Entry.setPeerParameters] before the entry is published and never
	// rewritten.
	peerIdleIntervalMs    uint32
	peerActiveIntervalMs  uint32
	peerActiveThresholdMs uint32
	// knownIdleIntervalMs / knownActiveIntervalMs /
	// knownActiveThresholdMs: what the initiator knew of the peer's MRP
	// intervals before the peer answered — on a resumption the resumption
	// record's parameters ([Manager.OpenFromSigmaAsInitiator] known). A
	// field the peer did not state in its handshake falls back to these
	// before the spec default ([Entry.PeerMRPSchedule]); the advertised
	// fields above stay what the peer stated. Written by
	// [Entry.setKnownParameters] before the entry is published and never
	// rewritten.
	knownIdleIntervalMs    uint32
	knownActiveIntervalMs  uint32
	knownActiveThresholdMs uint32
	// peerTransports / peerMaxTCPMessageSize: the peer's effective
	// SupportedTransports bitmap and TCP message bound (0 = not stated).
	peerTransports        uint16
	peerMaxTCPMessageSize uint32
	// isPase marks a session established via the PASE handshake. The
	// marker survives [Manager.AdoptFabricIndex] (the session stays a
	// PASE session even after AddNOC rewrites its FabricIndex) so
	// [Manager.ClosePASESessions] can honour Matter §11.10.7.6 step 4.
	// Mirrors matter.js SessionManager.ts:660-664 (at effbe2151) getPaseSession, which
	// identifies the PASE session by type, not by fabric.
	isPase bool
	// isInitiator marks a session this node opened as the CASE
	// initiator. Such sessions never claim a slot of the peer's
	// per-peer budget (matter.js SessionManager.ts:650-652: "ones we
	// initiated are ours to manage").
	isInitiator bool
	// establishing marks a CASE responder session whose handshake has not
	// completed: a new session until its Success StatusReport went out for
	// the first time, a resumed one until the initiator's Success arrived
	// ([Manager.CompleteEstablishment]). It receives and routes messages —
	// the table's lookups, closes, peer loss and teardown see it — but the
	// pickers ([Manager.NewestSessionForPeer], [Manager.SessionIDsForPeer]),
	// the session listing ([Manager.Sessions]), the peer-presence check
	// behind the reannounce and the per-peer cap do not. Mirrors matter.js
	// packages/protocol/src/session/NodeSession.ts:209-231 at effbe2151 (the
	// isEstablishing table). Guarded by the manager's mu, written only
	// while the entry holds its id.
	establishing bool
	// registration is the session's registration position: the value of
	// [Manager.RegistrationCount] when it entered the table with its keys
	// ([Manager.registerLocked]), an establishing CASE responder session
	// included. Written once under the manager's mu before the entry is
	// visible, never rewritten, and kept after the session left the table.
	// 0 and meaningless for a placeholder, which no sweep visits. Mirrors
	// matter.js packages/protocol/src/session/SessionManager.ts:1258 at
	// effbe2151 (#positions, a WeakMap nothing deletes from).
	registration uint64
	// createdAt is when the session was installed with its keys
	// ([Entry.CreatedAt]).
	createdAt time.Time
	// held marks an id kept for a session another table of the node owns
	// ([Manager.HoldStake]); nil for a stake and for a session of this
	// manager. Guarded by the manager's mu.
	held *heldEntry
	// lastActivityMono, lastPeerActivityMono and createdAtMono are the
	// same stamps on the clock's monotonic reading (clock.MonotonicOf): the
	// readings every interval is judged on — the peer-active threshold,
	// the per-peer LRU eviction — so a wall-clock step neither ages nor
	// rejuvenates a session. The wall times above are what the stamps
	// read as, for [SessionInfo]. matter.js keeps its timestamps on
	// Time.nowUs, the monotonic reading (Session.ts:142-152 at effbe2151),
	// and exposes them through the wall-clock offset (:155-163).
	lastActivityMono, lastPeerActivityMono, createdAtMono time.Duration
	// clock is the manager's clock when the entry opened; nil (an entry
	// built outside a manager) is clock.System.
	clock clock.Clock
	// mu guards the mutable fields above for concurrent Rx/Tx updates.
	mu sync.Mutex
}

// MarkActiveRx updates the entry's activity timestamp after a
// successful inbound message decryption.
func (e *Entry) MarkActiveRx() {
	now, mono := clock.Or(e.clock).Now(), clock.MonotonicOf(e.clock)
	e.mu.Lock()
	e.lastActivity, e.lastActivityMono = now, mono
	e.lastPeerActivity, e.lastPeerActivityMono = now, mono
	e.mu.Unlock()
}

// SessionID returns the local 16-bit session identifier carried in every
// encrypted Message Header. It is fixed when the session opens.
func (e *Entry) SessionID() datatype.SessionID { return e.sessionID }

// Session returns the [channel.Session] that encrypts and decrypts this
// peer's messages; nil for an entry that holds only a staked id. The
// pointer is fixed when the session opens.
func (e *Entry) Session() *channel.Session { return e.session }

// AttestationChallenge returns a copy of the session's 16-byte attestation
// challenge (see the field's comment for its derivation); nil when the
// entry carries none. A copy, so no caller can rewrite the challenge a
// later attestation or CSR request is signed over.
func (e *Entry) AttestationChallenge() []byte {
	if len(e.attestationChallenge) == 0 {
		return nil
	}
	return append([]byte(nil), e.attestationChallenge...)
}

// setPeerParameters stores what the peer stated in its handshake's
// SessionParameters, before the entry is published in the table: the MRP
// intervals (milliseconds; 0 = not advertised, readers fall back to the
// spec default for that field) and the transports — the SupportedTransports
// bitmap and MaxTCPMessageSize, passed through the Matter 1.5 gate
// ([sessionparams.Parameters.EffectiveTransports]). A TCP sender bounds
// its messages to the peer's size, as matter.js keeps
// `maxTcpMessageSize` on the Session (Session.ts:87, :119 at effbe2151).
// A nil p records nothing: the peer stated no parameters.
func (e *Entry) setPeerParameters(p *sessionparams.Parameters) {
	if p == nil {
		return
	}
	e.peerIdleIntervalMs = p.SessionIdleInterval
	e.peerActiveIntervalMs = p.SessionActiveInterval
	e.peerActiveThresholdMs = uint32(p.SessionActiveThreshold)
	e.peerTransports = p.EffectiveTransports()
	e.peerMaxTCPMessageSize = p.EffectiveMaxTCPMessageSize()
}

// setKnownParameters stores the MRP intervals the initiator knew of the
// peer before its answer (0 = not known); a nil p records nothing. Like
// [Entry.setPeerParameters], it runs before the entry is published.
func (e *Entry) setKnownParameters(p *sessionparams.Parameters) {
	if p == nil {
		return
	}
	e.knownIdleIntervalMs = p.SessionIdleInterval
	e.knownActiveIntervalMs = p.SessionActiveInterval
	e.knownActiveThresholdMs = uint32(p.SessionActiveThreshold)
}

// PeerMRPIntervals returns what the peer advertised in its handshake's
// SessionParameters (milliseconds; 0 = not advertised) — the device's
// record of the controller's intervals, the counterpart of
// client/exchange.Session.ReportedParameters on the initiator (matter.js
// NodeSession.ts:146, :193 reportedParameters, ReportedSessionParametersTest.ts).
//
// No lock: the fields are written before the entry is published and never
// rewritten (see the field comment), as [Entry.SessionID] reads its own.
func (e *Entry) PeerMRPIntervals() (idleMs, activeMs, activeThresholdMs uint32) {
	return e.peerIdleIntervalMs, e.peerActiveIntervalMs, e.peerActiveThresholdMs
}

// PeerTransportParameters returns the bitmap and the TCP message bound
// the peer stated in its SessionParameters at session open; zero when it
// stated none. No lock, for the reason [Entry.PeerMRPIntervals] gives.
func (e *Entry) PeerTransportParameters() (transports uint16, maxTCPMessageSize uint32) {
	return e.peerTransports, e.peerMaxTCPMessageSize
}

// RetransmitBaseInterval returns the MRP base interval for the next
// (re)transmission to this peer: the peer's active interval when it
// sent a message within its active threshold, its idle interval
// otherwise. Fields the peer never advertised fall back to the spec
// defaults. Mirrors the selection of matter.js MRP.ts:162-190
// retransmissionIntervalOf at effbe2151 (:181 "baseInterval = (isPeerActive
// ? activeInterval : idleInterval) + additionalDelay", re-evaluated per
// transmission; the additionalDelay term is the caller's, see the tracker's
// margin in bridge/outbound_reliable.go) and chip GetMRPBaseTimeout.
func (e *Entry) RetransmitBaseInterval(_ time.Time) time.Duration {
	idle, active, _, peerActive := e.PeerMRPSchedule()
	if peerActive {
		return active
	}
	return idle
}

// PeerMRPSchedule returns the peer's MRP schedule as a sender judges it
// now: its idle and active intervals and its active threshold, each the
// spec default where the peer advertised none, and whether the peer is
// active — it sent a message within its active threshold. A field the
// peer did not advertise is the one the initiator knew before the peer's
// answer, when it knew one ([Manager.OpenFromSigmaAsInitiator] known: the
// resumption record's), and the spec default otherwise — the overlay
// client/handshake/case.go builds for the client's session.
// [Entry.RetransmitBaseInterval] picks one interval of it; a bound on a
// wait for the peer's answer sums the whole schedule (review II,
// F-db021da0-13).
func (e *Entry) PeerMRPSchedule() (idle, active, threshold time.Duration, peerActive bool) {
	// The peer-active decision is an interval, judged on the clock's
	// monotonic reading so a wall-clock step cannot flip it (matter.js
	// Session.ts:149-151 on Time.nowUs).
	e.mu.Lock()
	lastPeer, lastPeerMono := e.lastPeerActivity, e.lastPeerActivityMono
	idleMs := cmp.Or(e.peerIdleIntervalMs, e.knownIdleIntervalMs)
	activeMs := cmp.Or(e.peerActiveIntervalMs, e.knownActiveIntervalMs)
	thresholdMs := cmp.Or(e.peerActiveThresholdMs, e.knownActiveThresholdMs)
	e.mu.Unlock()
	nowMono := clock.MonotonicOf(e.clock)

	idle = mrp.SessionIdleIntervalDefault
	if idleMs != 0 {
		idle = time.Duration(idleMs) * time.Millisecond
	}
	active = mrp.SessionActiveIntervalDefault
	if activeMs != 0 {
		active = time.Duration(activeMs) * time.Millisecond
	}
	threshold = mrp.SessionActiveThresholdDefault
	if thresholdMs != 0 {
		threshold = time.Duration(thresholdMs) * time.Millisecond
	}
	return idle, active, threshold, !lastPeer.IsZero() && nowMono-lastPeerMono < threshold
}

// MarkActiveTx updates the entry's activity timestamp after a
// successful outbound message encryption.
func (e *Entry) MarkActiveTx() {
	now, mono := clock.Or(e.clock).Now(), clock.MonotonicOf(e.clock)
	e.mu.Lock()
	e.lastActivity, e.lastActivityMono = now, mono
	e.mu.Unlock()
}

// lastActivityMonotonic is the monotonic reading of the last traffic, 0
// for an entry that never carried any.
func (e *Entry) lastActivityMonotonic() (time.Duration, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.lastActivityMono, !e.lastActivity.IsZero()
}

// LastActivity returns the last time this session exchanged a message.
// Returns the zero time for entries that have never been used (e.g.
// pre-allocated placeholders).
func (e *Entry) LastActivity() time.Time {
	e.mu.Lock()
	t := e.lastActivity
	e.mu.Unlock()
	return t
}

// LastPeerActivity returns when the peer last sent on this session, as
// the wall clock reads it now: set when the session opened, moved by every
// inbound decrypt ([Entry.MarkActiveRx]) and never by this node's own
// sends. The zero time for an entry that never carried a peer.
func (e *Entry) LastPeerActivity() time.Time {
	e.mu.Lock()
	defer e.mu.Unlock()
	return wallAsNow(e.clock, e.lastPeerActivity, e.lastPeerActivityMono)
}

// LastPeerActivityMonotonic is [Entry.LastPeerActivity] on the clock's
// monotonic reading ([clock.MonotonicOf]) — the reading
// [Manager.NewestSessionForPeer] orders by, which a wall-clock step does
// not move; false for an entry that never carried a peer.
func (e *Entry) LastPeerActivityMonotonic() (time.Duration, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.lastPeerActivityMono, !e.lastPeerActivity.IsZero()
}

// CreatedAt returns when the session was installed with its keys; the
// zero time for a pre-allocated placeholder.
func (e *Entry) CreatedAt() time.Time {
	e.mu.Lock()
	t := e.createdAt
	e.mu.Unlock()
	return t
}

// CreatedAtMonotonic is the clock's monotonic reading ([clock.MonotonicOf])
// when the session was installed with its keys; 0 for a placeholder.
func (e *Entry) CreatedAtMonotonic() time.Duration {
	e.mu.Lock()
	t := e.createdAtMono
	e.mu.Unlock()
	return t
}

// FabricIndex returns the fabric this session currently belongs to.
// Safe to call concurrently with [Manager.AdoptFabricIndex] — callers
// that resolve a fabric off an [Entry] captured earlier (e.g. via
// [Manager.Get]) MUST go through this accessor rather than reading a
// struct field, since AdoptFabricIndex can rewrite the value after the
// Entry pointer has already been handed out.
func (e *Entry) FabricIndex() datatype.FabricIndex {
	e.mu.Lock()
	v := e.fabricIndex
	e.mu.Unlock()
	return v
}

// IsPASE reports whether this session was established via the PASE
// handshake. The marker is independent of [Entry.FabricIndex]: after
// AddNOC, [Manager.AdoptFabricIndex] rewrites the fabric while the
// session stays a PASE session, so the two answers deliberately
// disagree for the commissioning channel. The bridge reads this to
// stamp [im.WithAuthModePASE] onto inbound requests, which keeps the
// implicit Administer grant matter.js keys on the auth mode
// (packages/protocol/src/interaction/FabricAccessControl.ts:190 at
// effbe2151, `authMode === Pase && isCommissioning`; isCommissioning is set
// only in the PASE branch of #getIsdFromMessage, :320-323, so the auth mode
// is the whole condition).
func (e *Entry) IsPASE() bool {
	e.mu.Lock()
	v := e.isPase
	e.mu.Unlock()
	return v
}

// setFabricIndex rewrites the fabric this session belongs to. Only
// [Manager.AdoptFabricIndex] calls this — kept unexported so the
// rewrite always goes through the manager's documented contract.
func (e *Entry) setFabricIndex(v datatype.FabricIndex) {
	e.mu.Lock()
	e.fabricIndex = v
	e.mu.Unlock()
}

// Errors.
var (
	// ErrSessionExhausted is returned when [1, 0xFFFE] is fully
	// occupied — pathological case, the bridge would never reach it
	// in practice.
	ErrSessionExhausted = errors.New("operational: session id space exhausted")
	// ErrSessionNotFound is returned by [Manager.Get] / [Manager.Close]
	// when no session matches the supplied id.
	ErrSessionNotFound = errors.New("operational: session not found")
	// ErrStakeLost is returned by [Manager.OpenEstablishing],
	// [Manager.OpenFromSigmaAsInitiator] and
	// [Manager.OpenFromPase] when the [Stake] no
	// longer holds its id: the handshake released it, the reaper reclaimed
	// it past [PlaceholderIDTTL], or an allocation at a full table gave the
	// id to another handshake, which may have established its session
	// under it since. Nothing is installed and the id's holder stays as it
	// is (review II, N3-findev-1).
	ErrStakeLost = errors.New("operational: session id stake lost")
	// ErrNotPASE is returned by [Manager.AdoptFabricIndex] for a session
	// that is not a PASE session.
	ErrNotPASE = errors.New("operational: not a PASE session")
)

// SetClock sets the clock the manager stamps sessions with and paces the
// idle reaper on; nil is [clock.System]. Call it before the first session
// opens: an entry keeps the clock it was opened under.
func (m *Manager) SetClock(c clock.Clock) { m.clock.Store(c) }

// clk is the manager's clock.
func (m *Manager) clk() clock.Clock { return m.clock.Load() }

// NewManager returns a manager backed by s.
func NewManager(s ResumptionStore) *Manager {
	return &Manager{
		store:    s,
		sessions: make(map[datatype.SessionID]*Entry),
		nextID:   randomInitialSessionID(),
	}
}

// randomInitialSessionID picks a random starting point in [1, 0xFFFE]
// for the session-id allocator. Mirrors matter.js
// packages/protocol/src/session/SessionManager.ts:306 at effbe2151
// (`(crypto.randomUint16 % ID_SPACE_UPPER_BOUND) + 1`). Starting at a random
// slot rather than always at 1 reduces the chance that, after a daemon
// restart, the bridge re-issues a low session id that a peer still has
// cached from a prior session — which would otherwise let the peer's
// new traffic land on a session-table slot it misidentifies. Falls
// back to 1 if the entropy source is unavailable.
func randomInitialSessionID() datatype.SessionID {
	var b [2]byte
	if _, err := rand.Read(b[:]); err != nil {
		return 1
	}
	v := uint16(b[0])<<8 | uint16(b[1])
	// Map onto the allocator's valid range [1, 0xFFFE]; id 0 is
	// reserved by Matter for unsecured traffic and 0xFFFF is out of
	// range for allocateIDLocked.
	return datatype.SessionID(v%0xFFFE + 1)
}

// Stake is a session id [Manager.AllocateStake] reserved for one
// handshake, and the reservation itself: [Manager.ReleaseStake] frees the
// id only while it still holds this reservation (review II,
// R2-P3-dr-dev-07). The zero Stake reserves nothing.
type Stake struct {
	// ID is the reserved session id.
	ID datatype.SessionID
	e  *Entry
}

// AllocateStake reserves the next-available session id without
// constructing a Session under it, and returns the reservation. The caller
// is responsible for passing the stake back to
// [Manager.OpenEstablishing] (or a sibling install) before the slot
// is reaped — and for releasing it via [Manager.ReleaseStake] if the
// handshake aborts before reaching key derivation. A handshake that does
// neither loses the slot to the reaper after [PlaceholderIDTTL].
//
// CASE responders need to know their allocated id BEFORE Sigma2 is
// built, because Sigma2.responderSessionID is what the commissioner
// echoes back as `dest.SessionID` on every operational packet.
// Hard-coding "1" (the previous behaviour) would collide every
// parallel CASE session into a single lookup slot and break peer →
// bridge routing.
func (m *Manager) AllocateStake() (Stake, error) {
	m.mu.Lock()
	id, err := m.allocateIDLocked()
	// Every id held by a live session — one fabric's administrator can
	// open them for as many node ids as it issues NOCs: a session is
	// closed and its id reused, as matter.js closes
	// findOldestInactiveSession's session and takes its id
	// (packages/protocol/src/session/SessionManager.ts:636-644, :610-618
	// at effbe2151). Which session is [Manager.leastRecentlyActiveLocked]'s
	// choice: inside the fabric holding the most (R2-P6-bound-0107). Its
	// close runs below, outside the lock (review II, R2-P3-admin-05).
	var evicted *Entry
	if errors.Is(err, ErrSessionExhausted) {
		if evicted = m.leastRecentlyActiveLocked(); evicted != nil {
			m.removeLocked(evicted.sessionID, evicted)
			id, err = evicted.sessionID, nil
		}
	}
	if err != nil {
		m.mu.Unlock()
		return Stake{}, err
	}
	defer m.closeEvicted(evicted)
	defer m.mu.Unlock()
	// Stake a placeholder so concurrent allocators do not hand the
	// same id out twice; the stake's install replaces it. The stamp
	// is what lets the reaper tell an in-flight handshake from one
	// that was abandoned — see [PlaceholderIDTTL].
	e := &Entry{sessionID: id, allocatedAtMono: clock.MonotonicOf(m.clk()), clock: m.clk()}
	m.sessions[id] = e
	m.placeholders = append(m.placeholders, placeholderRef{id: id, e: e})
	m.compactPlaceholdersLocked()
	return Stake{ID: id, e: e}, nil
}

// leastRecentlyActiveLocked returns the session a full id space gives up:
// the least recently active live session of the fabric that holds the
// most live sessions (PASE sessions and those not yet on a fabric count
// as fabric 0); between fabrics of equal size, the least recently active
// of all of them. nil when no live session exists. The order inside a
// fabric is [lessRecentlyActive]'s. Each session's fabric index is read
// once: [Manager.AdoptFabricIndex] changes it under the entry's lock, not
// the manager's, so a second read could count a session on one fabric
// and filter it on another.
//
// matter.js's findOldestInactiveSession filters by no fabric
// (SessionManager.ts:610-618, #leastRecentlyUsedSession :599-608 at
// effbe2151), so one fabric that keeps its sessions busy would push
// another fabric's idle ones out. The per-fabric choice is ahead of
// matter.js (R2-P6-bound-0107): connectedhomeip evicts from the fabric
// that holds the most sessions first and uses last activity only as the
// final tie-break (src/transport/SecureSessionTable.cpp:228-337,
// DefaultEvictionPolicy, Key1 :239-244, Key6 :333-335 at 043d5633), in a
// pool sized for three CASE sessions per fabric (src/lib/core/CHIPConfig.h:808-821);
// it counts by GetFabricIndex() equality, sessions without a fabric
// included (SecureSessionTable.cpp:149-151). matter.js bounds sessions per
// peer only (packages/protocol/src/session/SessionManager.ts:202-206 at
// effbe2151; MAX_SESSIONS_PER_PEER, :206, is that file's only cap). This
// choice takes chip's first and last key only; Key2
// SecureSessionTable.cpp:246-257 (the hint's
// fabric), Key3 :259-265 (the peer holding the most), Key4 :286-303 (the
// hinted peer) and Key5 :305-330 (the session state) are not applied.
// Caller holds m.mu.
func (m *Manager) leastRecentlyActiveLocked() *Entry {
	type live struct {
		e      *Entry
		fabric datatype.FabricIndex
	}
	sessions := make([]live, 0, len(m.sessions))
	held := make(map[datatype.FabricIndex]int)
	most := 0
	for _, e := range m.sessions {
		if e.session == nil {
			continue
		}
		f := e.FabricIndex()
		sessions = append(sessions, live{e, f})
		held[f]++
		most = max(most, held[f])
	}
	var oldest *Entry
	for _, l := range sessions {
		if held[l.fabric] != most {
			continue
		}
		if oldest == nil || lessRecentlyActive(l.e, oldest) {
			oldest = l.e
		}
	}
	return oldest
}

// closeEvicted closes the session [Manager.AllocateStake] took the id of,
// outside the manager's lock, as every local close does: the peer is told
// with a CloseSession (matter.js initiateClose on the evicted session,
// SessionManager.ts:640-642; "A final exchange will be opened to notify the
// peer of closure unless the peer is marked as lost", NodeSession.ts:436 at
// effbe2151), then the keys go and the hooks fire. Nil is nothing to close.
func (m *Manager) closeEvicted(e *Entry) {
	if e == nil {
		return
	}
	victims := []*Entry{e}
	m.notifyGracefulClose(victims, time.Time{})
	closeStaleEntries(victims)
	m.fireEvicted(victims, EvictedTableFull)
	m.fireOnSessionClose(victims)
	m.fireReannounceIfPeerGone(victims, PeerGoneClosed)
}

// placeholderRef is one id [Manager.AllocateStake] staked and the entry it
// staked it with.
type placeholderRef struct {
	id datatype.SessionID
	e  *Entry
}

// stakes reports whether ref's id still holds the placeholder ref staked,
// not a hold it became ([Manager.HoldStake]): an install takes the id of a
// stake only, and so does the allocator at a full table. Caller holds m.mu.
func (m *Manager) stakes(ref placeholderRef) bool {
	cur, ok := m.sessions[ref.id]
	return ok && cur == ref.e && cur.session == nil && cur.held == nil
}

// compactPlaceholdersLocked drops the queue's references to ids that no
// longer hold their placeholder once they outnumber the table twice over,
// so the queue stays within a constant factor of the table and each
// reference is dropped once (amortised constant time per allocation).
// Caller holds m.mu in write mode.
func (m *Manager) compactPlaceholdersLocked() {
	if len(m.placeholders) <= 2*len(m.sessions)+placeholderQueueSlack {
		return
	}
	m.placeholders = slices.DeleteFunc(m.placeholders, func(ref placeholderRef) bool { return !m.stakes(ref) })
}

// placeholderQueueSlack keeps a small table from compacting its placeholder
// queue on every allocation; any constant does, the bound is the factor
// two in [Manager.compactPlaceholdersLocked].
const placeholderQueueSlack = 64

// ReleaseStake frees s's id when the handshake that staked it never
// reached its install — only while the id still holds s's
// placeholder: an id an allocation at a full table gave to another
// handshake since, or one a session holds now, stays as it is. It ends a
// hold the same way ([Manager.HoldStake]), once the session it stood for is
// gone; its session-close observers do not run, as it was no session of
// this manager.
func (m *Manager) ReleaseStake(s Stake) {
	m.mu.Lock()
	if m.holdsLocked(s) {
		m.removeLocked(s.ID, s.e)
	}
	m.mu.Unlock()
}

// OpenFromSigmaAsInitiator installs a session this node opened as the
// CASE initiator under the id s reserved (see [Manager.AllocateStake]), in
// place of s's placeholder: it encrypts with the I2R key and decrypts with
// R2I. The only initiator in this module re-establishes former
// subscriptions after a restart (docs/adr/0008); matter.js creates the
// same session from CaseClient.ts:#doPair with `isInitiator: true`.
//
// The install takes the stake, not the bare id: it registers the session
// only while s still holds its id, and otherwise returns [ErrStakeLost]
// and installs nothing. At a full table [Manager.AllocateStake] may have
// handed s's id to another handshake since; that handshake's stake, or
// the session it established under the id, stays as it is (review II,
// N3-findev-1). The zero Stake holds nothing and is refused.
//
// peerSessionID is the responder's session id from Sigma2 — every
// outbound encrypted message carries it in Header.SessionID so the peer
// resolves the session in its own table. peerCATs is the set of CASE
// Authenticated Tags lifted out of the peer's NOC subject; stored on the
// session so the IM dispatcher's ACL gate can match CAT-bearing ACEs
// (Matter §9.10.5.7). Pass nil when the peer NOC carried no CATs.
//
// peer is what the responder stated in Sigma2 or Sigma2Resume (nil: no
// SessionParameters); known is what the initiator knew of the peer's
// parameters before that answer — on a resumption the resumption record's
// (nil: nothing). An MRP interval peer leaves out — idle, active or the
// active threshold — takes known's ([Entry.PeerMRPSchedule]); no other
// field of known is read, and [Entry.PeerMRPIntervals] stays what peer
// stated. matter.js lays whole parameter sets: the handshake session's,
// on a resumption the record's over them, the responder's on top
// (packages/protocol/src/session/case/CaseClient.ts:252-255, resumption
// :185-189 at effbe2151), as client/handshake/case.go does for the
// client's session.
//
// A new CASE does not close the peer's previous sessions: see
// [Manager.openFromSigma] for the per-peer cap.
//
// A CASE responder installs its session with [Manager.OpenEstablishing]
// and [Manager.CompleteEstablishment]; there is no install of an
// established responder session (review wave B, #75).
func (m *Manager) OpenFromSigmaAsInitiator(s Stake, fabricIndex datatype.FabricIndex, localNodeID, peerNodeID datatype.NodeID, peerSessionID datatype.SessionID, peerCATs []uint32, keys sigma.SessionKeys, peer, known *sessionparams.Parameters) (*Entry, error) {
	return m.openFromSigma(s.ID, &s, fabricIndex, localNodeID, peerNodeID, peerSessionID, peerCATs, keys, true, false, peer, known)
}

// OpenEstablishing installs a CASE responder session under the stake s
// whose handshake has not completed: the session is in the table under
// s.ID and receives and routes messages, but no picker returns it, the
// session listing leaves it out, the per-peer cap neither counts it nor
// runs for it, and it neither supersedes another session nor is
// superseded — until [Manager.CompleteEstablishment]. Its arguments are
// those of [Manager.OpenFromSigmaAsInitiator], peerSessionID being the
// InitiatorSessionID the peer sent in Sigma1; a stake that no longer holds
// its id installs nothing ([ErrStakeLost]). There is no establishing
// install under a bare id.
//
// A host that answers CASE as the responder installs each session this
// way from the handshake's established step and completes it once the
// handshake completed: a new session once its SigmaFinished went out for
// the first time, a resumed one once the initiator's SigmaFinished
// arrived. A handshake that fails before then closes the session with
// [Manager.CloseEntry]; the resumption record is saved only after the
// completion. bridge.CaseAdapter reports both outcomes
// (SetOnEstablishmentCompletion).
//
// Mirrors matter.js packages/protocol/src/session/case/CaseServer.ts:314-327
// (a new session: createSecureSession with `establishing: true`), :331
// (completed once SigmaFinished went out), :333-336 (a failure while
// establishing force-closes it), :177-190 and :214-220 (a resumption,
// completed at waitForSuccess, force-closed on any failure), :216-217 and
// :356-357 (the resumption record saved after the completion); the state
// table of packages/protocol/src/session/NodeSession.ts:216-217 (an
// establishing session is not in SessionManager.sessions, does not count
// for eviction, neither supersedes nor is superseded) and :223-224 (it
// receives messages in every state).
func (m *Manager) OpenEstablishing(s Stake, fabricIndex datatype.FabricIndex, localNodeID, peerNodeID datatype.NodeID, peerSessionID datatype.SessionID, peerCATs []uint32, keys sigma.SessionKeys, peer *sessionparams.Parameters) (*Entry, error) {
	return m.openFromSigma(s.ID, &s, fabricIndex, localNodeID, peerNodeID, peerSessionID, peerCATs, keys, false, true, peer, nil)
}

// openFromSigma installs a CASE session under id. A non-nil stake must
// still hold id when the session is installed, or nothing is and the
// error is [ErrStakeLost]; a nil stake installs under the bare id — a
// placeholder there is overwritten, a live session closed — which only
// the test seam sessionseam.OpenAt asks for.
//
// establishing installs a responder session whose handshake has not
// completed (see [Entry] establishing; [Manager.OpenEstablishing], the one
// caller that sets it, carries the matter.js lines).
//
// A new CASE does not close the peer's previous sessions: the peer
// keeps every session it established until it holds more than
// [MaxSessionsPerPeer], at which point the least recently active ones
// are force-closed (no CloseSession on the wire). Mirrors matter.js
// packages/protocol/src/session/SessionManager.ts:204-206
// (MAX_SESSIONS_PER_PEER) and :779-810 (#evictExcessSessionsFor) at
// effbe2151. A session installed established runs #sessionEstablished at
// once (SessionManager.ts:757-769, on the established set's `added`,
// :336; RegisteredSessions.add :1281-1283, at effbe2151) — supersession
// always, the per-peer cap only for a session the peer established
// (:764-768); an initiator's session evicts nothing.
func (m *Manager) openFromSigma(id datatype.SessionID, stake *Stake, fabricIndex datatype.FabricIndex, localNodeID, peerNodeID datatype.NodeID, peerSessionID datatype.SessionID, peerCATs []uint32, keys sigma.SessionKeys, initiator, establishing bool, peer, known *sessionparams.Parameters) (*Entry, error) {
	encryptKey, decryptKey := keys.R2IKey[:], keys.I2RKey[:]
	if initiator {
		encryptKey, decryptKey = keys.I2RKey[:], keys.R2IKey[:]
	}
	sess, err := channel.New(channel.Config{
		EncryptKey:    encryptKey,
		DecryptKey:    decryptKey,
		LocalNodeID:   localNodeID,
		PeerNodeID:    peerNodeID,
		PeerCATs:      peerCATs,
		PeerSessionID: peerSessionID,
	})
	if err != nil {
		return nil, fmt.Errorf("operational: build session: %w", err)
	}
	// AttestationChallenge is the third 16-byte slice of the 48-byte
	// HKDF-SHA256(IKM=sharedSecret, salt=sessionKeysSalt, info="SessionKeys")
	// output produced by the Sigma key schedule.
	// Mirrors matter.js packages/protocol/src/session/NodeSession.ts:98 at
	// effbe2151 — `const attestationKey = keys.slice(32, 48)` — and chip
	// CASESession.cpp:648-650 at 043d5633, whose InitFromSecret derives the
	// challenge with the two session keys (src/transport/CryptoContext.cpp:83).
	// OpenFromPase sets this identically; CASE must match.
	entry := &Entry{
		sessionID:            id,
		fabricIndex:          fabricIndex,
		session:              sess,
		attestationChallenge: append([]byte(nil), keys.AttestationChallenge[:]...),
		isInitiator:          initiator,
		establishing:         establishing && !initiator,
		createdAt:            m.clk().Now(),
		// The peer counts active from the session's creation: matter.js
		// NodeSession.ts:130 at effbe2151 ("We always set the active timestamp for Secure
		// sessions"), chip SecureSession.h:349 (mLastPeerActivityTime = now).
		lastPeerActivity:     m.clk().Now(),
		lastPeerActivityMono: clock.MonotonicOf(m.clk()),
		createdAtMono:        clock.MonotonicOf(m.clk()),
		clock:                m.clk(),
	}
	entry.setPeerParameters(peer)
	entry.setKnownParameters(known)
	// An establishing install supersedes nothing yet: only an
	// establishment takes the establishment order ([Manager.establishMu]).
	// The occupant's close hooks below — and its CloseSession — then run
	// inside it too; the hooks must not establish on this manager either.
	ordered := !entry.establishing
	if ordered {
		m.establishMu.Lock()
	}
	unorder := func() {
		if ordered {
			m.establishMu.Unlock()
		}
	}
	m.mu.Lock()
	// A stake that no longer holds its id installs nothing: the id's
	// holder now — another handshake's stake or its session — stays
	// (N3-findev-1). The check and the install share the lock.
	if stake != nil && !m.stakes(placeholderRef{id: stake.ID, e: stake.e}) {
		m.mu.Unlock()
		unorder()
		sess.Close()
		return nil, ErrStakeLost
	}
	// The pre-allocated id is in m.sessions as a placeholder Entry
	// (Session==nil) that is overwritten here. A LIVE session can hold
	// the slot too; it goes through the graceful close cascade rather
	// than being dropped silently. Tell its peer BEFORE zeroising the
	// keys — matter.js emits gracefulClose (session/NodeSession.ts:490-492
	// at effbe2151, skipped for a peer-lost session) while the session can
	// still encrypt, and the exchange layer, subscribed at
	// protocol/ExchangeManager.ts:767, ships the CloseSession
	// StatusReport (#sendCloseSession, :790-800).
	var occupied []*Entry
	if occupant := m.installEntryLocked(id, entry); occupant != nil {
		occupied = append(occupied, occupant)
	}
	m.indexPeerLocked(entry)
	// The per-peer cap runs once the session is established: here for one
	// installed established, at [Manager.CompleteEstablishment] for an
	// establishing one (matter.js SessionManager.ts:757-769 at effbe2151,
	// #sessionEstablished on the established set's added event, :336).
	var superseded, excess []*Entry
	if !entry.establishing {
		superseded = m.supersededByLocked(entry)
		excess = m.evictExcessPeerSessionsLocked(entry)
	}
	m.mu.Unlock()
	m.notifyGracefulClose(occupied, time.Time{})
	closeStaleEntries(occupied)
	m.fireOnSessionClose(occupied)
	// Supersession after the occupant's close — which closes what is
	// keyed to this id — and before the eviction closes the sessions the
	// moved subscriptions leave (matter.js SessionManager.ts:750-769 at
	// effbe2151, #sessionEstablished).
	if m.testBeforeSupersede != nil && ordered {
		m.testBeforeSupersede(entry)
	}
	m.fireOnSessionSuperseded(superseded, entry)
	unorder()
	// The per-peer cap force-closes without CloseSession — see
	// openFromSigma for the matter.js provenance.
	closeStaleEntries(excess)
	m.fireEvicted(excess, EvictedPerPeer)
	m.fireOnSessionClose(excess)
	return entry, nil
}

// paseSession runs the PASE key schedule of [Manager.OpenFromPase] and
// returns the session built on the two keys and a copy of the attestation
// challenge.
//
// The 48 derived bytes have served once the session holds its own copies
// of the keys (channel.New copies both; TestNewKeepsItsOwnKeys in
// secure/channel) and the challenge is copied out: they are overwritten on
// every way out, as the initiator overwrites its own
// (client/handshake/pase.go) and connectedhomeip the secret they come from
// (src/crypto/CHIPCryptoPALOpenSSL.cpp:1150-1151 at 6170af84,
// `ClearSecretData(Kae)`). Best effort, within Go's limits
// (secure/sigma/zero.go): crypto/hkdf and crypto/aes keep working state of
// their own. sharedSecret is the caller's and is not touched; what lives
// on is what the session is — its two keys, for as long as it is open, and
// the challenge in the entry (review II, W1-sec-05, R2-P0-rv-B03).
func paseSession(localNodeID, peerNodeID datatype.NodeID, peerSessionID datatype.SessionID, sharedSecret []byte) (*channel.Session, []byte, error) {
	if len(sharedSecret) == 0 {
		return nil, nil, errors.New("operational: empty PASE shared secret")
	}
	derived, err := hkdf.Key(sha256.New, sharedSecret, nil, "SessionKeys", 48)
	if err != nil {
		return nil, nil, fmt.Errorf("operational: PASE hkdf: %w", err)
	}
	defer func() {
		secretHook("pase.sessionKeyMaterial", derived)
		clear(derived)
	}()
	sess, err := channel.New(channel.Config{
		EncryptKey:    derived[16:32], // R2IKey — bridge → peer (responder→initiator)
		DecryptKey:    derived[0:16],  // I2RKey — peer → bridge
		LocalNodeID:   localNodeID,
		PeerNodeID:    peerNodeID,
		PeerSessionID: peerSessionID,
	})
	if err != nil {
		return nil, nil, fmt.Errorf("operational: build PASE session: %w", err)
	}
	return sess, append([]byte(nil), derived[32:48]...), nil
}

// secretHook is the test seam that sees a short-lived secret buffer just
// before it is overwritten, so a test can hold the slice and read it
// afterwards. Production code never replaces it.
var secretHook = func(string, []byte) {}

// OpenFromPase constructs a PASE session from the Spake2+ shared secret
// (Ke) and registers it under the id s reserved (see
// [Manager.AllocateStake]), in place of s's placeholder. PASE keys are
// derived via HKDF-SHA256(IKM=Ke, salt="", info="SessionKeys", L=48) per
// Matter §4.14.1.2 — the resulting 48 bytes split into I2RKey (16) ||
// R2IKey (16) || AttestationChallenge (16).
//
// PASE sessions never carry a fabric (commissioning happens before the
// operational fabric exists). The Entry's FabricIndex stays 0 to signal
// that; callers that need to gate fabric-scoped operations must check for
// FabricIndex==0.
//
// Use this when the responder session id must be known BEFORE the
// PBKDFParamResponse is sent — the commissioner echoes it back as
// Header.SessionID on every post-PASE-establishment packet (IM reads,
// writes, invokes). Pre-allocating the id and embedding it in the
// PBKDFParamResponse guarantees the bridge's session lookup resolves
// the correct entry for every subsequent datagram, even when other
// sessions occupy the lower-numbered slots.
//
// The install takes the stake, not the bare id, with the contract of
// [Manager.OpenFromSigmaAsInitiator]: it registers the session only while
// s still holds its id, and otherwise returns [ErrStakeLost] and
// installs nothing; another handshake's stake, or the session it
// established under the id, stays as it is (review II, decision 159).
func (m *Manager) OpenFromPase(s Stake, localNodeID, peerNodeID datatype.NodeID, peerSessionID datatype.SessionID, sharedSecret []byte, peer *sessionparams.Parameters) (*Entry, error) {
	return m.openFromPase(s.ID, &s, localNodeID, peerNodeID, peerSessionID, sharedSecret, peer)
}

// openFromPase installs a PASE session under id, with openFromSigma's
// stake contract: a non-nil stake must still hold id, or nothing is
// installed and the error is [ErrStakeLost]. A nil stake installs under
// the bare id; only tests ask for that.
func (m *Manager) openFromPase(id datatype.SessionID, stake *Stake, localNodeID, peerNodeID datatype.NodeID, peerSessionID datatype.SessionID, sharedSecret []byte, peer *sessionparams.Parameters) (*Entry, error) {
	sess, challenge, err := paseSession(localNodeID, peerNodeID, peerSessionID, sharedSecret)
	if err != nil {
		return nil, err
	}
	entry := &Entry{
		sessionID:            id,
		fabricIndex:          0, // PASE pre-dates the operational fabric
		session:              sess,
		attestationChallenge: challenge,
		isPase:               true,
		createdAt:            m.clk().Now(),
		// The peer counts active from the session's creation: matter.js
		// NodeSession.ts:130 at effbe2151 ("We always set the active timestamp for Secure
		// sessions"), chip SecureSession.h:349 (mLastPeerActivityTime = now).
		lastPeerActivity:     m.clk().Now(),
		lastPeerActivityMono: clock.MonotonicOf(m.clk()),
		createdAtMono:        clock.MonotonicOf(m.clk()),
		clock:                m.clk(),
	}
	entry.setPeerParameters(peer)
	m.mu.Lock()
	if stake != nil && !m.stakes(placeholderRef{id: stake.ID, e: stake.e}) {
		m.mu.Unlock()
		sess.Close()
		return nil, ErrStakeLost
	}
	displaced := m.installEntryLocked(id, entry)
	m.mu.Unlock()
	if displaced != nil {
		m.notifyGracefulClose([]*Entry{displaced}, time.Time{})
		closeStaleEntries([]*Entry{displaced})
		m.fireOnSessionClose([]*Entry{displaced})
	}
	return entry, nil
}

// installEntryLocked registers entry under id and returns the LIVE
// session it displaced, if any, for the caller to run through the
// close cascade outside the lock. Returns nil when the slot was free
// or held only the placeholder [Manager.AllocateStake] staked.
//
// A live occupant is never simply overwritten: dropping it from the
// table leaves its key material live and its subscriptions registered
// against an id that now belongs to somebody else, so the report pump
// would keep serving the old peer's subscriptions under the new peer's
// keys. Mirrors matter.js
// packages/protocol/src/session/SessionManager.ts:637-644 at effbe2151, where
// getNextAvailableSessionId closes a session before reusing its id.
//
// The install is the session's registration ([Manager.registerLocked]).
//
// The caller must hold m.mu in write mode.
func (m *Manager) installEntryLocked(id datatype.SessionID, entry *Entry) *Entry {
	m.registerLocked(entry)
	displaced := m.sessions[id]
	m.sessions[id] = entry
	if displaced == nil || displaced.session == nil {
		return nil
	}
	m.unindexPeerLocked(displaced)
	return displaced
}

// registerLocked gives entry the next registration position. Every keyed
// insert into the table calls it — the CASE and PASE installs, through
// [Manager.installEntryLocked] — and nothing else: not the entry's
// construction (its creation time may precede a registration made
// meanwhile), not [Manager.CompleteEstablishment] (an establishing
// session registers at its install, as it routes from then on), not the
// placeholder [Manager.AllocateStake] stakes (it has no keys). The
// caller must hold m.mu in write mode.
// Mirrors matter.js packages/protocol/src/session/SessionManager.ts:1266-1284 at effbe2151
// (RegisteredSessions.add: the position is set before the establishing check),
// called from packages/protocol/src/session/NodeSession.ts:163-165 at effbe2151
// (the NodeSession constructor, once the keys are derived).
func (m *Manager) registerLocked(entry *Entry) {
	entry.registration = m.registrations.Add(1) - 1
}

// RegistrationCount is the number of keyed sessions the manager has
// registered so far — the registration position the next one gets. A
// caller that reads it when an exchange begins and later passes it to
// [Manager.ClosePeerLostBefore] closes the peer's sessions that existed
// then, the exchange's own among them, and spares every session that
// registered since, whatever its creation time. Mirrors matter.js
// packages/protocol/src/session/SessionManager.ts:408-410 at effbe2151
// (registrationCount), read where an exchange's context is created
// (packages/protocol/src/protocol/ExchangeManager.ts:623 at effbe2151).
func (m *Manager) RegistrationCount() uint64 {
	return m.registrations.Load()
}

// Get looks up an established session by id.
//
// An id that [Manager.AllocateStake] has merely reserved — the CASE/PASE
// handshake that claimed it has not reached key derivation, or aborted
// before it — is reported as [ErrSessionNotFound]. The reservation is a
// placeholder with no Session under it, and every caller of Get uses the
// entry to reach that Session: handing the stub out reads to them as "a
// usable session exists", so a peer that echoes its pre-allocated
// responderSessionID back in an ordinary secure datagram makes the
// receive path dereference a nil session and panic. The panic is
// swallowed by the listener's per-datagram recover, so the only symptom
// is a controller whose messages vanish.
//
// Mirrors matter.js packages/protocol/src/session/SessionManager.ts:654-658
// (at effbe2151) getSession, whose map holds only constructed sessions — it reserves an
// id by asserting getSession(id) is undefined rather than by staking a
// stub, so a reserved id resolves to nothing there. The stub is ours
// alone (it keeps two concurrent allocators apart); keeping it out of
// Get restores the same observable contract.
func (m *Manager) Get(sessionID datatype.SessionID) (*Entry, error) {
	m.mu.RLock()
	entry, ok := m.sessions[sessionID]
	m.mu.RUnlock()
	if !ok || entry == nil || entry.session == nil {
		return nil, ErrSessionNotFound
	}
	return entry, nil
}

// AttestationChallengeFor returns the attestation challenge of the session
// sessionID (Matter §4.14.2.6), or false when the session is unknown or has
// none. SignVIDVerificationRequest signs over the challenge of the session
// it arrived on (matter.js session.attestationChallengeKey).
func (m *Manager) AttestationChallengeFor(sessionID datatype.SessionID) ([]byte, bool) {
	m.mu.RLock()
	entry, ok := m.sessions[sessionID]
	m.mu.RUnlock()
	if !ok || entry == nil || len(entry.attestationChallenge) == 0 {
		return nil, false
	}
	return append([]byte(nil), entry.attestationChallenge...), true
}

// AdoptFabricIndex rewrites the FabricIndex on the session identified
// by sessionID. Used by the OperationalCredentials cluster's
// OnFabricInstalled hook: after a successful AddNOC the PASE session
// the commissioner used to send the command must "become" the new
// fabric so the subsequent IM commands (CommissioningComplete, ACL
// reads, group-key writes) find an accessing fabric.
//
// Mirrors chip's `SecureSession::AdoptFabricIndex(newFabricIndex)`
// invoked at OperationalCredentialsCluster.cpp:510-514 BEFORE the
// ACL replace. Without the adoption Apple's commissioner sends
// CommissioningComplete on the same session, the bridge sees
// FabricIndex=0 (PASE) for an access check that requires the just-
// installed fabric, and the operation fails with InvalidAuthentication
// — Apple aborts the pair attempt with `MTRErrorDomain Code=9
// "System Commissioner Pairing — Completing"`.
//
// Returns [ErrSessionNotFound] when no session matches sessionID, an id
// only staked included, and [ErrNotPASE] for a CASE session, whose fabric is
// the one its handshake proved: neither changes.
// Idempotent: setting the same FabricIndex twice is a no-op.
func (m *Manager) AdoptFabricIndex(sessionID datatype.SessionID, newFabricIndex datatype.FabricIndex) error {
	m.mu.RLock()
	entry, ok := m.sessions[sessionID]
	m.mu.RUnlock()
	if !ok || entry.session == nil {
		return ErrSessionNotFound
	}
	if !entry.IsPASE() {
		return ErrNotPASE
	}
	entry.setFabricIndex(newFabricIndex)
	return nil
}

// Close terminates a session and frees its id slot.
//
// Used for peer-initiated teardown (an inbound Secure-Channel
// CloseSession StatusReport) among others, so it deliberately does
// NOT fire the graceful-close notifier — echoing a CloseSession back
// at a peer that just closed would be wrong. Mirrors matter.js
// NodeSession.ts:406-410 handlePeerClose, which marks the peer lost so
// close() skips the gracefulClose emit. The reannounce trigger still
// fires when the peer has no remaining session, matching matter.js
// DeviceAdvertiser.ts:132-149 (every session deletion conditionally
// resumes broadcast).
func (m *Manager) Close(sessionID datatype.SessionID) error {
	m.mu.Lock()
	entry, ok := m.sessions[sessionID]
	if !ok || entry.held != nil {
		m.mu.Unlock()
		return ErrSessionNotFound
	}
	m.removeLocked(sessionID, entry)
	m.mu.Unlock()
	m.finishClose(entry)
	return nil
}

// CloseEntry is [Manager.Close] of e itself rather than of its id: it
// closes e only while e still holds its id, and reports whether it did.
// A caller that closes the session it installed a moment ago uses it, so
// an id another session or stake holds by then is left alone (review
// II, decision 159 / Fable Q1 record): between the install and the close,
// the id may have been released and staked or installed again, and
// Close(id) would end that other session.
func (m *Manager) CloseEntry(e *Entry) bool {
	if e == nil {
		return false
	}
	m.mu.Lock()
	if cur, ok := m.sessions[e.sessionID]; !ok || cur != e || e.held != nil {
		m.mu.Unlock()
		return false
	}
	m.removeLocked(e.sessionID, e)
	m.mu.Unlock()
	m.finishClose(e)
	return true
}

// CompleteEstablishment ends the establishment of e, a responder session
// [Manager.OpenEstablishing] installed: from now on the pickers return it
// and it counts for the per-peer cap, whose check runs now — the sessions
// it evicts are force-closed (no CloseSession) outside the lock, as at an
// install — and the supersession it causes runs before that eviction. It
// reports true when e is established — also when it already was, and
// when it has been closed since — and false when e was closed while it
// was establishing, which therefore never becomes established: the
// caller treats that as a closed session and saves nothing for it.
//
// Mirrors matter.js packages/protocol/src/session/NodeSession.ts:241-251
// (completeEstablishment: true if not establishing, false if closing and
// the session stays establishing, else the flag goes and `established`
// is emitted), packages/protocol/src/session/SessionManager.ts:1266-1282
// (RegisteredSessions.add: an establishing session joins the established
// set on `established` only, and only while it is still registered,
// :1274-1280) and packages/protocol/src/session/case/CaseServer.ts:382-386
// (completeEstablishmentOf: false is a closed session); the per-peer cap
// and the supersession at the established event follow
// SessionManager.ts:750-769 at effbe2151 (#sessionEstablished). A closed
// entry is one no longer holding its id here, as this table has no
// closing state.
func (m *Manager) CompleteEstablishment(e *Entry) bool {
	if e == nil {
		return false
	}
	m.establishMu.Lock()
	m.mu.Lock()
	if !e.establishing {
		m.mu.Unlock()
		m.establishMu.Unlock()
		return true
	}
	if cur, ok := m.sessions[e.sessionID]; !ok || cur != e {
		m.mu.Unlock()
		m.establishMu.Unlock()
		return false
	}
	e.establishing = false
	superseded := m.supersededByLocked(e)
	excess := m.evictExcessPeerSessionsLocked(e)
	m.mu.Unlock()
	if m.testBeforeSupersede != nil {
		m.testBeforeSupersede(e)
	}
	// Supersession before the eviction closes anything (matter.js
	// SessionManager.ts:750-769 at effbe2151, #sessionEstablished).
	m.fireOnSessionSuperseded(superseded, e)
	m.establishMu.Unlock()
	closeStaleEntries(excess)
	m.fireEvicted(excess, EvictedPerPeer)
	m.fireOnSessionClose(excess)
	return true
}

// finishClose is the teardown of an entry [Manager.Close] took out of the
// table, outside the lock.
func (m *Manager) finishClose(entry *Entry) {
	// A pre-allocated id whose handshake never reached key derivation has
	// no Session under it; dropping the reservation is the whole teardown.
	if entry.session != nil {
		entry.session.Close()
	}
	m.fireOnSessionClose([]*Entry{entry})
	m.fireReannounceIfPeerGone([]*Entry{entry}, PeerGoneClosed)
}

// CloseAllGraceful tears down every live session, notifying each peer
// via the graceful-close hook (best-effort CloseSession StatusReport)
// before its keys are zeroised. Pre-allocated id placeholders are
// dropped silently. Returns the number of real sessions closed.
//
// deadline bounds the per-peer notification sweep: once passed, the
// remaining peers are closed locally without a wire notification so a
// daemon shutdown never blocks on the network. The reannounce trigger
// deliberately does not fire — the caller is shutting the bridge down
// and matter.js likewise kicks off the advertiser shutdown before removing
// sessions "to prevent re-announces when removing sessions" (at effbe2151,
// packages/node/src/behavior/system/network/ServerNetworkRuntime.ts:450-453).
//
// The CloseSession per session departs from matter.js at effbe2151, whose
// shutdown flushes each session's subscriptions and then force-closes the
// session without a CloseSession (SessionManager.ts:1189-1205
// closeAllSessions: closeSubscriptionsForShutdown, then
// initiateForceClose, which marks the peer lost, NodeSession.ts:450-453,
// so close() skips gracefulClose, :490-496). The flush is mirrored: the
// bridge's Stop reports what the subscriptions owe before it calls this.
// The CloseSession is kept by decision (review II, owner decision 49;
// notes/parity/by_design.md, BD-Matter-Shutdown-CloseSessionKept).
func (m *Manager) CloseAllGraceful(deadline time.Time) int {
	m.mu.Lock()
	victims := make([]*Entry, 0, len(m.sessions))
	for id, e := range m.sessions {
		if e != nil && e.held != nil {
			continue // another table's session, which that table ends
		}
		m.removeLocked(id, e)
		if e == nil || e.session == nil {
			continue // placeholder — no keys, no peer to notify
		}
		victims = append(victims, e)
	}
	m.mu.Unlock()
	m.notifyGracefulClose(victims, deadline)
	closeStaleEntries(victims)
	m.fireOnSessionClose(victims)
	return len(victims)
}

// CloseFabric tears down every session associated with fabricIndex.
// Used when a fabric is removed via OperationalCredentials.RemoveFabric.
func (m *Manager) CloseFabric(fabricIndex datatype.FabricIndex) {
	m.mu.Lock()
	victims := make([]*Entry, 0)
	for id, entry := range m.sessions {
		if entry.held == nil && entry.FabricIndex() == fabricIndex {
			victims = append(victims, entry)
			m.removeLocked(id, entry)
		}
	}
	m.mu.Unlock()
	closeStaleEntries(victims)
	m.fireOnSessionClose(victims)
}

// CloseFabricExcept tears down every session on fabricIndex except the one
// whose local session ID equals exceptSessionID. UpdateNOC must abort all
// OTHER CASE sessions on the rotated fabric while preserving the invoking
// session, so the NOCResponse still reaches the wire and the commissioner can
// re-CASE on that same session. Closing the invoking session here would drop
// its own response (the reply lookup fails on the deleted session) and the
// commissioner would time out. Mirrors chip
// FabricTable::AbortAllOtherCommunicationOnFabric, which pins the invoking
// exchange's session. exceptSessionID==0 falls back to closing every session
// on the fabric — no operational session is keyed under ID 0.
func (m *Manager) CloseFabricExcept(fabricIndex datatype.FabricIndex, exceptSessionID datatype.SessionID) {
	m.mu.Lock()
	victims := make([]*Entry, 0)
	for id, entry := range m.sessions {
		if entry.held == nil && entry.FabricIndex() == fabricIndex && id != exceptSessionID {
			victims = append(victims, entry)
			m.removeLocked(id, entry)
		}
	}
	m.mu.Unlock()
	closeStaleEntries(victims)
	m.fireOnSessionClose(victims)
}

// ClosePASESessions tears down every session established via PASE —
// including sessions whose FabricIndex was later rewritten by
// [Manager.AdoptFabricIndex] (adoption does not change the session's
// PASE nature). Matter §11.10.7.6 step 4 requires the server to clear
// any still-established PASE session on a successful
// CommissioningComplete, and the fail-safe expiry path does the same.
// Mirrors matter.js FailsafeContext.ts:138 (completeCommission) and
// :283 (fail-safe expired) → closePaseSession. Returns the number of
// sessions closed.
func (m *Manager) ClosePASESessions() int {
	m.mu.Lock()
	victims := make([]*Entry, 0, 1)
	for id, entry := range m.sessions {
		if entry.isPase {
			victims = append(victims, entry)
			m.removeLocked(id, entry)
		}
	}
	m.mu.Unlock()
	closeStaleEntries(victims)
	m.fireOnSessionClose(victims)
	return len(victims)
}

// PASESessionIDs returns the ids of the established PASE sessions in the
// table, the ones AddNOC adopted onto a fabric included. The bridge accepts
// no new PASE exchange while one of them is not closing, as matter.js
// ignores a new PASE exchange while `getPaseSession()` finds a PASE session
// that is not closing (packages/protocol/src/session/SessionManager.ts:660-664,
// packages/protocol/src/session/pase/PaseServer.ts:86-88 at effbe2151).
func (m *Manager) PASESessionIDs() []datatype.SessionID {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var ids []datatype.SessionID
	for id, entry := range m.sessions {
		if entry.isPase && entry.session != nil {
			ids = append(ids, id)
		}
	}
	return ids
}

// ClosePeerLostBefore force-closes every live session with the
// (fabricIndex, peerNodeID) pair that registered before registeredBefore —
// a value of [Manager.RegistrationCount] read when the exchange that
// observed the loss began. The exchange's own session is among them; a
// session that registered since, an establishing one included, carries the
// peer's data after the loss and is kept, whatever its creation time. No
// CloseSession goes on the wire: the peer is lost, so each session is
// marked peer-lost and force-closed. Returns the number of sessions closed.
// Mirrors matter.js packages/protocol/src/session/SessionManager.ts:742-748 at effbe2151
// (handlePeerLoss with PeerLossContext.registeredBefore),
// packages/protocol/src/session/SessionManager.ts:812-838 at effbe2151
// (#handlePeerLoss: a session not registered before the cutoff is skipped),
// packages/protocol/src/session/SessionManager.ts:1295-1298 at effbe2151
// (isRegisteredBefore: own position < registeredBefore),
// packages/protocol/src/session/NodeSession.ts:412-415 at effbe2151
// (handlePeerLoss: #isPeerLost, then initiateForceClose).
func (m *Manager) ClosePeerLostBefore(fabricIndex datatype.FabricIndex, peerNodeID datatype.NodeID, registeredBefore uint64) int {
	return m.closePeerLost(fabricIndex, peerNodeID, func(entry *Entry) bool {
		return entry.registration >= registeredBefore
	})
}

// closePeerLost is the sweep behind ClosePeerLostBefore: keep reports a
// session of the peer that survives the sweep. keep runs under m.mu.
func (m *Manager) closePeerLost(fabricIndex datatype.FabricIndex, peerNodeID datatype.NodeID, keep func(*Entry) bool) int {
	m.mu.Lock()
	victims := make([]*Entry, 0)
	for id, entry := range m.sessions {
		if entry.session == nil {
			continue // a placeholder has no keys and no peer yet
		}
		if entry.FabricIndex() != fabricIndex || entry.session.PeerNodeID() != peerNodeID {
			continue
		}
		if keep(entry) {
			continue // established after the loss was observed
		}
		victims = append(victims, entry)
		m.removeLocked(id, entry)
	}
	m.mu.Unlock()
	closeStaleEntries(victims)
	m.fireOnSessionClose(victims)
	m.fireReannounceIfPeerGone(victims, PeerGoneLost)
	return len(victims)
}

// MaxSessionsPerPeer is the number of sessions one peer may hold at a
// time. A new CASE does not close the peer's previous sessions, so a
// peer that reconnects repeatedly accumulates them; the cap is per
// peer rather than global so one noisy peer cannot evict another's.
// This file ports parts of matter.js
// packages/protocol/src/session/SessionManager.ts, here :204-206,
// MAX_SESSIONS_PER_PEER.
const MaxSessionsPerPeer = 5

// evictExcessPeerSessionsLocked removes the least recently active
// sessions of added's peer from the live map once the peer holds more
// than [MaxSessionsPerPeer], and returns them for the caller to close
// OUTSIDE the lock (Session.Close acquires its own privacy mutex).
// Caller MUST hold m.mu in write mode and MUST have installed added.
//
// Only sessions the peer established claim a slot: initiator sessions
// are this node's to manage, PASE sessions never trigger the check,
// placeholders (Session==nil) are mid-handshake and left alone, and
// added itself is excluded so a burst of new sessions cannot evict the
// one that prompted the check. Mirrors matter.js
// packages/protocol/src/session/SessionManager.ts:779-808,
// #evictExcessSessionsFor, and #leastRecentlyUsedSession (:600-608).
//
// Only a session the peer established runs the check: one we initiated
// evicts nothing, since the peer loss our own traffic reports sweeps
// those. Mirrors matter.js packages/protocol/src/session/SessionManager.ts:764-768
// (#sessionEstablished runs the check only for a responder session).
//
// The check runs once added is established and only established sessions
// count and are evicted: a session still establishing becomes established
// or closes within its handshake. Mirrors matter.js
// packages/protocol/src/session/SessionManager.ts:771-810 at effbe2151
// (#evictExcessSessionsFor over #establishedSessions, :790, :793-796).
func (m *Manager) evictExcessPeerSessionsLocked(added *Entry) []*Entry {
	if added.isPase || added.isInitiator || added.establishing {
		return nil
	}
	fabricIndex, peerNodeID := added.FabricIndex(), added.session.PeerNodeID()
	var claimants []*Entry
	for _, entry := range m.sessions {
		if entry == added || entry.session == nil || entry.isInitiator || entry.establishing {
			continue
		}
		if entry.FabricIndex() == fabricIndex && entry.session.PeerNodeID() == peerNodeID {
			claimants = append(claimants, entry)
		}
	}
	excess := len(claimants) + 1 - MaxSessionsPerPeer
	if excess <= 0 {
		return nil
	}
	// Least recently active first on the monotonic reading, so a
	// wall-clock step between two sessions' traffic does not reorder
	// them; a session that never carried traffic sorts before every one
	// that did; the lower session id breaks a tie so the eviction order
	// is deterministic.
	sort.Slice(claimants, func(i, j int) bool { return lessRecentlyActive(claimants[i], claimants[j]) })
	evicted := claimants[:excess]
	for _, entry := range evicted {
		m.removeLocked(entry.sessionID, entry)
	}
	return evicted
}

// lessRecentlyActive orders a before b when a was active less recently, on
// the monotonic reading, so a wall-clock step between two sessions' traffic
// does not reorder them; a session that never carried traffic sorts before
// every one that did; the lower session id breaks a tie so the order is
// deterministic.
func lessRecentlyActive(a, b *Entry) bool {
	ta, oka := a.lastActivityMonotonic()
	tb, okb := b.lastActivityMonotonic()
	switch {
	case oka != okb:
		return !oka
	case ta != tb:
		return ta < tb
	}
	return a.sessionID < b.sessionID
}

// closeStaleEntries shuts down each session outside any lock. Safe
// against the empty / nil slice — turning the eviction call sites
// into one-liners.
func closeStaleEntries(entries []*Entry) {
	for _, e := range entries {
		if e == nil || e.session == nil {
			continue
		}
		e.session.Close()
	}
}

// Active returns the count of live sessions. An id held for another
// table's session ([Manager.HoldStake]) is not counted.
func (m *Manager) Active() int {
	m.mu.RLock()
	defer m.mu.RUnlock()
	active := 0
	for _, e := range m.sessions {
		if e == nil || e.held == nil {
			active++
		}
	}
	return active
}

// SessionCount is the number of live sessions of the table that share a
// PASE mark and a fabric ([Manager.SessionCounts]).
type SessionCount struct {
	// PASE marks sessions established over PASE ([Entry.IsPASE]).
	PASE bool
	// FabricIndex is their fabric: 0 for a PASE session before AddNOC.
	FabricIndex datatype.FabricIndex
	// Sessions is how many there are, at least one.
	Sessions int
}

// SessionCounts returns the live sessions — those with key material
// installed, establishing ones included, as [SessionTableOccupancy].Live
// counts them — grouped by PASE mark and fabric, ordered by fabric and
// then PASE before CASE. An id a handshake only reserved names neither a
// type nor a fabric and is not counted. The sessions.open gauge of the
// metrics port reads it (contract.MetricSessionsOpen).
func (m *Manager) SessionCounts() []SessionCount {
	type group struct {
		pase   bool
		fabric datatype.FabricIndex
	}
	counts := map[group]int{}
	m.mu.RLock()
	for _, e := range m.sessions {
		if e == nil || e.session == nil {
			continue
		}
		e.mu.Lock()
		g := group{pase: e.isPase, fabric: e.fabricIndex}
		e.mu.Unlock()
		counts[g]++
	}
	m.mu.RUnlock()
	out := make([]SessionCount, 0, len(counts))
	for g, n := range counts {
		out = append(out, SessionCount{PASE: g.pase, FabricIndex: g.fabric, Sessions: n})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].FabricIndex != out[j].FabricIndex {
			return out[i].FabricIndex < out[j].FabricIndex
		}
		return out[i].PASE && !out[j].PASE
	})
	return out
}

// StartReaper launches a background goroutine that evicts sessions
// idle for longer than idleTimeout. The goroutine stops when ctx is
// cancelled. poll controls how often the sweep runs; a reasonable
// default is idleTimeout/2.
//
// Sessions with a nil channel (pre-allocated placeholders whose
// handshake has not completed) are skipped so that in-progress
// commissioning handshakes are not torn down. A session where
// LastActivity is the zero time (opened, no traffic yet) is measured
// from its creation instead. A session the reap exemption spares
// ([Manager.SetReapExemption]) — the bridge's: one that carries a live
// subscription — stays however long it is idle.
//
// The manager owns the goroutine: [Manager.StopReaper] cancels it and
// waits for it to return. One reaper runs at a time; a second StartReaper
// without a StopReaper in between is a no-op, as for the bridge's
// per-exchange providers (PerExchangeCaseProvider.StartReaper).
//
// Not a mirror: matter.js closes sessions for age only when every
// session id is taken and when a peer exceeds its per-peer cap
// (packages/protocol/src/session/SessionManager.ts:610-618, :637-645,
// :779-810 at effbe2151); the idle reaper is this module's addition,
// BD-Matter-IdleSessionReaper.
func (m *Manager) StartReaper(ctx context.Context, idleTimeout, poll time.Duration) {
	m.reaperMu.Lock()
	defer m.reaperMu.Unlock()
	if m.reaperStop != nil {
		return
	}
	rctx, cancel := context.WithCancel(ctx)
	m.reaperStop = cancel
	ticker := m.clk().NewTicker(poll)
	m.reaperWG.Go(func() {
		defer ticker.Stop()
		for {
			select {
			case <-rctx.Done():
				return
			case <-ticker.C():
				m.reapIdle(idleTimeout)
			}
		}
	})
}

// StopReaper stops the idle reaper [Manager.StartReaper] started and
// waits for its goroutine to return; a sweep in progress finishes first.
// It is idempotent and safe without StartReaper. The sessions stay; a
// later StartReaper starts a new reaper.
func (m *Manager) StopReaper() {
	m.reaperMu.Lock()
	cancel := m.reaperStop
	m.reaperStop = nil
	m.reaperMu.Unlock()
	if cancel != nil {
		cancel()
	}
	m.reaperWG.Wait()
}

// reapIdle collects and closes sessions whose last-activity timestamp
// is older than idleTimeout. Only entries with an established channel
// are considered. A session that never carried a message has no
// last-activity time; its idle clock starts at its creation, so it is
// reaped one idle timeout after it was installed (review II, W1-sec-06
// — before, such a session was exempt for good).
//
// A session the reap exemption spares ([Manager.SetReapExemption]) stays.
// The exemption is asked outside the manager's lock — it reaches into
// another component — so the idle sessions are collected first and taken
// out of the table afterwards, each only while it is still the entry
// under its id and still idle.
func (m *Manager) reapIdle(idleTimeout time.Duration) {
	// Ages are differences of the clock's monotonic reading, so a step of
	// the wall clock neither closes sessions nor reclaims ids.
	now := clock.MonotonicOf(m.clk())
	cutoff := now - idleTimeout
	placeholderCutoff := now - PlaceholderIDTTL
	type idleEntry struct {
		id datatype.SessionID
		e  *Entry
	}
	m.mu.Lock()
	var idle []idleEntry
	for id, e := range m.sessions {
		if e.held != nil {
			continue // released by its owner ([Manager.HoldStake])
		}
		if e.session == nil {
			// Placeholder for a handshake that has not opened its
			// session yet. Young ones belong to a handshake still in
			// flight; past [PlaceholderIDTTL] nothing can claim the id
			// any more, so it goes back into circulation. There is no
			// session to close and no peer to notify — the entry is
			// dropped silently rather than routed through the close
			// cascade.
			if e.allocatedAtMono < placeholderCutoff {
				delete(m.sessions, id)
			}
			continue
		}
		if idleSince(e, cutoff) {
			idle = append(idle, idleEntry{id: id, e: e})
		}
	}
	exempt := m.reapExempt
	m.mu.Unlock()
	if len(idle) == 0 {
		return
	}
	if exempt != nil {
		idle = slices.DeleteFunc(idle, func(c idleEntry) bool { return exempt(c.id) })
	}
	m.mu.Lock()
	victims := make([]*Entry, 0, len(idle))
	for _, c := range idle {
		if m.sessions[c.id] != c.e || !idleSince(c.e, cutoff) {
			continue // closed, replaced or active again meanwhile
		}
		victims = append(victims, c.e)
		m.removeLocked(c.id, c.e)
	}
	m.mu.Unlock()
	// Tell each reaped peer its session is gone while the keys can
	// still seal the CloseSession StatusReport, then resume mDNS
	// broadcast for peers left with zero sessions so they rediscover
	// the bridge instead of retransmitting into a dead session.
	// Mirrors matter.js ExchangeManager.ts:767/716-726 (gracefulClose →
	// #sendCloseSession) + DeviceAdvertiser.ts:132-149.
	m.notifyGracefulClose(victims, time.Time{})
	closeStaleEntries(victims)
	m.fireEvicted(victims, EvictedIdle)
	m.fireOnSessionClose(victims)
	m.fireReannounceIfPeerGone(victims, PeerGoneClosed)
}

// idleSince reports whether e's last activity — its creation when it
// never carried a message (a commissioning still in flight is inside the
// timeout) — lies before cutoff, a reading of the clock's monotonic time.
// An entry without either time is never idle.
func idleSince(e *Entry, cutoff time.Duration) bool {
	last, active := e.lastActivityMonotonic()
	if !active {
		if e.CreatedAt().IsZero() {
			return false
		}
		last = e.CreatedAtMonotonic()
	}
	return last < cutoff
}

// PersistResumption stores rec so a returning peer can resume via
// Sigma1.ResumptionID. rec.ResumptionID must be 16 bytes and
// rec.SharedSecret 32. rec.CASEAuthTags carries the CASE Authenticated
// Tags from the peer's verified NOC — the resume path re-grants them
// without re-validating the NOC, so dropping them here silently strips
// CAT-scoped ACL privilege from every resumed session. rec.SessionParameters
// are the peer's session parameters of the session the record resumes
// (zero = absent): the one record per peer a CASE client resumes from too
// (client/handshake.StoreResumption). Called from the CASE responder's
// completion after every established session. Mirrors matter.js
// packages/protocol/src/session/case/CaseServer.ts:226
// `this.#sessions.saveResumptionRecord(cx.resumptionRecord)` (the full
// handshake's save :367); matter.js's responder saves the session
// parameters with the record (CaseServer.ts:362 at effbe2151,
// `sessionParameters: secureSession.parameters`).
func (m *Manager) PersistResumption(ctx context.Context, rec store.ResumptionRecord) error {
	return m.store.UpsertResumption(ctx, rec)
}

// LookupResumption finds the resumption record by id only.
func (m *Manager) LookupResumption(ctx context.Context, resumptionID []byte) (store.ResumptionRecord, error) {
	return m.store.GetResumptionByID(ctx, resumptionID)
}

// GenerateResumptionID returns a fresh 16-byte random id from
// crypto/rand. Production callers use this to assign Sigma2's
// ResumptionID field.
func GenerateResumptionID() ([]byte, error) {
	out := make([]byte, 16)
	if _, err := rand.Read(out); err != nil {
		return nil, fmt.Errorf("operational: generate resumption id: %w", err)
	}
	return out, nil
}

// allocateIDLocked walks 1..0xFFFE for the next free session id. The
// caller must hold m.mu in write mode.
//
// When every id is taken it reclaims the oldest placeholder — an id
// staked for a handshake that never completed — rather than refusing
// the allocation, so a burst of aborted handshakes cannot lock out
// every later CASE exchange. Mirrors matter.js
// packages/protocol/src/session/SessionManager.ts:627-645 at effbe2151
// (`getNextAvailableSessionId` falls back to `findOldestInactiveSession`
// and reuses its id). We stop at placeholders and never evict a live
// session here: closing one has to run its graceful-close cascade
// outside this lock, so [Manager.AllocateStake] does that after this returns
// [ErrSessionExhausted] (review II, R2-P3-admin-05); see
// notes/parity/by_design.md BD-Matter-CASE-IDExhaustionEvictsPlaceholdersOnly.
func (m *Manager) allocateIDLocked() (datatype.SessionID, error) {
	const maxID = datatype.SessionID(SessionIDSpace)
	// The table holds ids 1..maxID only, so below that size an id is free
	// and the walk finds it; at that size there is none to find, and the
	// walk is skipped (review II, R2-P3-lan-dev-02).
	if len(m.sessions) < int(maxID) {
		for range maxID {
			id := m.nextID
			m.nextID++
			if m.nextID == 0 || m.nextID > maxID {
				m.nextID = 1
			}
			if _, in := m.sessions[id]; !in && id != 0 {
				return id, nil
			}
		}
	}
	// The oldest placeholder, from the front of the queue AllocateStake
	// appends to in allocation order: references that no longer stake
	// their id are dropped on the way, each once.
	for len(m.placeholders) > 0 {
		ref := m.placeholders[0]
		m.placeholders = m.placeholders[1:]
		if m.stakes(ref) {
			delete(m.sessions, ref.id)
			return ref.id, nil
		}
	}
	return 0, ErrSessionExhausted
}

// SessionInfo is a read-only view of one secure session, for operator
// diagnostics. It deliberately carries no key material, no attestation
// challenge and no session object — only what answers "is this
// controller still talking to us, and when did it last".
type SessionInfo struct {
	// SessionID is the local 16-bit identifier carried in the message
	// header of every encrypted exchange with this peer.
	SessionID datatype.SessionID
	// FabricIndex is the fabric the session belongs to. Zero means a
	// PASE session, which exists only during commissioning.
	FabricIndex datatype.FabricIndex
	// PeerNodeID / LocalNodeID identify the two ends of the session.
	PeerNodeID  datatype.NodeID
	LocalNodeID datatype.NodeID
	// IsPASE marks a session from the commissioning handshake rather
	// than an operational (CASE) one. It survives the fabric adoption
	// that AddNOC performs, so it stays true for the commissioning
	// session even once it carries a fabric index.
	IsPASE bool
	// LastActivity is when this session last carried traffic in either
	// direction; LastPeerActivity only counts what the peer sent. The
	// difference is what distinguishes "we keep reporting into a void"
	// from "the controller is still there" — an idle peer with recent
	// local activity is exactly the shape of a controller that went
	// away without closing its session.
	LastActivity     time.Time
	LastPeerActivity time.Time
	// PeerIdleIntervalMs, PeerActiveIntervalMs and PeerActiveThresholdMs
	// are the intervals the peer advertised in its handshake
	// ([Entry.PeerMRPIntervals]); 0 when it advertised none.
	PeerIdleIntervalMs, PeerActiveIntervalMs, PeerActiveThresholdMs uint32
}

// SessionTableOccupancy is how much of the session-id space the bridge
// currently holds, split by what holds it.
//
// The split is the point. A reserved id is one [Manager.AllocateStake]
// staked for a handshake that announced it in Sigma2 and never reached
// key derivation; it appears in no session list, survives for
// [PlaceholderIDTTL], and is the only shape in which the 16-bit space
// actually drains. Reporting it as a session would claim a controller is
// connected; leaving it out entirely hides the drain.
type SessionTableOccupancy struct {
	// Live counts sessions with key material installed.
	Live int
	// Reserved counts ids staked by a handshake that has not completed.
	Reserved int
	// Held counts the ids another session table of the node holds for
	// sessions of its own ([Manager.HoldStake]).
	Held int
	// Capacity is the size of the allocator's id space.
	Capacity int
}

// Free returns the ids neither a live session, a staked handshake nor
// another table's session holds. Never negative.
func (o SessionTableOccupancy) Free() int {
	free := o.Capacity - o.Live - o.Reserved - o.Held
	if free < 0 {
		return 0
	}
	return free
}

// Occupancy returns a snapshot of the session table's id usage.
func (m *Manager) Occupancy() SessionTableOccupancy {
	m.mu.RLock()
	defer m.mu.RUnlock()
	occ := SessionTableOccupancy{Capacity: SessionIDSpace}
	for _, e := range m.sessions {
		switch {
		case e == nil:
			continue
		case e.held != nil:
			occ.Held++
		case e.session == nil:
			occ.Reserved++
		default:
			occ.Live++
		}
	}
	return occ
}

// SessionIDsForPeer returns the ids of the live established sessions
// currently bound to (fabricIndex, peerNodeID), ordered by id. Staked ids
// are excluded: they carry no peer; so are sessions still establishing,
// which a picker does not hand out (matter.js maybeSessionFor reads the
// established set, packages/protocol/src/session/SessionManager.ts:683-700
// at effbe2151).
//
// Opening a session does not close the peer's earlier ones: only a
// session the peer establishes beyond [MaxSessionsPerPeer] closes its
// least recently active ones ([Manager.evictExcessPeerSessionsLocked]),
// so the list can hold several ids, and the bridge picks among them
// (bridge/case_initiator.go, the fallback when the registry has no
// [Manager.NewestSessionForPeer]).
func (m *Manager) SessionIDsForPeer(fabricIndex datatype.FabricIndex, peerNodeID datatype.NodeID) []datatype.SessionID {
	m.mu.RLock()
	var out []datatype.SessionID
	for _, e := range m.sessions {
		if e == nil || e.session == nil || e.establishing {
			continue
		}
		if e.FabricIndex() == fabricIndex && e.session.PeerNodeID() == peerNodeID {
			out = append(out, e.sessionID)
		}
	}
	m.mu.RUnlock()
	slices.Sort(out)
	return out
}

// NewestSessionForPeer returns the id of the live session with
// (fabricIndex, peerNodeID) the peer sent on last, among those usable
// accepts (nil accepts every one); false when none qualifies. Ties go to
// the higher id. usable runs without the manager's lock held, so it may
// call back into the manager.
//
// usable is asked about the candidates one at a time, newest first, and
// not again once it answered true: the id returned is the one of that
// last call. A caller may so keep what usable found for the id it
// accepted (bridge livePeerLink does) without comparing ids.
//
// Mirrors matter.js packages/protocol/src/peer/Peer.ts:572-592 at effbe2151
// (newestSession: the highest activeTimestamp among the sessions neither
// closing nor peer-lost, optionally of one channel type — here usable's
// part); activeTimestamp moves only when a message is received
// (packages/protocol/src/session/Session.ts:142-147), the stamp
// [Entry.MarkActiveRx] moves. A closed session is not in the table, so it
// is never a candidate, nor is a session still establishing: matter.js's
// pickers read the established set (maybeSessionFor,
// packages/protocol/src/session/SessionManager.ts:683-700 at effbe2151; the
// isEstablishing table, NodeSession.ts:214-217), so a request is not
// routed onto a session whose handshake has not completed.
func (m *Manager) NewestSessionForPeer(fabricIndex datatype.FabricIndex, peerNodeID datatype.NodeID, usable func(id datatype.SessionID) bool) (datatype.SessionID, bool) {
	type candidate struct {
		id   datatype.SessionID
		mono time.Duration
	}
	var cands []candidate
	m.mu.RLock()
	for _, e := range m.sessions {
		if e == nil || e.session == nil || e.establishing {
			continue
		}
		if e.FabricIndex() != fabricIndex || e.session.PeerNodeID() != peerNodeID {
			continue
		}
		e.mu.Lock()
		mono := e.lastPeerActivityMono
		e.mu.Unlock()
		cands = append(cands, candidate{id: e.sessionID, mono: mono})
	}
	m.mu.RUnlock()
	sort.Slice(cands, func(i, j int) bool {
		if cands[i].mono != cands[j].mono {
			return cands[i].mono > cands[j].mono
		}
		return cands[i].id > cands[j].id
	})
	for _, c := range cands {
		if usable == nil || usable(c.id) {
			return c.id, true
		}
	}
	return 0, false
}

// Sessions returns a snapshot of every open session, ordered by session
// id so repeated calls read consistently.
//
// It exists because the daemon tracks per-session liveness that nothing
// could see: the reaper consumed it internally and no operator surface
// could answer whether a controller was still connected. The snapshot is
// a copy — callers cannot reach the session keys through it.
//
// A session still establishing is not listed: matter.js's
// getActiveSessionInformation reads the established set
// (packages/protocol/src/session/SessionManager.ts:1145-1149 at effbe2151).
func (m *Manager) Sessions() []SessionInfo {
	m.mu.RLock()
	out := make([]SessionInfo, 0, len(m.sessions))
	for _, e := range m.sessions {
		if e == nil || e.session == nil || e.establishing {
			continue
		}
		e.mu.Lock()
		info := SessionInfo{
			SessionID:        e.sessionID,
			FabricIndex:      e.fabricIndex,
			PeerNodeID:       e.session.PeerNodeID(),
			LocalNodeID:      e.session.LocalNodeID(),
			IsPASE:           e.isPase,
			LastActivity:     wallAsNow(e.clock, e.lastActivity, e.lastActivityMono),
			LastPeerActivity: wallAsNow(e.clock, e.lastPeerActivity, e.lastPeerActivityMono),

			PeerIdleIntervalMs:    e.peerIdleIntervalMs,
			PeerActiveIntervalMs:  e.peerActiveIntervalMs,
			PeerActiveThresholdMs: e.peerActiveThresholdMs,
		}
		e.mu.Unlock()
		out = append(out, info)
	}
	m.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool { return out[i].SessionID < out[j].SessionID })
	return out
}

// wallAsNow is stamp as the wall clock reads it now: the monotonic
// reading mono carried over the clock's current wall-clock offset, so a
// step since the stamp moves the exposed time with the clock — matter.js
// Session.ts:154-162 wallClockActivity. A zero stamp (no traffic yet)
// stays zero.
func wallAsNow(clk clock.Clock, stamp time.Time, mono time.Duration) time.Time {
	if stamp.IsZero() {
		return time.Time{}
	}
	return clock.WallOf(clk, mono)
}
