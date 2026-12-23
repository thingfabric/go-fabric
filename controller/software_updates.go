// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package controller

import (
	"context"
	"errors"

	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/controller/internal/updates"
)

// SoftwareUpdates is the controller's update manager as a host drives it
// — matter.js's SoftwareUpdateManager (docs/OTA.md "Triggering an
// Update", "Monitoring Update Progress" at effbe2151): the consents, the
// checks, the queue and the events. The manager itself is the
// controller's: it observes the nodes, serves the provider and runs its
// queue, and nothing of that is the host's to call. [Controller.SoftwareUpdates]
// returns it.
//
// Once the controller's Close has begun, the methods that change the
// manager's state or start a check — AddUpdateConsent, ForceUpdate,
// RemoveConsent, QueryUpdates and CheckForUpdates — change nothing and
// return [ErrClosed], where they
// reported a success the closed manager no longer kept; that includes a
// call from an [SoftwareUpdates.Observe] callback delivering an event
// Close left queued. HasConsent, QueuedUpdates and AvailableUpdates read
// what is left.
type SoftwareUpdates struct{ m *updates.Manager }

// closed answers the manager's [updates.ErrClosed] with [ErrClosed];
// any other error passes through.
func closed(err error) error {
	if errors.Is(err, updates.ErrClosed) {
		return ErrClosed
	}
	return err
}

// Observe calls fn with every [softwareupdate.UpdateEvent] from now on,
// until the returned stop is called; stop is idempotent, and no event is
// delivered to fn after it returned except the one a running call is
// delivering. The events are delivered in the order the manager's state
// moved, one at a time, on a goroutine of the manager's that holds none
// of its locks — fn may call back into the manager (QueuedUpdates,
// HasConsent) and may close the controller. A panicking fn is logged
// (ota.manager.observer_panic) and the others still run. The controller's
// Close ends the events: those emitted before it are still delivered,
// after it returned when they had not been yet, and none emitted after
// it. ctx is the values of the context [New] was given, without its
// cancellation: the event is delivered after the state moved, so no
// caller's context owns it.
func (s *SoftwareUpdates) Observe(fn func(ctx context.Context, ev OTAUpdateEvent)) (stop func()) {
	return s.m.Observe(fn)
}

// AddUpdateConsent is the user's yes to one update: t names the product and
// the version, and replaces what was agreed for the node before. The result
// tells whether the update now has a place in the queue. It has none when the
// node needs no update (t's version is not above its own; nothing is stored)
// or takes none at the moment (the consent is stored for later). A caller with
// a wrong address gets [softwareupdate.ErrNoNode], one with another product
// than an applicable node's [softwareupdate.ErrMismatch], and the former
// consent stays.
//
// The queue decides when the node is announced to. An update the node already
// works on is not switched to t's version; t's follows it.
//
// The controller keeps the consents in [Config].DB across a restart
// (BD-Matter-OTAManager-ConsentsPersist); matter.js keeps them in memory only
// (SoftwareUpdateManager.ts:1557-1558 at effbe2151).
//
// Mirrors matter.js packages/node/src/behavior/system/software-update/SoftwareUpdateManager.ts:1538-1567
// at effbe2151 (addUpdateConsent).
func (s *SoftwareUpdates) AddUpdateConsent(ctx context.Context, p client.PeerAddress, t OTATarget) (bool, error) {
	queued, err := s.m.AddUpdateConsent(ctx, p, t)
	return queued, closed(err)
}

// ForceUpdate is [SoftwareUpdates.AddUpdateConsent] for a caller who does not
// want to wait: the node is announced to past the queue, at once unless an
// announcement to it is still on its way. A nil error says that the consent is
// stored, not that the node heard the announcement.
//
// It has no effect, and says why, where an update cannot begin:
// [softwareupdate.ErrNoNode] and [softwareupdate.ErrMismatch] as there,
// [softwareupdate.ErrNotApplicable] for a node that takes no updates now or
// needs none, and also for one in the middle of a download of something else
// than t's version, which is not interrupted. If the download is of t's
// version, there is nothing to announce and only the consent is renewed. Any
// other update underway is begun again.
//
// The node's next download, not this call, replaces a BDX session registered
// for it.
//
// Mirrors matter.js packages/node/src/behavior/system/software-update/SoftwareUpdateManager.ts:1455-1524
// at effbe2151 (forceUpdate).
func (s *SoftwareUpdates) ForceUpdate(ctx context.Context, p client.PeerAddress, t OTATarget) error {
	return closed(s.m.ForceUpdate(ctx, p, t))
}

