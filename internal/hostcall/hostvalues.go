// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package hostcall

import "context"

// WithHostValues returns the context module work continues under after it
// handed module to a host hook that may add values to it and hands back
// host — a tracer's StartSpan, whose returned context carries the host's
// span (concept v16 rule T2; contract.Tracer).
//
// Of host only the values count. The cancellation and the deadline stay
// module's (invariant I: cancellation flows from the module to the host
// only). A module-owned request value — a key whose type is a
// [RequestKey] — is answered from module, never from host, so a host can
// neither remove nor shadow the accessing subject or a change's origin.
// Every other key is answered from host first and falls back to module
// when host does not know it: a host that hands back
// [context.Background] or a cancelled context changes nothing. A nil host
// returns module itself; a nil module is [context.Background].
//
// [Enter] and the no-request test see through the wrapper: a span begun
// on an entered context, or on [NoRequest], leaves it entered, or the
// module's own no-request context — whatever values the tracer added: they
// are observation, and the mark means no subject, not the host's call.
func WithHostValues(module, host context.Context) context.Context {
	if module == nil {
		module = context.Background()
	}
	if host == nil {
		return module
	}
	// The host's context is detached: its cancel state does not answer
	// the standard library's own lookup (context.Cause reads the nearest
	// cancelCtx through Value), so a host can no more replace the
	// module's cancellation cause than its cancellation (review Fable F1).
	return hostValues{Context: module, host: context.WithoutCancel(host)}
}

// hostValues is the module's context with a host's values over it: the
// embedded Context is the module's, which answers Done, Err, Deadline and
// every module request key.
type hostValues struct {
	context.Context
	host context.Context
}

// Value answers a module request key from the module's context, and any
// other key from the host's first.
func (c hostValues) Value(key any) any {
	if _, module := key.(RequestKey); !module {
		if v := c.host.Value(key); v != nil {
			return v
		}
	}
	return c.Context.Value(key)
}

// moduleContext peels every [WithHostValues] wrapper off ctx: the
// module's context below, which decides whether ctx is entered.
func moduleContext(ctx context.Context) context.Context {
	for {
		hv, ok := ctx.(hostValues)
		if !ok {
			return ctx
		}
		ctx = hv.Context
	}
}
