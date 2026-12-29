// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package opstate_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/specbase"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/opstate"
	opdef "thingfabric.dev/go-fabric/cluster/spec/operationalstate"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
)

// phasedWasher is a washer with two phases, a countdown and the
// OperationCompletion event.
func phasedWasher(t *testing.T) (*opstate.Server, *recorder) {
	t.Helper()
	rec := &recorder{}
	srv := newWasher(t, &device{}, func(cfg *opstate.Config) {
		cfg.Phases = []string{"wash", "rinse"}
		cfg.Attributes = []datatype.AttributeID{opdef.AttrCountdownTime}
		cfg.Events = []datatype.EventID{opdef.EventOperationCompletion}
		zero := uint8(0)
		cfg.CurrentPhase = &zero
	})
	srv.SetMatterEventEmitter(rec)
	srv.SetEndpoint(1) // events go out on the endpoint the server is mounted on
	return srv, rec
}

// TestSetAttributesRefusesWhatTheDefinitionOrTheRulesRefuse: every value
// is held to the definition and to the rules of its setter before any is
// applied, so a refusal changes nothing.
func TestSetAttributesRefusesWhatTheDefinitionOrTheRulesRefuse(t *testing.T) {
	t.Parallel()

	badUTF8 := "\xff"
	nilID := struct {
		ErrorStateId      *uint8 //nolint:revive // the generated types spell an id "Id"
		ErrorStateLabel   *string
		ErrorStateDetails *string
	}{}
	cases := []struct {
		name   string
		values map[datatype.AttributeID]any
		want   error
	}{
		{"an attribute the server does not serve", map[datatype.AttributeID]any{0xFFF0: uint8(1)}, specserver.ErrNotServed},
		{"a state of the wrong type", map[datatype.AttributeID]any{opdef.AttrOperationalState: "running"}, specserver.ErrInvalidValue},
		{"a state outside the list", map[datatype.AttributeID]any{opdef.AttrOperationalState: uint8(0x81)}, opstate.ErrStateNotListed},
		{"an error state without an ID", map[datatype.AttributeID]any{opdef.AttrOperationalError: nilID}, specserver.ErrInvalidValue},
		{"an error state with an unlisted ID", map[datatype.AttributeID]any{opdef.AttrOperationalError: opdef.ErrorStateStruct{ErrorStateId: 0x7F}}, specserver.ErrInvalidValue},
		{"an error state with an invalid label", map[datatype.AttributeID]any{opdef.AttrOperationalError: opdef.ErrorStateStruct{
			ErrorStateId: opdef.ErrorStateUnableToStartOrResume, ErrorStateDetails: &badUTF8,
		}}, opstate.ErrTooLong},
		{"a phase list that is a string", map[datatype.AttributeID]any{opdef.AttrPhaseList: "wash"}, specserver.ErrInvalidValue},
		{"a phase list a phase beyond the current one", map[datatype.AttributeID]any{
			opdef.AttrPhaseList: []string{"a"}, opdef.AttrCurrentPhase: uint8(3),
		}, opstate.ErrCurrentPhase},
		{"a phase outside the list", map[datatype.AttributeID]any{opdef.AttrCurrentPhase: uint8(9)}, opstate.ErrCurrentPhase},
		{"a countdown beyond the maximum", map[datatype.AttributeID]any{opdef.AttrCountdownTime: opstate.CountdownTimeMax + 1}, nil},
		{"the configured list", map[datatype.AttributeID]any{opdef.AttrOperationalStateList: []opdef.OperationalStateStruct{{}}}, specserver.ErrNotHeld},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			srv, rec := phasedWasher(t)
			before := srv.MatterDataVersion()
			err := srv.SetAttributes(context.Background(), specbase.Values(c.values))
			switch {
			case err == nil:
				t.Fatal("SetAttributes succeeded")
			case c.want != nil && !errors.Is(err, c.want):
				t.Fatalf("SetAttributes = %v, want %v", err, c.want)
			}
			if srv.MatterDataVersion() != before || len(rec.all()) != 0 {
				t.Error("a refused Set changed something")
			}
		})
	}
}

// TestSetAttributesPhaseListWithoutAPhase: a new list needs a phase to
// start on, and the current one is null when the server has none.
func TestSetAttributesPhaseListWithoutAPhase(t *testing.T) {
	t.Parallel()

	plain := newWasher(t, &device{}, nil)
	err := plain.SetAttributes(context.Background(), specbase.Values{opdef.AttrPhaseList: []string{"a"}})
	if !errors.Is(err, opstate.ErrCurrentPhase) {
		t.Errorf("a phase list without a current phase: %v, want ErrCurrentPhase", err)
	}
	// Both together are accepted; an any-typed list is a list of strings.
	if err := plain.SetAttributes(context.Background(), specbase.Values{opdef.AttrPhaseList: []any{"a", "b"}, opdef.AttrCurrentPhase: uint8(1)}); err != nil {
		t.Errorf("SetAttributes(any list) = %v", err)
	}
	if v, _ := plain.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), opdef.AttrCurrentPhase); v != uint8(1) {
		t.Errorf("CurrentPhase %v, want 1", v)
	}
}