// RemoveConsent undoes [SoftwareUpdates.AddUpdateConsent] for version; 0 means
// whatever the node has. How much of a running update it can still stop:
//
//   - all of it up to the apply: the queue entry goes, reported as
//     [softwareupdate.UpdateFailed] with [softwareupdate.ErrUpdateCancelled]
//     unless its failure was reported before; so do a transfer and an
//     announcement on their way. The update token stops working, and a query
//     still without an answer gets NotAvailable;
//   - nothing of an apply in progress.
//
// With 0 the node's transfer ends too when no queue entry stands for it. A
// consent to another version that the node still has is queued after a
// cancelled transfer. Once the controller's Close began the call fails with
// the closed error and changes nothing.
//
// The removal is also stored before the call returns. An error that wraps
// [softwareupdate.ErrConsentNotStored] says that it was not: the consent is
// removed as long as the controller runs, and the manager goes on trying to store
// that ([softwareupdate.UpdateConsentStoreWorks]), but a controller started again
// before it succeeds may have the consent back.
//
// Mirrors matter.js packages/node/src/behavior/system/software-update/SoftwareUpdateManager.ts:1639-1723
// at effbe2151 (removeConsent).
func (s *SoftwareUpdates) RemoveConsent(p client.PeerAddress, version uint32) error {
	return closed(s.m.RemoveConsent(p, version))
}

// HasConsent answers for one version, or for any when version is 0.
//
// Mirrors matter.js packages/node/src/behavior/system/software-update/SoftwareUpdateManager.ts:1627-1637
// at effbe2151 (hasConsent).
func (s *SoftwareUpdates) HasConsent(p client.PeerAddress, version uint32) bool {
	return s.m.HasConsent(p, version)
}

// QueryUpdates checks every node, or only, for updates over the ledgers
// and — with includeStored — the stored images, and returns the nodes it
// found one for — queryUpdates (SoftwareUpdateManager.ts:810-870 at
// effbe2151). A check the manager ran (it
// was not suppressed) ends with an [softwareupdate.UpdateCheckFinished] event. A product
// whose check failed is logged and passed over and the others are still
// checked: the nodes returned are those of the products that succeeded,
// and the error joins the failures, one [*softwareupdate.ProductCheckError] per product
// naming its nodes (errors.Join, [softwareupdate.ProductCheckErrors]; the event's Err is
// the same error). It is nil only when every product's check succeeded, so a
// caller that treats any error as fatal discards the updates found
// besides (review II, R2-P6-err-1912).
func (s *SoftwareUpdates) QueryUpdates(ctx context.Context, only *client.Node, includeStored bool) ([]OTAPeerUpdate, error) {
	out, err := s.m.QueryUpdates(ctx, only, includeStored)
	return out, closed(err)
}

// QueuedUpdates lists what the update queue holds, each entry with the status
// its phase stands for; a silent one reads as stalled. Failed updates are left
// out, a caller learns of them by [softwareupdate.UpdateFailed].
//
// Mirrors matter.js packages/node/src/behavior/system/software-update/SoftwareUpdateManager.ts:388-430
// at effbe2151 (queuedUpdates).
func (s *SoftwareUpdates) QueuedUpdates() []OTAPendingUpdate { return s.m.QueuedUpdates() }

// AvailableUpdates is a snapshot of the updates the checks found, one per
// node, by fabric index and node id: the update's details, the version
// the node ran when a check found it, when, and the last check of the
// node's product that failed since. An update stays listed until the
// node's queued update completes (also to a lower version than the one
// found, as matter.js's #completeUpdate drops it,
// SoftwareUpdateManager.ts:1126-1127 at effbe2151), the node reports the
// found version or a higher one, or another vendor or product than the
// update's ([softwareupdate.UpdateWithdrawn]), a check
// of the product succeeds without an update within the scope the update
// was found in — a check without the stored images withdraws only an
// update such a check found ([softwareupdate.AvailableUpdate].LedgerOnly),
// a check with them either ([softwareupdate.UpdateWithdrawn]) — a check
// finds another one ([softwareupdate.UpdateAvailable] replaces it), or the
// node is deleted; a check that fails keeps it. The controller keeps
// them in [Config].DB across a restart and restores them, without events,
// when it comes back, dropping by the same rule those whose node is gone,
// changed its vendor or product or runs the version by then.
//
// Ahead of matter.js packages/node/src/behavior/system/software-update/SoftwareUpdateManager.ts:2272 at effbe2151
// (knownUpdates, in memory only, without a getter; read only in
// queryUpdates, :854; not cleared by a check that finds nothing,
// :886-888): BD-Matter-OTAManager-KnownUpdatesKept.
func (s *SoftwareUpdates) AvailableUpdates() []OTAAvailableUpdate { return s.m.AvailableUpdates() }

// CheckForUpdates checks every node for updates, stored images included,
// and purges the stored images no node needs — checkForUpdates
// (SoftwareUpdateManager.ts:722-725 at effbe2151). It runs under every
// [softwareupdate.CheckPolicy], [softwareupdate.CheckOnRequestOnly] included: the host asked.
// A product whose check failed is logged and passed over, the others are
// still checked and the purge still runs; the error joins the failures of
// those products (errors.Join), as [SoftwareUpdates.QueryUpdates] returns them,
// and is nil only when every product's check succeeded (review II,
// R2-P6-err-1912).
func (s *SoftwareUpdates) CheckForUpdates(ctx context.Context) error {
	return closed(s.m.CheckForUpdates(ctx))
}
