// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/node/src/behavior/system/software-update/SoftwareUpdateManager.ts (matter.js) — pin lifts are followed function by function.

// Update checks: the provider's queries, the products' checks.

package updates

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"strconv"

	"thingfabric.dev/go-fabric/client/exchange"
	provdef "thingfabric.dev/go-fabric/cluster/spec/otasoftwareupdateprovider"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/controller/softwareupdate"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/dcl"
	"thingfabric.dev/go-fabric/internal/pairsignal"
)

// validatePeerDetails is #matchingBasicInformation
// (SoftwareUpdateManager.ts:615-629 at 2fc8945be). Beside it, a
// query whose ids are not the node's attested ones is logged
// ([Manager.noteAttestedIdentity]); the answer does not depend on it.
func (m *Manager) validatePeerDetails(p exchange.PeerAddress, version uint32, vid datatype.VendorID, pid uint16) bool {
	if n := m.nodeAt(p); n != nil {
		m.noteAttestedIdentity(p, n.Record(), vid, pid)
	}
	st, ok := m.basicInformationOf(p)
	return ok && st.SoftwareVersion == version && st.VendorId == vid && st.ProductId == pid
}

// noteAttestedIdentity logs, as one Warn line, a QueryImage whose vendor
// and product id differ from the ids the node's attestation validated when
// it was commissioned (client.Record.AttestedVendorID/AttestedProductID).
// A query the manager answers carries the node's BasicInformation ids, so
// the line means the node reports another identity than the one its
// Certification Declaration was checked against. Nothing is refused on it.
// A node whose attested ids are unknown is not judged. A white-label
// product is not flagged for its DAC's ids: the attested ids are its
// BasicInformation ones, which the declaration lists. A product id the
// same declaration also lists, other than the attested one, is flagged:
// the declaration's product list is not kept.
func (m *Manager) noteAttestedIdentity(p exchange.PeerAddress, rec client.Record, vid datatype.VendorID, pid uint16) {
	av, ap := rec.AttestedVendorID, rec.AttestedProductID
	if av == nil || ap == nil || (*av == vid && *ap == pid) {
		return
	}
	m.log.Warn("ota.manager.attested_identity_mismatch", slog.String("node", peerString(p)),
		slog.Int("attested_vendor_id", int(*av)), slog.Int("attested_product_id", int(*ap)),
		slog.Int("vendor_id", int(vid)), slog.Int("product_id", int(pid)))
}

// UpdateExistsFor is the stored update the querying node gets: the
// node's details must match the query; the candidates are the applicable
// stored images over its version (prod ones, test ones only with
// AllowTestImages, local ones only with AllowLocalImages), newest first; the one whose version is the consent's
// comes first — also for 24 hours after its update failed — else the
// newest, flagged consent-required, when the consent may be delegated to
// the node ([Config].DelegateConsentToRequestor, mayDelegateConsentTo);
// else nothing. A stored image the store would not serve ([Images.Open]:
// a prod or test image not bound to a ledger checksum, unless
// [ImagesConfig].AllowUnverifiedLedgerImages) is no candidate. The error is a
// failed read of the stored images that leaves open whether the node has an
// update: the store could not be listed, or the image that could not be read is
// the consent's or, when the consent may be delegated, any.
//
// Mirrors matter.js packages/node/src/behavior/system/software-update/SoftwareUpdateManager.ts:657-715 at 2fc8945be
// (updateExistsFor).
func (m *Manager) UpdateExistsFor(ctx context.Context, p exchange.PeerAddress, req provdef.QueryImageRequest) (softwareupdate.AvailableDetails, bool, error) {
	if !m.validatePeerDetails(p, req.SoftwareVersion, req.VendorId, req.ProductId) {
		m.log.InfoContext(ctx, "ota.manager.peer_details_mismatch", slog.String("node", peerString(p)))
		m.signal(p, pairsignal.OTAPeerMismatch, req.SoftwareVersion, 0)
		return softwareupdate.AvailableDetails{}, false, nil
	}
	candidates, unread, err := m.storedCandidates(ctx, req.VendorId, req.ProductId, req.SoftwareVersion)
	if err != nil {
		return softwareupdate.AvailableDetails{}, false, err
	}
	delegate := m.mayDelegateConsentTo(p, req)
	m.mu.Lock()
	chosen, required := m.offerOfLocked(p, candidates, req.VendorId, req.ProductId, delegate)
	consented, hasConsent := m.targetOfLocked(p, req.VendorId, req.ProductId)
	m.mu.Unlock()
	if chosen != nil {
		return softwareupdate.AvailableDetails{
			NewSoftwareVersion: chosen.SoftwareVersion, NewSoftwareVersionString: chosen.SoftwareVersionString,
			Filename: chosen.Filename, ConsentRequired: required,
		}, true, nil
	}
	for _, e := range unread {
		if delegate || hasConsent && e.SoftwareVersion == consented {
			return softwareupdate.AvailableDetails{}, false, e
		}
	}
	if len(candidates) == 0 {
		m.signal(p, pairsignal.OTANoCandidate, req.SoftwareVersion, 0)
		return softwareupdate.AvailableDetails{}, false, nil
	}
	m.log.InfoContext(ctx, "ota.manager.no_candidate", slog.String("node", peerString(p)))
	m.signal(p, pairsignal.OTANoConsent, req.SoftwareVersion, 0)
	return softwareupdate.AvailableDetails{}, false, nil
}

