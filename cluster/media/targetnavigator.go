// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package media

import (
	"context"
	"fmt"

	targetdef "thingfabric.dev/go-fabric/cluster/spec/targetnavigator"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/datatype"
)

// TargetState is the TargetNavigator attribute state
// (target-navigator.element.ts:22-29), the cluster's generated State.
// TargetList is mandatory and has no default: nil refuses construction
// ([ErrMissingState]). CurrentTarget (optional, served when the
// configuration lists it) is 0xFF — the element's default (:28) — while no
// target is current.
type TargetState = targetdef.State

func targetValues(st TargetState) map[datatype.AttributeID]any {
	return map[datatype.AttributeID]any{
		targetdef.AttrTargetList:    listOr(st.TargetList),
		targetdef.AttrCurrentTarget: st.CurrentTarget,
	}
}

// Targets is the TargetNavigator host port (the generated
// [targetdef.Targets], the declaration's Targets): NavigateTarget
// (:41-48), answered by NavigateTargetResponse (:50-54); the port makes
// the target current in st.
type Targets = targetdef.Targets

// TargetsConfig carries the construction parameters of a TargetNavigator
// server.
type TargetsConfig struct {
	// Port carries out NavigateTarget; required.
	Port Targets
	// Attributes lists the optional attributes served: AttrCurrentTarget.
	Attributes []datatype.AttributeID
	// Events lists the optional events emitted: EventTargetUpdated.
	Events []datatype.EventID
	// Initial is the state the server starts with.
	Initial TargetState
}

// TargetsServer is a TargetNavigator (0x0505) server.
type TargetsServer struct {
	*specserver.Server
	stateful[TargetState]
}

// NewTargets builds a TargetNavigator server over cfg.Port.
func NewTargets(cfg TargetsConfig) (*TargetsServer, error) {
	if cfg.Port == nil {
		return nil, fmt.Errorf("%w: TargetNavigator", ErrNilPort)
	}
	s := &TargetsServer{}
	h := handlers{}
	port := cfg.Port
	handleState(h, &s.stateful, targetdef.CmdNavigateTarget, func(ctx context.Context, st *TargetState, req targetdef.NavigateTargetRequest) (any, error) {
		return port.NavigateTarget(ctx, st, req)
	})
	srv, err := newServer(targetdef.Definition, specserver.Selection{Attributes: cfg.Attributes, Events: cfg.Events},
		specserver.Config{Handlers: h})
	if err != nil {
		return nil, fmt.Errorf("media: TargetNavigator: %w", err)
	}
	s.Server = srv
	if err := s.init(srv, cfg.Initial, targetValues, TargetState.Clone, storeState[TargetState]); err != nil {
		return nil, fmt.Errorf("media: TargetNavigator: %w", err)
	}
	if err := checkState(srv); err != nil {
		return nil, err
	}
	return s, nil
}

// SetAttributes implements [specserver.AttributeSetter] ([stateful.setAttributes]).
func (s *TargetsServer) SetAttributes(values map[datatype.AttributeID]any) error {
	return s.setAttributes(values)
}

// EmitTargetUpdated emits TargetUpdated (event 0x00, info; :31-39), which
// the server emits when cfg.Events lists it.
func (s *TargetsServer) EmitTargetUpdated(ev targetdef.TargetUpdatedEvent) error {
	return s.EmitEvent(targetdef.EventTargetUpdated, ev)
}

// SetEndpoint implements [contract.EndpointReceiver]: the endpoint the
// server's events are addressed to, the store's ([specserver.Server.EmitEvent]).
func (s *TargetsServer) SetEndpoint(endpoint datatype.EndpointNumber) { s.Server.SetEndpoint(endpoint) }