// TestSetAttributesOvenCavityHoldsThePhasesToTheCluster: the oven
// cavity's PhaseList is limited to the phases the cluster names, a
// restriction the Set applies as the initialisation does.
func TestSetAttributesOvenCavityHoldsThePhasesToTheCluster(t *testing.T) {
	t.Parallel()

	srv, err := opstate.NewOvenCavityOperationalState(opstate.Config{
		Version: versiontest.Profile(),
		Handler: &device{}, States: washerStates, State: opstate.StateStopped,
	})
	if err != nil {
		t.Fatal(err)
	}
	err = srv.SetAttributes(context.Background(), specbase.Values{opdef.AttrPhaseList: []string{"baking"}, opdef.AttrCurrentPhase: uint8(0)})
	if !errors.Is(err, opstate.ErrPhaseNotAllowed) {
		t.Errorf("a phase outside the cluster's: %v, want ErrPhaseNotAllowed", err)
	}
	// The setter follows the same rule.
	if err := srv.SetPhaseList(context.Background(), []string{"baking"}, new(uint8(0))); !errors.Is(err, opstate.ErrPhaseNotAllowed) {
		t.Errorf("SetPhaseList of a phase outside the cluster's: %v, want ErrPhaseNotAllowed", err)
	}
	err = srv.SetAttributes(context.Background(), specbase.Values{opdef.AttrPhaseList: opstate.OvenCavityPhases, opdef.AttrCurrentPhase: uint8(1)})
	if err != nil {
		t.Errorf("the cluster's own phases: %v", err)
	}
}

// TestEmitRefusesWhatTheEventListDoesNot: an event outside the EventList
// is refused, a completion needs one of the cluster's error codes, and a
// served event reaches the emitter or is dropped without one.
func TestEmitRefusesWhatTheEventListDoesNot(t *testing.T) {
	t.Parallel()

	plain := newWasher(t, &device{}, nil)
	if err := plain.EmitEvent(context.Background(), opdef.EventOperationCompletion, nil); !errors.Is(err, specserver.ErrNotEmitted) {
		t.Errorf("Emit(OperationCompletion) on a server without it = %v, want ErrNotEmitted", err)
	}

	srv, rec := phasedWasher(t)
	srv.SetMatterEventEmitter(nil)
	// Without an emitter the server is not in the topology.
	if err := srv.EmitEvent(context.Background(), opdef.EventOperationCompletion, nil); !errors.Is(err, specserver.ErrNotMounted) {
		t.Errorf("EmitEvent without an emitter = %v, want ErrNotMounted", err)
	}
	srv.SetMatterEventEmitter(rec)
	srv.SetEndpoint(2)
	// A payload without a completion code is not held to the error states.
	for _, data := range []any{nil, struct{ Other uint8 }{}, &struct{ CompletionErrorCode *uint8 }{}} {
		if err := srv.EmitEvent(context.Background(), opdef.EventOperationCompletion, data); err != nil {
			t.Errorf("EmitEvent(%T) = %v", data, err)
		}
	}
	code := uint8(opdef.ErrorStateNoError)
	if err := srv.EmitEvent(context.Background(), opdef.EventOperationCompletion, &struct{ CompletionErrorCode *uint8 }{&code}); err != nil {
		t.Fatalf("Emit(pointer payload) = %v", err)
	}
	if evs := rec.all(); len(evs) != 4 || evs[3].endpoint != 2 {
		t.Errorf("events %+v, want four on endpoint 2", evs)
	}
	if err := srv.EmitEvent(context.Background(), opdef.EventOperationCompletion, struct{ CompletionErrorCode uint8 }{0x7F}); !errors.Is(err, opstate.ErrUnknownError) {
		t.Errorf("Emit(unknown code) = %v, want ErrUnknownError", err)
	}
}

