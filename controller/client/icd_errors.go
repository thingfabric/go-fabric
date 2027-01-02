// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package client

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/icd"
)

// TrustedEcosystemVendors are the administrators an ICD registration's
// single-admin guard ignores by default: Apple (0x1384, whose keychain
// does not subscribe), Samsung SmartThings (0x110a) and the Open Home
// Foundation / Home Assistant (0x134b). Mirrors matter.js
// packages/node/src/behavior/system/icd/IcdMultiAdminError.ts:37-41
// (TRUSTED_ECOSYSTEM_VENDORS).
var TrustedEcosystemVendors = []datatype.VendorID{0x1384, 0x110a, 0x134b}

// ICDMultiAdminError refuses an ICD registration on a peer administered
// by more than one fabric of vendors not ignored: their Check-In clients
// would compete for the device's few slots. It is an [ErrICDOperation].
// Mirrors matter.js IcdMultiAdminError.ts:16-27.
type ICDMultiAdminError struct {
	// AdminVendorIDs are the counted vendors, each once.
	AdminVendorIDs []datatype.VendorID
}

func (e *ICDMultiAdminError) Error() string {
	return fmt.Sprintf("client: no ICD registration beside %d administrators of other vendors: "+
		"allow it with AllowMultiAdmin, or name their vendor ids in IgnoredVendors", len(e.AdminVendorIDs))
}

// Unwrap makes the error an [ErrICDOperation], as matter.js's is an
// ImplementationError.
func (e *ICDMultiAdminError) Unwrap() error { return ErrICDOperation }

// AssertSingleAdmin refuses more than one administrator of vendors outside
// ignored unless allowMultiAdmin. Mirrors IcdMultiAdminError.ts:56-73.
func AssertSingleAdmin(vendorIDs, ignored []datatype.VendorID, allowMultiAdmin bool) error {
	if allowMultiAdmin {
		return nil
	}
	var counted []datatype.VendorID
	for _, v := range vendorIDs {
		if !slices.Contains(ignored, v) {
			counted = append(counted, v)
		}
	}
	if len(counted) <= 1 {
		return nil
	}
	var unique []datatype.VendorID
	for _, v := range counted {
		if !slices.Contains(unique, v) {
			unique = append(unique, v)
		}
	}
	return &ICDMultiAdminError{AdminVendorIDs: unique}
}

// ICDPeerAsleepError is a held interaction whose LIT ICD peer did not wake
// in time. Mirrors matter.js IcdPeerAsleepError.ts:17-25.
type ICDPeerAsleepError struct {
	Peer    PeerAddress
	Timeout time.Duration
}

func (e *ICDPeerAsleepError) Error() string {
	return fmt.Sprintf("client: the LIT ICD %s slept on for %v", peerAddressString(e.Peer), e.Timeout)
}

// ICDPeerNotAwaitedError is the end of a hold for a LIT ICD peer that slept
// while its registration ended: by [ICDClient.Forget] or
// [ICDClient.Unregister], because the node was removed or because the
// registry was closed. The peer did not wake, and what waited for it was not
// sent. matter.js sends then (`suspend`, IcdPeerWakefulness.ts:185-191 at
// 2fc8945be; BD-Matter-ICDClient-HoldEndsWithRegistration).
type ICDPeerNotAwaitedError struct {
	Peer PeerAddress
}

func (e *ICDPeerNotAwaitedError) Error() string {
	return fmt.Sprintf("client: the LIT ICD %s is no longer awaited: its registration ended while it slept", peerAddressString(e.Peer))
}

// notAwaited reports an [*ICDPeerNotAwaitedError].
func notAwaited(err error) bool {
	_, ok := errors.AsType[*ICDPeerNotAwaitedError](err)
	return ok
}

// Errors of the ICD client.
var (
	// ErrICDOperation: an ICD client call its state refuses — matter.js's
	// ImplementationError of IcdClient (a registration exists, another
	// operation runs, no subscription, the peer offline or without CIP).
	ErrICDOperation = errors.New("client: ICD operation refused")
	// ErrICDAbandoned: an ICD operation another one, decommission or
	// shutdown abandoned — matter.js's AbortedError.
	ErrICDAbandoned = errors.New("client: ICD operation abandoned")
)

type icdAwaitKey struct{}

// ModuleRequestKey marks icdAwaitKey as a module-owned context key
// (internal/hostcall.RequestKey): a host call's entry masks it.
func (icdAwaitKey) ModuleRequestKey() {}

// icdAwait is the hold of one interaction: skip, or a timeout override.
type icdAwait struct {
	skip    bool
	timeout time.Duration
}

// WithICDAwaitTimeout sets how long the Read, Write, Invoke or
// [ICDClient.Unregister] under ctx waits for a LIT ICD that sleeps, instead of
// up to its next Check-In — matter.js's per-request icdAwaitTimeout
// (ClientRequest.ts:65), which its unregister does not take.
func WithICDAwaitTimeout(ctx context.Context, d time.Duration) context.Context {
	return context.WithValue(ctx, icdAwaitKey{}, icdAwait{timeout: d})
}

// withoutICDHold sends the interaction ctx carries without a hold,
// for the ICD client's own interactions. This module's: matter.js holds
// every read, write and invoke (ClientNodeInteraction.ts:87, :194, :219).
func withoutICDHold(ctx context.Context) context.Context {
	return context.WithValue(ctx, icdAwaitKey{}, icdAwait{skip: true})
}

// HoldUntilICDPeerAwake waits, for a peer that needs awaiting and sleeps,
// until w reports it awake: at most timeout (0: w's NextCheckInWithin,
// the time to the peer's next Check-In) on w's clock. A peer without a
// wakefulness, or awake, passes at once, and so does one that leaves the LIT
// mode meanwhile, since it can be reached. A peer that does not wake in
// time is an [*ICDPeerAsleepError], one whose registration ends while it
// sleeps an [*ICDPeerNotAwaitedError]; an ended ctx its error. Mirrors
// matter.js packages/node/src/behavior/system/icd/holdUntilIcdPeerAwake.ts:21-69,
// where the end of the registration passes as well
// (BD-Matter-ICDClient-HoldEndsWithRegistration).
func HoldUntilICDPeerAwake(ctx context.Context, w *icd.PeerWakefulness, peer PeerAddress, timeout time.Duration, log *slog.Logger) error {
	if w == nil {
		return nil
	}
	if timeout <= 0 {
		timeout = w.NextCheckInWithin()
	}
	// AwaitAwake alone decides; this look is for the log.
	if log != nil && !w.Awake() {
		attrs := []any{slog.String("peer", peerAddressString(peer)), slog.Duration("timeout", timeout)}
		if due, ok := w.NextCheckInDue(); ok {
			attrs = append(attrs, slog.Time("next_check_in", due))
		}
		log.InfoContext(ctx, "matter.controller.client.icd_hold", attrs...)
	}
	switch w.AwaitAwake(ctx, timeout) {
	case icd.AwaitAborted:
		return ctx.Err()
	case icd.AwaitTimeout:
		return &ICDPeerAsleepError{Peer: peer, Timeout: timeout}
	case icd.AwaitEnded:
		return &ICDPeerNotAwaitedError{Peer: peer}
	case icd.AwaitAwakeResult, icd.AwaitNotNeeded:
	}
	return nil
}
