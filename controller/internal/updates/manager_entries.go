// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/node/src/behavior/system/software-update/SoftwareUpdateManager.ts (matter.js) — pin lifts are followed function by function.

// The queue entries' state: version changes, failure, completion, events.

package updates

import (
	"log/slog"
	"slices"
	"time"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/client/peer"
	mattercore "thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/controller/softwareupdate"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/pairsignal"
)

func (m *Manager) indexOfLocked(p exchange.PeerAddress) int {
	return slices.IndexFunc(m.queue, func(e *queueEntry) bool { return e.peer == p })
}

// entryOfLocked is the node's queue entry, nil for none (#entryFor,
// SoftwareUpdateManager.ts:595-597 at 2fc8945be).
func (m *Manager) entryOfLocked(p exchange.PeerAddress) *queueEntry {
	if i := m.indexOfLocked(p); i >= 0 {
		return m.queue[i]
	}
	return nil
}

// onSoftwareVersionChanged is #onSoftwareVersionChanged: a startUp of the
// reboot the provider already handled is suppressed; a version below the
// target after a startUp of an applying update fails it; the target's version
// or a higher one completes it; a version below resets an update that is
// underway, and the queue runs.
//
// Mirrors matter.js packages/node/src/behavior/system/software-update/SoftwareUpdateManager.ts:1035-1089
// at 2fc8945be (#onSoftwareVersionChanged).
func (m *Manager) onSoftwareVersionChanged(p exchange.PeerAddress, newVersion uint32, isStartUp bool) {
	m.mu.Lock()
	if isStartUp {
		if suppressed, ok := m.startUpSuppress[p]; ok {
			delete(m.startUpSuppress, p)
			var current datatype.SessionID
			var have bool
			if m.cfg.SessionID != nil {
				m.mu.Unlock()
				current, have = m.cfg.SessionID(p)
				m.mu.Lock()
			}
			if have && current == suppressed {
				m.mu.Unlock()
				return
			}
		}
	}
	e := m.entryOfLocked(p)
	if e == nil {
		m.mu.Unlock()
		return
	}
	previous, target := e.phase.status(), e.TargetSoftwareVersion
	if newVersion < target && isStartUp && previous != nil && *previous == mattercore.OTAUpdateApplying {
		m.log.Warn("ota.manager.apply_failed_reboot", slog.String("node", peerString(p)),
			slog.Uint64("version", uint64(newVersion)), slog.Uint64("target", uint64(target)))
		m.signal(p, pairsignal.OTAAppliedBelowStartUp, newVersion, target)
		m.failUpdateLocked(e)
		m.unlock()
		return
	}
	if newVersion >= target {
		m.log.Info("ota.manager.updated", slog.String("node", peerString(p)), slog.Uint64("version", uint64(newVersion)))
		m.completeUpdateLocked(e, newVersion)
		m.unlock()
		return
	}
	m.log.Info("ota.manager.below_target", slog.String("node", peerString(p)),
		slog.Uint64("version", uint64(newVersion)), slog.Uint64("target", uint64(target)))
	// Already announced again after this reboot's other event
	// (SoftwareUpdateManager.ts:1081 at 2fc8945be).
	if e.phase.underway() {
		m.log.Info("ota.manager.version_change_clears_progress", slog.String("node", peerString(p)))
		m.resetEntryProgressLocked(e)
	}
	m.requestQueueRunLocked()
	m.unlock()
}

// onSubscribedAfterApply catches the device that came back without a startUp
// event: subscribed anew, past its restart deadline, and still on the old
// version, so the apply failed (#onSubscribedAfterApply,
// SoftwareUpdateManager.ts:1091-1118 at 2fc8945be).
func (m *Manager) onSubscribedAfterApply(p exchange.PeerAddress, n *client.Node) {
	if st, ok := basicInformation(n); ok {
		m.subscribedAfterApply(p, st.SoftwareVersion)
	}
}

