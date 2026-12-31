// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package sessionturn carries the turn of a session's message through the
// context its handler runs under: of a session's messages the bridge handles
// one after the other (bridge/session_order.go), and a handler that waits for
// something other than the session's next message — the peer's answer on the
// same session, a held WebRTC signal — hands the turn on first, so the message
// it waits for is not queued behind it.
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
	return context.WithValue(ctx, key{}, func() bool { once.Do(release); return true })
}

// Keep returns a copy of ctx whose turn cannot be left: for a message whose
// followers must not be handled beside it, whatever its handler waits for — a
// group message, whose copies are told apart in the order they arrive, and a
// part of a chunked write that another follows, which goes on from what this one
// leaves.
func Keep(ctx context.Context) context.Context {
	return context.WithValue(ctx, key{}, func() bool { return false })
}

// Leave hands the turn of the session the message behind ctx arrived on
// to that session's next message. A context without a turn releases
// nothing, and leaving a turn already left is a no-op. It reports whether the
// handler holds up no message of the session any more: false when the turn is
// kept ([Keep]), and a wait that others hold up has to be short.
func Leave(ctx context.Context) (left bool) {
	leave, ok := ctx.Value(key{}).(func() bool)
	return !ok || leave()
}
