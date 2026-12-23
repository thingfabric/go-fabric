// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/node/src/behavior/system/software-update/SoftwareUpdateManager.ts (matter.js) — pin lifts are followed function by function.

// Forced updates, consents and the end of a node.

package updates

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strconv"

	"thingfabric.dev/go-fabric/client/exchange"
	mattercore "thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/controller/softwareupdate"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/pairsignal"
)

// ForceUpdate is [controller.SoftwareUpdates].ForceUpdate, whose documentation states
// the contract.
func (m *Manager) ForceUpdate(_ context.Context, p exchange.PeerAddress, t softwareupdate.Target) error {
	if err := m.closedErr(); err != nil {
		return err
	}
	if err := assertTarget(t); err != nil {
		return err
	}
	endpoint, applicable, err := m.otaEndpointFor(p, t)
	if err != nil {
		return err
	}
	if !applicable {
		return fmt.Errorf("%w: %s", softwareupdate.ErrNotApplicable, peerString(p))
	}
	running, known := m.softwareVersionOf(p)
	if known && running >= t.TargetSoftwareVersion {
		return fmt.Errorf("%w: %s has version %d already, the target is %d", softwareupdate.ErrNotApplicable, peerString(p), running, t.TargetSoftwareVersion)
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return ErrClosed
	}
	gone := m.readPresenceLocked()
	transfers := m.bdxSessionForLocked(p) != nil
	if transfers {
		var transferred *uint32
		for _, a := range m.attempts.Offered(mattercore.OTAPeer{FabricIndex: p.FabricIndex, NodeID: p.NodeID}) {
			if a.Answered() {
				if v, ok := a.Version(); ok {
					transferred = &v
				}
				break
			}
		}
		if transferred == nil || *transferred != t.TargetSoftwareVersion {
			m.mu.Unlock()
			what := "an update of unknown version"
			if transferred != nil {
				what = "version " + strconv.FormatUint(uint64(*transferred), 10)
			}
			return fmt.Errorf("%w: %s transfers %s right now, cannot force version %d", softwareupdate.ErrNotApplicable, peerString(p), what, t.TargetSoftwareVersion)
		}
		m.log.Info("ota.manager.force_transfers_target", slog.String("node", peerString(p)))
	}
	if e := m.entryOfLocked(p); !transfers && e != nil && e.phase.underway() {
		m.log.Info("ota.manager.force_resets", slog.String("node", peerString(p)))
		m.abortAnnouncementLocked(e)
		e.phase = &updatePhase{state: phaseQueued, resetAt: m.clock.Now()}
	}
	// #storeConsent runs the queue (#queueUpdate,
	// SoftwareUpdateManager.ts:1266-1293 at effbe2151) before the forced
	// announcement (SoftwareUpdateManager.ts:1521 at effbe2151), so a waiting
	// update of another node is announced too.
	if e := m.storeConsentLocked(p, t, endpoint, true, running, known); e != nil {
		m.queueRunPending = false
		m.runQueueLocked(gone)
		m.startAnnouncementLocked(e, gone)
	}
	m.unlock()
	return nil
}

// closeTransfer disables the node for the "ota" scope and closes its
// transfer (#cancelBdxTransfer, SoftwareUpdateManager.ts:1239-1250 at
// effbe2151), outside m.mu: the
// closed transfer reports its status back into the manager.
func (m *Manager) closeTransfer(p exchange.PeerAddress) {
	_ = m.deps.disablePeer(p)
}

// TransferOptionsFor merges the manager's defaults under the options of the
// node's consent, for the provider's BDX registration.
//
// Mirrors matter.js packages/node/src/behavior/system/software-update/SoftwareUpdateManager.ts:1526-1536
// at effbe2151 (bdxTransferOptionsFor).
func (m *Manager) TransferOptionsFor(p exchange.PeerAddress) softwareupdate.TransferOptions {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := softwareupdate.TransferOptions{AdditionalMrpDelay: m.cfg.BDXAdditionalMrpDelay}
	if m.cfg.MaxBDXBlockSize != 0 {
		b := m.cfg.MaxBDXBlockSize
		out.MaxBlockSize = &b
	}
	if c := m.consents[p]; c != nil {
		if c.MaxBDXBlockSize != nil {
			out.MaxBlockSize = c.MaxBDXBlockSize
		}
		if c.BDXAdditionalMrpDelay != nil {
			out.AdditionalMrpDelay = c.BDXAdditionalMrpDelay
		}
	}
	return out
}