// subscribedAfterApply is onSubscribedAfterApply over the version the
// node reports: an update in progress whose attempt applies, resubscribed
// after its restart deadline below the target, failed.
//
// Mirrors matter.js packages/node/src/behavior/system/software-update/SoftwareUpdateManager.ts:1091-1118 at 2fc8945be
// (#onSubscribedAfterApply).
func (m *Manager) subscribedAfterApply(p exchange.PeerAddress, version uint32) {
	m.mu.Lock()
	e := m.entryOfLocked(p)
	if e == nil || e.phase.state != phaseProgress {
		m.mu.Unlock()
		return
	}
	ph := e.phase
	var since time.Time
	var delay time.Duration
	if ph.attempt != nil {
		since, delay = ph.attempt.LastActivity(), ph.attempt.ApplyDelay()
	}
	if s := ph.status(); s == nil || *s != mattercore.OTAUpdateApplying ||
		m.clock.Now().Before(since.Add(peer.RebootReturnTimeout(delay))) || version >= e.TargetSoftwareVersion {
		m.mu.Unlock()
		return
	}
	m.log.Warn("ota.manager.apply_failed_resubscribed", slog.String("node", peerString(p)), slog.Uint64("version", uint64(version)))
	m.signal(p, pairsignal.OTAAppliedBelowResub, version, e.TargetSoftwareVersion)
	m.failUpdateLocked(e)
	m.unlock()
}

// failUpdateLocked ends the entry's update as failed: the announcement is
// aborted, the startUp suppression dropped, the attempt the entry follows
// Cancelled when it applies and ended, and the entry waits as queued. Without
// a consent the entry leaves with updateFailed; else the first failure of the
// consent's version sets failedAt and reports updateFailed, a later one of
// that version is not reported again, a failure of another version is, and the
// entry goes on with the version consented to. The queue runs afterwards. m.mu
// is held.
//
// Mirrors matter.js packages/node/src/behavior/system/software-update/SoftwareUpdateManager.ts:1142-1174
// at 2fc8945be (#failUpdate).
func (m *Manager) failUpdateLocked(e *queueEntry) {
	p, failed, ph := e.peer, e.Target, e.phase
	m.abortAnnouncementLocked(e)
	delete(m.startUpSuppress, p)
	if ph.state == phaseProgress && ph.attempt != nil {
		m.attempts.Fail(ph.attempt)
	}
	e.phase = &updatePhase{state: phaseQueued}
	if c := m.consents[p]; c == nil {
		m.dequeueLocked(e, softwareupdate.UpdateFailed, softwareupdate.ErrNotApplied)
	} else {
		if c.TargetSoftwareVersion != failed.TargetSoftwareVersion || c.failedAt.IsZero() {
			m.postOutcomeLocked(softwareupdate.UpdateFailed, p, failed, softwareupdate.ErrNotApplied)
		}
		e.progressEnded = true
		if c.TargetSoftwareVersion == failed.TargetSoftwareVersion && c.failedAt.IsZero() {
			c.failedAt = m.clock.Now()
			m.consentsKept.dirty = true
			m.scheduleExpiryLocked()
		}
		m.retargetLocked(e)
	}
	m.requestQueueRunLocked()
}

// scheduleExpiryLocked keeps one timer for all failed consents, set by the
// oldest. Call it after any change of them. m.mu is held.
//
// Mirrors matter.js packages/node/src/behavior/system/software-update/SoftwareUpdateManager.ts:1176-1190
// at 2fc8945be (#scheduleExpiry).
func (m *Manager) scheduleExpiryLocked() {
	if m.expiryTimer != nil {
		m.expiryTimer.Stop()
		m.expiryTimer = nil
	}
	m.expiryGen++
	if m.closed {
		return
	}
	var next time.Time
	for _, c := range m.consents {
		if !c.failedAt.IsZero() && (next.IsZero() || c.failedAt.Before(next)) {
			next = c.failedAt
		}
	}
	if next.IsZero() {
		return
	}
	gen := m.expiryGen
	delay := max(0, next.Add(failedUpdateRetention).Sub(m.clock.Now()))
	m.expiryTimer = m.clock.AfterFunc(delay, func() { m.expireFailedUpdates(gen) })
}

