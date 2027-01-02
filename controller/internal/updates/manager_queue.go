// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/node/src/behavior/system/software-update/SoftwareUpdateManager.ts (matter.js) — pin lifts are followed function by function.

// The update queue and its announcements.

package updates

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"slices"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/client/peer"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/controller/softwareupdate"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/pairsignal"
)

// queueUpdateLocked gives the consent for the product its entry, new or
// retargeted, and lets the queue run. The result is the entry, nil if the peer
// has none in the end. [UpdateQueued] for a new entry is Go-only. m.mu is
// held.
//
// Mirrors matter.js packages/node/src/behavior/system/software-update/SoftwareUpdateManager.ts:1261-1293
// at 2fc8945be (#queueUpdate).
func (m *Manager) queueUpdateLocked(p exchange.PeerAddress, endpoint datatype.EndpointNumber, vid datatype.VendorID, pid uint16) *queueEntry {
	if e := m.entryOfLocked(p); e != nil {
		e.endpoint = endpoint
		m.retargetLocked(e)
	} else if _, ok := m.targetOfLocked(p, vid, pid); ok {
		m.log.Info("ota.manager.queued", slog.String("node", peerString(p)))
		e := &queueEntry{Target: m.consents[p].Target, peer: p, endpoint: endpoint, phase: &updatePhase{state: phaseQueued}}
		m.queue = append(m.queue, e)
		m.touchLocked(p)
		t := e.Target
		m.postEventLocked(softwareupdate.UpdateEvent{Kind: softwareupdate.UpdateQueued, Peer: p, Target: t})
	}
	m.requestQueueRunLocked()
	return m.entryOfLocked(p)
}

// triggerQueuedUpdate runs the update queue as a change of its own.
func (m *Manager) triggerQueuedUpdate() {
	m.mu.Lock()
	m.requestQueueRunLocked()
	m.unlock()
}

// runQueueLocked is one turn of the queue, made after each change and by a
// timer every 5 minutes while the queue is not empty. It tidies up first (gone
// nodes, stalled entries), then announces to one node, and only if no other is
// being updated. Fresh entries are served before those reset, which wait in
// line by resetAt, so a node that never answers cannot block the rest. An update
// that had its turn for maxActiveTime counts as none being updated: it goes on
// beside the next one (BD-Matter-OTAManager-ActiveTimeBounded). gone is
// readPresenceLocked's answer. m.mu is held.
//
// Mirrors matter.js packages/node/src/behavior/system/software-update/SoftwareUpdateManager.ts:1295-1340
// at 2fc8945be (#triggerQueuedUpdate).
func (m *Manager) runQueueLocked(gone func(exchange.PeerAddress) bool) {
	if m.suppress {
		return
	}
	now := m.clock.Now()
	active, overlong := 0, 0
	for _, e := range slices.Clone(m.queue) {
		if !slices.Contains(m.queue, e) || m.dequeueIfGoneLocked(e, gone) || e.phase.state == phaseQueued {
			continue
		}
		if !m.refreshBdxProgressLocked(e) && e.phase.stalled(now) {
			m.log.Info("ota.manager.stalled_reset", slog.String("node", peerString(e.peer)))
			m.signal(e.peer, pairsignal.OTAStalledReset, 0, e.TargetSoftwareVersion)
			m.resetEntryProgressLocked(e)
			continue
		}
		if e.activeSince.IsZero() {
			e.activeSince = now
		}
		if now.Sub(e.activeSince) >= maxActiveTime {
			overlong++
			continue
		}
		active++
	}
	waiting := func(e *queueEntry) bool { return e.phase.state == phaseQueued && !m.isFailedLocked(e) }
	if active > 0 || overlong > 0 && !slices.ContainsFunc(m.queue, waiting) {
		if m.queueTimer == nil {
			m.restartQueueTimerLocked()
		}
		return
	}
	m.stopQueueTimerLocked()
	resetAt := func(e *queueEntry) int64 {
		if e.phase.state == phaseQueued && !e.phase.resetAt.IsZero() {
			return e.phase.resetAt.UnixNano()
		}
		return 0
	}
	slices.SortStableFunc(m.queue, func(a, b *queueEntry) int { return cmp.Compare(resetAt(a), resetAt(b)) })
	i := slices.IndexFunc(m.queue, waiting)
	if i < 0 {
		return
	}
	m.startAnnouncementLocked(m.queue[i], gone)
	m.restartQueueTimerLocked()
}

// dequeueIfGoneLocked drops an entry whose node is gone, silently: the node
// can have been deleted at a time when updates were suppressed and
// [Manager.NodeDeleted] did nothing. m.mu is held.
//
// Mirrors matter.js packages/node/src/behavior/system/software-update/SoftwareUpdateManager.ts:1342-1353
// at 2fc8945be (#dequeueIfGone).
func (m *Manager) dequeueIfGoneLocked(e *queueEntry, gone func(exchange.PeerAddress) bool) bool {
	if !gone(e.peer) {
		return false
	}
	m.log.Debug("ota.manager.node_gone_dequeued", slog.String("node", peerString(e.peer)))
	m.dequeueLocked(e, 0, nil)
	return true
}

// restartQueueTimerLocked starts the periodic queue run anew (#restartQueueTimer,
// SoftwareUpdateManager.ts:1355-1362 at 2fc8945be, every 5 minutes).
func (m *Manager) restartQueueTimerLocked() {
	m.stopQueueTimerLocked()
	if m.closed {
		return
	}
	gen := m.queueGen
	m.queueTimer = m.clock.AfterFunc(queueCheckInterval, func() { m.queueTick(gen) })
}

