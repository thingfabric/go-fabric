// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package softwareupdate

import (
	"context"
	"time"

	"thingfabric.dev/go-fabric/client/exchange"
)

// StoredConsent is a consent as a [ConsentStore] keeps it: the peer, the
// update it is for, and when the update to its version failed — zero
// while it did not.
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
