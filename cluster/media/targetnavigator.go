// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package media

import (
	"context"
	"fmt"

	targetdef "thingfabric.dev/go-fabric/cluster/spec/targetnavigator"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/hostcall"
	"thingfabric.dev/go-fabric/internal/versiondef"
	"thingfabric.dev/go-fabric/schema"
)

func targetValues(st targetdef.State) map[datatype.AttributeID]any {
	return map[datatype.AttributeID]any{
		targetdef.AttrTargetList:    listOr(st.TargetList),
		targetdef.AttrCurrentTarget: st.CurrentTarget,
	}
}

// TargetsConfig carries the construction parameters of a TargetNavigator
// server.
type TargetsConfig struct {
	// Version is the profile of the Matter version the server is built at;
	// required.
	Version *schema.VersionProfile
	// Port carries out NavigateTarget; required.
	Port targetdef.Targets
	// Attributes lists the optional attributes served: AttrCurrentTarget.
	Attributes []datatype.AttributeID
	// Events lists the optional events emitted: EventTargetUpdated.
	Events []datatype.EventID
	// Initial is the state the server starts with.
	Initial targetdef.State
}

// TargetsServer is a TargetNavigator (0x0505) server.
type TargetsServer struct {
	*specserver.Server
	stateful[targetdef.State]
}

// NewTargets builds a TargetNavigator server over cfg.Port.
func NewTargets(cfg TargetsConfig) (*TargetsServer, error) {
	if err := versiondef.Check(cfg.Version, "media.TargetsConfig"); err != nil {
		return nil, err
	}
	if cfg.Port == nil {
		return nil, fmt.Errorf("%w: TargetNavigator", ErrNilPort)
	}
	s := &TargetsServer{}
	h := handlers{}
	port := cfg.Port
	handleState(h, &s.stateful, targetdef.CmdNavigateTarget, func(ctx context.Context, st *targetdef.State, req targetdef.NavigateTargetRequest) (any, error) {
		return port.NavigateTarget(ctx, st, req)
	})
	srv, err := newServer(targetdef.Definition(cfg.Version), specserver.Selection{Attributes: cfg.Attributes, Events: cfg.Events},
		specserver.Config{Handlers: h})
	if err != nil {
		return nil, fmt.Errorf("media: TargetNavigator: %w", err)
	}
	s.Server = srv
	if err := s.init(srv, cfg.Initial, targetValues, targetdef.State.Clone, storeState[targetdef.State]); err != nil {
		return nil, fmt.Errorf("media: TargetNavigator: %w", err)
	}
	if err := checkState(srv); err != nil {
		return nil, err
	}
	return s, nil
}

// EmitTargetUpdated emits TargetUpdated (event 0x00, info;
// target-navigator.element.ts:31-39 at 2fc8945be), which the server emits when cfg.Events lists it.
// ctx is the host's: entered (internal/hostcall.Enter), the event's
// emitter sees it, and the call is not abortable.
func (s *TargetsServer) EmitTargetUpdated(ctx context.Context, ev targetdef.TargetUpdatedEvent) error {
	return s.EmitEvent(hostcall.Enter(ctx), targetdef.EventTargetUpdated, ev)
}

// SetEndpoint implements [contract.EndpointReceiver]: the endpoint the
// server's events are addressed to, the store's ([specserver.Server.EmitEvent]).
func (s *TargetsServer) SetEndpoint(endpoint datatype.EndpointNumber) { s.Server.SetEndpoint(endpoint) }
