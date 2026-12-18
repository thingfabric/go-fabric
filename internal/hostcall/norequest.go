// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package hostcall

import "context"

// noRequestKey marks the context of a change no request caused
// ([NoRequest]).
type noRequestKey struct{}

// ModuleRequestKey marks noRequestKey as a module-owned context key: a
// context a host derived from [NoRequest] and hands back to a setter is
// the host's call, and [Enter] masks the mark on it.
func (noRequestKey) ModuleRequestKey() {}

var (
	// noRequest is the one "no request" context.
	noRequest = context.WithValue(context.Background(), noRequestKey{}, true)
	// noRequestDetached is noRequest as a notify seam hands it on
	// ([context.WithoutCancel] of it; the wrapper is a comparable value,
	// so equal wrappers compare equal).
	noRequestDetached = context.WithoutCancel(noRequest)
)

// NoRequest is the context of a change no request caused: an interface
// watcher's poll, an assembly-time stamp, a module-to-module seam without
// a context. It carries no value of its own but the mark. The seam that
// hands a change to the host's hooks — the bridge's hook context, behind
// which the node's and the controller's fan-outs sit — replaces it with
// the run's values (the host's HandlerContext), so a host hook sees the
// same values for a change with no request behind it as for one with
// (concept v15 §D row 2). A server's own observers, which no run owns,
// get it as it is.
func NoRequest() context.Context { return noRequest }

// IsNoRequest reports whether ctx is [NoRequest] or derived from it
// without being entered: the mark survives [context.WithoutCancel] and
// a module's own [context.WithValue], and [Enter] masks it on a context a
// host derived from it.
func IsNoRequest(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	v, _ := ctx.Value(noRequestKey{}).(bool)
	return v
}

// isBareNoRequest reports whether ctx is [NoRequest] itself, or it as a
// notify seam detached it: the module's own deferral of a change no
// request caused, which [Enter] keeps as it is.
func isBareNoRequest(ctx context.Context) bool {
	return ctx == noRequest || ctx == noRequestDetached
}
