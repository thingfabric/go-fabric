// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridge

import (
	"log/slog"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im/subscription"
)

// SessionSuperseded tells the bridge that secure session newerID, just
// established, supersedes olderID: a CASE session of the same subscriber
// with the same CASE Authenticated Tags. The host calls it from the session
// registry's supersession hook (operational.Manager.SetOnSessionSuperseded),
// which fires before the eviction that establishment causes closes
// anything. The subscriptions of olderID move onto newerID in the attached
// subscription manager ([subscription.Manager.MoveSession]) and their
// routes with them: each reports on newerID from its next report on, keeps
// its id, request and intervals, and starts its count of failed updates
// again. olderID stays open; its close no longer reaches the moved
// subscriptions. A report already under way on olderID that fails there
// is not counted and is resent at once on newerID.
//
// Mirrors matter.js packages/node/src/node/server/ServerSubscription.ts
// :819-834 at effbe2151 (#follow: the session changes, the subscription
// joins the newer session, #sendUpdateErrorCounter = 0 — "Failures on the
// former session say nothing about the new one") and :569-577 (a failure on
// the session it left is no error count, the update is resent at once).
// Calling it for sessions that carry no subscription is a no-op.
//
// The hook names both sessions by id outside the registry's lock, so the
// method checks what it can: nothing moves when newerID resolves to
// another fabric or subject node than the subscriptions on olderID, and
// what moved onto a newerID the session lookup no longer holds — closed
// before the move, its close hook already run — is closed here.
func (b *Bridge) SessionSuperseded(olderID, newerID datatype.SessionID) {
	if olderID == newerID {
		return
	}
	// The manager moves first, then the routes of the subscriptions it
	// moved. A route stored meanwhile — the capture after a Subscribe or a
	// Restore — is re-pointed by whichever of this loop and
	// [Bridge.followMovedSession] runs after it: both take updateMu
	// after the manager's move. The manager's change hook fires outside
	// the bridge's locks.
	m := b.subscriptionManagerLocked()
	if m == nil {
		return
	}
	if !b.supersedingSubjectMatches(m, olderID, newerID) {
		return
	}
	ids := m.MoveSession(olderID, newerID)
	// A newer session closed between its establishment and this call has
	// had its close hook already, which found nothing on it yet: what just
	// moved onto it closes here, as the close would have closed it. Read
	// after the move, so a close after this point finds the moved
	// subscriptions itself.
	if len(ids) > 0 && !b.sessionLive(newerID) {
		m.CloseSession(newerID)
		return
	}
	var moved int
	b.reports.withUpdateLock(func() {
		for _, subID := range ids {
			if b.followMovedSessionLocked(m, subID) {
				moved++
			}
		}
	})
	if moved > 0 && b.logger != nil {
		b.logger.Debug("matter.subscribe.session_superseded",
			slog.Int("from_session_id", int(olderID)),
			slog.Int("to_session_id", int(newerID)),
			slog.Int("subscription_count", moved))
	}
}

// sessionLive reports whether the session lookup still holds sessionID, or
// another stack of the node does ([Bridge.AddForeignSession]).
// The nil branch is defensive only: AttachSessionLookup installs
// noopSessionLookup for a nil lookup, which always misses, and a bridge
// with that lookup has no secure session to move.
func (b *Bridge) sessionLive(sessionID datatype.SessionID) bool {
	if b.routes.foreignSession(sessionID) != nil {
		return true
	}
	b.mu.RLock()
	sessions := b.sessions
	b.mu.RUnlock()
	if sessions == nil {
		return true
	}
	_, ok := sessions.Lookup(sessionID)
	return ok
}

// supersedingSubjectMatches reports whether newerID's fabric and subject
// node are those of every subscription on olderID. The session registry
// established newerID as a session of the same subject, but the hook names
// both by id outside its lock: an id freed and allocated again in between
// would name another subject's session, and nothing moves onto it.
//
// A newerID the session lookup still holds is judged on one read of its
// descriptor ([SessionDescriptorResolver]): it takes nothing when it is a
// PASE session, is not a CASE session either, has no fabric in 1..254, or
// names subject node 0 — matter.js supersedes only with a CASE session of
// the same peer (packages/protocol/src/session/SessionManager.ts:1242-1250
// at effbe2151: !newer.isPase && newer.peerIs(older.peerAddress)), and a
// PASE session the node facade adopted onto a fabric keeps peer node 0.
// Only a newerID the lookup no longer holds passes (what moves onto it is
// closed by [Bridge.SessionSuperseded]); one it holds but does not
// describe has no subject and takes nothing — matter.js supersedes only on
// a positive match (SessionManager.ts:1242-1244 at effbe2151).
func (b *Bridge) supersedingSubjectMatches(m *subscription.Manager, olderID, newerID datatype.SessionID) bool {
	if !b.sessionLive(newerID) {
		return true
	}
	d, ok := b.describeSession(newerID)
	if !ok {
		b.logSupersessionRefused(olderID, newerID, "undescribed")
		return false
	}
	if d.AuthMode == datatype.AuthModePASE {
		b.logSupersessionRefused(olderID, newerID, "pase")
		return false
	}
	fabricIndex, nodeID := d.Fabric, d.PeerNodeID
	if !fabricIndex.IsValid() {
		b.logSupersessionRefused(olderID, newerID, "no_fabric")
		return false
	}
	if d.AuthMode != datatype.AuthModeCASE || nodeID == 0 {
		b.logSupersessionRefused(olderID, newerID, "no_subject")
		return false
	}
	for _, info := range m.Snapshot() {
		if info.SessionID == olderID && (info.FabricIndex != fabricIndex || info.PeerNodeID != nodeID) {
			if b.logger != nil {
				b.logger.Warn("matter.subscribe.session_superseded.subject_mismatch",
					slog.Int("from_session_id", int(olderID)),
					slog.Int("to_session_id", int(newerID)),
					slog.Int("subscription_id", int(info.ID)))
			}
			return false
		}
	}
	return true
}

