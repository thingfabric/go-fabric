// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package opstate_test

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/cluster/opstate"
	opdef "thingfabric.dev/go-fabric/cluster/spec/operationalstate"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/specbase"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestALabelForAStandardStateIsRefused: a label belongs to a
// manufacturer-specific state; one given for a standard state is refused
// rather than dropped, and an empty label of a manufacturer state is
// admitted.
func TestALabelForAStandardStateIsRefused(t *testing.T) {
	t.Parallel()
	_, err := opstate.NewOperationalState(opstate.Config{Version: versiontest.Profile(), States: []opstate.StateEntry{{ID: opstate.StateStopped, Label: "idle"}, {ID: opstate.StateError}}})
	if !errors.Is(err, specserver.ErrInvalidValue) {
		t.Errorf("a label for Stopped: %v, want specserver.ErrInvalidValue", err)
	}
	if _, err := opstate.NewOperationalState(opstate.Config{Version: versiontest.Profile(), States: []opstate.StateEntry{{ID: 0x80, Label: ""}, {ID: 0x81, Label: "drying"}, {ID: opstate.StateError}}, State: opstate.StateError}); err != nil {
		t.Errorf("manufacturer states with and without a label: %v", err)
	}
}

// TestAnErrorBesideAnotherStateIsRefused: SetAttributes with an
// OperationalError other than NoError and an OperationalState other than
// Error is refused before anything is applied, so no OperationalError
// event announces an error the state then clears.
func TestAnErrorBesideAnotherStateIsRefused(t *testing.T) {
	t.Parallel()
	srv, err := opstate.NewOperationalState(opstate.Config{Version: versiontest.Profile(), States: []opstate.StateEntry{{ID: opstate.StateStopped}, {ID: opstate.StateRunning}, {ID: opstate.StateError}}, State: opstate.StateRunning})
	if err != nil {
		t.Fatal(err)
	}
	rec := &countingEmitter{}
	srv.SetMatterEventEmitter(rec)
	srv.SetEndpoint(1) // events go out on the endpoint the server is mounted on
	failure := opdef.ErrorStateStruct{ErrorStateId: opdef.ErrorStateUnableToStartOrResume}
	err = srv.SetAttributes(context.Background(), specbase.Values{opdef.AttrOperationalError: failure, opdef.AttrOperationalState: uint8(opstate.StateStopped)})
	if !errors.Is(err, specserver.ErrInvalidValue) {
		t.Errorf("error with Stopped: %v, want specserver.ErrInvalidValue", err)
	}
	if rec.n != 0 {
		t.Errorf("%d events emitted by the refused call", rec.n)
	}
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), opdef.AttrOperationalState); v != uint8(opstate.StateRunning) {
		t.Errorf("OperationalState %v after the refused call, want Running", v)
	}
	// The same error with Error is the consistent pair.
	if err := srv.SetAttributes(context.Background(), specbase.Values{opdef.AttrOperationalError: failure, opdef.AttrOperationalState: uint8(opstate.StateError)}); err != nil {
		t.Errorf("error with Error: %v", err)
	}
}

type countingEmitter struct{ n int }

func (c *countingEmitter) MatterEmitEvent(context.Context, datatype.EndpointNumber, datatype.ClusterID, datatype.EventID, any, contract.EventPriority) {
	c.n++
}
