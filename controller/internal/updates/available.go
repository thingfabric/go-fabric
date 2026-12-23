// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package updates

import (
	"cmp"
	"errors"
	"log/slog"
	"maps"
	"slices"

	"thingfabric.dev/go-fabric/client/exchange"
	basicinfo "thingfabric.dev/go-fabric/cluster/spec/basicinformation"
	"thingfabric.dev/go-fabric/controller/softwareupdate"
	"thingfabric.dev/go-fabric/datatype"
)

// The updates a check found (m.known) — matter.js's Internal.knownUpdates
// — kept readable, persisted and invalidated.
//
// Ahead of matter.js packages/node/src/behavior/system/software-update/SoftwareUpdateManager.ts:2272 at effbe2151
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
// at effbe2151).
// m.mu is held.
func (m *Manager) foundLocked(p exchange.PeerAddress, details softwareupdate.SoftwareUpdateInfo, version uint32, includeStored bool) {
	m.known[p] = softwareupdate.AvailableUpdate{
		Peer: p, Info: details, NodeSoftwareVersion: version, CheckedAt: m.clock.Now(), LedgerOnly: !includeStored,
	}
	m.knownKept.dirty = true
}

// forgetKnownLocked drops p's kept update without an event — completion
// and deletion, as matter.js drops knownUpdates (#completeUpdate,
// #forgetPeer). m.mu is held.
func (m *Manager) forgetKnownLocked(p exchange.PeerAddress) {
	m.goneUnreadLocked(p)
	if _, ok := m.known[p]; ok {
		delete(m.known, p)
		m.knownKept.dirty = true
	}
}

// goneUnreadLocked marks that no stored update of p applies any more while the
// stored ones are not read yet (rememberRemovedLocked). m.mu is held.
func (m *Manager) goneUnreadLocked(p exchange.PeerAddress) {
	if m.knownKept.save == nil || m.knownKept.loaded || m.closed {
		return
	}
	if m.knownGone == nil {
		m.knownGone = map[exchange.PeerAddress]bool{}
	}
	m.knownGone[p] = true
}

// withdrawLocked drops p's kept update and reports it as
// [softwareupdate.UpdateWithdrawn]. m.mu is held.
func (m *Manager) withdrawLocked(p exchange.PeerAddress, why string) {
	u, ok := m.known[p]
	if !ok {
		return
	}
	delete(m.known, p)
	m.knownKept.dirty = true
	m.log.Info("ota.manager.update_withdrawn", slog.String("node", peerString(p)),
		slog.Uint64("version", uint64(u.Info.SoftwareVersion)), slog.String("reason", why))
	t := softwareupdate.Target{VendorID: u.Info.VendorID, ProductID: u.Info.ProductID, TargetSoftwareVersion: u.Info.SoftwareVersion}
	m.postEventLocked(softwareupdate.UpdateEvent{Kind: softwareupdate.UpdateWithdrawn, Peer: p, Target: t, Info: u.Info})
}

// stillApplies reports whether the kept update u still applies to the
// node whose Basic Information is st, and why not when it does not: the
// node's vendor or product differ from the update's — checked first, as
// a version of another product says nothing about this one — or the node
// runs the update's version or a higher one. The restore (loadAvailable)
// and the run time (basicInformationChanged) judge by this one rule.
func stillApplies(u softwareupdate.SoftwareUpdateInfo, st basicinfo.State) (ok bool, why string) {
	if uint16(st.VendorId) != uint16(u.VendorID) || st.ProductId != u.ProductID {
		return false, "node does not match the update's vendorId/productId"
	}
	if st.SoftwareVersion >= u.SoftwareVersion {
		return false, "node runs the version or a higher one"
	}
	return true, ""
}

// basicInformationChanged withdraws p's kept update when it no longer
// applies to the node's Basic Information st (stillApplies) — NodeChanged,
// which sees every applied read or report, a changed vendorId or
// productId as much as a changed softwareVersion.
func (m *Manager) basicInformationChanged(p exchange.PeerAddress, st basicinfo.State) {
	m.mu.Lock()
	u, ok := m.known[p]
	if !ok || m.suppress {
		m.mu.Unlock()
		return
	}
	if ok, why := stillApplies(u.Info, st); !ok {
		m.withdrawLocked(p, why)
	}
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
		if includeStored {
			m.goneUnreadLocked(t.peer)
		}
		if u, ok := m.known[t.peer]; ok && u.Info.VendorID == vid && u.Info.ProductID == pid && (includeStored || u.LedgerOnly) {
			m.withdrawLocked(t.peer, "no update found")
		}
	}
	m.unlock()
}

