// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package specserver

import (
	"context"
	"errors"
	"fmt"
	"reflect"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/hostcall"
)

// The typed layer: script/clustergen generates, beside each cluster
// definition, a typed server (<cluster>def.Server, server_gen.go) over any
// contract.ClusterServer of the cluster — the generated [Server] or a
// self-held one — with a typed State, a Patch, typed command handlers and
// typed events. The helpers below are what that generated code calls; they
// add no semantics: a value still passes the server's own SetAttributes,
// MatterWrite, MatterInvoke and Emit as it does untyped.
//
// A generated State fills itself from the stored values
// ([spec.StateReader]) and a generated Patch lists the values it sets
// ([Patch]), each written per field by the generator: nothing here
// walks a State or a Patch by reflection.

// The optional interfaces a typed server reaches the server's own methods
// through. [*Server] implements all four.
//
// SetAttributes, RestoreAttributes and EmitEvent are host calls that
// change module state: ctx is the host's, first, and an implementation
// enters it as every such call does (internal/hostcall.Enter) —
// cancel-free, every module request value masked — before any of its
// work sees it. None of them is abortable.
type (
	// AttributeSetter is a server the host sets attributes of, all or
	// nothing ([Server.SetAttributes]): the attributes a [Patch] — the
	// cluster's generated Patch — sets, the form a [Tx] takes too.
	AttributeSetter interface {
		SetAttributes(ctx context.Context, patch Patch) error
	}
	// Restorer is a server that takes back the values a store kept of
	// its nonvolatile attributes across a restart, once, after its
	// construction and before it is served: the node's persister prefers
	// it to [AttributeSetter]. A server implements it where a kept value
	// is its own state the host may not set — the camera's allocated
	// streams — or where its construction applied a start-up rule to
	// values the restore replaces (OnOff's StartUpOnOff). All or nothing.
	Restorer interface {
		RestoreAttributes(ctx context.Context, patch Patch) error
	}
	// CommandRegistrar is a server that takes command handlers. The
	// host's handler is the whole command method: once registered, the
	// server runs nothing of its own for the command — no gate, no scene
	// invalidation, no transition — and holds only the handler's response
	// to the definition (FAILURE on a broken one); a host that wants the
	// server's logic with its own effect implements the server's port
	// instead. A scene recall never reaches the handler: it goes to the
	// server's logic. nil hands the command back, and a command the server
	// does not accept is refused ([ErrNotAccepted]) — [Server.Handle],
	// [HostHandlers].
	CommandRegistrar interface {
		Handle(cmdID datatype.CommandID, fn CommandHandler) error
	}
	// EventEmitting is a server that emits its cluster's events on the
	// endpoint it is mounted on ([Server.EmitEvent]): the call the
	// generated typed server's Record<Event> makes.
	EventEmitting interface {
		EmitEvent(ctx context.Context, eventID datatype.EventID, data any) error
	}
	// BeforeWriteSetter is a server that takes the host's write veto
	// ([Server.SetBeforeWrite]): consulted behind the server's own rules
	// and its comparison with the held value, so a write of the held value
	// never reaches it, and never replacing the server's own rule
	// ([Config.WriteRule]).
	BeforeWriteSetter interface {
		SetBeforeWrite(fn func(ctx context.Context, attrID datatype.AttributeID, value any) error)
	}
)

// The typed server's refusals for a server without the optional interface
// an operation needs.
var (
	// ErrNotSettable: the server is no [AttributeSetter].
	ErrNotSettable = errors.New("specserver: the server does not set attributes (no SetAttributes)")
	// ErrNoHandlers: the server is no [CommandRegistrar].
	ErrNoHandlers = errors.New("specserver: the server takes no command handlers (no Handle)")
	// ErrNoEvents: the server is no [EventEmitting].
	ErrNoEvents = errors.New("specserver: the server emits no events (no Emit)")
	// ErrNoWriteVeto: the server is no [BeforeWriteSetter].
	ErrNoWriteVeto = errors.New("specserver: the server takes no write veto (no SetBeforeWrite)")
	// ErrWrongCluster is a server bound to the typed server of another
	// cluster: a declaration's hooks on a server of another cluster.
	ErrWrongCluster = errors.New("specserver: the server serves another cluster than the typed server")
)