// offerOfLocked is the candidate UpdateExistsFor offers: the one whose
// version is the peer's consent for the product, else — when delegate —
// the newest one, flagged consent-required; nil for none. m.mu is held.
//
// Mirrors matter.js packages/node/src/behavior/system/software-update/SoftwareUpdateManager.ts:698-701 at 2fc8945be
// (the consented candidate, else the delegated one).
func (m *Manager) offerOfLocked(p exchange.PeerAddress, candidates []softwareupdate.StoredImage, vid datatype.VendorID, pid uint16, delegate bool) (*softwareupdate.StoredImage, bool) {
	if v, ok := m.targetOfLocked(p, vid, pid); ok {
		for i := range candidates {
			if candidates[i].SoftwareVersion == v {
				return &candidates[i], false
			}
		}
	}
	if delegate && len(candidates) > 0 {
		return &candidates[0], true
	}
	return nil, false
}

// mayDelegateConsentTo reports whether a node whose QueryImage is req may
// obtain the user's consent itself: it says it can, the delegation is on
// ([Config].DelegateConsentToRequestor), and its cached Basic Information
// exists and does not have LocalConfigDisabled set. Called without m.mu.
//
// Mirrors matter.js packages/node/src/behavior/system/software-update/SoftwareUpdateManager.ts:638-647 at 2fc8945be
// (mayDelegateConsentTo).
func (m *Manager) mayDelegateConsentTo(p exchange.PeerAddress, req provdef.QueryImageRequest) bool {
	if req.RequestorCanConsent == nil || !*req.RequestorCanConsent || !m.cfg.DelegateConsentToRequestor {
		return false
	}
	st, ok := m.basicInformationOf(p)
	return ok && !st.LocalConfigDisabled
}

// storedCandidates are UpdateExistsFor's candidates: the stored images
// of vid/pid applicable over version in the modes storedModes allows, as
// [Images.applicable] selects them for the update check — the same set in
// the same order, with what could not be read.
//
// Mirrors matter.js packages/node/src/behavior/system/software-update/SoftwareUpdateManager.ts:685-690 at 2fc8945be
// (updateExistsFor's findApplicable call; #includeNonProductionImages at
// SoftwareUpdateManager.ts:653-655 at 2fc8945be).
func (m *Manager) storedCandidates(ctx context.Context, vid datatype.VendorID, pid uint16, version uint32) ([]softwareupdate.StoredImage, []*softwareupdate.UnreadableImageError, error) {
	return applicable(m.cfg.Images, ctx, vid, pid, version, m.storedModes())
}

// storedModes are the modes of the stored images the manager offers, in
// the check and at QueryImage: prod always, test with AllowTestImages,
// local with AllowLocalImages.
func (m *Manager) storedModes() softwareupdate.ModeSet {
	var modes []softwareupdate.Mode
	if m.cfg.AllowTestImages {
		modes = append(modes, softwareupdate.ModeTest)
	}
	if m.cfg.AllowLocalImages {
		modes = append(modes, softwareupdate.ModeLocal)
	}
	return softwareupdate.StoredModes(modes...)
}

// CheckForUpdates is [controller.SoftwareUpdates].CheckForUpdates, whose documentation states
// the contract.
func (m *Manager) CheckForUpdates(ctx context.Context) error {
	if err := m.closedErr(); err != nil {
		return err
	}
	return m.checkForUpdates(ctx)
}

