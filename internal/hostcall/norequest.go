// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package hostcall

import (
	"context"
	"reflect"
)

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
	// noRequestPtr is noRequest's identity (a [context.WithValue] context
	// is a pointer), as [isBareNoRequest] compares it.
	noRequestPtr = reflect.ValueOf(noRequest).Pointer()
	// withoutCancelType is the type [context.WithoutCancel] returns.
	withoutCancelType = reflect.TypeOf(context.WithoutCancel(context.Background()))
	// hostValuesType is the type [WithHostValues] returns.
	hostValuesType = reflect.TypeOf(hostValues{})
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

// isBareNoRequest reports whether ctx is [NoRequest] itself, or it
// detached by any number of [context.WithoutCancel] — a notify seam, a
// module listener and a timer's capture each may detach once more: the
// module's own deferral of a change no request caused, which [Enter]
// keeps as it is.
//
// The detaches are peeled by their type, the one [context.WithoutCancel]
// returns: only the standard library builds one, and it answers every
// Value with its parent's, so a chain of them ending in noRequest carries
// the mark and nothing else — a host value or cancellation on the way is
// another type, and the chain is not bare.
//
// A host's values over the module's context ([WithHostValues]: a tracer's
// span) are peeled the same way, by the module's context they wrap: they
// are observation, not the host's call (concept v16 rule T3).
func isBareNoRequest(ctx context.Context) bool {
	v := reflect.ValueOf(ctx)
	for {
		switch {
		case v.Type() == withoutCancelType && v.Kind() == reflect.Struct && v.NumField() == 1 && v.Field(0).Kind() == reflect.Interface:
			v = v.Field(0).Elem() // never nil: WithoutCancel refuses a nil parent
		case v.Type() == hostValuesType:
			v = v.Field(0).Elem() // the module's context; WithHostValues never wraps a nil one
		default:
			return v.Kind() == reflect.Pointer && v.Pointer() == noRequestPtr
		}
	}
}