// expireFailedUpdates is the expiry timer's function: consents older than
// [failedUpdateRetention] since their failure go, and the entries that waited
// on them. It reports only [UpdateConsentChanged] (Go-only). It does not touch
// attempts, so a node at work with an offer may still apply.
//
// Mirrors matter.js packages/node/src/behavior/system/software-update/SoftwareUpdateManager.ts:1192-1214
// at 2fc8945be (#expireFailedUpdates).
func (m *Manager) expireFailedUpdates(gen uint64) {
	m.mu.Lock()
	if gen != m.expiryGen || m.closed {
		m.mu.Unlock()
		return
	}
	m.expiryTimer = nil
	now := m.clock.Now()
	for p, c := range m.consents {
		if c.failedAt.IsZero() || c.failedAt.Add(failedUpdateRetention).After(now) {
			continue
		}
		m.log.Info("ota.manager.failed_update_expired", slog.String("node", peerString(p)))
		delete(m.consents, p)
		m.consentsKept.dirty = true
		m.postConsentChangedLocked(p, c.Target, false)
		if e := m.entryOfLocked(p); e != nil {
			m.dequeueLocked(e, 0, nil)
		}
	}
	m.scheduleExpiryLocked()
	m.requestQueueRunLocked()
	m.unlock()
}

// completeUpdateLocked is called when the node is found to run completed.
// Everything at or below that version is settled, consent and attempts
// included; what is consented to above it is the node's next update. m.mu is
// held.
//
// Mirrors matter.js packages/node/src/behavior/system/software-update/SoftwareUpdateManager.ts:1120-1140
// at 2fc8945be (#completeUpdate).
func (m *Manager) completeUpdateLocked(e *queueEntry, completed uint32) {
	p := e.peer
	m.forgetKnownLocked(p)
	m.dequeueLocked(e, softwareupdate.UpdateDone, nil)
	if c := m.consents[p]; c != nil && c.TargetSoftwareVersion <= completed {
		delete(m.consents, p)
		m.consentsKept.dirty = true
		m.scheduleExpiryLocked()
	}
	for _, a := range m.attempts.Of(mattercore.OTAPeer{FabricIndex: p.FabricIndex, NodeID: p.NodeID}) {
		if v, ok := a.Version(); ok && v <= completed {
			m.attempts.EndAttempt(a)
		}
	}
	m.queueUpdateLocked(p, e.endpoint, e.VendorID, e.ProductID)
}

// resetEntryProgressLocked sends the entry back to the queue behind the fresh
// ones (resetAt is now). m.mu is held.
//
// Mirrors matter.js packages/node/src/behavior/system/software-update/SoftwareUpdateManager.ts:475-480
// at 2fc8945be (#resetEntryProgress).
func (m *Manager) resetEntryProgressLocked(e *queueEntry) {
	m.abortAnnouncementLocked(e)
	e.phase = &updatePhase{state: phaseQueued, resetAt: m.clock.Now()}
	m.retargetLocked(e)
}

// retargetLocked is called after a change of the peer's consents. In
// phaseProgress the attempt decides and the call does nothing; else the entry
// takes the consented version, and starts over if that is another, or goes
// when there is no consent. [UpdateQueued] is Go-only. m.mu is held.
//
// Mirrors matter.js packages/node/src/behavior/system/software-update/SoftwareUpdateManager.ts:482-507
// at 2fc8945be (#retarget).
func (m *Manager) retargetLocked(e *queueEntry) {
	if e.phase.state == phaseProgress {
		return
	}
	c := m.consents[e.peer]
	if c == nil {
		m.dequeueLocked(e, softwareupdate.UpdateFailed, softwareupdate.ErrUpdateCancelled)
		return
	}
	e.VendorID, e.ProductID = c.VendorID, c.ProductID
	e.MaxBDXBlockSize, e.BDXAdditionalMrpDelay = c.MaxBDXBlockSize, c.BDXAdditionalMrpDelay
	if c.TargetSoftwareVersion == e.TargetSoftwareVersion {
		return
	}
	m.log.Info("ota.manager.retarget", slog.String("node", peerString(e.peer)),
		slog.Uint64("from", uint64(e.TargetSoftwareVersion)), slog.Uint64("to", uint64(c.TargetSoftwareVersion)))
	e.TargetSoftwareVersion = c.TargetSoftwareVersion
	m.abortAnnouncementLocked(e)
	e.phase = &updatePhase{state: phaseQueued}
	m.newUpdateLocked(e, true)
}

// newUpdateLocked starts a new report cycle of the entry's Go-only events:
// the marks of [UpdateTransferStarted] and [UpdateTransferProgress] are
// cleared, so the next Downloading reports the transfer started again and
// its progress follows, and queued reports [UpdateQueued]. An entry whose
// attempt applies keeps progressEnded, so no progress follows its
// [UpdateApplying]. m.mu is held.
func (m *Manager) newUpdateLocked(e *queueEntry, queued bool) {
	e.transferStarted, e.progressAt, e.progressLast = false, time.Time{}, 0
	if !e.phase.applying() {
		e.progressEnded = false
	}
	if !queued {
		return
	}
	p, t := e.peer, e.Target
	m.postEventLocked(softwareupdate.UpdateEvent{Kind: softwareupdate.UpdateQueued, Peer: p, Target: t})
}

