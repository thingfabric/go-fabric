// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package updates

import (
	"errors"
	"log/slog"
	"maps"
	"slices"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/controller/softwareupdate"
	"thingfabric.dev/go-fabric/datatype"
)

// restoredConsent is a stored consent Start restores, with what it read
// of the node: its OTA requestor endpoint while it is applicable.
type restoredConsent struct {
	softwareupdate.StoredConsent
	endpoint   datatype.EndpointNumber
	applicable bool
}

// readConsents reads the stored consents and makes them the manager's: at Start,
// and again after a while when the store failed. Called without m.mu.
func (m *Manager) readConsents() {
	restored, err := m.confirmedConsents()
	m.mu.Lock()
	m.takeConsentsLocked(restored, err)
	m.unlock()
}

// confirmedConsents loads the stored consents and has the store take them again,
// as they are now, before any of them counts. A store that does not take a write
// could not take a removal either, and a consent the host has withdrawn may be in it
// for that very reason: what the manager acts on, it can also revoke. A store
// without consents is not written. Called without m.mu.
func (m *Manager) confirmedConsents() ([]restoredConsent, error) {
	restored, err := m.loadConsents()
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	restored = m.leaveOutRemovedLocked(restored)
	if len(restored) == 0 {
		m.mu.Unlock()
		return nil, nil
	}
	set := m.storedConsentsLocked()
	for _, rc := range restored {
		set = append(set, rc.StoredConsent)
	}
	m.consentsKept.dirty = false // a change from here on is saved again
	m.mu.Unlock()
	slices.SortFunc(set, func(a, b softwareupdate.StoredConsent) int { return comparePeers(a.Peer, b.Peer) })
	m.saveMu.Lock()
	defer m.saveMu.Unlock()
	if err := m.cfg.Consents.Save(m.saveCtx, set); err != nil {
		m.log.Warn("ota.manager.consents_not_confirmed", slog.Int("count", len(set)), slog.Any("err", err))
		// The set held what the manager was given before the read as well.
		m.mu.Lock()
		m.consentsKept.dirty = true
		m.mu.Unlock()
		return nil, err
	}
	return restored, nil
}

// leaveOutRemovedLocked is restored without the consents that were removed or
// replaced since the store was written. m.mu is held.
func (m *Manager) leaveOutRemovedLocked(restored []restoredConsent) []restoredConsent {
	return slices.DeleteFunc(restored, func(rc restoredConsent) bool {
		removed := m.removedUnreadLocked(rc.Peer, rc.Target.TargetSoftwareVersion)
		if removed {
			m.log.Info("ota.manager.stored_consent_dropped", slog.String("node", peerString(rc.Peer)),
				slog.Uint64("target", uint64(rc.Target.TargetSoftwareVersion)), slog.String("reason", "removed before it was read"))
		}
		if removed || m.consents[rc.Peer] != nil {
			m.consentsKept.dirty = true
			return true
		}
		return false
	})
}

// takeConsentsLocked takes what loadConsents returned. m.mu is held.
func (m *Manager) takeConsentsLocked(restored []restoredConsent, err error) {
	switch {
	case m.consentsKept.save == nil || m.consentsKept.loaded || m.closed:
	case err != nil:
		m.consentsKept.failedLocked(err)
	default:
		m.restoreConsentsLocked(restored)
	}
}

