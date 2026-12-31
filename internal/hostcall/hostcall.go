// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package hostcall is the entry of a host call: the context a host hands a
// method that changes module state — a generated typed server's Set,
// MarkChanged and Record<Event>, a kit server's host mutator,
// specserver's SetAttributes and EmitEvent — passes [Enter] before any of
// the call's work sees it (issue #811).
//
// Enter makes the call the host's, wherever the host makes it from. A
// host may hand back a context the module gave it — the one an OnChanged
// observer, a command handler or a write veto received — and that context
// carries a controller request's module-owned values: the accessing
// subject, the change's origin, a server's commit window, the write
// transaction, the after-response hook, the session turn. None of them
// may change what the host's call means, so Enter masks every one: its
// [context.Context.Value] answers nil for a key whose type is a
// [RequestKey]. Every value the host put on the context itself, and every
// value of a host's HandlerContext hook, passes through unchanged.
//
// Enter also strips the cancellation and the deadline: a host call that
// changes module state is not abortable. The module never checks the
// context's Err at a host entry, before or between the steps of the
// call; a cancelled context changes nothing (invariant I: cancellation
// flows from the module to the host only).
//
// matter.js does the opposite by default: a reactor joins the context of
// the emitter and writes with that session's authority. This module's
// divergence is recorded in notes/parity/by_design.md.
package hostcall

import "context"

// RequestKey is the marker of a context key type the module owns: a key
// it puts on a request's context with [context.WithValue]. The method set
// is the marker — a key type declares the method, with no body, and
// [Enter] masks every key whose type has it. The method is exported so a
// package that may not import this one (contract, which imports the
// standard library and datatype only) marks its keys by the method alone.
//
// Every key type the module passes to context.WithValue carries the
// marker; TestEveryModuleContextKeyIsMarked fails naming a key type that
// does not.
type RequestKey interface {
	// ModuleRequestKey marks the type; it is never called.
	ModuleRequestKey()
}

// Enter returns the context a host call runs under: ctx without its
// cancellation and its deadline ([context.WithoutCancel]), and with every
// module-owned request value masked ([RequestKey]). It is the context all
// of the call's follow-on work sees — the change observers, the event
// emitter, a Sink, a timer the call arms.
//
// A nil ctx is treated as [context.Background]. Entering a context that
// was entered already returns it unchanged, and so does entering
// [NoRequest] itself (or it detached by [context.WithoutCancel]): the
// module's deferral of a change no request caused — a Quieter's report —
// still says so. A context a host derived from [NoRequest] is entered
// like any other, the mark masked. A host's values over the module's
// context ([WithHostValues], a tracer's span) do not count for either
// test: an entered context with a span is entered. Work under the returned
// context may put module values on it again ([context.WithValue]); those
// are answered as usual, only the ones below the entry are masked.
func Enter(ctx context.Context) context.Context {
	if ctx == nil {
		return context.Background()
	}
	if _, ok := moduleContext(ctx).(entered); ok {
		return ctx
	}
	if isBareNoRequest(ctx) {
		return ctx
	}
	return entered{context.WithoutCancel(ctx)}
}

// entered is a host call's context: a cancel-free parent whose
// module-owned values are masked.
type entered struct{ context.Context }

// Value answers nil for a module-owned request key and the parent's value
// for every other key. The one that asks for the masked command answers
// [CameFrom] alone, and names no authority.
func (e entered) Value(key any) any {
	if _, ok := key.(maskedCommandKey); ok {
		return e.Context.Value(commandKey{})
	}
	if _, ok := key.(RequestKey); ok {
		return nil
	}
	return e.Context.Value(key)
}