// logSupersessionRefused records a supersession whose newer session
// cannot take a subscription.
func (b *Bridge) logSupersessionRefused(olderID, newerID datatype.SessionID, reason string) {
	if b.logger != nil {
		b.logger.Warn("matter.subscribe.session_superseded.refused",
			slog.Int("from_session_id", int(olderID)),
			slog.Int("to_session_id", int(newerID)),
			slog.String("reason", reason))
	}
}

// supersededTarget is target re-pointed at newerID. The subject — fabric,
// node id, CATs — is the same on newerID by the supersession rule, and the
// address is read per session at every send ([Bridge.currentPeerAddr]);
// the fallback address becomes newerID's. Either session may be one another
// stack of the node keeps ([Bridge.routeOnSession]). The DestNodeID echo
// (peerSourceNodeID) stays: it names the subscriber's node, which newerID
// shares. Ongoing reports open a fresh exchange each, so the Subscribe
// exchange the route remembers is not used on newerID.
func (b *Bridge) supersededTarget(target subTarget, newerID datatype.SessionID) subTarget {
	target.src = b.routeOnSession(newerID, target.src)
	target.sessionID = newerID
	return target
}

// followMovedSession re-points subID's route at the session the
// subscription reports on when it moved there before the route was stored
// — a supersession between the manager's Subscribe or Restore and the
// route's capture.
func (b *Bridge) followMovedSession(m *subscription.Manager, subID uint32) {
	if m == nil {
		return
	}
	b.reports.withUpdateLock(func() { b.followMovedSessionLocked(m, subID) })
}

// followMovedSessionLocked re-points subID's route at the session the
// subscription reports on in m, when it differs, and starts the count of
// failed updates again; it reports whether it did. The caller holds
// updateMu.
func (b *Bridge) followMovedSessionLocked(m *subscription.Manager, subID uint32) bool {
	sub, err := m.Get(subID)
	if err != nil {
		return false
	}
	raw, ok := b.reports.loadTarget(subID)
	if !ok {
		return false
	}
	target, ok := raw.(subTarget)
	current := sub.CurrentSessionID()
	if !ok || current == target.sessionID {
		return false
	}
	b.reports.storeTarget(subID, b.supersededTarget(target, current))
	// Failures on the former session say nothing about the new one
	// (matter.js ServerSubscription.ts:830-831 at effbe2151).
	b.reports.clearSendErrorsLocked(subID)
	return true
}

// requeueLeftSession owes what a report carried again after it failed on
// a session sub has left since it went out: no failed update is counted —
// neither the bridge's count nor the subscription's — and the subscription
// engine resends it at once on the session sub reports on now
// ([subscription.Subscription.RequeueAbortedAttributes]). Mirrors matter.js
// packages/node/src/node/server/ServerSubscription.ts:569-577 at effbe2151
// (#requeueUpdate, #sendNextUpdateImmediately, no #sendUpdateErrorCounter).
func (b *Bridge) requeueLeftSession(sub *subscription.Subscription, owed *owedReport, op string, err error) {
	if b.logger != nil {
		b.logger.Debug("matter.tx.subscribe."+op+".left_session",
			slog.Int("subscription_id", int(sub.ID)),
			slog.Any("err", err))
	}
	owed.requeueAborted(sub)
}

// leftSession reports whether subID's route has moved off sessionID, the
// session one of its reports went out on, since that report was sent: a
// failure there says nothing about the session the subscription reports
// on now. Mirrors matter.js
// packages/node/src/node/server/ServerSubscription.ts:569-577 at effbe2151
// (sentOn !== this.session).
func (b *Bridge) leftSession(subID uint32, sessionID datatype.SessionID) bool {
	raw, ok := b.reports.loadTarget(subID)
	if !ok {
		return false
	}
	target, ok := raw.(subTarget)
	return ok && target.sessionID != sessionID
}
