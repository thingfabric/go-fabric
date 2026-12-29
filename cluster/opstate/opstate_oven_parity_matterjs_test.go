// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package opstate_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"

	opdef "thingfabric.dev/go-fabric/cluster/spec/operationalstate"

	"thingfabric.dev/go-fabric/cluster/opstate"
	ovendef "thingfabric.dev/go-fabric/cluster/spec/ovencavityoperationalstate"
	"thingfabric.dev/go-fabric/cluster/spec/spectest"
	"thingfabric.dev/go-fabric/internal/paritytest"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/schema"
)

var ovenStates = []opstate.StateEntry{
	{ID: opstate.StateStopped}, {ID: opstate.StateRunning}, {ID: opstate.StateError},
}

// TestParityMatterJS_OvenCavityServer holds OvenCavityOperationalState,
// bare and with every optional element, against matter.js
// oven-cavity-operational-state.element.ts (spectest.CheckServer).
func TestParityMatterJS_OvenCavityServer(t *testing.T) {
	t.Parallel()
	for _, cfg := range []opstate.Config{
		{Version: versiontest.Profile(), States: ovenStates[2:], State: opstate.StateError},
		{
			Version: versiontest.Profile(),
			Handler: &device{}, Commands: []datatype.CommandID{opdef.CmdStart, opdef.CmdStop},
			States: ovenStates, State: opstate.StateStopped, Attributes: []datatype.AttributeID{opdef.AttrCountdownTime},
			DeviceType: opstate.DeviceTypeTemperatureControlledCabinet,
		},
	} {
		srv, err := opstate.NewOvenCavityOperationalState(cfg)
		if err != nil {
			t.Fatal(err)
		}
		spectest.CheckServer(t, srv, ovendef.Definition(versiontest.Profile()), 0)
		if srv.MatterDescribe().ID != ovendef.ClusterID || ovendef.Definition(versiontest.Profile()).Revision != ovendef.Definition(versiontest.Profile()).Revision {
			t.Errorf("cluster 0x%04X revision %d", srv.MatterDescribe().ID, ovendef.Definition(versiontest.Profile()).Revision)
		}
	}
}

// TestParityMatterJS_OvenCavitySnapshot pins the snapshot facts the
// derivation rests on: it derives from OperationalState, Pause and Resume
// are "X", Start "O" and Stop "Start, O"; the TemperatureControlledCabinet
// offers it ("[Heater]") with OperationCompletion mandatory, and the
// MicrowaveOven mandates OperationalState with CountdownTime.
func TestParityMatterJS_OvenCavitySnapshot(t *testing.T) {
	t.Parallel()
	js := paritytest.ClusterSnapshot(t, ovendef.ClusterID)
	if js.Base != "OperationalState" {
		t.Errorf("base %q", js.Base)
	}
	for name, want := range map[string]string{"Pause": "X", "Resume": "X"} {
		if c := js.Command(t, name); c.Conformance != want {
			t.Errorf("%s %+v", name, c)
		}
	}
	for _, c := range ovendef.Definition(versiontest.Profile()).Commands {
		switch c.Name {
		case "Start":
			if c.Conformance.Text != "O" {
				t.Errorf("Start %q", c.Conformance.Text)
			}
		case "Stop":
			if c.Conformance.Text != "Start, O" {
				t.Errorf("Stop %q", c.Conformance.Text)
			}
		}
	}
	if allowed, known := schema.DeviceTypeAllowsServerCluster(opstate.DeviceTypeTemperatureControlledCabinet, ovendef.ClusterID); !allowed || !known {
		t.Error("TemperatureControlledCabinet does not offer OvenCavityOperationalState")
	}
	if !schema.DeviceTypeRequiresServerCluster(opstate.DeviceTypeMicrowaveOven, opdef.ClusterID) {
		t.Error("MicrowaveOven does not mandate OperationalState")
	}
	srv, err := opstate.NewOperationalState(opstate.Config{Version: versiontest.Profile(), States: washerStates, DeviceType: opstate.DeviceTypeMicrowaveOven})
	if err != nil {
		t.Fatal(err)
	}
	// microwave-oven.element.ts: CountdownTime and OperationCompletion "M".
	if !slices.Contains(srv.MatterDescribe().Attributes, opdef.AttrCountdownTime) || !slices.Contains(srv.MatterDescribe().Events, opdef.EventOperationCompletion) {
		t.Errorf("microwave OperationalState attributes %v events %v", srv.MatterDescribe().Attributes, srv.MatterDescribe().Events)
	}
	cab, err := opstate.NewOvenCavityOperationalState(opstate.Config{Version: versiontest.Profile(), States: ovenStates, DeviceType: opstate.DeviceTypeTemperatureControlledCabinet})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(cab.MatterDescribe().Events, opdef.EventOperationCompletion) {
		t.Error("OperationCompletion is mandatory on the cabinet")
	}
	if _, err := opstate.NewOvenCavityOperationalState(opstate.Config{Version: versiontest.Profile(), States: ovenStates, DeviceType: opstate.DeviceTypeLaundryWasher}); !errors.Is(err, opstate.ErrDeviceType) {
		t.Errorf("oven cavity on a washer: %v", err)
	}
}