// checkForUpdates is CheckForUpdates.
func (m *Manager) checkForUpdates(ctx context.Context) error {
	_, failed := m.queryUpdatesAndReport(ctx, nil, true)
	m.cleanupObsoleteUpdates(ctx)
	m.trimImages(ctx)
	return failed
}

// trimImages has the store give up ledger images beyond its total size
// ([softwareupdate.Images.Trim]). It keeps those of a product a node reports, or
// that an update consented to or queued is of. With no node known it does
// nothing: the store may be read before the nodes are.
func (m *Manager) trimImages(ctx context.Context) {
	needed := map[product]struct{}{}
	for _, p := range m.deps.products() {
		needed[p] = struct{}{}
	}
	if len(needed) == 0 {
		return
	}
	m.mu.Lock()
	for _, c := range m.consents {
		needed[product{c.VendorID, c.ProductID}] = struct{}{}
	}
	for _, e := range m.queue {
		needed[product{e.VendorID, e.ProductID}] = struct{}{}
	}
	m.mu.Unlock()
	if _, err := m.cfg.Images.Trim(ctx, func(vid datatype.VendorID, pid uint16) bool {
		_, ok := needed[product{vid, pid}]
		return ok
	}); err != nil {
		m.log.WarnContext(ctx, "ota.manager.trim_failed", slog.Any("err", err))
	}
}

// cleanupObsoleteUpdates is #cleanupObsoleteUpdates
// (SoftwareUpdateManager.ts:734-799 at 2fc8945be): a stored
// prod or test image every node of its product runs at or above goes, and
// so does every test image while test images are not allowed; local
// images stay. An image that cannot be read stays, and is logged.
func (m *Manager) cleanupObsoleteUpdates(ctx context.Context) {
	type key struct {
		vid datatype.VendorID
		pid uint16
	}
	versions := map[key]uint32{}
	for _, n := range m.cfg.Registry.Nodes() {
		st, ok := basicInformation(n)
		if !ok {
			continue
		}
		k := key{st.VendorId, st.ProductId}
		if v, seen := versions[k]; !seen || st.SoftwareVersion < v {
			versions[k] = st.SoftwareVersion
		}
	}
	purgeTest := !m.cfg.AllowTestImages
	if len(versions) == 0 && !purgeTest {
		return
	}
	opts := softwareupdate.FindOptions{}
	if len(versions) == 0 {
		opts.Modes = softwareupdate.ModesOf(softwareupdate.ModeTest)
	}
	stored, err := m.cfg.Images.Find(ctx, opts)
	if err != nil {
		m.log.WarnContext(ctx, "ota.manager.cleanup_incomplete", slog.Any("err", err))
	}
	for _, st := range stored {
		if st.Mode == softwareupdate.ModeLocal {
			continue
		}
		if st.Mode == softwareupdate.ModeTest && purgeTest {
			if n, err := m.cfg.Images.Delete(ctx, softwareupdate.DeleteOptions{Filename: st.Filename}); err == nil && n > 0 {
				m.log.InfoContext(ctx, "ota.manager.cleaned_test_image", slog.String("file", st.Filename))
			}
			continue
		}
		v, ok := versions[key{st.VendorID, st.ProductID}]
		if !ok {
			continue
		}
		if st.SoftwareVersion <= v {
			if n, err := m.cfg.Images.Delete(ctx, softwareupdate.DeleteOptions{Filename: st.Filename}); err == nil && n > 0 {
				m.log.InfoContext(ctx, "ota.manager.cleaned_obsolete_image", slog.String("file", st.Filename))
			}
		}
	}
}

// QueryUpdates is [controller.SoftwareUpdates].QueryUpdates, whose documentation states
// the contract.
func (m *Manager) QueryUpdates(ctx context.Context, only *client.Node, includeStored bool) ([]softwareupdate.PeerUpdate, error) {
	if err := m.closedErr(); err != nil {
		return nil, err
	}
	return m.queryUpdatesAndReport(ctx, only, includeStored)
}

// queryUpdatesAndReport is QueryUpdates.
func (m *Manager) queryUpdatesAndReport(ctx context.Context, only *client.Node, includeStored bool) ([]softwareupdate.PeerUpdate, error) {
	out, ran, failed := m.queryUpdates(ctx, only, includeStored)
	if ran {
		ev := softwareupdate.UpdateEvent{Kind: softwareupdate.UpdateCheckFinished, Updates: slices.Clone(out), Err: failed}
		if only != nil {
			ev.Peer, _ = only.PeerAddress()
		}
		m.obs.emit(ev)
	}
	return out, failed
}

