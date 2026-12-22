// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// The provider's update attempts and the BDX transfers behind them.

package updates

import (
	"log/slog"
	"time"

	"thingfabric.dev/go-fabric/bdx"
	"thingfabric.dev/go-fabric/client/exchange"
	mattercore "thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/controller/softwareupdate"
)

// entryForLocked is the node's queue entry, nil for none.
func (m *Manager) entryForLocked(p mattercore.OTAPeer) *queueEntry {
	return m.entryOfLocked(peerOf(p))
}

func (m *Manager) linkedEntryLocked(a *mattercore.OTAUpdateAttempt) *queueEntry {
	if e := m.entryForLocked(a.Peer()); e != nil && e.phase.state == phaseProgress && e.phase.attempt == a {
		return e
	}
	return nil
}

func (m *Manager) linkAttemptLocked(a *mattercore.OTAUpdateAttempt) *queueEntry {
	// The attempts the answer replaced ended first and reset the entry they
	// held, so it may take a new target before it is linked (#answerAttempt
	// runs before #linkAttempt, SoftwareUpdateManager.ts:1774-1778 at
	// effbe2151).
	m.resetEndedLocked()
	e := m.entryForLocked(a.Peer())
	if e == nil || !a.Answered() {
		return nil
	}
	if v, ok := a.Version(); !ok || v != e.TargetSoftwareVersion {
		return nil
	}
	if e.phase.state == phaseProgress && e.phase.attempt == a {
		return e
	}
	wasFailed := m.isFailedLocked(e)
	e.phase = &updatePhase{state: phaseProgress, attempt: a}
	if wasFailed {
		m.requestQueueRunLocked()
	}
	return e
}

// reportAttemptStatusLocked records a status of the attempt and moves the
// queue entry linked to it: Cancelled resets it for a retry, Applying arms
// the restart's fast resubscription and reports the update applying once.
// Every status is also reported as [softwareupdate.UpdateStatus]. m.mu is
// held.
//
// Mirrors matter.js packages/node/src/behavior/system/software-update/SoftwareUpdateManager.ts:2037-2066 at effbe2151
// (#reportAttemptStatus).
func (m *Manager) reportAttemptStatusLocked(a *mattercore.OTAUpdateAttempt, status mattercore.OTAUpdateStatus, applyDelay time.Duration) {
	wasApplying := a.Status() == mattercore.OTAUpdateApplying
	m.attempts.SetStatus(a, status, applyDelay)
	p := peerOf(a.Peer())
	version, _ := a.Version()
	m.postStatusLocked(p, status, version)
	if m.suppress {
		return
	}
	var e *queueEntry
	if status == mattercore.OTAUpdateCancelled {
		e = m.linkedEntryLocked(a)
	} else {
		e = m.linkAttemptLocked(a)
	}
	if e == nil {
		return
	}
	target := e.Target
	switch status {
	case mattercore.OTAUpdateCancelled:
		m.log.Info("ota.manager.bdx_cancelled_retry", slog.String("node", peerString(p)))
		m.resetEntryProgressLocked(e) // #retryUpdate (SoftwareUpdateManager.ts:585-588 at effbe2151)
		m.requestQueueRunLocked()
		armer := m.cfg.Armer
		m.post = append(m.post, func() {
			if armer != nil {
				armer.Disarm(p)
			}
		})
	case mattercore.OTAUpdateApplying:
		// Armed under m.mu with the entry still queued, so a NodeDeleted
		// that removes it disarms after (review II, R2-P6-bound-1914).
		if m.cfg.Armer != nil {
			m.cfg.Armer.Arm(p, applyDelay)
		}
		if !wasApplying {
			m.postApplyingLocked(p, target)
		}
		e.progressEnded = true
	case mattercore.OTAUpdateDownloading:
		// Go-only: the entry's first transfer reports [UpdateTransferStarted].
		if !e.transferStarted {
			e.transferStarted = true
			m.postEventLocked(softwareupdate.UpdateEvent{Kind: softwareupdate.UpdateTransferStarted, Peer: p, Target: target})
		}
	default:
		// Any other status only moves the attempt.
	}
}

// bdxSessionFor is #bdxSessionFor (SoftwareUpdateManager.ts:432-438 at
// effbe2151); nil when no transfer runs.
func (m *Manager) bdxSessionFor(p exchange.PeerAddress) bdxTransfer {
	return m.bdxSessionWith(p, m.bdxResponder())
}

