// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package softwareupdate

import (
	"errors"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/cluster/core"
)

// UpdateEventKind is what an [UpdateEvent] reports.
type UpdateEventKind uint8

// The kinds of an [UpdateEvent]. Available, Applying, Done and Failed are
// matter.js's SoftwareUpdateManager events updateAvailable, updateApplying,
// updateDone and updateFailed (packages/node/src/behavior/system/
// software-update/SoftwareUpdateManager.ts:2296-2325 at effbe2151), emitted
// where matter.js emits them (requestConsentForUpdate,
// SoftwareUpdateManager.ts:1257-1259 at effbe2151; #reportAttemptStatus,
// SoftwareUpdateManager.ts:2037-2066 at effbe2151; #dequeue,
// SoftwareUpdateManager.ts:529-537 at effbe2151, from #completeUpdate,
// #retarget, #failUpdate and removeConsent). ConsentChanged,
// CheckFinished, Queued, TransferStarted, Status, TransferProgress and
// Withdrawn are this module's own: matter.js emits nothing when a consent
// is added, removed or expires, when a check ends, when #queueUpdate
// queues an entry or #retarget moves its target, or when an attempt first
// reports Downloading, and it never withdraws a found update: knownUpdates
// has no getter and no event when an update no longer applies. One update
// reports Queued, TransferStarted, TransferProgress while the image
// transfers, Applying, then Done or Failed.
const (
	// UpdateAvailable: a check found an update for a node the manager
	// holds no consent for (requestConsentForUpdate); Info
	// carries its details. AddUpdateConsent grants it. It is the edge of
	// the update entering [Manager.AvailableUpdates]: a node that reported
	// the found version or a higher one while the check ran gets none,
	// where matter.js emits updateAvailable without comparing the version
	// (BD-Matter-OTAManager-KnownUpdatesKept).
	UpdateAvailable UpdateEventKind = iota + 1
	// UpdateConsentChanged: a consent was added or replaced
	// (AddUpdateConsent, ForceUpdate) or removed (RemoveConsent, a node
	// deleted, a failed consent expired after 24 hours); Consented says
	// which. Go-only.
	UpdateConsentChanged
	// UpdateCheckFinished: a check for updates ended (QueryUpdates, and so
	// CheckForUpdates and the periodic check); Updates are the nodes it
	// found an update for, Err the errors of the products whose check
	// failed and was passed over (QueryUpdates itself goes on, as
	// queryUpdates does, SoftwareUpdateManager.ts:810-870 at effbe2151).
	// Peer is the node of a check of one
	// node, zero otherwise. Go-only.
	UpdateCheckFinished
	// UpdateApplying: the node was allowed to apply the image its queued
	// update follows, the first Applying of the linked attempt.
	UpdateApplying
	// UpdateDone: the node runs the target version.
	UpdateDone
	// UpdateFailed closes a queued update without success; Err tells a failure
	// ([ErrNotApplied]) from a withdrawal ([ErrUpdateCancelled]). A listener
	// sees one per consent, and can still see UpdateDone after it, as a node
	// may repeat the update by itself while the consent lasts. What ends
	// without a listener's concern, the node's deletion or an expired consent,
	// has no event (SoftwareUpdateManager.ts:2319-2325 at effbe2151).
	UpdateFailed
	// UpdateQueued: an update entered the queue (#queueUpdate)
	// — a consent that queues, ForceUpdate, or a check that found an
	// update with a consent held — or a queued entry not yet in progress
	// took a different target, or a new consent to the version whose
	// update failed made the waiting entry a new update; not when a
	// periodic check queues the same target again. Go-only.
	UpdateQueued
	// UpdateTransferStarted: the node began downloading the image — the
	// update's first Downloading status, which the provider reports when
	// the node's BDX session starts; a retry's new session does not
	// report it again. A new update — a different target, or a new
	// consent after the update failed — reports it again. Go-only.
	UpdateTransferStarted
	// UpdateStatus: the provider reported a status of a node's update
	// attempt — every status, and Done with the version a node's
	// NotifyUpdateApplied names; Status and Version carry them. It is
	// delivered as every event is, never on the path that received the
	// node's message. Go-only.
	UpdateStatus
	// UpdateTransferProgress: the node's BDX download of the queued
	// update moved; Transferred and Length carry the values
	// [PendingUpdate].BDXTransferred and BDXDataLength report for it.
	// Throttled per update to one event a second on the manager's clock,
	// with the newest value; the transfer's final value is reported though
	// it falls inside the second, so the count reaches its end before
	// UpdateApplying. Reported after the update's TransferStarted and never
	// after its Applying, Done or Failed; only the node's running transfer
	// reports, so a late report of a transfer a retry replaced is dropped.
	// A retry's new transfer reports from its own counter, so Transferred
	// may fall below the value last reported; no other mark tells the
	// retry. Go-only.
	UpdateTransferProgress
	// UpdateWithdrawn: an update [Manager.AvailableUpdates] listed for the
	// node is no longer available — the node's Basic Information reports
	// the found version or a higher one (also while a check runs) or
	// another vendorId or productId than the update's, or a
	// check of the node's product succeeded without an update within the
	// scope the update was found in ([AvailableUpdate].LedgerOnly); Info
	// and Target carry the withdrawn
	// update. Not reported when the update completes (UpdateDone reports
	// that) or the node is deleted, nor for an update a check replaced
	// with another (UpdateAvailable reports the new one) or one Start
	// drops while it restores them. Go-only
	// (BD-Matter-OTAManager-KnownUpdatesKept).
	UpdateWithdrawn
	// UpdateConsentStoreFailed: the [ConsentStore] could not be read or written; Err
	// tells why. The stored consents a manager could not read, or could not write
	// back, count as not given. A consent removed since may still be stored. If
	// the controller ends before UpdateConsentStoreWorks and the store works again
	// at the next start, that consent is given again: a host that shows consents
	// tells its user so. The manager goes on trying and does not repeat the
	// report. Go-only.
	UpdateConsentStoreFailed
	// UpdateConsentStoreWorks: the store that failed took what the manager holds;
	// what was removed meanwhile is out of it. It does not follow a failure with
	// [ErrConsentsUnreadable]: what was stored then is lost, not late. Go-only.
	UpdateConsentStoreWorks
)

