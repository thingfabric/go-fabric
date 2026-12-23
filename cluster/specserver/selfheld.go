// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package specserver

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/hostcall"
)

// The parts a self-held server — a hand-written cluster server with its
// own command logic over a definition — implements the typed server's
// optional interfaces with ([AttributeSetter], [CommandRegistrar],
// [EventEmitting], [BeforeWriteSetter]), so the typed server has one shape
// over every server, generated or self-held (ADR 0025 principle 2).

// Errors of the self-held parts.
var (
	// ErrNotAccepted: a command handler for a command the server does not
	// accept ([CommandRegistrar]).
	ErrNotAccepted = errors.New("specserver: the server does not accept the command")
	// ErrNotHeld: a value for an attribute the server derives or reads
	// from a host port rather than holding it ([AttributeSetter]).
	ErrNotHeld = errors.New("specserver: the attribute is not held by the server")
)

// HostHandlers holds the command handlers a host registers over a
// self-held server's own command logic, with the meaning
// [CommandRegistrar] states; nil hands the command back to the server.
type HostHandlers struct {
	// mu guards m and inst.
	mu sync.Mutex
	m  map[datatype.CommandID]CommandHandler
	// inst is the instance the handlers were registered against, whose
	// definition holds their responses ([HostHandlers.Invoke]).
	inst *Elements
}

