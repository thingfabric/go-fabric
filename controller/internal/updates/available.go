// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package updates

import (
	"cmp"
	"log/slog"
	"maps"
	"slices"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/controller/softwareupdate"
	"thingfabric.dev/go-fabric/datatype"
)

// The updates a check found (m.known) — matter.js's Internal.knownUpdates
// — kept readable, persisted and invalidated.
//
// Ahead of matter.js packages/node/src/behavior/system/software-update/SoftwareUpdateManager.ts:2256 at db91886c
// (knownUpdates is in memory only, without a getter), :854 (it is read only
// inside queryUpdates) and :886-888 (a check that finds nothing returns
// without clearing it): BD-Matter-OTAManager-KnownUpdatesKept.

// AvailableUpdates is [controller.SoftwareUpdates].AvailableUpdates,
// whose documentation states the contract: the kept updates, by fabric
// index and node id.
func (m *Manager) AvailableUpdates() []softwareupdate.AvailableUpdate {
	m.mu.Lock()
	defer m.mu.Unlock()
	return sortedAvailableLocked(m.known)
}

// sortedAvailableLocked is known's updates by fabric index and node id.
func sortedAvailableLocked(known map[exchange.PeerAddress]softwareupdate.AvailableUpdate) []softwareupdate.AvailableUpdate {
	out := make([]softwareupdate.AvailableUpdate, 0, len(known))
	for _, p := range slices.SortedFunc(maps.Keys(known), comparePeers) {
		out = append(out, known[p])
	}
	return out
}

func comparePeers(a, b exchange.PeerAddress) int {
	return cmp.Or(cmp.Compare(a.FabricIndex, b.FabricIndex), cmp.Compare(a.NodeID, b.NodeID))
}

// foundLocked keeps the update a check found for p, whose node ran
// version, by a check with or without the stored images (includeStored).
// The set compares no version and no scope, as matter.js's does
// (#checkProductForUpdates, SoftwareUpdateManager.ts:876, its set at :920
// at db91886c).
// m.mu is held.
func (m *Manager) foundLocked(p exchange.PeerAddress, details softwareupdate.SoftwareUpdateInfo, version uint32, includeStored bool) {
	m.known[p] = softwareupdate.AvailableUpdate{
		Peer: p, Info: details, NodeSoftwareVersion: version, CheckedAt: m.clock.Now(), LedgerOnly: !includeStored,
	}
	m.knownDirty = true
}

// forgetKnownLocked drops p's kept update without an event — completion
// and deletion, as matter.js drops knownUpdates (#completeUpdate,
// #forgetPeer). m.mu is held.
func (m *Manager) forgetKnownLocked(p exchange.PeerAddress) {
	if _, ok := m.known[p]; ok {
		delete(m.known, p)
		m.knownDirty = true
	}
}

// withdrawLocked drops p's kept update and reports it as
// [softwareupdate.UpdateWithdrawn]. m.mu is held.
func (m *Manager) withdrawLocked(p exchange.PeerAddress, why string) {
	u, ok := m.known[p]
	if !ok {
		return
	}
	delete(m.known, p)
	m.knownDirty = true
	m.log.Info("ota.manager.update_withdrawn", slog.String("node", peerString(p)),
		slog.Uint64("version", uint64(u.Info.SoftwareVersion)), slog.String("reason", why))
	t := softwareupdate.Target{VendorID: u.Info.VendorID, ProductID: u.Info.ProductID, TargetSoftwareVersion: u.Info.SoftwareVersion}
	m.post = append(m.post, func() {
		m.emit(softwareupdate.UpdateEvent{Kind: softwareupdate.UpdateWithdrawn, Peer: p, Target: t, Info: u.Info})
	})
}

// versionReached withdraws p's kept update when its node runs version, the
// update's version or a higher one (NodeChanged).
func (m *Manager) versionReached(p exchange.PeerAddress, version uint32) {
	m.mu.Lock()
	if u, ok := m.known[p]; !ok || m.suppress || version < u.Info.SoftwareVersion {
		m.mu.Unlock()
		return
	}
	m.withdrawLocked(p, "node runs the version")
	m.unlock()
}

// productHasNoUpdate withdraws the kept updates of the targets of the
// product vid-pid, whose check succeeded without an update, within the
// check's scope: a check of the ledgers only (includeStored false)
// withdraws only an update a ledger-only check found, since a stored image
// it did not look at may still offer the other; a check with the stored
// images withdraws either.
func (m *Manager) productHasNoUpdate(vid datatype.VendorID, pid uint16, targets []prepared, includeStored bool) {
	m.mu.Lock()
	if m.suppress {
		m.mu.Unlock()
		return
	}
	for _, t := range targets {
		if u, ok := m.known[t.peer]; ok && u.Info.VendorID == vid && u.Info.ProductID == pid && (includeStored || u.LedgerOnly) {
			m.withdrawLocked(t.peer, "no update found")
		}
	}
	m.unlock()
}