// loadConsents loads the stored consents and drops those that would not have
// survived at run time: of a peer without a node, or with a node of another
// vendor or product (forgetGone, AddUpdateConsent); for a version the node
// already has or has passed (completeUpdateLocked); of an update that failed,
// once its 24 hours are over (expireFailedUpdates). Without a store
// there is none. Called without m.mu: it reads the registry.
func (m *Manager) loadConsents() (out []restoredConsent, err error) {
	store := m.cfg.Consents
	if store == nil {
		return nil, nil
	}
	stored, err := store.Load(m.life)
	if errors.Is(err, softwareupdate.ErrConsentsUnreadable) {
		// Tried again, it would fail the same way for good.
		m.log.Warn("ota.manager.consents_unreadable_dropped", slog.Any("err", err))
		m.mu.Lock()
		m.consentsKept.dirty = true
		m.consentsKept.report(err)
		m.mu.Unlock()
		return nil, nil
	}
	if err != nil {
		m.log.Warn("ota.manager.consents_load_failed", slog.Any("err", err))
		return nil, err
	}
	now := m.clock.Now()
	for _, sc := range stored {
		p, t := sc.Peer, sc.Target
		drop := func(why string) {
			m.log.Info("ota.manager.stored_consent_dropped", slog.String("node", peerString(p)),
				slog.Uint64("target", uint64(t.TargetSoftwareVersion)), slog.String("reason", why))
		}
		if err := assertTarget(t); err != nil {
			drop(err.Error())
			continue
		}
		if !sc.FailedAt.IsZero() && !sc.FailedAt.Add(failedUpdateRetention).After(now) {
			drop("failed update retention ended")
			continue
		}
		endpoint, applicable, err := m.otaEndpointFor(p, t)
		if err != nil {
			drop(err.Error())
			continue
		}
		if running, known := m.softwareVersionOf(p); known && t.TargetSoftwareVersion <= running {
			drop("node runs the target or a higher version")
			continue
		}
		out = append(out, restoredConsent{StoredConsent: sc, endpoint: endpoint, applicable: applicable})
	}
	if len(out) != len(stored) {
		// The dropped ones leave the store with the first save.
		m.mu.Lock()
		m.consentsKept.dirty = true
		m.mu.Unlock()
	}
	return out, nil
}

// rememberRemovedLocked marks the consent of p to version (0: every version) as
// removed while the stored consents are not read yet — before Start, or while the
// store fails — so they do not bring it back. A p without a node id stands for its
// whole fabric. m.mu is held.
func (m *Manager) rememberRemovedLocked(p exchange.PeerAddress, version uint32) {
	if m.cfg.Consents == nil || m.consentsKept.loaded || m.closed {
		return
	}
	if m.removedUnread == nil {
		m.removedUnread = map[exchange.PeerAddress][]uint32{}
	}
	m.removedUnread[p] = append(m.removedUnread[p], version)
}

// removedUnreadLocked reports whether the consent of p to version was
// removed before the stored ones were read. m.mu is held.
func (m *Manager) removedUnreadLocked(p exchange.PeerAddress, version uint32) bool {
	fabric := exchange.PeerAddress{FabricIndex: p.FabricIndex} // no node has the id 0
	return len(m.removedUnread[fabric]) > 0 ||
		slices.ContainsFunc(m.removedUnread[p], func(v uint32) bool { return v == 0 || v == version })
}

// restoreConsentsLocked takes the restored consents as storeConsentLocked
// takes a new one — reported as [UpdateConsentChanged], an applicable
// node's update queued — keeping a failed one's failedAt, so its retention
// runs on and its entry waits as failed. A consent given before Start
// stays and the stored one of that peer is dropped, as is one that
// RemoveConsent or NodeDeleted removed before Start. From now on the
// consents are saved. The removals are known until then. m.mu is held.
func (m *Manager) restoreConsentsLocked(restored []restoredConsent) {
	for _, rc := range m.leaveOutRemovedLocked(restored) {
		p, t := rc.Peer, rc.Target
		m.consents[p] = &consent{Target: t, peer: p, failedAt: rc.FailedAt}
		m.touchLocked(p)
		m.postConsentChangedLocked(p, t, true)
		m.log.Info("ota.manager.consent_restored", slog.String("node", peerString(p)),
			slog.Uint64("target", uint64(t.TargetSoftwareVersion)))
		if rc.applicable {
			m.queueUpdateLocked(p, rc.endpoint, t.VendorID, t.ProductID)
		}
	}
	m.scheduleExpiryLocked()
	m.removedUnread = nil
	m.consentsKept.readLocked()
}

// storedConsentsLocked is the consents as their store keeps them, by peer. m.mu is
// held.
func (m *Manager) storedConsentsLocked() []softwareupdate.StoredConsent {
	out := make([]softwareupdate.StoredConsent, 0, len(m.consents))
	for _, p := range slices.SortedFunc(maps.Keys(m.consents), comparePeers) {
		c := m.consents[p]
		out = append(out, softwareupdate.StoredConsent{Peer: p, Target: c.Target, FailedAt: c.failedAt})
	}
	return out
}
