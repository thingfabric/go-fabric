// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package hostcall

import (
	"context"
	"sync/atomic"
)

// commandKey carries the running commands a context was handed out for
// ([ForCommand]).
type commandKey struct{}

// ModuleRequestKey marks commandKey ([RequestKey]).
func (commandKey) ModuleRequestKey() {}

// runningCommand is one command of one server.
type runningCommand struct {
	server any
	ended  atomic.Bool
	outer  *runningCommand // the command it was invoked from
}

// ForCommand returns ctx for the host's part of a command server runs — its
// port, its own handler — and the function that ends the command. A change
// the host makes on server with that context, before the command ends, is a
// part of the command ([InCommand]); one made with any other context is the
// host's own, whatever else runs. server is a pointer.
func ForCommand(ctx context.Context, server any) (handed context.Context, end func()) {
	outer := runningIn(ctx)
	c := &runningCommand{server: server, outer: outer}
	return context.WithValue(ctx, commandKey{}, c), func() { c.ended.Store(true) }
}

// InCommand reports whether ctx was handed out for a command of server that
// still runs. A host method asks with the context it was called with, before
// [Enter], which masks it.
func InCommand(ctx context.Context, server any) bool {
	for c := runningIn(ctx); c != nil; c = c.outer {
		if c.server == server && !c.ended.Load() {
			return true
		}
	}
	return false
}

// EnterSet is [Enter] for a call that hands a host's set on to the server
// that takes it: every request value is masked, but the server still learns
// whether the host set with a command's context ([InCommand]). The server
// enters the call itself, which masks that too.
func EnterSet(ctx context.Context) context.Context {
	c := runningIn(ctx)
	if c == nil {
		return Enter(ctx)
	}
	return context.WithValue(Enter(ctx), commandKey{}, c)
}

// runningIn is the innermost command ctx was handed out for; nil
// for none.
func runningIn(ctx context.Context) *runningCommand {
	if ctx == nil {
		return nil
	}
	c, _ := ctx.Value(commandKey{}).(*runningCommand)
	return c
}

// PastCommand is ctx for those told of a change: what they do in answer is
// their own and no part of the command.
func PastCommand(ctx context.Context) context.Context {
	if runningIn(ctx) == nil {
		return ctx
	}
	return context.WithValue(ctx, commandKey{}, (*runningCommand)(nil))
}