// isFailedLocked tells the queue and [Manager.QueuedUpdates] to pass the entry
// over: its consent has a failedAt and no attempt runs (phaseProgress).
//
// Mirrors matter.js packages/node/src/behavior/system/software-update/SoftwareUpdateManager.ts:509-515
// at 2fc8945be (#isFailed).
func (m *Manager) isFailedLocked(e *queueEntry) bool {
	c := m.consents[e.peer]
	return e.phase.state != phaseProgress && c != nil && !c.failedAt.IsZero()
}

// targetOfLocked looks up the consented version for the product, false without
// a consent. failedAt is not regarded.
//
// Mirrors matter.js packages/node/src/behavior/system/software-update/SoftwareUpdateManager.ts:517-523
// at 2fc8945be (#targetOf).
func (m *Manager) targetOfLocked(p exchange.PeerAddress, vid datatype.VendorID, pid uint16) (uint32, bool) {
	if c := m.consents[p]; c != nil && c.VendorID == vid && c.ProductID == pid {
		return c.TargetSoftwareVersion, true
	}
	return 0, false
}

// dequeueLocked is the one place an entry is taken out, so that its
// announcement and startUp suppression always go too. kind, if not 0, is
// reported for the peer, with err. m.mu is held.
//
// Mirrors matter.js packages/node/src/behavior/system/software-update/SoftwareUpdateManager.ts:525-537
// at 2fc8945be (#dequeue).
func (m *Manager) dequeueLocked(e *queueEntry, kind softwareupdate.UpdateEventKind, err error) {
	m.abortAnnouncementLocked(e)
	delete(m.startUpSuppress, e.peer)
	m.queue = slices.DeleteFunc(m.queue, func(x *queueEntry) bool { return x == e })
	if kind != 0 {
		m.postOutcomeLocked(kind, e.peer, e.Target, err)
	}
}

// abortAnnouncementLocked cancels the entry's announcement, if one is running
// (#abortAnnouncement, SoftwareUpdateManager.ts:590-593 at 2fc8945be).
func (m *Manager) abortAnnouncementLocked(e *queueEntry) {
	if e.announcement != nil {
		e.announcement.abort(errAnnouncementAborted)
	}
}

// postOutcomeLocked queues [UpdateDone] or [UpdateFailed] of the peer,
// emitted once the change ends (#queueEvent,
// SoftwareUpdateManager.ts:563-569 at 2fc8945be).
func (m *Manager) postOutcomeLocked(kind softwareupdate.UpdateEventKind, p exchange.PeerAddress, t softwareupdate.Target, err error) {
	m.postEventLocked(softwareupdate.UpdateEvent{Kind: kind, Peer: p, Target: t, Err: err})
}

// postUpdateAvailableLocked queues updateAvailable of the peer
// (requestConsentForUpdate, SoftwareUpdateManager.ts:1252-1259 at
// 2fc8945be).
func (m *Manager) postUpdateAvailableLocked(p exchange.PeerAddress, details softwareupdate.SoftwareUpdateInfo, t softwareupdate.Target) {
	m.postEventLocked(softwareupdate.UpdateEvent{Kind: softwareupdate.UpdateAvailable, Peer: p, Target: t, Info: details})
}

// postConsentChangedLocked queues [UpdateConsentChanged] (Go-only).
func (m *Manager) postConsentChangedLocked(p exchange.PeerAddress, t softwareupdate.Target, consented bool) {
	m.postEventLocked(softwareupdate.UpdateEvent{Kind: softwareupdate.UpdateConsentChanged, Peer: p, Target: t, Consented: consented})
}

// requestQueueRunLocked has the running change end with a queue run
// (#triggerQueuedUpdate).
func (m *Manager) requestQueueRunLocked() { m.queueRunPending = true }

// touchLocked records that a change gave p state (seq, touched). m.mu is
// held.
func (m *Manager) touchLocked(p exchange.PeerAddress) {
	m.seq++
	m.touched[p] = m.seq
}

