// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package sessionturn carries the turn of a session's message through the
// context its handler runs under: of a session's messages the bridge handles
// one after the other (bridge/session_order.go), and a handler that waits for
// something other than the session's next message — the peer's answer on the
// same session, a held WebRTC signal — hands the turn on first, so the message
// it waits for is not queued behind it. A handler that does not come back has its
// turn taken ([Overdue]).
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

// turn is what a context carries of its message's turn.
type turn struct {
	release func() // at most once; nil without a turn to hand on
	// keep: the handler does not leave the turn by itself; always: nor is it
	// taken from it.
	keep, always bool
	// overdue are told when the turn is taken, the one added last first.
	overdue []func()
}

func of(ctx context.Context) turn {
	t, _ := ctx.Value(key{}).(turn)
	return t
}

// With returns a copy of ctx that carries release, the hand-over of the
// turn of the session whose message the handler under ctx serves. release
// runs at most once, however often the turn is left; a nil release
// carries no turn.
func With(ctx context.Context, release func()) context.Context {
	if release == nil {
		return ctx
	}
	var once sync.Once
	return context.WithValue(ctx, key{}, turn{release: func() { once.Do(release) }})
}

// Keep returns a copy of ctx whose turn cannot be left, nor taken: for a message
// whose follower goes on from what this one leaves, a part of a chunked write that
// another follows.
func Keep(ctx context.Context) context.Context {
	t := of(ctx)
	t.keep, t.always = true, true
	return context.WithValue(ctx, key{}, t)
}

// KeepWhileDue returns a copy of ctx whose turn its handler cannot leave, whatever
// it waits for, and which is taken from it once it is [Overdue]: for a group
// message, which the next one follows in order as long as the handler comes back.
func KeepWhileDue(ctx context.Context) context.Context {
	t := of(ctx)
	t.keep = true
	return context.WithValue(ctx, key{}, t)
}

// OnOverdue returns a copy of ctx whose [Overdue] calls f as well, before it takes
// the turn: for what the message's handling withholds from others until it returns.
func OnOverdue(ctx context.Context, f func()) context.Context {
	t := of(ctx)
	t.overdue = append([]func(){f}, t.overdue...)
	return context.WithValue(ctx, key{}, t)
}

// Leave hands the turn of the session the message behind ctx arrived on
// to that session's next message. A context without a turn releases
// nothing, and leaving a turn already left is a no-op. It reports whether the
// handler holds up no message of the session any more: false when the turn is
// kept ([Keep], [KeepWhileDue]), and a wait that others hold up has to be short.
func Leave(ctx context.Context) (left bool) {
	t := of(ctx)
	if t.keep {
		return false
	}
	t.end()
	return true
}

// Overdue says that the handler of the message behind ctx has not come back for
// longer than the others wait for it: what it withholds is let go ([OnOverdue]), and
// its turn goes to the session's next message, while it runs on beside that one.
// Called for each call the handler does not come back from. It reports whether the
// handler holds up no message any more: false for a turn that is never taken ([Keep]).
func Overdue(ctx context.Context) (left bool) {
	t := of(ctx)
	for _, f := range t.overdue {
		f()
	}
	if t.always {
		return false
	}
	t.end()
	return true
}

func (t turn) end() {
	if t.release != nil {
		t.release()
	}
}