// Register sets fn as the host's handler of cmdID; nil removes it. A
// command inst does not accept is refused with [ErrNotAccepted].
func (h *HostHandlers) Register(inst *Elements, cmdID datatype.CommandID, fn CommandHandler) error {
	if !inst.Accepts(cmdID) {
		return fmt.Errorf("%w: %s command 0x%02X", ErrNotAccepted, inst.def.Name, cmdID)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.inst = inst
	if fn == nil {
		delete(h.m, cmdID)
		return nil
	}
	if h.m == nil {
		h.m = map[datatype.CommandID]CommandHandler{}
	}
	h.m[cmdID] = fn
	return nil
}

// Invoke runs the host's handler of cmdID; handled is false when the host
// registered none, and the server's own logic runs. The request's and the
// response's model checks are the endpoint dispatcher's ([CheckRequest],
// [CheckResponse]), run around the server; a direct call is a local one
// and is not validated.
func (h *HostHandlers) Invoke(ctx context.Context, cmdID datatype.CommandID, fields any) (resp any, handled bool, err error) {
	return h.invoke(ctx, cmdID, fields)
}

// invoke is [HostHandlers.Invoke].
func (h *HostHandlers) invoke(ctx context.Context, cmdID datatype.CommandID, fields any) (resp any, handled bool, err error) {
	h.mu.Lock()
	fn := h.m[cmdID]
	h.mu.Unlock()
	if fn == nil {
		return nil, false, nil
	}
	resp, err = fn(ctx, fields)
	return resp, true, err
}

// Events is a self-held server's event path: the emitter the endpoint
// hands it ([contract.EventReceiver]) and the emission of its cluster's
// events with the definition's priority.
type Events struct {
	// mu guards emitter, endpoint and mounted.
	mu       sync.Mutex
	emitter  contract.EventEmitter
	endpoint datatype.EndpointNumber
	mounted  bool
}

// SetEndpoint stores the endpoint the server is mounted on, which
// [Events.EmitEvent] emits on.
func (e *Events) SetEndpoint(endpoint datatype.EndpointNumber) {
	e.mu.Lock()
	e.endpoint, e.mounted = endpoint, true
	e.mu.Unlock()
}

// Endpoint is the endpoint the server is mounted on, 0 before
// [Events.SetEndpoint]: the one [Events.Emit] is handed by a server that
// emits for itself.
func (e *Events) Endpoint() datatype.EndpointNumber {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.endpoint
}

// EmitEvent emits eventID with data on the endpoint the server is mounted
// on at the priority inst's definition gives it, as [Server.EmitEvent]: an
// event outside inst's EventList is [ErrNotEmitted], one while the server
// is not in the topology — no endpoint or no emitter — [ErrNotMounted].
// It is a host's Record<Event>: ctx is the host's, entered as
// [Server.EmitEvent] enters it, and the emitter gets the entered context.
func (e *Events) EmitEvent(ctx context.Context, inst *Elements, eventID datatype.EventID, data any) error {
	if !inst.Emits(eventID) {
		return fmt.Errorf("%w: %s event 0x%02X", ErrNotEmitted, inst.def.Name, eventID)
	}
	e.mu.Lock()
	emitter, endpoint, mounted := e.emitter, e.endpoint, e.mounted
	e.mu.Unlock()
	if !mounted || emitter == nil {
		return fmt.Errorf("%w: %s event 0x%02X", ErrNotMounted, inst.def.Name, eventID)
	}
	emitter.MatterEmitEvent(hostcall.Enter(ctx), endpoint, inst.def.ID, eventID, data, inst.EventPriority(eventID))
	return nil
}

// SetEmitter stores the endpoint's emitter.
func (e *Events) SetEmitter(emitter contract.EventEmitter) {
	e.mu.Lock()
	e.emitter = emitter
	e.mu.Unlock()
}

// Emit emits eventID with data on endpoint at the priority inst's
// definition gives it. An event outside inst's EventList is an error
// ([ErrNotEmitted]); without an emitter the event is dropped, as
// [SelfHeld.Emit] drops it. ctx is the emitting work's — a command's, a
// timer's — and the emitter gets it as given.
func (e *Events) Emit(ctx context.Context, inst *Elements, endpoint datatype.EndpointNumber, eventID datatype.EventID, data any) error {
	if !inst.Emits(eventID) {
		return fmt.Errorf("%w: %s event 0x%02X", ErrNotEmitted, inst.def.Name, eventID)
	}
	e.mu.Lock()
	emitter := e.emitter
	e.mu.Unlock()
	if emitter != nil {
		emitter.MatterEmitEvent(ctx, endpoint, inst.def.ID, eventID, data, inst.EventPriority(eventID))
	}
	return nil
}

// WriteVeto is a self-held server's write veto ([BeforeWriteSetter]):
// the host's hook [Server.SetBeforeWrite] is on the generated server.
// The server's own rules are its own code, in front of its comparison
// with the held value; the veto is consulted behind it.
type WriteVeto struct {
	// mu guards fn.
	mu sync.Mutex
	fn func(ctx context.Context, attrID datatype.AttributeID, value any) error
}

// Set installs fn, replacing the one before; nil removes it.
func (w *WriteVeto) Set(fn func(ctx context.Context, attrID datatype.AttributeID, value any) error) {
	w.mu.Lock()
	w.fn = fn
	w.mu.Unlock()
}

// Check runs the veto on a controller's write that passed the
// definition's checks and the server's own rules, with the value in its
// stored form; nil without a veto. The server calls it after its own
// comparison with the value it holds, for a write that changes it only: a
// write of the held value calls no veto, advances no data version and
// notifies nothing, as [Server.MatterWrite] does. The error is returned as
// given: its IM status when it carries one, FAILURE at the dispatcher
// otherwise.
func (w *WriteVeto) Check(ctx context.Context, attrID datatype.AttributeID, value any) error {
	w.mu.Lock()
	fn := w.fn
	w.mu.Unlock()
	if fn == nil {
		return nil
	}
	return fn(ctx, attrID, value)
}

// SelfHeld gives a self-held server whose state is a [Server] it keeps
// (the server's own logic around the generated store) the four optional
// interfaces: SetAttributes sets the store, Handle registers a host
// handler over the server's own logic ([HostHandlers]), Emit emits
// through the store's emitter, and SetBeforeWrite vetoes the writes the
// store takes. The server embeds it, routes MatterInvoke through
// [InvokeHeld], forwards its emitter with [SelfHeld.SetMatterEventEmitter]
// unless it keeps its own, and overrides SetAttributes where its own state
// sits beside the store. Every method it promotes is one of those the
// server answers anyway.
type SelfHeld struct {
	srv  *Server
	host HostHandlers
}

// NewSelfHeld returns the four interfaces over srv.
func NewSelfHeld(srv *Server) SelfHeld { return SelfHeld{srv: srv} }

// SetAttributes implements [AttributeSetter]: the host's own change,
// checked against the attribute's type and constraint, stored and
// reported, all or nothing ([Server.SetAttributes]); ctx is the host's.
func (h *SelfHeld) SetAttributes(ctx context.Context, patch Patch) error {
	return h.srv.SetAttributes(ctx, patch)
}

// Handle implements [CommandRegistrar] ([HostHandlers]).
func (h *SelfHeld) Handle(cmdID datatype.CommandID, fn CommandHandler) error {
	return h.host.Register(h.srv.Elements, cmdID, fn)
}

// Emit emits eventID on endpoint with the priority the definition gives
// it; an event outside EventList is an error ([ErrNotEmitted]), and
// without an emitter the event is dropped. ctx is the emitting work's,
// handed to the emitter as given.
func (h *SelfHeld) Emit(ctx context.Context, endpoint datatype.EndpointNumber, eventID datatype.EventID, data any) error {
	return h.srv.emitOn(ctx, endpoint, eventID, data)
}

// EmitEvent implements [EventEmitting]: eventID with data on the endpoint
// the store is mounted on ([Server.EmitEvent]); ctx is the host's.
func (h *SelfHeld) EmitEvent(ctx context.Context, eventID datatype.EventID, data any) error {
	return h.srv.EmitEvent(ctx, eventID, data)
}

// SetEndpoint implements [contract.EndpointReceiver] by handing the
// endpoint to the store; a server with a SetEndpoint of its own calls it
// from there.
func (h *SelfHeld) SetEndpoint(endpoint datatype.EndpointNumber) { h.srv.SetEndpoint(endpoint) }

// SetBeforeWrite implements [BeforeWriteSetter] ([Server.SetBeforeWrite]):
// the host's veto; the store's [Config.WriteRule] stays.
func (h *SelfHeld) SetBeforeWrite(fn func(ctx context.Context, attrID datatype.AttributeID, value any) error) {
	h.srv.SetBeforeWrite(fn)
}

// SetMatterEventEmitter implements [contract.EventReceiver] by handing the
// emitter to the store.
func (h *SelfHeld) SetMatterEventEmitter(emitter contract.EventEmitter) {
	h.srv.SetMatterEventEmitter(emitter)
}

// InvokeHeld is a self-held server's MatterInvoke: the host's handler of
// cmdID runs when one is registered ([SelfHeld.Handle]), the store's — the
// server's own logic — otherwise. The request's model check is the
// endpoint dispatcher's ([CheckRequest]), run before the server; a direct
// call is a local one and is not validated. It is a function rather than
// a method so that embedding [SelfHeld] promotes no second invoke onto the
// server.
func InvokeHeld(ctx context.Context, h *SelfHeld, cmdID datatype.CommandID, fields any) (any, error) {
	if resp, handled, err := h.host.invoke(ctx, cmdID, fields); handled {
		return resp, err
	}
	return h.srv.dispatch(ctx, cmdID, fields)
}

// RequestOf returns a decoded request payload as the generated request
// type T: the value as it is, or the value a non-nil *T points to — the
// two forms a self-held server takes its cluster's generated requests in.
func RequestOf[T any](fields any) (T, bool) {
	switch v := fields.(type) {
	case *T:
		if v != nil {
			return *v, true
		}
	case T:
		return v, true
	}
	var zero T
	return zero, false
}