// Patch is a generated Patch: AttributeValues returns the
// attributes it sets in their stored form, generated per cluster
// (script/clustergen), so a list of a structure is its [spec.List].
type Patch interface {
	AttributeValues() map[datatype.AttributeID]any
}

// SetPatch sets the attributes a generated Patch sets
// ([Patch.AttributeValues]) on srv, all or nothing as its
// SetAttributes sets them; [ErrNotSettable] for a server that is no
// [AttributeSetter]. ctx is the host's, entered here
// (internal/hostcall.Enter) before srv sees it, so an [AttributeSetter]
// that is no [*Server] — a self-held server — receives it masked too; one
// that tells a command's change by the context the command handed the host
// still can (internal/hostcall.EnterSet).
func SetPatch(ctx context.Context, srv contract.ClusterServer, patch Patch) error {
	setter, ok := srv.(AttributeSetter)
	if !ok {
		return fmt.Errorf("%w: %T", ErrNotSettable, srv)
	}
	return setter.SetAttributes(hostcall.EnterSet(ctx), patch)
}

// EmitEvent emits eventID with data through srv's [EventEmitting]
// ([Server.EmitEvent]); [ErrNoEvents] for a server that is none. It is the
// route of the generated typed server's Record<Event>. ctx is the host's,
// entered here (internal/hostcall.Enter) before srv sees it, so an
// [EventEmitting] that is no [*Server] receives it masked too.
func EmitEvent(ctx context.Context, srv contract.ClusterServer, eventID datatype.EventID, data any) error {
	em, ok := srv.(EventEmitting)
	if !ok {
		return ErrNoEvents
	}
	return em.EmitEvent(hostcall.Enter(ctx), eventID, data)
}

// RestorePatch takes back the kept values patch carries through srv's
// [Restorer]; handled is false for a server that is none, which the
// caller then sets through its [AttributeSetter] ([SetPatch]). ctx is
// entered here (internal/hostcall.Enter) before srv sees it, as
// [SetPatch] enters it.
func RestorePatch(ctx context.Context, srv contract.ClusterServer, patch Patch) (handled bool, err error) {
	r, ok := srv.(Restorer)
	if !ok {
		return false, nil
	}
	return true, r.RestoreAttributes(hostcall.Enter(ctx), patch)
}

// StateOf returns the generated State S of srv: each field the value srv
// reads for its attribute (MatterRead), converted to the field's type
// ([spec.StateReader]). An attribute srv does not answer, or answers with a
// value the field's type cannot hold, leaves the field at its zero value.
// It reads as a local actor does, with no request behind the read: every
// fabric's entries whole.
//
// For a *[Server] the stored values are the ones one store left: they
// are taken together under the server's lock ([Server.snapshotRead]), so
// a SetAttributes that sets two attributes is seen whole or not at all,
// never one of them beside the other's value from the store before. A
// [Source] answers at the read, as MatterRead asks it.
//
// The read reaches the [Source] — a provider the host may answer with I/O
// — so it takes the caller's ctx, first, with its cancellation: the
// Source reads under it, with the internal subject in place of any
// accessing one.
func StateOf[S any, P interface {
	*S
	spec.StateReader
}](ctx context.Context, srv contract.ClusterServer) S {
	var st S
	P(&st).FromAttributeValues(localRead(ctx, srv))
	return st
}

// stateWith reads S from srv with the values stated has in place of the
// server's.
func stateWith[S any, P interface {
	*S
	spec.StateReader
}](ctx context.Context, srv contract.ClusterServer, stated func(datatype.AttributeID) (any, bool)) S {
	var st S
	read := localRead(ctx, srv)
	P(&st).FromAttributeValues(func(id datatype.AttributeID) (any, bool) {
		if v, ok := stated(id); ok {
			return v, true
		}
		return read(id)
	})
	return st
}

