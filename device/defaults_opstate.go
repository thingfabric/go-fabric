// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package device

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"thingfabric.dev/go-fabric/cluster/opstate"
	opdef "thingfabric.dev/go-fabric/cluster/spec/operationalstate"
	ovendef "thingfabric.dev/go-fabric/cluster/spec/ovencavityoperationalstate"
	rvcopdef "thingfabric.dev/go-fabric/cluster/spec/rvcoperationalstate"
	"thingfabric.dev/go-fabric/contract"
)

// The OperationalState derivations' server ([opstate]) on the declared
// CommandHandler (<derivation>def.Declare) — matter.js's
// OperationalStateServer, RvcOperationalStateServer and
// OvenCavityOperationalStateServer, whose state the host's device moves:
// OperationalStateList, OperationalState, PhaseList and CurrentPhase come
// from the declaration's Initial, the commands, CountdownTime and the
// OperationCompletion event from the selection.

func init() {
	selfHeldDefaults[opdef.ClusterID] = opstateServer(opstate.NewOperationalState, opstateHandler)
	selfHeldDefaults[rvcopdef.ClusterID] = opstateServer(opstate.NewRvcOperationalState, rvcOpstateHandler)
	selfHeldDefaults[ovendef.ClusterID] = opstateServer(opstate.NewOvenCavityOperationalState, ovenOpstateHandler)
}

// opstateHandler is the OperationalState declaration's CommandHandler as
// the server's, nil without one.
func opstateHandler(p any) opstate.CommandHandler {
	d, _ := p.(opdef.Declare)
	h := d.CommandHandler
	if h == nil {
		return nil
	}
	return opHandler(func(ctx context.Context, cmd opstate.Command) (opstate.ErrorState, error) {
		switch cmd {
		case opstate.CommandPause:
			return opCall(ctx, h.Pause)
		case opstate.CommandStop:
			return opCall(ctx, h.Stop)
		case opstate.CommandStart:
			return opCall(ctx, h.Start)
		case opstate.CommandResume:
			return opCall(ctx, h.Resume)
		default:
			return opstate.ErrorState{}, errOpCommand(cmd)
		}
	})
}

// rvcOpstateHandler is the RvcOperationalState declaration's
// CommandHandler as the server's, nil without one.
func rvcOpstateHandler(p any) opstate.CommandHandler {
	d, _ := p.(rvcopdef.Declare)
	h := d.CommandHandler
	if h == nil {
		return nil
	}
	return opHandler(func(ctx context.Context, cmd opstate.Command) (opstate.ErrorState, error) {
		switch cmd {
		case opstate.CommandPause:
			return rvcCall(ctx, h.Pause)
		case opstate.CommandResume:
			return rvcCall(ctx, h.Resume)
		case opstate.CommandGoHome:
			return rvcCall(ctx, h.GoHome)
		default:
			return opstate.ErrorState{}, errOpCommand(cmd)
		}
	})
}

// ovenOpstateHandler is the OvenCavityOperationalState declaration's
// CommandHandler as the server's, nil without one. Its ErrorStateStruct
// is OperationalState's (#103).
func ovenOpstateHandler(p any) opstate.CommandHandler {
	d, _ := p.(ovendef.Declare)
	h := d.CommandHandler
	if h == nil {
		return nil
	}
	return opHandler(func(ctx context.Context, cmd opstate.Command) (opstate.ErrorState, error) {
		switch cmd {
		case opstate.CommandStop:
			return opCall(ctx, h.Stop)
		case opstate.CommandStart:
			return opCall(ctx, h.Start)
		default:
			return opstate.ErrorState{}, errOpCommand(cmd)
		}
	})
}

// opHandler is a derivation's declared CommandHandler — one method per
// command (#47) — as the [opstate.CommandHandler] the server calls: the
// server's command picks the method.
type opHandler func(ctx context.Context, cmd opstate.Command) (opstate.ErrorState, error)

// HandleOperationalCommand implements [opstate.CommandHandler].
func (h opHandler) HandleOperationalCommand(ctx context.Context, cmd opstate.Command) (opstate.ErrorState, error) {
	return h(ctx, cmd)
}