func (m *Manager) stopQueueTimerLocked() {
	if m.queueTimer != nil {
		m.queueTimer.Stop()
		m.queueTimer = nil
	}
	m.queueGen++
}

// queueTick is a tick of the periodic queue run (#runQueue,
// SoftwareUpdateManager.ts:1364-1366 at 2fc8945be): the timer runs on until
// a run stops it.
func (m *Manager) queueTick(gen uint64) {
	m.mu.Lock()
	if gen != m.queueGen || m.closed {
		m.mu.Unlock()
		return
	}
	m.queueTimer = m.clock.AfterFunc(queueCheckInterval, func() { m.queueTick(gen) })
	m.requestQueueRunLocked()
	m.unlock()
}

// startAnnouncementLocked makes the node send its QueryImage. The call is safe
// for any entry: it does nothing where an announcement is out of place, and
// drops an entry without a node. The send has [ProgressTimeout], on a
// goroutine that Close cancels and waits for. m.mu is held.
//
// Mirrors matter.js packages/node/src/behavior/system/software-update/SoftwareUpdateManager.ts:1368-1397
// at 2fc8945be (#startAnnouncement).
func (m *Manager) startAnnouncementLocked(e *queueEntry, gone func(exchange.PeerAddress) bool) {
	if m.suppress || e.phase.state != phaseQueued || m.dequeueIfGoneLocked(e, gone) {
		return
	}
	a := m.announcements
	if a == nil {
		m.log.Info("ota.manager.not_initialized", slog.String("node", peerString(e.peer)))
		return
	}
	if m.bdxSessionForLocked(e.peer) != nil {
		m.log.Info("ota.manager.bdx_active_skip", slog.String("node", peerString(e.peer)))
		return
	}
	phase := &updatePhase{state: phaseAnnouncing}
	run := &announcement{}
	run.timer = m.clock.AfterFunc(softwareupdate.ProgressTimeout, func() { run.abort(errAnnouncementTimeout) })
	e.phase, e.announcement, e.activeSince = phase, run, m.clock.Now()
	m.running[run] = struct{}{}
	p, endpoint := e.peer, e.endpoint
	m.log.Info("ota.manager.announcing", slog.String("node", peerString(p)))
	m.signal(p, pairsignal.OTAAnnounced, 0, e.TargetSoftwareVersion)
	m.work.Go(func() { m.runAnnouncement(a, e, phase, run, p, endpoint) })
}

// runAnnouncement is the goroutine of one announcement. An entry still in
// phase gets the outcome, announced or back in the queue; one that moved on in
// the meantime does not. Writing to an entry removed meanwhile is harmless,
// nobody reads it.
//
// Mirrors matter.js packages/node/src/behavior/system/software-update/SoftwareUpdateManager.ts:1399-1415
// at 2fc8945be (#runAnnouncement).
//
//nolint:contextcheck // the announcement runs on the manager's lifetime (m.life), as matter.js's on its own abort, not on a caller's context
func (m *Manager) runAnnouncement(a *announcements, e *queueEntry, phase *updatePhase, run *announcement, p exchange.PeerAddress, endpoint datatype.EndpointNumber) {
	ctx, cancel := context.WithCancelCause(m.life)
	run.bind(cancel)
	err := m.announceTo(ctx, a, p, endpoint)
	m.logAnnouncement(ctx, p, err)
	run.timer.Stop()
	cancel(nil)
	m.mu.Lock()
	delete(m.running, run)
	if e.announcement == run {
		e.announcement = nil
	}
	if e.phase == phase {
		if err == nil {
			e.phase = &updatePhase{state: phaseAnnounced, since: m.clock.Now()}
		} else {
			e.phase = &updatePhase{state: phaseQueued, resetAt: m.clock.Now()}
		}
	}
	m.unlock()
}

// logAnnouncement classifies a failed announcement: one aborted after
// [ProgressTimeout] got no answer; any other abort logs nothing; a closed
// connection is a debug line, and so is a node that is being removed; any other
// failure an info line.
//
// Mirrors matter.js packages/node/src/behavior/system/software-update/SoftwareUpdateManager.ts:1417-1444 at 2fc8945be
// (#announce).
func (m *Manager) logAnnouncement(ctx context.Context, p exchange.PeerAddress, err error) {
	switch {
	case err == nil:
	case ctx.Err() != nil:
		if errors.Is(context.Cause(ctx), errAnnouncementTimeout) {
			m.log.InfoContext(ctx, "ota.manager.announce_unanswered", slog.String("node", peerString(p)), slog.Duration("within", softwareupdate.ProgressTimeout))
			m.signal(p, pairsignal.OTAAnnounceUnanswered, 0, 0)
		}
	case errors.Is(err, exchange.ErrSessionClosed) || errors.Is(err, peer.ErrClosed) || errors.Is(err, client.ErrClosed):
		m.log.DebugContext(ctx, "ota.manager.announce_closed", slog.String("node", peerString(p)), slog.Any("err", err))
	default:
		m.log.InfoContext(ctx, "ota.manager.announce_failed", slog.String("node", peerString(p)), slog.Any("err", err))
		m.signal(p, pairsignal.OTAAnnounceFailed, 0, 0)
	}
}