// bdxSessionForLocked is bdxSessionFor with m.mu held.
func (m *Manager) bdxSessionForLocked(p exchange.PeerAddress) bdxTransfer {
	return m.bdxSessionWith(p, m.cfg.BDX)
}

func (m *Manager) bdxSessionWith(p exchange.PeerAddress, r *bdx.Responder) bdxTransfer {
	return m.deps.transferOf(p, r)
}

// responderSession is the "ota" transfer of p on r (liveDeps); nil when
// none runs.
func responderSession(p exchange.PeerAddress, r *bdx.Responder) bdxTransfer {
	if r == nil {
		return nil
	}
	s := r.SessionFor(bdx.Peer{FabricIndex: p.FabricIndex, NodeID: p.NodeID}, "ota")
	if s == nil {
		return nil // no typed nil in the interface
	}
	return s
}

// isTransferring is #isTransferring (SoftwareUpdateManager.ts:440-447 at
// effbe2151): a retried download restarts its counter below the one
// recorded, so any change of the counter is liveness.
func isTransferring(ph *updatePhase, transferred *uint64) bool {
	if transferred == nil {
		return false
	}
	var recorded uint64
	if ph.state == phaseProgress && ph.bdxTransferred != nil {
		recorded = *ph.bdxTransferred
	}
	return *transferred != recorded
}

// refreshBdxProgressLocked records a moving transfer of an entry in
// progress as the attempt's activity. m.mu is held.
//
// Mirrors matter.js packages/node/src/behavior/system/software-update/SoftwareUpdateManager.ts:449-462 at effbe2151
// (#refreshBdxProgress).
func (m *Manager) refreshBdxProgressLocked(e *queueEntry) bool {
	ph := e.phase
	t := transferredOf(m.bdxSessionForLocked(e.peer))
	if ph.state != phaseProgress || !isTransferring(ph, t) {
		return false
	}
	ph.bdxTransferred = t
	if ph.attempt != nil {
		ph.attempt.Touch()
	}
	return true
}

func transferredOf(s bdxTransfer) *uint64 {
	if s == nil {
		return nil
	}
	v := s.Transferred()
	return &v
}

// QueuedUpdates is [controller.SoftwareUpdates].QueuedUpdates, whose documentation states
// the contract.
func (m *Manager) QueuedUpdates() []softwareupdate.PendingUpdate {
	type listed struct {
		u  softwareupdate.PendingUpdate
		ph updatePhase
	}
	m.mu.Lock()
	entries := make([]listed, 0, len(m.queue))
	for _, e := range m.queue {
		if m.isFailedLocked(e) {
			continue
		}
		ph := *e.phase
		u := softwareupdate.PendingUpdate{Peer: e.peer, VendorID: e.VendorID, ProductID: e.ProductID, TargetSoftwareVersion: e.TargetSoftwareVersion}
		switch ph.state {
		case phaseProgress:
			u.LastProgressStatus = ph.status()
			if ph.attempt != nil {
				u.LastProgressUpdateTime = ph.attempt.LastActivity()
			}
		case phaseAnnounced:
			u.LastProgressUpdateTime = ph.since
		case phaseQueued:
			if !ph.resetAt.IsZero() {
				unknown := mattercore.OTAUpdateUnknown
				u.LastProgressStatus = &unknown
			}
		default:
		}
		entries = append(entries, listed{u: u, ph: ph})
	}
	m.mu.Unlock()
	now := m.clock.Now()
	out := make([]softwareupdate.PendingUpdate, 0, len(entries))
	for i := range entries {
		u, ph := entries[i].u, entries[i].ph
		s := m.bdxSessionFor(u.Peer)
		switch {
		case ph.state == phaseQueued:
			u.Status = softwareupdate.PendingQueued
		case ph.stalled(now) && !isTransferring(&ph, transferredOf(s)):
			u.Status = softwareupdate.PendingStalled
		default:
			u.Status = softwareupdate.PendingInProgress
		}
		if u.Status == softwareupdate.PendingInProgress && s != nil {
			u.BDXTransferred = transferredOf(s)
			if res, ok := s.Negotiated(); ok && res.Length != nil {
				l := *res.Length
				u.BDXDataLength = &l
			}
		}
		out = append(out, u)
	}
	return out
}