// productCheckFailedFor keeps the targets' updates of the product vid-pid,
// recording the failed check — as matter.js keeps knownUpdates when a
// product's check throws (queryUpdates, SoftwareUpdateManager.ts:851-865 at
// effbe2151).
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
			m.knownKept.dirty = true
		}
	}
	m.unlock()
}

// readAvailable reads the stored updates and makes them the manager's, as
// readConsents does the consents. Called without m.mu.
func (m *Manager) readAvailable() {
	restored, err := m.loadAvailable()
	m.mu.Lock()
	m.takeAvailableLocked(restored, err)
	m.unlock()
}

// takeAvailableLocked takes what loadAvailable returned. m.mu is held.
func (m *Manager) takeAvailableLocked(restored []softwareupdate.AvailableUpdate, err error) {
	switch {
	case m.knownKept.save == nil || m.knownKept.loaded || m.closed:
	case err != nil:
		m.knownKept.failedLocked(err)
	default:
		m.restoreAvailableLocked(restored)
	}
}

// loadAvailable loads the stored updates and judges them by the rule
// that holds at run time (stillApplies, as NodeChanged applies it): the
// update of a peer no node has, whose node's vendor or product differ, or
// whose node runs the update's version or a higher one is dropped, without
// an event. A node whose Basic Information is not cached keeps its update.
// A Load that found the stored updates unreadable
// ([softwareupdate.ErrAvailableUpdatesUnreadable]) is no update and no
// error, so the first save overwrites what cannot be read. Called without
// m.mu: it reads the registry.
func (m *Manager) loadAvailable() (out []softwareupdate.AvailableUpdate, err error) {
	store := m.cfg.AvailableUpdates
	if store == nil {
		return nil, nil
	}
	stored, err := store.Load(m.life)
	if errors.Is(err, softwareupdate.ErrAvailableUpdatesUnreadable) {
		// Kept unloaded, the store would stay unwritten for good: every
		// later Start fails on the same content.
		m.log.Warn("ota.manager.available_unreadable_dropped", slog.Any("err", err))
		m.mu.Lock()
		m.knownKept.dirty = true
		m.mu.Unlock()
		return nil, nil
	}
	if err != nil {
		m.log.Warn("ota.manager.available_load_failed", slog.Any("err", err))
		return nil, err
	}
	for i := range stored {
		u := &stored[i]
		drop := func(why string) {
			m.log.Info("ota.manager.stored_update_dropped", slog.String("node", peerString(u.Peer)),
				slog.Uint64("version", uint64(u.Info.SoftwareVersion)), slog.String("reason", why))
		}
		if !m.peerPresent(u.Peer) {
			drop("its node is gone")
			continue
		}
		if st, known := m.basicInformationOf(u.Peer); known {
			if ok, why := stillApplies(u.Info, st); !ok {
				drop(why)
				continue
			}
		}
		out = append(out, *u)
	}
	if len(out) != len(stored) {
		// The dropped ones leave the store with the first save.
		m.mu.Lock()
		m.knownKept.dirty = true
		m.mu.Unlock()
	}
	return out, nil
}

// restoreAvailableLocked takes the restored updates, without an event; an
// update found since is kept over the stored one. From now on the updates
// are saved. m.mu is held.
//
// It does not judge them again: loadAvailable read the registry without
// m.mu, and a NodeDeleted or NodeChanged between that read and this call
// finds the manager suppressed and changes nothing. Such an update stays
// until the node's next NodeChanged (basicInformationChanged) or the next
// full check (forgetGone), which drop it as at run time.
func (m *Manager) restoreAvailableLocked(restored []softwareupdate.AvailableUpdate) {
	for i := range restored {
		u := &restored[i]
		if _, ok := m.known[u.Peer]; ok || m.knownGone[u.Peer] {
			m.knownKept.dirty = true
			continue
		}
		m.known[u.Peer] = *u
		m.touchLocked(u.Peer)
	}
	if len(restored) > 0 {
		m.log.Info("ota.manager.available_restored", slog.Int("count", len(restored)))
	}
	m.knownGone = nil
	m.knownKept.readLocked()
}