// queryUpdates is QueryUpdates; ran is false when the manager was
// suppressed before the check ended, failed joins the errors of the
// products whose check failed and was passed over.
func (m *Manager) queryUpdates(ctx context.Context, only *client.Node, includeStored bool) (_ []softwareupdate.PeerUpdate, ran bool, failed error) {
	type group struct {
		vid     datatype.VendorID
		pid     uint16
		version uint32
		targets []prepared
	}
	var order []string
	groups := map[string]*group{}
	nodes := m.deps.updatable(only)
	if only == nil {
		m.forgetGone()
	}
	for _, d := range nodes {
		if m.suppressed() {
			return nil, false, nil
		}
		m.observe(d)
		k := strconv.Itoa(int(d.vendorID)) + "-" + strconv.Itoa(int(d.productID)) + "-" + strconv.FormatUint(uint64(d.softwareVersion), 10)
		g := groups[k]
		if g == nil {
			g = &group{vid: datatype.VendorID(d.vendorID), pid: d.productID, version: d.softwareVersion}
			groups[k] = g
			order = append(order, k)
		}
		g.targets = append(g.targets, d)
	}
	if len(groups) == 0 {
		m.log.InfoContext(ctx, "ota.manager.no_updatable_nodes")
		return nil, true, nil
	}
	var out []softwareupdate.PeerUpdate
	for _, k := range order {
		if m.suppressed() {
			return nil, false, nil
		}
		g := groups[k]
		peers, err := m.checkProductForUpdates(ctx, g.vid, g.pid, g.version, g.targets, includeStored)
		if err != nil {
			m.log.WarnContext(ctx, "ota.manager.check_failed", slog.Int("vendor_id", int(g.vid)), slog.Int("product_id", int(g.pid)), slog.Any("err", err))
			failed = errors.Join(failed, productCheckFailed(g.vid, g.pid, g.version, g.targets, err))
			m.productCheckFailedFor(g.vid, g.pid, g.targets, err)
			continue
		}
		m.mu.Lock()
		for _, p := range peers {
			if u, ok := m.known[p]; ok {
				out = append(out, softwareupdate.PeerUpdate{Peer: p, Info: u.Info})
			}
		}
		m.mu.Unlock()
	}
	return out, true, failed
}

// forgetGone drops what the manager keeps for every peer that is gone as
// of one read of the registry (readPresenceLocked): the version it
// observed, the update it found, a startUp to suppress, its attempts, its
// consent (reported as [UpdateConsentChanged], as NodeDeleted does), and
// its queued update, without an event — what #forgetPeer drops
// (SoftwareUpdateManager.ts:312-342 at 2fc8945be) and #dequeueIfGone
// (SoftwareUpdateManager.ts:1342-1353 at 2fc8945be). A check of every node
// runs it, so what a node that left the registry without NodeDeleted
// leaves behind lasts until the next check or queue run.
func (m *Manager) forgetGone() {
	m.mu.Lock()
	gone := m.readPresenceLocked()
	maps.DeleteFunc(m.observed, func(p exchange.PeerAddress, _ uint32) bool { return gone(p) })
	for _, a := range m.attempts.All() {
		if gone(peerOf(a.Peer())) {
			m.attempts.ForgetPeer(a.Peer())
		}
	}
	for p := range m.known {
		if gone(p) {
			m.forgetKnownLocked(p)
		}
	}
	maps.DeleteFunc(m.startUpSuppress, func(p exchange.PeerAddress, _ datatype.SessionID) bool { return gone(p) })
	for p, c := range m.consents {
		if gone(p) {
			m.rememberRemovedLocked(p, 0)
			delete(m.consents, p)
			m.consentsKept.dirty = true
			m.postConsentChangedLocked(p, c.Target, false)
		}
	}
	for _, e := range slices.Clone(m.queue) {
		m.dequeueIfGoneLocked(e, gone)
	}
	maps.DeleteFunc(m.touched, func(p exchange.PeerAddress, _ uint64) bool { return gone(p) })
	m.scheduleExpiryLocked()
	m.unlock()
}

func (m *Manager) suppressed() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.suppress
}

