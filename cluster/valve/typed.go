// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package valve

import (
	"context"
	"fmt"

	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

// The typed server's optional interfaces: Handle ([specserver.SelfHeld]), the
// events ([specserver.Events]) and SetBeforeWrite ([specserver.WriteVeto]). The state is
// the host's StateSource: the host moves the valve there and tells the
// bridge through the source's contract.ChangeNotifier, so SetAttributes
// refuses every value.
var (
	_ specserver.AttributeSetter   = (*Server)(nil)
	_ specserver.CommandRegistrar  = (*Server)(nil)
	_ specserver.EventEmitting     = (*Server)(nil)
	_ specserver.BeforeWriteSetter = (*Server)(nil)
)

// SetAttributes implements [specserver.AttributeSetter]: every attribute is the
// StateSource's ([specserver.ErrNotHeld]).
//
// ctx is unused: the call changes nothing.
func (*Server) SetAttributes(_ context.Context, patch specserver.Patch) error {
	values := patch.AttributeValues()
	for id := range values {
		return fmt.Errorf("%w: valve: attribute 0x%04X is the StateSource's", specserver.ErrNotHeld, id)
	}
	return nil
}

// Handle implements [specserver.CommandRegistrar] ([specserver.SelfHeld.Handle]).
func (s *Server) Handle(cmdID datatype.CommandID, fn specserver.CommandHandler) error {
	return s.held.Handle(cmdID, fn)
}

// EmitEvent emits eventID on the endpoint the server is mounted on
// ([specserver.Events.EmitEvent]) — the call the typed Record<Event> makes.
// ctx is the host's, entered as a host call (internal/hostcall.Enter); the
// event emitter gets the entered context.
func (s *Server) EmitEvent(ctx context.Context, eventID datatype.EventID, data any) error {
	return s.events.EmitEvent(ctx, s.inst, eventID, data)
}

// SetEndpoint implements contract.EndpointReceiver: the endpoint
// [Server.EmitEvent] emits on.
func (s *Server) SetEndpoint(endpoint datatype.EndpointNumber) { s.events.SetEndpoint(endpoint) }

// SetMatterEventEmitter implements contract.EventReceiver: the emitter
// [Server.Emit] emits through.
func (s *Server) SetMatterEventEmitter(emitter contract.EventEmitter) {
	s.events.SetEmitter(emitter)
}

// SetBeforeWrite implements [specserver.BeforeWriteSetter]: the veto of a
// controller's DefaultOpenDuration write, before the StateSource takes it.
func (s *Server) SetBeforeWrite(fn func(ctx context.Context, attrID datatype.AttributeID, value any) error) {
	s.veto.Set(fn)
}
