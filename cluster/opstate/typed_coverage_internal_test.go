// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package opstate

import (
	"context"
	"maps"
	"reflect"
	"slices"
	"testing"

	opdef "thingfabric.dev/go-fabric/cluster/spec/operationalstate"
	rvcdef "thingfabric.dev/go-fabric/cluster/spec/rvcoperationalstate"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/specbase"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestSetAttributesIsWholeOrNothing: the values of one set are judged and
// applied in one hold of the server's lock, so a refused one leaves nothing
// applied, whichever attribute it is.
func TestSetAttributesIsWholeOrNothing(t *testing.T) {
	t.Parallel()
	details := "lid open"
	failure := opdef.ErrorStateStruct{ErrorStateId: opdef.ErrorStateUnableToStartOrResume, ErrorStateDetails: &details}
	whole := map[datatype.AttributeID]any{
		opdef.AttrPhaseList: []string{"rinse", "spin"}, opdef.AttrCurrentPhase: uint8(1), opdef.AttrOperationalError: failure,
		opdef.AttrOperationalState: uint8(StateError), opdef.AttrCountdownTime: uint32(60),
	}
	newServer := func(tb testing.TB) *Server {
		tb.Helper()
		srv, err := NewOperationalState(Config{
			Version: versiontest.Profile(),
			States:  []StateEntry{{ID: StateStopped}, {ID: StateRunning}, {ID: StateError}},
			Phases:  []string{"wash"}, CurrentPhase: ptrTo(uint8(0)), Attributes: []datatype.AttributeID{opdef.AttrCountdownTime},
		})
		if err != nil {
			tb.Fatal(err)
		}
		return srv
	}

	srv := newServer(t)
	var told []contract.Change
	srv.OnAttributeChange(func(_ context.Context, c contract.Change) { told = append(told, c) })
	if err := srv.SetAttributes(context.Background(), specbase.Values(whole)); err != nil {
		t.Fatal(err)
	}
	if len(told) != 1 || len(told[0].Attributes) != len(whole) {
		t.Fatalf("listener told %v, want one change naming the five attributes", told)
	}
	st := srv.held()
	if st.state != StateError || st.opError != (ErrorState{ID: ErrorUnableToStartOrResume, Details: details}) || !slices.Equal(st.phases, []string{"rinse", "spin"}) || *st.currentPhase != 1 || *st.countdown != 60 {
		t.Fatalf("state %+v", st)
	}

	for id, bad := range map[datatype.AttributeID]any{
		opdef.AttrPhaseList: []string{"rinse"}, opdef.AttrCurrentPhase: uint8(2),
		opdef.AttrOperationalError: opdef.ErrorStateStruct{ErrorStateId: 0x7F}, opdef.AttrOperationalState: uint8(StateRunning),
		opdef.AttrCountdownTime: CountdownTimeMax + 1,
	} {
		srv := newServer(t)
		before, version := srv.held(), srv.MatterDataVersion()
		set := maps.Clone(whole)
		set[id] = bad
		if err := srv.SetAttributes(context.Background(), specbase.Values(set)); err == nil {
			t.Errorf("a set with attribute 0x%04X = %v was accepted", id, bad)
		}
		if got := srv.held(); !reflect.DeepEqual(got, before) || srv.MatterDataVersion() != version {
			t.Errorf("a refused 0x%04X left %+v, want %+v", id, got, before)
		}
	}
}

// TestErrorStateOfEveryDerivation: a set takes OperationalError in the
// generated type of any of the three clusters, or in one with its fields.
func TestErrorStateOfEveryDerivation(t *testing.T) {
	t.Parallel()
	label := "lid"
	for _, v := range []any{
		opdef.ErrorStateStruct{ErrorStateId: 0x80, ErrorStateLabel: &label},
		&opdef.ErrorStateStruct{ErrorStateId: 0x80, ErrorStateLabel: &label},
		rvcdef.ErrorStateStruct{ErrorStateId: 0x80, ErrorStateLabel: &label},
		struct {
			ErrorStateID    uint8
			ErrorStateLabel string
		}{0x80, label},
	} {
		if got, ok := decode[opdef.ErrorStateStruct](v); !ok || got.ErrorStateId != 0x80 || stringOf(got.ErrorStateLabel) != label || got.ErrorStateDetails != nil {
			t.Errorf("%T: %+v, %v", v, got, ok)
		}
	}
	for _, v := range []any{nil, 3, struct{ Other uint8 }{}} {
		if got, ok := decode[opdef.ErrorStateStruct](v); ok {
			t.Errorf("%T was read as %+v", v, got)
		}
	}
}

// TestEveryAcceptedSelectionBinds: each command set checkCommands accepts,
// with and without CountdownTime and OperationCompletion, is one the
// derivation's definition binds.
func TestEveryAcceptedSelectionBinds(t *testing.T) {
	t.Parallel()
	for _, v := range []variant{baseVariant, rvcVariant, ovenVariant} {
		v, err := v.at(versiontest.Profile())
		if err != nil {
			t.Fatal(err)
		}
		var states []StateEntry
		for _, e := range v.states.Values {
			states = append(states, StateEntry{ID: State(e.Value)}) //nolint:gosec // an enum8
		}
		built := 0
		for set := range 1 << len(commandIDs) {
			for optional := range 2 {
				cfg := Config{Version: versiontest.Profile(), Handler: noHandler{}, States: states, State: StateStopped}
				var cmds Command
				for i, c := range commandIDs {
					if set&(1<<i) != 0 {
						cfg.Commands = append(cfg.Commands, c.id)
						cmds |= c.cmd
					}
				}
				if optional == 1 {
					cfg.Attributes = []datatype.AttributeID{opdef.AttrCountdownTime}
					cfg.Events = []datatype.EventID{opdef.EventOperationCompletion}
				}
				srv, err := newServer(v, cfg)
				if accepted := checkCommands(v, cmds, cfg.Handler) == nil; accepted != (err == nil) {
					t.Errorf("%s, commands %v: %v, accepted %v", v.def.Name, cfg.Commands, err, accepted)
				}
				if err == nil {
					built++
					if got := len(srv.MatterDescribe().AcceptedCommands); got != len(cfg.Commands) {
						t.Errorf("%s: %d accepted commands, want %d", v.def.Name, got, len(cfg.Commands))
					}
				}
			}
		}
		if built == 0 {
			t.Errorf("%s: no selection was built", v.def.Name)
		}
	}
}

type noHandler struct{}

func (noHandler) HandleOperationalCommand(context.Context, Command) (ErrorState, error) {
	return ErrorState{}, nil
}

func ptrTo[T any](v T) *T { return &v }

// TestLabelOfFollowsTheConformance pins the manufacturer-specific range
// the OperationalStateLabel / ErrorStateLabel conformance names,
// "OperationalStateID >= 128 & OperationalStateID <= 191"
// (OperationalStateLabel, operational-state.element.ts:94-97;
// ErrorStateLabel, operational-state.element.ts:112-115): the label is
// sent there and nowhere else.
func TestLabelOfFollowsTheConformance(t *testing.T) {
	t.Parallel()
	for id, want := range map[uint8]bool{0x00: false, 0x03: false, 0x46: false, 0x7F: false, 0x80: true, 0xBF: true, 0xC0: false, 0xFF: false} {
		if got := labelOf(id, "x") != nil; got != want {
			t.Errorf("labelOf(0x%02X) present = %v, want %v", id, got, want)
		}
	}
	if detailsOf("") != nil || detailsOf("d") == nil {
		t.Error("detailsOf: want absent for an empty string, present otherwise")
	}
}