// checkProductForUpdates is #checkProductForUpdates
// (SoftwareUpdateManager.ts:876-938 at 2fc8945be): the
// product's update is found and made available in the store; a node the
// manager holds a consent for exactly that version is queued, every other
// one reported as needing consent.
func (m *Manager) checkProductForUpdates(ctx context.Context, vid datatype.VendorID, pid uint16, version uint32, targets []prepared, includeStored bool) ([]exchange.PeerAddress, error) {
	var opts softwareupdate.CheckOptions
	if includeStored {
		opts.Stored = m.storedModes()
	}
	if !m.cfg.AllowTestImages {
		opts.Ledgers = softwareupdate.ProductionLedger
	}
	started := m.clock.Now()
	info, err := m.cfg.Images.CheckForUpdate(ctx, vid, pid, version, opts)
	m.signalLookup(vid, pid, version, info.SoftwareVersion, m.clock.Now().Sub(started), err)
	if m.suppressed() {
		return nil, nil
	}
	if errors.Is(err, dcl.ErrNotFound) {
		// Ahead of matter.js packages/node/src/behavior/system/software-update/SoftwareUpdateManager.ts:886-888 at 2fc8945be
		// (a check that finds nothing returns before knownUpdates.set at :920, so it leaves knownUpdates as it is): the
		// product's kept updates are withdrawn
		// (BD-Matter-OTAManager-KnownUpdatesKept).
		m.productHasNoUpdate(vid, pid, targets, includeStored)
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if _, err := m.cfg.Images.DownloadUpdate(ctx, info, false); err != nil {
		return nil, err
	}
	m.trimImages(ctx)
	details := softwareupdate.SoftwareUpdateInfo{
		VendorID: info.VendorID, ProductID: info.ProductID, SoftwareVersion: info.SoftwareVersion,
		SoftwareVersionString: info.SoftwareVersionString, ReleaseNotesURL: info.ReleaseNotesURL,
		SpecificationVersion: info.SpecificationVersion, Source: info.Source,
	}
	peers := make([]exchange.PeerAddress, 0, len(targets))
	for _, t := range targets {
		// Mirrors matter.js packages/node/src/behavior/system/software-update/SoftwareUpdateManager.ts:876-938 at 2fc8945be
		// (#checkProductForUpdates, its loop :902-935: a node removed during the check is
		// skipped; a consent for the product queues its version; consent is
		// asked when there is none or it is below the version found).
		if !m.peerPresent(t.peer) {
			m.log.DebugContext(ctx, "ota.manager.removed_during_check", slog.String("node", peerString(t.peer)))
			continue
		}
		peers = append(peers, t.peer)
		m.mu.Lock()
		seen, observed := m.observed[t.peer]
		reached := observed && seen >= details.SoftwareVersion
		if reached {
			// Ahead of matter.js packages/node/src/behavior/system/software-update/SoftwareUpdateManager.ts:920 at 2fc8945be
			// (knownUpdates is set without comparing the node's version): the
			// node reported the found version or a higher one while the check
			// ran, so the update is not kept, one kept before is withdrawn,
			// and updateAvailable — which matter.js emits here without
			// comparing the version (:931-932, emitted at :1257-1258) — is
			// withheld, so UpdateAvailable stays the edge of entering
			// AvailableUpdates (BD-Matter-OTAManager-KnownUpdatesKept). The
			// queueing below is matter.js's unchanged (:927-930): #queueUpdate
			// reads the consent only (:1266-1292, #targetOf :518-523,
			// #retarget :487-507), never the node's version.
			m.withdrawLocked(t.peer, "node runs the version")
		} else {
			m.foundLocked(t.peer, details, version, includeStored)
		}
		m.touchLocked(t.peer)
		if m.suppress {
			// The check began unsuppressed (suppressed above), so this is
			// Close: the withdrawal's pending event may stay behind, as the closed
			// observers drop every later one, and what changed is saved once Close
			// has waited for this check (knownKept.saveLast).
			m.mu.Unlock()
			break
		}
		target, ok := m.targetOfLocked(t.peer, vid, pid)
		if ok {
			m.queueUpdateLocked(t.peer, t.endpoint, vid, pid)
		}
		if !reached && (!ok || target < info.SoftwareVersion) {
			m.postUpdateAvailableLocked(t.peer, details, softwareupdate.Target{VendorID: vid, ProductID: pid, TargetSoftwareVersion: info.SoftwareVersion})
		}
		m.unlock()
	}
	return peers, nil
}
