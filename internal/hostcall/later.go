// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package hostcall

import "context"

// tellerKey carries the caller that tells a module-to-module call's
// changes ([TellLater]).
type tellerKey struct{}

// ModuleRequestKey marks tellerKey ([RequestKey]).
func (tellerKey) ModuleRequestKey() {}

// TellLater returns ctx for one module server's call of another's host
// method while the caller holds a lock its own callers may take: the
// callee's change is made at once, but telling its observers — who may call
// the caller back — is handed to hold ([Tell]), for the caller to run once
// it released the lock. It is put on the ctx of that one call only: a host
// a caller's port reaches with the command's ctx tells its own changes.
func TellLater(ctx context.Context, hold func(tell func())) context.Context {
	return context.WithValue(ctx, tellerKey{}, hold)
}

// Tell runs tell, or hands it to the caller that asked for it with
// [TellLater]. ctx is the one the method was called with, before [Enter].
func Tell(ctx context.Context, tell func()) {
	if ctx != nil {
		if hold, ok := ctx.Value(tellerKey{}).(func(func())); ok {
			hold(tell)
			return
		}
	}
	tell()
}
