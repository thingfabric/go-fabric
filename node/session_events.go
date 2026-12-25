// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/node/src/behavior/system/sessions/SessionsBehavior.ts (matter.js) — pin lifts are followed function by function.

package node

import (
	"context"
	"maps"
	"slices"
	"sync"

	"thingfabric.dev/go-fabric/datatype"
)

// sessionEvents turns the session table's and the subscription engine's
// changes into the Observers' session hooks, as matter.js's
// SessionsBehavior turns its SessionManager's (packages/node/src/behavior/
// system/sessions/SessionsBehavior.ts:50-95 at effbe2151): a CASE session
// is announced when it opens and remembered, so its close and its
// subscription changes are reported only for a session that was
// announced; a PASE session is never.
type sessionEvents struct {
	// n is the node, set once New built the security layer.
	n *Node

	// mu guards known and announcing.
	mu sync.Mutex
	// known are the announced sessions, by id — matter.js's
	// state.sessions.
	known map[datatype.SessionID]SessionInfo
	// announcing are the sessions opened is announcing, by id; true once
	// a close arrived meanwhile, which opened then reports after the open.
	announcing map[datatype.SessionID]bool
}

// info is the session id as the facade reports it now; ok is false for a
// session the table does not hold.
func (e *sessionEvents) info(id datatype.SessionID) (SessionInfo, bool) {
	n := e.n
	if n == nil || n.sec == nil {
		return SessionInfo{}, false
	}
	subs := n.subscriptionIDs()
	for _, s := range n.sec.sessions.Sessions() {
		if s.SessionID == id {
			return sessionInfoOf(s, subs[id], n.Clock().Now()), true
		}
	}
	return SessionInfo{}, false
}

// opened announces a session a handshake established (#sessionOpened,
// SessionsBehavior.ts:58-65): a PASE session is skipped. The session can
// close on another goroutine at any point: one that closed before opened
// recorded it — the table no longer holds it then, and closed found
// nothing to report — is dropped unannounced, and one that closes while
// its open is announced is reported closed after the open, so every
// observer sees an open before its close and no session stays recorded
// as open (TestSessionClosedWhileOpenedRecordsItLeavesNoOpenSession,
// TestSessionClosedDuringItsOpenHookReportsOpenBeforeClose).
func (e *sessionEvents) opened(id datatype.SessionID) {
	info, ok := e.info(id)
	if !ok || info.PASE {
		return
	}
	e.mu.Lock()
	if e.known == nil {
		e.known = map[datatype.SessionID]SessionInfo{}
	}
	if e.announcing == nil {
		e.announcing = map[datatype.SessionID]bool{}
	}
	e.known[id] = info
	e.announcing[id] = false
	e.mu.Unlock()
	// The table drops a session before its close hook runs: one gone now
	// closed before or while it was recorded.
	if !e.inTable(id) {
		e.mu.Lock()
		delete(e.known, id)
		delete(e.announcing, id)
		e.mu.Unlock()
		return
	}
	if n := e.n; n != nil {
		n.operationalConnected(info.FabricIndex)
		if n.pairRec != nil {
			n.pairRec.caseOpened(uint8(info.FabricIndex))
		}
		if n.reachRec != nil {
			n.reachRec.sessionOpened(info)
		}
	}
	e.emit("session_opened", info, func(o Observers) func(context.Context, SessionInfo) { return o.OnSessionOpened })
	e.mu.Lock()
	closedMeanwhile := e.announcing[id]
	delete(e.announcing, id)
	last := e.known[id]
	if closedMeanwhile {
		delete(e.known, id)
	}
	e.mu.Unlock()
	if closedMeanwhile {
		last = e.recounted(last)
		e.reachClosed(last)
		e.emit("session_closed", last, func(o Observers) func(context.Context, SessionInfo) { return o.OnSessionClosed })
	}
}

// inTable reports whether the session table still holds id.
func (e *sessionEvents) inTable(id datatype.SessionID) bool {
	n := e.n
	if n == nil || n.sec == nil {
		return false
	}
	_, err := n.sec.sessions.Get(id)
	return err == nil
}

