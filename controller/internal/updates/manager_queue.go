// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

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
	"thingfabric.dev/go-fabric/controller/softwareupdate"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/pairsignal"
)

// queueUpdateLocked brings the queue in line with the peer's consent for the
// product: an entry the peer has is retargeted (#retarget), a peer without one
// gets it. Then the queue runs, in which a failed update stays unannounced. It
// returns the peer's entry, if any. A new entry reports [UpdateQueued]
// (Go-only, matter.js emits nothing here). m.mu is held.
//
// Mirrors matter.js packages/node/src/behavior/system/software-update/SoftwareUpdateManager.ts:1261-1293
// at effbe2151 (#queueUpdate).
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

// runQueueLocked runs the update queue: an entry whose node is gone leaves it
// without an event, a stalled entry is reset, and with no entry active the
// first queued entry that is not failed is announced. Entries never reset come
// first, the others by the time of their reset, the earliest first. The timer
// calls it every 5 minutes as long as an entry is waiting or active. gone says
// which peers no node has the address of (readPresenceLocked). m.mu is held.
//
// Mirrors matter.js packages/node/src/behavior/system/software-update/SoftwareUpdateManager.ts:1295-1340
// at effbe2151 (#triggerQueuedUpdate).
func (m *Manager) runQueueLocked(gone func(exchange.PeerAddress) bool) {
	if m.suppress {
		return
	}
	now := m.clock.Now()
	active := 0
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
		active++
	}
	if active > 0 {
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
	i := slices.IndexFunc(m.queue, func(e *queueEntry) bool { return e.phase.state == phaseQueued && !m.isFailedLocked(e) })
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
// at effbe2151 (#dequeueIfGone).
func (m *Manager) dequeueIfGoneLocked(e *queueEntry, gone func(exchange.PeerAddress) bool) bool {
	if !gone(e.peer) {
		return false
	}
	m.log.Debug("ota.manager.node_gone_dequeued", slog.String("node", peerString(e.peer)))
	m.dequeueLocked(e, 0, nil)
	return true
}

// restartQueueTimerLocked starts the periodic queue run anew (#restartQueueTimer,
// SoftwareUpdateManager.ts:1355-1362 at effbe2151, every 5 minutes).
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
// SoftwareUpdateManager.ts:1364-1366 at effbe2151): the timer runs on until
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

// startAnnouncementLocked announces the provider to the entry's node, so that
// the node sends a QueryImage. The entry must be queued, and updates, the
// announcements and the node must be ready: suppressed updates, announcements
// that do not run yet and an open BDX transfer of the node each prevent it. If
// the node is gone, its entry is dropped. The entry is announcing at once, its
// announcement aborts after [ProgressTimeout] and runs on a goroutine Close
// aborts and waits for. m.mu is held.
//
// Mirrors matter.js packages/node/src/behavior/system/software-update/SoftwareUpdateManager.ts:1368-1397
// at effbe2151 (#startAnnouncement).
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
	e.phase, e.announcement = phase, run
	m.running[run] = struct{}{}
	p, endpoint := e.peer, e.endpoint
	m.log.Info("ota.manager.announcing", slog.String("node", peerString(p)))
	m.signal(p, pairsignal.OTAAnnounced, 0, e.TargetSoftwareVersion)
	m.work.Go(func() { m.runAnnouncement(a, e, phase, run, p, endpoint) })
}

// runAnnouncement sends the announcement and records its outcome in the entry:
// announced, or, after an error or an abort, queued and reset now. It records
// nothing in an entry that is no longer in phase, for an attempt or a reset
// has moved it on; on a removed entry it has no effect (its phase is written,
// as matter.js writes it, but the entry is in no queue).
//
// Mirrors matter.js packages/node/src/behavior/system/software-update/SoftwareUpdateManager.ts:1399-1415
// at effbe2151 (#runAnnouncement).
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
// connection is a debug line; any other failure an info line.
//
// Mirrors matter.js packages/node/src/behavior/system/software-update/SoftwareUpdateManager.ts:1417-1444 at effbe2151
// (#announce).
func (m *Manager) logAnnouncement(ctx context.Context, p exchange.PeerAddress, err error) {
	switch {
	case err == nil:
	case ctx.Err() != nil:
		if errors.Is(context.Cause(ctx), errAnnouncementTimeout) {
			m.log.InfoContext(ctx, "ota.manager.announce_unanswered", slog.String("node", peerString(p)), slog.Duration("within", softwareupdate.ProgressTimeout))
			m.signal(p, pairsignal.OTAAnnounceUnanswered, 0, 0)
		}
	case errors.Is(err, exchange.ErrSessionClosed) || errors.Is(err, peer.ErrClosed):
		m.log.DebugContext(ctx, "ota.manager.announce_closed", slog.String("node", peerString(p)), slog.Any("err", err))
	default:
		m.log.InfoContext(ctx, "ota.manager.announce_failed", slog.String("node", peerString(p)), slog.Any("err", err))
		m.signal(p, pairsignal.OTAAnnounceFailed, 0, 0)
	}
}