// localRead is the read of a State over srv under ctx: a *[Server]'s
// [Server.snapshotRead], any other server's MatterRead per attribute. It
// reads as a local actor does, with the internal subject in place of any
// accessing one: no accessing fabric may filter what it sees.
func localRead(ctx context.Context, srv contract.ClusterServer) func(datatype.AttributeID) (any, bool) {
	ctx = contract.WithSubject(ctx, contract.InternalSubject())
	if s, ok := srv.(*Server); ok {
		return s.snapshotRead(ctx)
	}
	return func(id datatype.AttributeID) (any, bool) { return srv.MatterRead(ctx, id) }
}

// OnChanged calls fn with the State S of srv and the change after every
// change srv reports, one at a time and in the order srv stored them, on the
// goroutine that made the change or on the one that is telling an earlier
// change of srv already. So a change is told before the operation that made it
// returns, unless another goroutine is telling then, or fn itself made it: that
// one is told when fn and the listeners after it returned. A peer's write or
// command is answered only when its changes were told. The changes come through its
// [contract.AttributeChangeNotifier] as it reports it, or through its
// [contract.ChangeNotifier] with every attribute it reports and
// [contract.OriginUnknown] — the switch of device.Device.OnChanged. It returns the unsubscribe function; a server
// that notifies nothing never calls fn.
//
// A field of the state whose attribute has an entry in change.Values is the
// change's own; every other field is read when fn is called, and may be of a
// later change. Attributes one act stored together therefore arrive together,
// whatever is stored while fn waits to run.
//
// fn takes the context of the change, first, as [Changes] hands it on —
// matter.js hands every `ChangedObservable` observer (an attribute's $Changed
// event) the change's context
// (packages/node/src/behavior/cluster/ClusterEvents.ts:61-64 at 2fc8945be)
// and emits it after the commit (state/managed/Datasource.ts:1512-1533).
// The state is read under that context. Which context it is, is stated
// on [contract.AttributeChangeNotifier]: a request's without its
// cancellation, a host's as entered, a timer's arming values.
func OnChanged[S any, P interface {
	*S
	spec.StateReader
}](srv contract.ClusterServer, fn func(ctx context.Context, state S, change contract.Change)) (unsubscribe func()) {
	if fn == nil {
		return func() {}
	}
	return Changes(srv, func(ctx context.Context, c contract.Change) { fn(ctx, stateWith[S, P](ctx, srv, c.Value), c) })
}

// Changes calls fn with every change srv reports, inline: through its
// [contract.AttributeChangeNotifier] as it reports it, or through its
// [contract.ChangeNotifier] with every attribute it reports and
// [contract.OriginUnknown]. It returns the unsubscribe
// function; a server that notifies nothing never calls fn.
//
// fn takes the change's context, first: the one the server's notifier
// hands its listeners, without its cancellation and deadline — stripped
// by the server's notify seam for an [contract.AttributeChangeNotifier],
// here for a host's [contract.ChangeNotifier], whose context the host
// gives (invariant I: a host's context never ends the module's work).
func Changes(srv contract.ClusterServer, fn func(ctx context.Context, change contract.Change)) (unsubscribe func()) {
	switch n := srv.(type) {
	case contract.AttributeChangeNotifier:
		return n.OnAttributeChange(fn)
	case contract.ChangeNotifier:
		//nolint:contextcheck // a host notifier's nil context is the background one; any other is inherited
		return n.OnMatterValueChanged(func(ctx context.Context) {
			if ctx == nil {
				ctx = context.Background()
			}
			fn(context.WithoutCancel(ctx), contract.Change{Attributes: srv.MatterDescribe().Reportable, Origin: contract.OriginUnknown})
		})
	default:
		return func() {}
	}
}