// String is the kind's name: available, consent_changed, check_finished,
// applying, done, failed, queued, transfer_started, status,
// transfer_progress, withdrawn, consent_store_failed,
// consent_store_works.
func (k UpdateEventKind) String() string {
	switch k {
	case UpdateAvailable:
		return "available"
	case UpdateConsentChanged:
		return "consent_changed"
	case UpdateCheckFinished:
		return "check_finished"
	case UpdateApplying:
		return "applying"
	case UpdateDone:
		return "done"
	case UpdateFailed:
		return "failed"
	case UpdateQueued:
		return "queued"
	case UpdateTransferStarted:
		return "transfer_started"
	case UpdateStatus:
		return "status"
	case UpdateTransferProgress:
		return "transfer_progress"
	case UpdateWithdrawn:
		return "withdrawn"
	case UpdateConsentStoreFailed:
		return "consent_store_failed"
	case UpdateConsentStoreWorks:
		return "consent_store_works"
	}
	return "unknown"
}

// ErrNotApplied is the Err of an [UpdateFailed] whose update failed: the
// node came back from its restart, resubscribed or queried again below
// the target version after it applied, or its query found no image for
// the update (#failUpdate, SoftwareUpdateManager.ts:1142-1174 at
// effbe2151).
var ErrNotApplied = errors.New("softwareupdate: the node did not apply the update")

// ErrConsentNotStored is RemoveConsent's error for a consent that is removed, as
// long as the manager runs, but may still be in the [ConsentStore]: the store
// could not be read or written. It wraps the store's error.
var ErrConsentNotStored = errors.New("softwareupdate: the consent is removed, but the consent store may still hold it")

// ErrUpdateCancelled is the Err of an [UpdateFailed] whose update was
// cancelled before it applied — its consent removed (removeConsent,
// SoftwareUpdateManager.ts:1694-1713 at effbe2151) — or that ended without a
// consent left (#retarget, SoftwareUpdateManager.ts:487-496 at effbe2151).
var ErrUpdateCancelled = errors.New("softwareupdate: the update was cancelled")

// UpdateEvent is one report of the update manager's Observe
// (controller.SoftwareUpdates.Observe).
type UpdateEvent struct {
	Kind UpdateEventKind
	// Peer is the node; zero for an [UpdateCheckFinished] of every node.
	Peer exchange.PeerAddress
	// Target is the update: the found version of UpdateAvailable and
	// UpdateWithdrawn, the consent's of UpdateConsentChanged, the queued
	// entry's otherwise.
	Target Target
	// Info is the found update of UpdateAvailable, the withdrawn one of
	// UpdateWithdrawn.
	Info SoftwareUpdateInfo
	// Consented, for UpdateConsentChanged, is whether the manager holds
	// the consent now.
	Consented bool
	// Updates are the nodes an UpdateCheckFinished found an update for.
	Updates []PeerUpdate
	// Err is the error of UpdateCheckFinished, UpdateFailed and
	// UpdateConsentStoreFailed.
	Err error
	// Status and Version are the status an UpdateStatus reports and the
	// version of the attempt it belongs to.
	Status  core.OTAUpdateStatus
	Version uint32
	// Transferred and Length, for UpdateTransferProgress, are the bytes
	// the transfer sent and its length, nil while unknown — the values of
	// [PendingUpdate].BDXTransferred and BDXDataLength.
	Transferred uint64
	Length      *uint64
}
