// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package softwareupdate

import (
	"context"
	"errors"
	"time"

	"thingfabric.dev/go-fabric/client/exchange"
)

// StoredConsent is a consent as a [ConsentStore] keeps it: the peer, the
// update it is for, and the time that update failed at — zero while it did
// not.
type StoredConsent struct {
	Peer     exchange.PeerAddress
	Target   Target
	FailedAt time.Time
}

// ConsentStore keeps the manager's consents across a restart
// ([Config].Consents). matter.js keeps them in memory only ("The consents
// are not persisted.", SoftwareUpdateManager.ts:1557-1558 at effbe2151);
// a consent is an explicit act of the user that a restart in the middle
// of an update should not revoke (BD-Matter-OTAManager-ConsentsPersist).
//
// Load is called by [Manager.Start], and again as long as it fails. Save is called
// with every consent the manager holds after each change of them, never with the
// manager's lock held and one call at a time; it replaces what was stored. Both run
// on the goroutine of an operation of the manager or of its retry and must return
// promptly: [Manager.Close] waits for a Save under way without a bound, and does
// not cancel its context.
//
// A Load whose error wraps [ErrConsentsUnreadable] found a record that is no consents
// and never will be: it counts as none, and the first save replaces it.
//
// A store that fails never makes a consent. Loaded consents count once the store took
// them in a Save of this manager; one that reads and does not write gives none. Until
// then they count as not given, and one that is removed or replaced meanwhile is left
// out. A change that could not be saved stays in force in memory. The observers hear
// of the first failure ([UpdateConsentStoreFailed]) and of the end of it
// ([UpdateConsentStoreWorks]), and RemoveConsent returns [ErrConsentNotStored]. The
// manager tries again with the next change of its state, by itself after a minute and
// then less and less often, once an hour at the least, and a last time in
// [Manager.Close].
//
// One case is left. A removal is lost when the store fails from then on until the
// process ends and works again at the next start: the store then holds what it would
// hold had nothing been removed. Only an UpdateConsentStoreWorks, or a later
// RemoveConsent without an error, says that it is safe.
type ConsentStore interface {
	Load(ctx context.Context) ([]StoredConsent, error)
	Save(ctx context.Context, consents []StoredConsent) error
}

// ErrConsentsUnreadable is wrapped by a [ConsentStore]'s Load whose stored content
// cannot be read as consents (a corrupt record), as opposed to a store that could
// not be read (an I/O error).
var ErrConsentsUnreadable = errors.New("softwareupdate: the stored consents cannot be read")