// opCall and rvcCall run one method of a declared CommandHandler and
// convert the ErrorStateStruct it returns — OperationalState's (which
// OvenCavityOperationalState shares) or RvcOperationalState's own.
func opCall(ctx context.Context, method func(context.Context) (opdef.ErrorStateStruct, error)) (opstate.ErrorState, error) {
	e, err := method(ctx)
	if err != nil {
		return opstate.ErrorState{}, err
	}
	return opstate.ErrorState{ID: opstate.ErrorID(e.ErrorStateId), Label: deref(e.ErrorStateLabel), Details: deref(e.ErrorStateDetails)}, nil
}

func rvcCall(ctx context.Context, method func(context.Context) (rvcopdef.ErrorStateStruct, error)) (opstate.ErrorState, error) {
	e, err := method(ctx)
	if err != nil {
		return opstate.ErrorState{}, err
	}
	return opstate.ErrorState{ID: opstate.ErrorID(e.ErrorStateId), Label: deref(e.ErrorStateLabel), Details: deref(e.ErrorStateDetails)}, nil
}

// errOpCommand is the error of a command the derivation does not define:
// the server accepts none (opstate.ErrCommandNotAllowed), so it is not
// reached.
func errOpCommand(cmd opstate.Command) error {
	return fmt.Errorf("device: operational command %d is none the cluster defines", cmd)
}

// deref is *p, "" for nil.
func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// opstateServer is the factory of a derivation's server.
func opstateServer(build func(opstate.Config) (*opstate.Server, error), port func(any) opstate.CommandHandler) serverFactory {
	return func(b defaultBuild) (contract.ClusterServer, error) {
		h := port(b.ports)
		if h == nil {
			return nil, notServed(fmt.Errorf("%s: %w", b.def.Name, errNoPort))
		}
		cfg := opstate.Config{
			Handler: h, DeviceType: b.deviceType, Clock: b.clock,
			Commands: slices.Clone(b.opts.Commands), Attributes: slices.Clone(b.opts.Attributes), Events: slices.Clone(b.opts.Events),
		}
		if v, ok := b.initial[opdef.AttrOperationalStateList]; ok {
			delete(b.initial, opdef.AttrOperationalStateList)
			cfg.States = stateEntriesOf(v)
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

// stateEntriesOf converts a derivation's generated OperationalStateList —
// each derivation's own OperationalStateStruct, the same fields in every
// one — to the server's.
func stateEntriesOf(v any) []opstate.StateEntry {
	rv := reflect.ValueOf(v)
	if rv.Kind() != reflect.Slice {
		return nil
	}
	out := make([]opstate.StateEntry, 0, rv.Len())
	for i := range rv.Len() {
		e := reflect.Indirect(rv.Index(i))
		out = append(out, opstate.StateEntry{
			ID:    opstate.State(uintField(e, "OperationalStateId")), //nolint:gosec // the generated field is a uint8 enum
			Label: stringField(e, "OperationalStateLabel"),
		})
	}
	return out
}

// uintField is the unsigned field name of the struct v, the name compared
// without case; zero when there is none.
func uintField(v reflect.Value, name string) uint64 {
	f := fieldNamed(v, name)
	switch f.Kind() {
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return f.Uint()
	default:
		return 0
	}
}

// stringField is the string or *string field name of the struct v; ""
// for none or nil.
func stringField(v reflect.Value, name string) string {
	f := fieldNamed(v, name)
	if f.Kind() == reflect.Pointer {
		if f.IsNil() {
			return ""
		}
		f = f.Elem()
	}
	if f.Kind() == reflect.String {
		return f.String()
	}
	return ""
}

// fieldNamed is the field name of the struct v, the name compared without
// case; the zero Value when there is none.
func fieldNamed(v reflect.Value, name string) reflect.Value {
	v = reflect.Indirect(v)
	if v.Kind() != reflect.Struct {
		return reflect.Value{}
	}
	return v.FieldByNameFunc(func(n string) bool { return strings.EqualFold(n, name) })
}
