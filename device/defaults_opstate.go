// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package device

import (
	"context"
	"fmt"
	"slices"

	"thingfabric.dev/go-fabric/cluster/opstate"
	opdef "thingfabric.dev/go-fabric/cluster/spec/operationalstate"
	ovendef "thingfabric.dev/go-fabric/cluster/spec/ovencavityoperationalstate"
	rvcopdef "thingfabric.dev/go-fabric/cluster/spec/rvcoperationalstate"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

// The OperationalState derivations' server ([opstate]) on the declared
// CommandHandler (<derivation>def.Declare) — matter.js's
// OperationalStateServer, RvcOperationalStateServer and
// OvenCavityOperationalStateServer, whose state the host's device moves:
// OperationalStateList, OperationalState, PhaseList and CurrentPhase come
// from the declaration's Initial, the commands, CountdownTime and the
// OperationCompletion event from the selection.

// opstateDefaults are the OperationalState derivations' servers ([selfHeldDefaults]).
var opstateDefaults = map[datatype.ClusterID]serverFactory{
	opdef.ClusterID:    opstateServer(opstate.NewOperationalState, opstateHandler),
	rvcopdef.ClusterID: opstateServer(opstate.NewRvcOperationalState, rvcOpstateHandler),
	ovendef.ClusterID:  opstateServer(opstate.NewOvenCavityOperationalState, ovenOpstateHandler),
}

// opstateHandler is the OperationalState declaration's CommandHandler as
// the server's, nil without one.
func opstateHandler(d opdef.Declare) opstate.CommandHandler {
	h := d.CommandHandler
	if h == nil {
		return nil
	}
	return opHandler{
		opstate.CommandPause: opCall(h.Pause), opstate.CommandStop: opCall(h.Stop),
		opstate.CommandStart: opCall(h.Start), opstate.CommandResume: opCall(h.Resume),
	}
}

// rvcOpstateHandler is the RvcOperationalState declaration's
// CommandHandler as the server's, nil without one.
func rvcOpstateHandler(d rvcopdef.Declare) opstate.CommandHandler {
	h := d.CommandHandler
	if h == nil {
		return nil
	}
	return opHandler{
		opstate.CommandPause: opCall(h.Pause), opstate.CommandResume: opCall(h.Resume), opstate.CommandGoHome: opCall(h.GoHome),
	}
}

// ovenOpstateHandler is the OvenCavityOperationalState declaration's
// CommandHandler as the server's, nil without one. Its ErrorStateStruct
// is OperationalState's (#103).
func ovenOpstateHandler(d ovendef.Declare) opstate.CommandHandler {
	h := d.CommandHandler
	if h == nil {
		return nil
	}
	return opHandler{opstate.CommandStop: opCall(h.Stop), opstate.CommandStart: opCall(h.Start)}
}

// opHandler is a derivation's declared CommandHandler — one method per
// command (#47) — as the [opstate.CommandHandler] the server calls: the
// server's command picks the method.
type opHandler map[opstate.Command]opMethod

type opMethod func(ctx context.Context) (opstate.ErrorState, error)

// HandleOperationalCommand implements [opstate.CommandHandler]. The server
// accepts no command its derivation does not define
// (opstate.ErrCommandNotAllowed), so every command it hands on is here.
func (h opHandler) HandleOperationalCommand(ctx context.Context, cmd opstate.Command) (opstate.ErrorState, error) {
	method, ok := h[cmd]
	if !ok {
		return opstate.ErrorState{}, fmt.Errorf("device: operational command %d is none the cluster defines", cmd)
	}
	return method(ctx)
}

// errorStateStruct is a derivation's ErrorStateStruct: OperationalState's,
// which OvenCavityOperationalState shares, or RvcOperationalState's own of
// the same fields.
type errorStateStruct interface {
	opdef.ErrorStateStruct | rvcopdef.ErrorStateStruct
}

// opCall is one method of a declared CommandHandler with the
// ErrorStateStruct it returns read into the server's.
func opCall[E errorStateStruct](method func(context.Context) (E, error)) opMethod {
	return func(ctx context.Context) (opstate.ErrorState, error) {
		reply, err := method(ctx)
		if err != nil {
			return opstate.ErrorState{}, err
		}
		var e opdef.ErrorStateStruct
		switch r := any(reply).(type) {
		case opdef.ErrorStateStruct:
			e = r
		case rvcopdef.ErrorStateStruct:
			e = opdef.ErrorStateStruct{ErrorStateId: opdef.ErrorStateEnum(r.ErrorStateId), ErrorStateLabel: r.ErrorStateLabel, ErrorStateDetails: r.ErrorStateDetails}
		}
		return opstate.ErrorState{ID: opstate.ErrorID(e.ErrorStateId), Label: deref(e.ErrorStateLabel), Details: deref(e.ErrorStateDetails)}, nil
	}
}

// deref is *p, "" for nil.
func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// opstateServer is the factory of a derivation's server; D is its Declare.
func opstateServer[D any](build func(opstate.Config) (*opstate.Server, error), port func(D) opstate.CommandHandler) serverFactory {
	return func(b defaultBuild) (contract.ClusterServer, error) {
		d, _ := b.ports.(D)
		h := port(d)
		if h == nil {
			return nil, notServed(fmt.Errorf("%s: %w", b.def.Name, errNoPort))
		}
		cfg := opstate.Config{
			Handler: h, DeviceType: b.deviceType, Clock: b.clock,
			Commands: slices.Clone(b.opts.Commands), Attributes: slices.Clone(b.opts.Attributes), Events: slices.Clone(b.opts.Events),
		}
		// The list is the server's configuration, not a value to set later,
		// so one of another shape is refused here. Every derivation's
		// OperationalStateStruct has OperationalState's fields.
		var states []opdef.OperationalStateStruct
		take(b.initial, opdef.AttrOperationalStateList, &states)
		if v, left := b.initial[opdef.AttrOperationalStateList]; left {
			return nil, fmt.Errorf("%s: initial values: %w: OperationalStateList is a %T", b.def.Name, specserver.ErrInvalidValue, v)
		}
		for _, e := range states {
			cfg.States = append(cfg.States, opstate.StateEntry{ID: opstate.State(e.OperationalStateId), Label: deref(e.OperationalStateLabel)})
		}
		if v, ok := consume8(b.initial, opdef.AttrOperationalState); ok {
			cfg.State = opstate.State(v)
		}
		// A value of another shape stays for the definition's check to
		// refuse (R2-P6-err-2506).
		if v, ok := b.initial[opdef.AttrPhaseList].([]string); ok {
			delete(b.initial, opdef.AttrPhaseList)
			cfg.Phases = v
		}
		if v, ok := consume8(b.initial, opdef.AttrCurrentPhase); ok {
			cfg.CurrentPhase = &v
		} else if v, has := b.initial[opdef.AttrCurrentPhase]; has && v == nil {
			delete(b.initial, opdef.AttrCurrentPhase) // null
		}
		return build(cfg)
	}
}