// OnChangedAsync is [OnChanged] with fn queued on w's queue: the state
// is built and the change taken when the server reports it, and fn runs
// later, one call after the other, on the queue's goroutine. A wrapper
// without a queue ([NewWrapper]) delivers nothing — as a device that is
// not added delivers nothing (by_design
// BD-Matter-AsyncCallbacks-OnlyWhileAdded). It returns the unsubscribe
// function.
//
// fn takes the context captured when the server reported the change,
// first, entered (internal/hostcall.Enter) and queued with the state and
// the change: the queue owns the delivery, so nothing of the request ends
// it, and fn sees the host's values of the context that made the change
// however much later it runs — but none of the module's request values
// (the accessing subject, the write's commit, its transaction, its session
// turn), which belong to a request that has ended by then and would
// otherwise be kept alive by the queue. The change's origin is
// [contract.Change.Origin]; a fn that needs the accessing subject
// observes with [OnChanged], inline.
func OnChangedAsync[S any, P interface {
	*S
	spec.StateReader
}](w Wrapper, fn func(ctx context.Context, state S, change contract.Change)) (unsubscribe func()) {
	if w.queue == nil || fn == nil {
		return func() {}
	}
	q := w.queue
	return OnChanged[S, P](w.srv, func(ctx context.Context, state S, change contract.Change) {
		ctx = hostcall.Enter(ctx)
		q.Enqueue(ctx, func(ctx context.Context) { fn(ctx, state, change) })
	})
}

// OnWrite installs a typed write veto on srv ([Server.SetBeforeWrite]):
// fn receives the State S of srv with the written value in place of the
// attribute's, and the attribute id; nil removes the veto. The server's own
// rule ([Config.WriteRule]) stays in place either way.
// [ErrNoWriteVeto] for a server that is no [BeforeWriteSetter].
func OnWrite[S any, P interface {
	*S
	spec.StateReader
}](srv contract.ClusterServer, fn func(ctx context.Context, next S, attrID datatype.AttributeID) error) error {
	setter, ok := srv.(BeforeWriteSetter)
	if !ok {
		return fmt.Errorf("%w: %T", ErrNoWriteVeto, srv)
	}
	if fn == nil {
		setter.SetBeforeWrite(nil)
		return nil
	}
	setter.SetBeforeWrite(func(ctx context.Context, attrID datatype.AttributeID, value any) error {
		next := stateWith[S, P](ctx, srv, func(id datatype.AttributeID) (any, bool) { return value, id == attrID })
		return fn(ctx, next, attrID)
	})
	return nil
}

// Handle registers a typed handler for the request command cmdID on srv
// ([HandlerOf]), replacing the server's own handling of it; nil hands the
// command back to the server. [ErrNoHandlers] for a server that is no
// [CommandRegistrar], the server's refusal ([ErrNotAccepted]) for a
// command it does not accept.
func Handle[Req, Resp any](srv contract.ClusterServer, cmdID datatype.CommandID, fn func(ctx context.Context, req Req) (Resp, error)) error {
	reg, ok := srv.(CommandRegistrar)
	if !ok {
		return fmt.Errorf("%w: %T", ErrNoHandlers, srv)
	}
	return reg.Handle(cmdID, HandlerOf(fn))
}

// HandlerOf adapts a typed command handler to [CommandHandler]: the
// decoded request payload is asserted to Req (a payload of another type is
// INVALID_COMMAND), and a response of type struct{} — a status-only
// command — answers no payload. nil adapts to nil.
func HandlerOf[Req, Resp any](fn func(ctx context.Context, req Req) (Resp, error)) CommandHandler {
	if fn == nil {
		return nil
	}
	return func(ctx context.Context, fields any) (any, error) {
		req, ok := fields.(Req)
		if !ok {
			if p, isPtr := fields.(*Req); isPtr && p != nil {
				req, ok = *p, true
			} else if fields == nil && emptyStruct(reflect.TypeFor[Req]()) {
				ok = true
			}
		}
		if !ok {
			return nil, spec.Errorf(contract.StatusInvalidCommand, "specserver: request payload %T, want %T", fields, req)
		}
		resp, err := fn(ctx, req)
		if err != nil {
			return nil, err
		}
		if _, status := any(resp).(struct{}); status {
			return nil, nil
		}
		return resp, nil
	}
}

func emptyStruct(t reflect.Type) bool { return t.Kind() == reflect.Struct && t.NumField() == 0 }