// readPresenceLocked reads the registry with m.mu released and returns, with
// m.mu held again, which peers are gone as of that read: no node has the
// address, and no change gave the peer state after the read began. m.mu
// is held on entry and on return.
func (m *Manager) readPresenceLocked() (gone func(exchange.PeerAddress) bool) {
	snap := m.seq
	m.mu.Unlock()
	present := m.presence()
	m.mu.Lock()
	return func(p exchange.PeerAddress) bool { return !present(p) && m.touched[p] <= snap }
}

// unlock ends a change of the manager's state (#mutate,
// SoftwareUpdateManager.ts:539-561 at 2fc8945be): the attempts the rules
// ended reset the entries that followed them (#endAttempt,
// SoftwareUpdateManager.ts:1216-1227 at 2fc8945be), a queue run the change
// asked for runs — it reads the registry outside m.mu, so m.mu is released
// for that read (readPresenceLocked). The change's events are emitted —
// appended to the observers' queue, which takes their own lock and never
// blocks — before each release of m.mu, so they are queued in the order
// the changes held m.mu, whatever runs between a release and the next
// change: a synchronous Save cannot let a later change's events overtake
// them (the order [controller.SoftwareUpdates].Observe promises). The
// saves and the other post-work run once m.mu is released, on the
// caller. Another operation may take the change's snapshot while m.mu is
// released for the registry; its save is waited for then, so a change is
// saved, or its save has failed, when the call that made it returns.
func (m *Manager) unlock() {
	var post []func()
	var consents, known uint64 // the snapshots that carry the change
	for {
		m.resetEndedLocked()
		if !m.queueRunPending {
			break
		}
		m.queueRunPending = false
		m.emitEventsLocked()
		post = append(post, m.post...)
		m.post = nil
		consents, known = max(consents, m.consentsKept.carrierLocked()), max(known, m.knownKept.carrierLocked())
		m.runQueueLocked(m.readPresenceLocked())
	}
	m.emitEventsLocked()
	post = append(post, m.post...)
	m.post = nil
	save, saveKnown := m.consentsKept.takeSaveLocked(), m.knownKept.takeSaveLocked()
	if saveKnown != nil {
		// The updates found hold the changes of every consents' snapshot so far,
		// and the consents of a change are saved first.
		consents = m.consentsKept.seq
	}
	// The stored set was read meanwhile: that wrote the change, and no snapshot has it.
	consents, known = min(consents, m.consentsKept.seq), min(known, m.knownKept.seq)
	m.mu.Unlock()
	m.saveTaken(save, saveKnown, consents)
	if known != 0 {
		m.knownKept.awaitTried(known)
	}
	for _, fn := range post {
		fn()
	}
}

// saveTaken runs the saves of the snapshots an operation took, nil for none: the
// consents' first, then, once a save of the consents' snapshot numbered consents
// (0 for none) was tried, that of the updates found. The latter is tried also when
// the host's store panics in the former: other operations and Close wait for every
// snapshot taken. Called without m.mu.
func (m *Manager) saveTaken(save, saveKnown func(), consents uint64) {
	if saveKnown != nil {
		defer saveKnown()
	}
	if save != nil {
		save()
	}
	if consents != 0 {
		m.consentsKept.awaitTried(consents)
	}
}

// postEventLocked records ev, an event of the running change; unlock
// emits it. m.mu is held.
func (m *Manager) postEventLocked(ev softwareupdate.UpdateEvent) {
	m.events = append(m.events, ev)
}

// emitEventsLocked emits the running change's events, in order. m.mu is
// held: emit only appends to the observers' queue.
func (m *Manager) emitEventsLocked() {
	for i := range m.events {
		m.obs.emit(m.events[i])
	}
	clear(m.events)
	m.events = m.events[:0]
}

// resetEndedLocked resets the entries linked to the attempts the rules
// ended since the last call (#endAttempt, SoftwareUpdateManager.ts:1216-1227
// at 2fc8945be), except while updates are suppressed. m.mu is held.
func (m *Manager) resetEndedLocked() {
	for _, a := range m.attempts.TakeEnded() {
		if m.suppress {
			continue
		}
		if e := m.linkedEntryLocked(a); e != nil {
			m.log.Info("ota.manager.attempt_ended_reset", slog.String("node", peerString(e.peer)), slog.String("attempt", a.String()))
			m.resetEntryProgressLocked(e)
		}
	}
}
