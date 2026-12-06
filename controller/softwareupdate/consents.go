// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package softwareupdate

import (
	"cmp"
	"context"
	"log/slog"
	"maps"
	"slices"
	"time"

	"thingfabric.dev/go-fabric/datatype"
)

// StoredConsent is a consent as a [ConsentStore] keeps it: the peer, the
// update it is for, and when the update to its version failed — zero
// while it did not.
type StoredConsent struct {
	Peer     Peer
	Target   Target
	FailedAt time.Time
}

// ConsentStore keeps the manager's consents across a restart
// ([Config].Consents). matter.js keeps them in memory only ("The consents
// are not persisted.", SoftwareUpdateManager.ts:1557-1558 at db91886c);
// a consent is an explicit act of the user that a restart in the middle
// of an update should not revoke (BD-Matter-OTAManager-ConsentsPersist).
//
// Load is called once, by [Manager.Start]. Save is called with every
// consent the manager holds after each change of them, never with the
// manager's lock held and one call at a time; it replaces what was
// stored. Save runs on the goroutine of an operation of the manager — the
// change's own or one that ends while it runs — and must return promptly:
// [Manager.Close] waits for a Save under way without a bound, and does
// not cancel its context.
//
// A failed Load leaves the manager with the consents in memory and saves
// nothing, so the stored ones are not overwritten. A failed Save is
// logged, the change stays in force in memory, and the consents count as
// unsaved again unless a newer save is already under way: the next change
// of the manager's state saves them. The retry comes only with such
// activity — a store that keeps failing costs one attempt and one warning
// per operation — and after [Manager.Close] there is none.
type ConsentStore interface {
	Load(ctx context.Context) ([]StoredConsent, error)
	Save(ctx context.Context, consents []StoredConsent) error
}

// restoredConsent is a stored consent Start restores, with what it read
// of the node: its OTA requestor endpoint while it is applicable.
type restoredConsent struct {
	StoredConsent
	endpoint   datatype.EndpointNumber
	applicable bool
}

// loadConsents loads the stored consents and judges them by the rules that
// hold at run time: the consent of a peer no node has, or whose node's
// vendor or product differ, is dropped (as forgetGone and
// AddUpdateConsent drop and refuse it); one for a version at or below the
// one the node runs is dropped (as completeUpdateLocked drops it); a
// failed one whose 24-hour retention ended is dropped (as
// expireFailedUpdates drops it). ok is false without a store or when Load
// failed. Called without m.mu: it reads the registry.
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
		if err := t.assert(); err != nil {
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
		m.consentsDirty = true
		m.mu.Unlock()
	}
	return out, true
}

// rememberRemovedLocked marks the consent of p to version (0: every
// version) as removed while the stored consents are not restored yet —
// before Start, with a store — so Start does not bring it back. m.mu is
// held.
func (m *Manager) rememberRemovedLocked(p Peer, version uint32) {
	if m.cfg.Consents == nil || m.consentsLoaded || m.closed || !m.suppress {
		return
	}
	if m.removedBeforeStart == nil {
		m.removedBeforeStart = map[Peer][]uint32{}
	}
	m.removedBeforeStart[p] = append(m.removedBeforeStart[p], version)
}

// removedBeforeStartLocked reports whether the consent of p to version was
// removed before Start. m.mu is held.
func (m *Manager) removedBeforeStartLocked(p Peer, version uint32) bool {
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
			m.consentsDirty = true
			continue
		}
		if m.consents[p] != nil {
			m.consentsDirty = true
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
	m.consentsLoaded = true
}

// takeConsentSaveLocked takes a snapshot of the consents when they changed
// since the last one and returns the save of it, which the caller runs
// once m.mu is released; nil when there is nothing to save, no store, the
// stored consents are not loaded yet, or the manager is closed. m.mu is
// held.
func (m *Manager) takeConsentSaveLocked() func() {
	if !m.consentsDirty || !m.consentsLoaded || m.cfg.Consents == nil || m.closed {
		return nil
	}
	m.consentsDirty = false
	m.consentSeq++
	seq := m.consentSeq
	snap := make([]StoredConsent, 0, len(m.consents))
	for _, p := range slices.SortedFunc(maps.Keys(m.consents), func(a, b Peer) int {
		return cmp.Or(cmp.Compare(a.FabricIndex, b.FabricIndex), cmp.Compare(a.NodeID, b.NodeID))
	}) {
		c := m.consents[p]
		snap = append(snap, StoredConsent{Peer: p, Target: c.Target, FailedAt: c.failedAt})
	}
	m.saves.Add(1)
	return func() { m.saveConsents(seq, snap) }
}

// saveConsents saves the snapshot seq, unless a newer one was saved
// already. A failed save marks the consents unsaved again while seq is the
// newest snapshot taken — a newer one carries the change and is saved on
// its own — so the next unlock takes another. Called without m.mu.
func (m *Manager) saveConsents(seq uint64, snap []StoredConsent) {
	defer m.saves.Done()
	m.saveMu.Lock()
	defer m.saveMu.Unlock()
	if seq <= m.savedSeq {
		return
	}
	m.savedSeq = seq
	if err := m.cfg.Consents.Save(m.saveCtx, snap); err != nil {
		m.log.Warn("ota.manager.consents_save_failed", slog.Int("count", len(snap)), slog.Any("err", err))
		m.mu.Lock()
		if seq == m.consentSeq {
			m.consentsDirty = true
		}
		m.mu.Unlock()
	}
}
