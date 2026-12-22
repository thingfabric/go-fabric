// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package sessionturn carries the turn of a session's message through the
// context its handler runs under: the bridge hands a session's messages to
// their handlers one at a time, in arrival order (bridge/session_order.go),
// and a handler that waits for something other than the session's next
// message — the peer's answer on the same session, a held WebRTC signal
// (decision 744, cluster/camera Requestor.HoldUnknownSignals) — hands the
// turn on first, so the message it waits for is not queued behind it.
//
// The package is a leaf both sides import: bridge puts the release into
// the dispatch context ([With]), a server's handler releases it ([Leave]).
// It replaces a mutable seam variable the bridge installed from its init,
// which broke the one import cycle among the seams (cluster/camera →
// bridge → cluster/camera).
package sessionturn

import (
	"context"
	"sync"
)

type key struct{}

// ModuleRequestKey marks key as a module-owned context key
// (internal/hostcall.RequestKey): a host call's entry masks it.
func (key) ModuleRequestKey() {}

// With returns a copy of ctx that carries release, the hand-over of the
// turn of the session whose message the handler under ctx serves. release
// runs at most once, however often the turn is left; a nil release
// carries no turn.
func With(ctx context.Context, release func()) context.Context {
	if release == nil {
		return ctx
	}
	var once sync.Once
	return context.WithValue(ctx, key{}, func() { once.Do(release) })
}

// Leave hands the turn of the session the message behind ctx arrived on
// to that session's next message. A context without a turn releases
// nothing, and leaving a turn already left is a no-op.
func Leave(ctx context.Context) {
	if release, ok := ctx.Value(key{}).(func()); ok {
		release()
	}
}