// AddUpdateConsent is [controller.SoftwareUpdates].AddUpdateConsent, whose documentation states
// the contract.
func (m *Manager) AddUpdateConsent(_ context.Context, p exchange.PeerAddress, t softwareupdate.Target) (bool, error) {
	if err := m.closedErr(); err != nil {
		return false, err
	}
	if err := assertTarget(t); err != nil {
		return false, err
	}
	endpoint, applicable, err := m.otaEndpointFor(p, t)
	if err != nil {
		return false, err
	}
	running, known := m.softwareVersionOf(p)
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return false, ErrClosed
	}
	e := m.storeConsentLocked(p, t, endpoint, applicable, running, known)
	m.unlock()
	return e != nil, nil
}

// storeConsentLocked puts a consent into the store and the queue in step. The
// result is the node's queue entry, nil if it has none and gets none
// (applicable is false). A consent that would not raise the node's version is
// refused; known tells whether that version, running, was read.
//
// The consent is a new one also when it names the version that failed. So
// failedAt is empty again and the update is reported from the start
// (newUpdateLocked): by [UpdateQueued] if it waits, by the next
// [UpdateTransferStarted] if the node is at it already (phaseProgress).
// [UpdateConsentChanged] is Go-only. m.mu is held.
//
// Mirrors matter.js packages/node/src/behavior/system/software-update/SoftwareUpdateManager.ts:1590-1625
// at effbe2151 (#storeConsent).
func (m *Manager) storeConsentLocked(p exchange.PeerAddress, t softwareupdate.Target, endpoint datatype.EndpointNumber, applicable bool, running uint32, known bool) *queueEntry {
	if known && t.TargetSoftwareVersion <= running {
		m.log.Info("ota.manager.consent_not_above_running", slog.String("node", peerString(p)),
			slog.Uint64("running", uint64(running)), slog.Uint64("target", uint64(t.TargetSoftwareVersion)))
		return nil
	}
	m.rememberRemovedLocked(p, 0) // a stored one not read yet is replaced too
	old := m.consents[p]
	m.consents[p] = &consent{Target: t, peer: p}
	m.consentsKept.dirty = true
	m.touchLocked(p)
	m.postConsentChangedLocked(p, t, true)
	m.scheduleExpiryLocked()
	if e := m.entryOfLocked(p); e != nil {
		if old != nil && !old.failedAt.IsZero() && old.TargetSoftwareVersion == e.TargetSoftwareVersion &&
			t.TargetSoftwareVersion == e.TargetSoftwareVersion {
			// A new consent to the failed update (SoftwareUpdateManager.ts:1604-1611
			// at effbe2151): a version the entry changes to is a new update
			// in retargetLocked already.
			m.newUpdateLocked(e, e.phase.state != phaseProgress)
		}
		m.retargetLocked(e)
	}
	if !applicable {
		m.log.Info("ota.manager.not_applicable_yet", slog.String("node", peerString(p)))
		return nil
	}
	return m.queueUpdateLocked(p, endpoint, t.VendorID, t.ProductID)
}

// HasConsent is [controller.SoftwareUpdates].HasConsent, whose documentation states
// the contract.
func (m *Manager) HasConsent(p exchange.PeerAddress, version uint32) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	c := m.consents[p]
	return c != nil && (version == 0 || c.TargetSoftwareVersion == version)
}