// TestOvenCavityPhaseList: #assertPhaseList refuses a phase name the oven
// cavity does not define, at initialization
// (OvenCavityOperationalStateServer.ts:24, :35-46).
func TestOvenCavityPhaseList(t *testing.T) {
	t.Parallel()
	zero := uint8(0)
	if _, err := opstate.NewOvenCavityOperationalState(opstate.Config{Version: versiontest.Profile(), States: ovenStates, Phases: []string{"pre-heating", "baking"}, CurrentPhase: &zero}); !errors.Is(err, opstate.ErrPhaseNotAllowed) {
		t.Errorf("phase baking: %v", err)
	}
	srv, err := opstate.NewOvenCavityOperationalState(opstate.Config{Version: versiontest.Profile(), States: ovenStates, Phases: opstate.OvenCavityPhases, CurrentPhase: &zero})
	if err != nil {
		t.Fatal(err)
	}
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), opdef.AttrPhaseList); !slices.Equal(v.([]string), []string{"pre-heating", "pre-heated", "cooling down"}) {
		t.Errorf("PhaseList %v", v)
	}
	// The base cluster has no such rule.
	if _, err := opstate.NewOperationalState(opstate.Config{Version: versiontest.Profile(), States: washerStates, Phases: []string{"baking"}, CurrentPhase: &zero}); err != nil {
		t.Errorf("base PhaseList: %v", err)
	}
}

// TestOvenCavityCommands: Pause and Resume are refused at construction;
// Start runs through the base checks and the error reactors hold.
func TestOvenCavityCommands(t *testing.T) {
	t.Parallel()
	if _, err := opstate.NewOvenCavityOperationalState(opstate.Config{Version: versiontest.Profile(), Handler: &device{}, Commands: []datatype.CommandID{opdef.CmdPause, opdef.CmdResume}, States: washerStates}); !errors.Is(err, opstate.ErrCommandNotAllowed) {
		t.Errorf("Pause/Resume: %v", err)
	}
	d := &device{follow: map[opstate.Command]opstate.State{opstate.CommandStart: opstate.StateRunning, opstate.CommandStop: opstate.StateStopped}}
	srv, err := opstate.NewOvenCavityOperationalState(opstate.Config{Version: versiontest.Profile(), Handler: d, Commands: []datatype.CommandID{opdef.CmdStart, opdef.CmdStop}, States: ovenStates, State: opstate.StateStopped})
	if err != nil {
		t.Fatal(err)
	}
	d.srv = srv
	rec := &recorder{}
	srv.SetMatterEventEmitter(rec)
	srv.SetEndpoint(1) // events go out on the endpoint the server is mounted on
	resp, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), opdef.CmdStart, nil)
	if err != nil || resp.(ovendef.OperationalCommandResponse).CommandResponseState.ErrorStateId != 0 {
		t.Fatalf("Start: %v %v", resp, err)
	}
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), opdef.AttrOperationalState); v != uint8(opstate.StateRunning) {
		t.Errorf("state %v", v)
	}
	if _, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), opdef.CmdPause, nil); err == nil {
		t.Error("Pause accepted")
	}
	if err := srv.SetOperationalError(context.Background(), opstate.ErrorState{ID: opstate.ErrorUnableToCompleteOperation}); err != nil {
		t.Fatal(err)
	}
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), opdef.AttrOperationalState); v != uint8(opstate.StateError) || len(rec.all()) != 1 {
		t.Errorf("state %v, events %v", v, rec.all())
	}
	if err := srv.SetOperationalState(context.Background(), opstate.StateStopped); err != nil {
		t.Fatal(err)
	}
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), opdef.AttrOperationalError); v.(opdef.ErrorStateStruct).ErrorStateId != 0 {
		t.Errorf("error %v not cleared", v)
	}
}