// TestSetBeforeWriteAcceptsAVeto: every attribute is read-only, so the
// veto is set and removed without ever running.
func TestSetBeforeWriteAcceptsAVeto(t *testing.T) {
	t.Parallel()

	srv, _ := phasedWasher(t)
	ran := false
	srv.SetBeforeWrite(func(context.Context, datatype.AttributeID, any) error { ran = true; return nil })
	if _, err := srv.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), opdef.AttrOperationalState, uint8(opstate.StatePaused)); err == nil {
		t.Error("a write of the read-only OperationalState succeeded")
	}
	if ran {
		t.Error("the veto ran for a read-only attribute")
	}
	srv.SetBeforeWrite(nil)
}

// TestAHandlerReplyOutsideTheErrorStatesIsAFailure: the reply is held to
// the cluster's error states, and the failure carries IM Failure.
func TestAHandlerReplyOutsideTheErrorStatesIsAFailure(t *testing.T) {
	t.Parallel()

	d := &device{reply: opstate.ErrorState{ID: 0x7F}}
	srv := newWasher(t, d, nil)
	_, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), opdef.CmdStart, nil)
	var sce im.StatusCodeError
	if !errors.As(err, &sce) || sce.MatterStatusCode() != contract.StatusFailure {
		t.Fatalf("MatterInvoke = %v, want an IM Failure", err)
	}
	if !strings.Contains(err.Error(), opstate.ErrInvalidHandlerReply.Error()) {
		t.Errorf("error %q does not name the invalid reply", err)
	}
}

// TestStateChangeAdvancesTheDataVersion: a host-set state advances the
// server's own data version.
func TestStateChangeAdvancesTheDataVersion(t *testing.T) {
	t.Parallel()

	srv := newWasher(t, &device{}, nil)
	before := srv.MatterDataVersion()
	if err := srv.SetOperationalState(context.Background(), opstate.StateRunning); err != nil {
		t.Fatal(err)
	}
	if srv.MatterDataVersion() == before {
		t.Errorf("server version %d (was %d)", srv.MatterDataVersion(), before)
	}
}

// TestDerivationsBuildTheirOwnGeneratedTypes: RvcOperationalState and
// OvenCavityOperationalState answer the command response, the
// OperationalError and the OperationCompletion events with their own
// definition's types, not OperationalState's. The state list is the
// derivation's OperationalStateStruct: RvcOperationalState's own,
// OvenCavityOperationalState's OperationalState's, which it does not
// change.
func TestDerivationsBuildTheirOwnGeneratedTypes(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		build func(opstate.Config) (*opstate.Server, error)
		cmds  []datatype.CommandID
		cmd   datatype.CommandID
		want  string // the generated package's name
		list  string // the state list's type
	}{
		{"rvc", opstate.NewRvcOperationalState, []datatype.CommandID{opdef.CmdPause, opdef.CmdResume}, opdef.CmdPause, "rvcoperationalstate.", "[]rvcoperationalstate.OperationalStateStruct"},
		{"oven", opstate.NewOvenCavityOperationalState, []datatype.CommandID{opdef.CmdStop, opdef.CmdStart}, opdef.CmdStop, "ovencavityoperationalstate.", "[]operationalstate.OperationalStateStruct"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			rec := &recorder{}
			srv, err := c.build(opstate.Config{
				Version: versiontest.Profile(),
				Handler: &device{}, Commands: c.cmds, States: washerStates, State: opstate.StateRunning,
				Events: []datatype.EventID{opdef.EventOperationCompletion},
			})
			if err != nil {
				t.Fatal(err)
			}
			srv.SetMatterEventEmitter(rec)
			srv.SetEndpoint(1) // events go out on the endpoint the server is mounted on
			typeOf := func(what string, v any) {
				t.Helper()
				if got := fmt.Sprintf("%T", v); !strings.Contains(got, c.want) {
					t.Errorf("%s is a %s, want a type of %s", what, got, c.want)
				}
			}
			list, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), opdef.AttrOperationalStateList)
			if !ok {
				t.Fatal("OperationalStateList unreadable")
			}
			if got := fmt.Sprintf("%T", list); got != c.list {
				t.Errorf("OperationalStateList is a %s, want %s", got, c.list)
			}
			resp, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), c.cmd, nil)
			if err != nil {
				t.Fatal(err)
			}
			typeOf("the command response", resp)
			if err := srv.SetOperationalError(context.Background(), opstate.ErrorState{ID: opstate.ErrorUnableToCompleteOperation}); err != nil {
				t.Fatal(err)
			}
			if err := srv.EmitOperationCompletion(context.Background(), opstate.OperationCompletion{}); err != nil {
				t.Fatal(err)
			}
			events := rec.all()
			if len(events) != 2 {
				t.Fatalf("events = %+v, want OperationalError and OperationCompletion", events)
			}
			typeOf("OperationalError", events[0].data)
			typeOf("OperationCompletion", events[1].data)
		})
	}
}