// productCheckFailedFor keeps the targets' updates of the product vid-pid,
// recording the failed check — as matter.js keeps knownUpdates when a
// product's check throws (queryUpdates, SoftwareUpdateManager.ts:851-865 at
// db91886c).
func (m *Manager) productCheckFailedFor(vid datatype.VendorID, pid uint16, targets []prepared, err error) {
	m.mu.Lock()
	if m.suppress {
		m.mu.Unlock()
		return
	}
	now := m.clock.Now()
	for _, t := range targets {
		if u, ok := m.known[t.peer]; ok && u.Info.VendorID == vid && u.Info.ProductID == pid {
			u.CheckFailedAt, u.CheckError = now, err.Error()
			m.known[t.peer] = u
			m.knownDirty = true
		}
	}
	m.unlock()
}

// loadAvailable loads the stored updates and judges them by the rules
// that hold at run time: the update of a peer no node has, whose node's
// vendor or product differ, or whose node runs the update's version or a
// higher one is dropped. A node whose Basic Information is not cached
// keeps its update. ok is false without a store or when Load failed.
// Called without m.mu: it reads the registry.
func (m *Manager) loadAvailable() (out []softwareupdate.AvailableUpdate, ok bool) {
	store := m.cfg.AvailableUpdates
	if store == nil {
		return nil, false
	}
	stored, err := store.Load(m.life)
	if err != nil {
		m.log.Warn("ota.manager.available_load_failed", slog.Any("err", err))
		return nil, false
	}
	for i := range stored {
		u := &stored[i]
		drop := func(why string) {
			m.log.Info("ota.manager.stored_update_dropped", slog.String("node", peerString(u.Peer)),
				slog.Uint64("version", uint64(u.Info.SoftwareVersion)), slog.String("reason", why))
		}
		if !m.peerPresent(u.Peer) {
			drop("no node has the peer address")
			continue
		}
		if st, known := m.basicInformationOf(u.Peer); known {
			if uint16(st.VendorId) != uint16(u.Info.VendorID) || st.ProductId != u.Info.ProductID {
				drop("node does not match the update's vendorId/productId")
				continue
			}
			if st.SoftwareVersion >= u.Info.SoftwareVersion {
				drop("node runs the version or a higher one")
				continue
			}
		}
		out = append(out, *u)
	}
	if len(out) != len(stored) {
		// The dropped ones leave the store with the first save.
		m.mu.Lock()
		m.knownDirty = true
		m.mu.Unlock()
	}
	return out, true
}

// restoreAvailableLocked takes the restored updates, without an event; an
// update found since is kept over the stored one. From now on the updates
// are saved. m.mu is held.
//
// It does not judge them again: loadAvailable read the registry without
// m.mu, and a NodeDeleted or NodeChanged between that read and this call
// finds the manager suppressed and changes nothing. Such an update stays
// until the node's next NodeChanged (versionReached) or the next full
// check (forgetGone), which drop it as at run time.
func (m *Manager) restoreAvailableLocked(restored []softwareupdate.AvailableUpdate) {
	for i := range restored {
		u := &restored[i]
		if _, ok := m.known[u.Peer]; ok {
			m.knownDirty = true
			continue
		}
		m.known[u.Peer] = *u
		m.touchLocked(u.Peer)
	}
	if len(restored) > 0 {
		m.log.Info("ota.manager.available_restored", slog.Int("count", len(restored)))
	}
	m.knownLoaded = true
}

// takeAvailableSaveLocked is takeConsentSaveLocked for the kept updates.
// m.mu is held.
func (m *Manager) takeAvailableSaveLocked() func() {
	if !m.knownDirty || !m.knownLoaded || m.cfg.AvailableUpdates == nil || m.closed {
		return nil
	}
	m.knownDirty = false
	m.knownSeq++
	seq := m.knownSeq
	snap := sortedAvailableLocked(m.known)
	m.saves.Add(1)
	return func() { m.saveAvailable(seq, snap) }
}

// saveAvailable is saveConsents for the kept updates. Called without m.mu.
func (m *Manager) saveAvailable(seq uint64, snap []softwareupdate.AvailableUpdate) {
	defer m.saves.Done()
	m.saveMu.Lock()
	defer m.saveMu.Unlock()
	if seq <= m.savedKnownSeq {
		return
	}
	m.savedKnownSeq = seq
	if err := m.cfg.AvailableUpdates.Save(m.saveCtx, snap); err != nil {
		m.log.Warn("ota.manager.available_save_failed", slog.Int("count", len(snap)), slog.Any("err", err))
		m.mu.Lock()
		if seq == m.knownSeq {
			m.knownDirty = true
		}
		m.mu.Unlock()
	}
}
