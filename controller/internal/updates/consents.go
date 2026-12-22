// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package updates

import (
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

// loadConsents loads the stored consents and drops those that would not have
// survived at run time: of a peer without a node, or with a node of another
// vendor or product (forgetGone, AddUpdateConsent); for a version the node
// already has or has passed (completeUpdateLocked); of an update that failed,
// once its 24 hours are over (expireFailedUpdates). ok is false without a
// store or when Load failed. Called without m.mu: it reads the registry.
func (m *Manager) loadConsents() (out []restoredConsent, ok bool) {
	store := m.cfg.Consents
	if store == nil {
		return nil, false
	}
	stored, err := store.Load(m.life)
	if err != nil {
		m.log.Warn("ota.manager.consents_load_failed", slog.Any("err", err))
		return nil, false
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
	return out, true
}

// rememberRemovedLocked marks the consent of p to version (0: every
// version) as removed while the stored consents are not restored yet —
// before Start, with a store — so Start does not bring it back. m.mu is
// held.
func (m *Manager) rememberRemovedLocked(p exchange.PeerAddress, version uint32) {
	if m.cfg.Consents == nil || m.consentsKept.loaded || m.closed || !m.suppress {
		return
	}
	if m.removedBeforeStart == nil {
		m.removedBeforeStart = map[exchange.PeerAddress][]uint32{}
	}
	m.removedBeforeStart[p] = append(m.removedBeforeStart[p], version)
}

// removedBeforeStartLocked reports whether the consent of p to version was
// removed before Start. m.mu is held.
func (m *Manager) removedBeforeStartLocked(p exchange.PeerAddress, version uint32) bool {
	for _, v := range m.removedBeforeStart[p] {
		if v == 0 || v == version {
			return true
		}
	}
	return false
}

// restoreConsentsLocked takes the restored consents as storeConsentLocked
// takes a new one — reported as [UpdateConsentChanged], an applicable
// node's update queued — keeping a failed one's failedAt, so its retention
// runs on and its entry waits as failed. A consent given before Start
// stays and the stored one of that peer is dropped, as is one that
// RemoveConsent or NodeDeleted removed before Start. From now on the
// consents are saved. m.mu is held.
func (m *Manager) restoreConsentsLocked(restored []restoredConsent) {
	for _, rc := range restored {
		p, t := rc.Peer, rc.Target
		if m.removedBeforeStartLocked(p, t.TargetSoftwareVersion) {
			m.log.Info("ota.manager.stored_consent_dropped", slog.String("node", peerString(p)),
				slog.Uint64("target", uint64(t.TargetSoftwareVersion)), slog.String("reason", "removed before Start"))
			m.consentsKept.dirty = true
			continue
		}
		if m.consents[p] != nil {
			m.consentsKept.dirty = true
			continue
		}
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
	m.consentsKept.loaded = true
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