// RemoveConsent is [controller.SoftwareUpdates].RemoveConsent, whose documentation states
// the contract.
func (m *Manager) RemoveConsent(p exchange.PeerAddress, version uint32) error {
	removesAll := version == 0
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return ErrClosed
	}
	m.rememberRemovedLocked(p, version)
	c := m.consents[p]
	if c != nil && (removesAll || c.TargetSoftwareVersion == version) {
		delete(m.consents, p)
		m.consentsKept.dirty = true
		m.scheduleExpiryLocked()
		m.postConsentChangedLocked(p, c.Target, false)
	} else {
		m.log.Info("ota.manager.no_consent", slog.String("node", peerString(p)))
	}
	m.attempts.RemoveConsent(mattercore.OTAPeer{FabricIndex: p.FabricIndex, NodeID: p.NodeID}, version, removesAll)
	cancelTransfer := false
	var cancelled *queueEntry
	e := m.entryOfLocked(p)
	switch {
	case e == nil || (!removesAll && version != e.TargetSoftwareVersion):
		m.log.Info("ota.manager.cancel_none", slog.String("node", peerString(p)))
		cancelTransfer = removesAll
	case e.phase.applying():
		m.log.Info("ota.manager.cancel_too_late", slog.String("node", peerString(p)))
	default:
		m.log.Info("ota.manager.cancelled", slog.String("node", peerString(p)))
		if armer := m.cfg.Armer; armer != nil {
			m.post = append(m.post, func() { armer.Disarm(p) })
		}
		reportedFailed := c != nil && c.TargetSoftwareVersion == e.TargetSoftwareVersion && !c.failedAt.IsZero()
		underway := e.phase.underway()
		if reportedFailed {
			m.dequeueLocked(e, 0, nil)
		} else {
			m.dequeueLocked(e, softwareupdate.UpdateFailed, softwareupdate.ErrUpdateCancelled)
		}
		m.requestQueueRunLocked()
		cancelTransfer = removesAll || underway
		if underway {
			cancelled = e
		}
	}
	started := !m.suppress
	m.unlock()
	if cancelTransfer {
		m.closeTransfer(p)
	}
	if cancelled != nil {
		m.mu.Lock()
		m.queueUpdateLocked(cancelled.peer, cancelled.endpoint, cancelled.VendorID, cancelled.ProductID)
		m.unlock()
	}
	if !started {
		return nil // Start reads the store and leaves the removed ones out
	}
	if err := m.consentsKept.notStored(); err != nil {
		return fmt.Errorf("%w: %w", softwareupdate.ErrConsentNotStored, err)
	}
	return nil
}

// NodeDeleted is the registry's OnNodeDeleted hook: nothing the manager keeps
// by p outlives the node, or a node commissioned later under the address would
// inherit it. Only the queue entry stays until the queue next runs, which
// finds no node for it and drops it without an event. [UpdateConsentChanged]
// is reported for the consent (Go-only).
//
// Before [Manager.Start] the peer is only marked, so that Start leaves its
// stored consent out ([Config].Consents); after [Manager.Close] the call does
// nothing. A deletion that was not reported here is caught by the next full
// check (review II, R2-P6-bound-1914).
//
// Mirrors matter.js packages/node/src/behavior/system/software-update/SoftwareUpdateManager.ts:312-342
// at effbe2151 (#forgetPeer).
func (m *Manager) NodeDeleted(p exchange.PeerAddress) {
	m.mu.Lock()
	if m.suppress {
		m.rememberRemovedLocked(p, 0)
		m.mu.Unlock()
		return
	}
	m.log.Info("ota.manager.node_deleted", slog.String("node", peerString(p)))
	m.forgetPeerLocked(p)
	m.requestQueueRunLocked()
	armer := m.cfg.Armer
	m.unlock()
	if armer != nil {
		armer.Disarm(p)
	}
	m.closeTransfer(p)
}

// forgetPeerLocked drops what the manager keeps by p, but for its queue entry.
// m.mu is held.
func (m *Manager) forgetPeerLocked(p exchange.PeerAddress) {
	m.rememberRemovedLocked(p, 0)
	if c := m.consents[p]; c != nil {
		delete(m.consents, p)
		m.consentsKept.dirty = true
		m.postConsentChangedLocked(p, c.Target, false)
	}
	delete(m.startUpSuppress, p)
	m.forgetKnownLocked(p)
	delete(m.observed, p)
	delete(m.touched, p)
	m.attempts.ForgetPeer(mattercore.OTAPeer{FabricIndex: p.FabricIndex, NodeID: p.NodeID})
	m.scheduleExpiryLocked()
}

// keptPeersLocked are the nodes the manager keeps anything by. m.mu is held.
func (m *Manager) keptPeersLocked() map[exchange.PeerAddress]bool {
	peers := map[exchange.PeerAddress]bool{}
	for p := range m.consents {
		peers[p] = true
	}
	for p := range m.known {
		peers[p] = true
	}
	for p := range m.startUpSuppress {
		peers[p] = true
	}
	for p := range m.observed {
		peers[p] = true
	}
	for _, a := range m.attempts.All() {
		peers[peerOf(a.Peer())] = true
	}
	for _, e := range m.queue {
		peers[e.peer] = true
	}
	return peers
}

// forgetFabricLocked is [Manager.forgetPeerLocked] for every node of a removed
// fabric, its queued update included, whether the registry still lists the node
// or not. It returns the nodes. m.mu is held.
func (m *Manager) forgetFabricLocked(fabricIndex datatype.FabricIndex) []exchange.PeerAddress {
	m.rememberRemovedLocked(exchange.PeerAddress{FabricIndex: fabricIndex}, 0)
	peers := slices.DeleteFunc(slices.SortedFunc(maps.Keys(m.keptPeersLocked()), comparePeers), func(p exchange.PeerAddress) bool {
		return p.FabricIndex != fabricIndex
	})
	for _, p := range peers {
		if e := m.entryOfLocked(p); e != nil {
			m.dequeueLocked(e, 0, nil)
		}
		m.forgetPeerLocked(p)
	}
	return peers
}

