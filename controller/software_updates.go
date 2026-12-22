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

// AddUpdateConsent lets the node be updated to t's version and reports whether
// an update of it is queued then. A node holds one consent, so a new one takes
// the place of the last, whether that failed or not:
//
//   - an address without a node is [softwareupdate.ErrNoNode], a vendor or
//     product other than the applicable node's [softwareupdate.ErrMismatch];
//     both leave everything as it was;
//   - for a node already at t's version or above it stores nothing and returns
//     false;
//   - for a node that takes no updates now it stores the consent and returns
//     false;
//   - for every other it stores the consent and queues the update; one that is
//     queued, and that the node has not begun to follow, changes to t's
//     version.
//
// The announcement waits for its turn in the queue. While the node still
// follows an update to another version, the consent waits for the end of that
// one. The controller keeps the consents in [Config].DB across a restart
// (BD-Matter-OTAManager-ConsentsPersist); matter.js keeps them in memory only
// (SoftwareUpdateManager.ts:1557-1558 at effbe2151).
//
// Mirrors matter.js packages/node/src/behavior/system/software-update/SoftwareUpdateManager.ts:1538-1567
// at effbe2151 (addUpdateConsent).
func (s *SoftwareUpdates) AddUpdateConsent(ctx context.Context, p client.PeerAddress, t OTATarget) (bool, error) {
	queued, err := s.m.AddUpdateConsent(ctx, p, t)
	return queued, closed(err)
}

// ForceUpdate stores the consent as [SoftwareUpdates.AddUpdateConsent] does,
// but announces without waiting for the queue, whatever other nodes are doing:
//
//   - an address without a node is [softwareupdate.ErrNoNode], another vendor
//     or product [softwareupdate.ErrMismatch]; a node that takes no updates
//     now, or is at t's version or above, is
//     [softwareupdate.ErrNotApplicable]. None of them changes anything;
//   - while the node downloads t's version over BDX, only the consent changes:
//     the download goes on, unannounced;
//   - while it downloads any other version, or one the manager does not know,
//     the call is refused with [softwareupdate.ErrNotApplicable];
//   - in every other case an update underway starts over with the new consent,
//     and is announced unless an announcement is still running.
//
// A BDX session registered for the node stays registered until its next
// download takes the place. Success does not mean that the node was announced
// to.
//
// Mirrors matter.js packages/node/src/behavior/system/software-update/SoftwareUpdateManager.ts:1455-1524
// at effbe2151 (forceUpdate).
func (s *SoftwareUpdates) ForceUpdate(ctx context.Context, p client.PeerAddress, t OTATarget) error {
	return closed(s.m.ForceUpdate(ctx, p, t))
}

// RemoveConsent withdraws the node's consent for version, or whatever it holds
// when version is 0. Offers of that version (of any, for 0) lose their apply
// right, so an ApplyUpdateRequest under their token is refused unless the
// update already applies, and the node's queries that made no offer yet end,
// answered NotAvailable. What becomes of a queued update to that version
// depends on how far it is:
//
//   - applying: nothing can stop it, it goes on;
//   - announced, or taken up by the node: it is dropped with updateFailed
//     ([softwareupdate.ErrUpdateCancelled]) and its BDX transfer cancelled;
//   - waiting, or being announced: it is dropped with updateFailed and the
//     announcement aborted.
//
// An update that already had its updateFailed gets no second one. With 0, the
// node's transfer is cancelled even if no queued update belongs to it, unless
// an update applies. If the node still has a consent once a transfer was
// cancelled, its update is queued anew. After the controller's Close began it
// removes nothing and returns the closed error.
//
// Mirrors matter.js packages/node/src/behavior/system/software-update/SoftwareUpdateManager.ts:1639-1723
// at effbe2151 (removeConsent).
func (s *SoftwareUpdates) RemoveConsent(p client.PeerAddress, version uint32) error {
	return closed(s.m.RemoveConsent(p, version))
}

// HasConsent reports a consent of the node, for version when it is not 0; the
// consent of an update that failed counts for 24 more hours.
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

// QueuedUpdates is a snapshot of the update queue. An update that failed is
// absent from the moment updateFailed reported it, and back when the node
// tries again unasked; the status is the phase's, stalled for an update
// underway without activity or a moving transfer.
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
