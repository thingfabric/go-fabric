// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package subscriptionseam carries the one-way seam through which the
// module's tests reach a subscription manager's engine tick, which is not
// public API: a test drives one tick at a time and waits for the reports
// it started, where production runs the manager's own ticker (review #69).
//
// Direction of the edge: package im/subscription installs the resolver
// from its init; the module's tests read it.
//
// Form R (one resolver per subject type): this package must not import
// im/subscription — subscription imports this one to install the resolver,
// and the reverse edge would close an import cycle — so the resolver takes
// its subject as any, asserts it once, and returns a view typed over the
// standard library. A subject of another type is a build defect and panics
// in the resolver.
package subscriptionseam

import (
	"context"
	"time"
)

// Manager is the test-support view of a *subscription.Manager.
type Manager interface {
	// Tick runs one engine tick at now — the reports that are due, the
	// keep-alives, the ended subscriptions — and waits for the reports it
	// started, so a test observes them deterministically.
	Tick(ctx context.Context, now time.Time)
}

// Of returns the view of m, a non-nil *subscription.Manager. Set by
// im/subscription's init; nil until that package is linked.
var Of func(m any) Manager