// updateAppliedLocked records the node's NotifyUpdateApplied under token:
// the attempt of the token ends Done, linked to the node's queued update
// first; the update is done at or above its target, retried below it when
// it followed that attempt, and left as it is otherwise. Every
// NotifyUpdateApplied is reported as [softwareupdate.UpdateStatus] Done
// with the version.
// m.mu is held.
//
// Mirrors matter.js packages/node/src/behavior/system/software-update/SoftwareUpdateManager.ts:1974-2020 at effbe2151
// (updateApplied, #updateApplied).
func (m *Manager) updateAppliedLocked(op mattercore.OTAPeer, token []byte, softwareVersion uint32) {
	p := peerOf(op)
	m.postStatusLocked(p, mattercore.OTAUpdateDone, softwareVersion)
	var linked *queueEntry
	if a := m.attempts.Find(op, token); a != nil && !m.suppress {
		linked = m.linkAttemptLocked(a)
	}
	m.attempts.UpdateApplied(op, token)
	if m.suppress {
		return
	}
	e := m.entryOfLocked(p)
	if e == nil {
		return
	}
	switch {
	case softwareVersion >= e.TargetSoftwareVersion:
		m.log.Info("ota.manager.done", slog.String("node", peerString(p)))
		m.completeUpdateLocked(e, softwareVersion)
	case linked == e:
		m.log.Info("ota.manager.applied_below_target_retry", slog.String("node", peerString(p)), slog.Uint64("version", uint64(softwareVersion)))
		m.resetEntryProgressLocked(e) // #retryUpdate (SoftwareUpdateManager.ts:585-588 at effbe2151)
		m.requestQueueRunLocked()
	default:
		m.log.Debug("ota.manager.applied_below_target_ignored", slog.String("node", peerString(p)), slog.Uint64("version", uint64(softwareVersion)))
	}
}

// postStatusLocked queues [softwareupdate.UpdateStatus] of the peer: a
// status the provider reported, at the update's version (Go-only).
func (m *Manager) postStatusLocked(p exchange.PeerAddress, status mattercore.OTAUpdateStatus, version uint32) {
	m.postEventLocked(softwareupdate.UpdateEvent{Kind: softwareupdate.UpdateStatus, Peer: p, Status: status, Version: version})
}

// postApplyingLocked queues [UpdateApplying] of the peer.
func (m *Manager) postApplyingLocked(p exchange.PeerAddress, t softwareupdate.Target) {
	m.postEventLocked(softwareupdate.UpdateEvent{Kind: softwareupdate.UpdateApplying, Peer: p, Target: t})
}

// dropUndeliverableUpdate fails the update of a node whose QueryImage was
// answered with no image ([Manager.UpdateExistsFor] offered none, C-5), so
// that the queue does not wait for it. An entry in another phase than
// phaseAnnouncing or phaseAnnounced stays as it is, and so does one whose node
// reported the target, a version above it, or one that is not the cached one.
//
// Mirrors matter.js packages/node/src/behavior/system/software-update/SoftwareUpdateManager.ts:2107-2141
// at effbe2151 (dropUndeliverableUpdate).
func (m *Manager) dropUndeliverableUpdate(p exchange.PeerAddress, reported uint32) {
	cached, known := m.softwareVersionOf(p)
	m.mu.Lock()
	e := m.entryOfLocked(p)
	if e == nil || (e.phase.state != phaseAnnouncing && e.phase.state != phaseAnnounced) ||
		reported >= e.TargetSoftwareVersion || !known || cached != reported {
		m.mu.Unlock()
		return
	}
	m.log.Info("ota.manager.undeliverable", slog.String("node", peerString(p)), slog.Uint64("target", uint64(e.TargetSoftwareVersion)))
	m.signal(p, pairsignal.OTAUndeliverable, reported, e.TargetSoftwareVersion)
	m.failUpdateLocked(e)
	m.unlock()
}

func peerString(p exchange.PeerAddress) string {
	return "@" + strconv.Itoa(int(p.FabricIndex)) + ":" + strconv.FormatUint(uint64(p.NodeID), 16)
}