// recounted is info with the subscriptions its session has now: none once it
// closed, whose subscriptions end before the close is reported
// ([thingfabric.dev/go-fabric/im/subscription.Manager.CloseSession], which
// reports no change of its own).
// matter.js converts the closed session at that moment too, after its
// subscriptions left it (#convertToExposedSession, SessionsBehavior.ts:73;
// closeSubscriptions(), NodeSession.ts:498, before the session leaves the
// manager's registeredSessions, NodeSession.ts:503, at effbe2151).
func (e *sessionEvents) recounted(info SessionInfo) SessionInfo {
	if n := e.n; n != nil && n.sec != nil && n.sec.subs != nil {
		ids := n.subscriptionIDs()[info.ID]
		info.Subscriptions, info.SubscriptionIDs = len(ids), ids
	}
	return info
}

// closed reports an announced session's close with its last state
// (#sessionClosed, SessionsBehavior.ts:67-74); a session whose open is
// still being announced has its close reported by opened, after the open.
func (e *sessionEvents) closed(id datatype.SessionID) {
	e.mu.Lock()
	if _, pending := e.announcing[id]; pending {
		e.announcing[id] = true
		e.mu.Unlock()
		return
	}
	info, ok := e.known[id]
	delete(e.known, id)
	e.mu.Unlock()
	if !ok {
		return
	}
	info = e.recounted(info)
	e.reachClosed(info)
	e.emit("session_closed", info, func(o Observers) func(context.Context, SessionInfo) { return o.OnSessionClosed })
}

// subscriptionsChanged reports an announced session's new subscription
// count (#subscriptionsChanged, SessionsBehavior.ts:76-95).
func (e *sessionEvents) subscriptionsChanged(id datatype.SessionID) {
	e.mu.Lock()
	info, ok := e.known[id]
	e.mu.Unlock()
	if !ok {
		return
	}
	if now, live := e.info(id); live {
		info = now
	} else {
		info = e.recounted(info)
	}
	e.mu.Lock()
	if _, still := e.known[id]; still {
		e.known[id] = info
	}
	e.mu.Unlock()
	if n := e.n; n != nil && n.pairRec != nil && info.Subscriptions > 0 {
		n.pairRec.subscribed(uint8(info.FabricIndex))
	}
	e.emit("subscriptions_changed", info, func(o Observers) func(context.Context, SessionInfo) { return o.OnSubscriptionsChanged })
}

// fabricStays reports the subscription changes of the announced sessions of
// fabricIndex that the flush of the leaving fabric kept silent
// ([thingfabric.dev/go-fabric/im/subscription.Manager.OnSessionSubscriptionsChanged]):
// the store refused to remove the fabric, so no close of the sessions tells
// them.
func (e *sessionEvents) fabricStays(fabricIndex datatype.FabricIndex) {
	e.mu.Lock()
	told := map[datatype.SessionID][]uint32{}
	for id := range e.known {
		if info := e.known[id]; info.FabricIndex == fabricIndex {
			told[id] = slices.Sorted(slices.Values(info.SubscriptionIDs))
		}
	}
	e.mu.Unlock()
	for _, id := range slices.Sorted(maps.Keys(told)) {
		if now, live := e.info(id); live && !slices.Equal(slices.Sorted(slices.Values(now.SubscriptionIDs)), told[id]) {
			e.subscriptionsChanged(id)
		}
	}
}

// emit runs every observer's hook for event, after the facade's own
// handling, as the other Observers run. The session table's hooks carry
// no request, so the hook gets the node's run values ([Node.runValues]).
func (e *sessionEvents) emit(event string, info SessionInfo, hook func(Observers) func(context.Context, SessionInfo)) {
	n := e.n
	if n == nil {
		return
	}
	ctx := n.runValues()
	for _, o := range n.observerList() {
		if fn := hook(o); fn != nil {
			observe(n.logger, event, func() { fn(ctx, info) })
		}
	}
}

// reachClosed hands the reachability recorder a closed session's last
// state.
func (e *sessionEvents) reachClosed(info SessionInfo) {
	if n := e.n; n != nil && n.reachRec != nil {
		n.reachRec.sessionClosed(info)
	}
}
