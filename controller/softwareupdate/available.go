// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package softwareupdate

import (
	"context"
	"errors"
	"time"

	"thingfabric.dev/go-fabric/client/exchange"
)

// AvailableUpdate is an update a check found for a node, as
// [Manager.AvailableUpdates] lists it and an [AvailableUpdateStore] keeps
// it. matter.js keeps the same per peer (Internal.knownUpdates,
// SoftwareUpdateManager.ts:2272 at effbe2151) but in memory only and
// without a getter (BD-Matter-OTAManager-KnownUpdatesKept).
//
// The manager keeps it until the node's queued update completes (also to a
// lower version than the one found, as matter.js's #completeUpdate drops
// knownUpdates, SoftwareUpdateManager.ts:1126-1127 at effbe2151), the node's
// Basic Information reports the found version or a higher one or another
// vendor or product than the update's, a check of
// the node's product succeeds without an update within the scope it was
// found in (see LedgerOnly), a later check finds another one (which
// replaces it), or the node is deleted. A check of the product that fails
// keeps it and records the failure.
type AvailableUpdate struct {
	Peer exchange.PeerAddress
	Info SoftwareUpdateInfo
	// NodeSoftwareVersion is the version the node ran when a check last
	// found Info.
	NodeSoftwareVersion uint32
	// CheckedAt is when a check last found Info.
	CheckedAt time.Time
	// CheckFailedAt and CheckError are the last check of the node's
	// product that failed after CheckedAt — when, and the cause of its
	// [ProductCheckError] — zero and empty while none did.
	CheckFailedAt time.Time
	CheckError    string
	// LedgerOnly is set when the check that found it asked the ledgers
	// only (QueryUpdates without includeStored). A later check of the
	// ledgers only that finds nothing withdraws only such an update; a
	// check with the stored images withdraws either. The zero value, as a
	// store without the field restores it, counts as found with the stored
	// images: only a check with them withdraws it.
	LedgerOnly bool
}

// AvailableUpdateStore keeps the updates the manager found across a
// restart ([Config].AvailableUpdates), as [ConsentStore] keeps the
// consents. matter.js keeps them in memory only
// (BD-Matter-OTAManager-KnownUpdatesKept).
//
// Load is called by [Manager.Start], before the first check, and again as
// long as it fails. Save
// is called with every update the manager keeps after each change of
// them, never with the manager's lock held and one call at a time; it
// replaces what was stored, and must return promptly: [Manager.Close]
// waits for a Save under way without a bound.
//
// Start judges what Load returns by the rule that holds at run time, when
// the node's Basic Information changes: the update of a peer no node has,
// whose node's vendor or product differ from the update's, or whose node
// runs the found version or a higher one is dropped — at Start without an
// event, at run time with [UpdateWithdrawn]. A failed Load leaves the
// manager with what it finds from then on and saves nothing until a later one
// succeeds, so the stored updates are not overwritten — except a Load whose error wraps
// [ErrAvailableUpdatesUnreadable]: what is stored cannot be read and never
// will be, so Start logs it, starts without stored updates and overwrites
// it with its first save. A store that failed is tried again as a [ConsentStore]
// is; the failure is logged.
type AvailableUpdateStore interface {
	Load(ctx context.Context) ([]AvailableUpdate, error)
	Save(ctx context.Context, updates []AvailableUpdate) error
}

// ErrAvailableUpdatesUnreadable is wrapped by an [AvailableUpdateStore]'s
// Load whose stored content cannot be read as updates (a corrupt record),
// as opposed to a store that could not be read (an I/O error).
var ErrAvailableUpdatesUnreadable = errors.New("softwareupdate: the stored available updates cannot be read")
