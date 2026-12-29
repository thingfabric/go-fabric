// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package opstate_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	opdef "thingfabric.dev/go-fabric/cluster/spec/operationalstate"
	rvcdef "thingfabric.dev/go-fabric/cluster/spec/rvcoperationalstate"

	"thingfabric.dev/go-fabric/cluster/opstate"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/paritytest"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/schema"
)

// TestParityMatterJS_OperationalStateRevisionIDsAndAccess pins both
// clusters' revisions, element ids and attribute access, and the quality
// of CountdownTime, against the matter.js HEAD snapshot.
func TestParityMatterJS_OperationalStateRevisionIDsAndAccess(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		id  datatype.ClusterID
		rev uint16
	}{{opdef.ClusterID, opdef.Definition(versiontest.Profile()).Revision}, {rvcdef.ClusterID, rvcdef.Definition(versiontest.Profile()).Revision}} {
		js := paritytest.ClusterSnapshot(t, c.id)
		if c.rev != js.Revision {
			t.Errorf("0x%04X revision %d, matter.js %d", c.id, c.rev, js.Revision)
		}
		if len(js.Features) != 0 {
			t.Errorf("0x%04X: matter.js defines features %v; the server advertises none", c.id, js.Features)
		}
		attrs := map[string]uint32{
			"PhaseList": uint32(opdef.AttrPhaseList), "CurrentPhase": uint32(opdef.AttrCurrentPhase),
			"CountdownTime": uint32(opdef.AttrCountdownTime), "OperationalStateList": uint32(opdef.AttrOperationalStateList),
			"OperationalState": uint32(opdef.AttrOperationalState), "OperationalError": uint32(opdef.AttrOperationalError),
		}
		for _, a := range js.Attributes {
			if a.ID >= 0xFFF0 {
				continue
			}
			if id, ok := attrs[a.Name]; !ok || id != a.ID {
				t.Errorf("0x%04X attribute %s (0x%04X) has constant 0x%04X (known %v)", c.id, a.Name, a.ID, id, ok)
			}
			if a.Access != "R V" {
				t.Errorf("0x%04X %s access %q; the server serves it read-only", c.id, a.Name, a.Access)
			}
		}
		if q := js.Attribute(t, "CountdownTime").Quality; q != "X Q" {
			t.Errorf("CountdownTime quality %q; the server reports it as a quieter attribute", q)
		}
		cmds := map[string]uint32{
			"Pause": uint32(opdef.CmdPause), "Stop": uint32(opdef.CmdStop), "Start": uint32(opdef.CmdStart), "Resume": uint32(opdef.CmdResume),
			"OperationalCommandResponse": uint32(opdef.CmdOperationalCommandResponse), "GoHome": uint32(rvcdef.CmdGoHome),
		}
		for _, cmd := range js.Commands {
			if id, ok := cmds[cmd.Name]; !ok || id != cmd.ID {
				t.Errorf("0x%04X command %s (0x%02X) has constant 0x%02X (known %v)", c.id, cmd.Name, cmd.ID, id, ok)
			}
		}
		for _, e := range js.Events {
			want := map[string]uint32{"OperationalError": uint32(opdef.EventOperationalError), "OperationCompletion": uint32(opdef.EventOperationCompletion)}[e.Name]
			if want != e.ID {
				t.Errorf("0x%04X event %s id 0x%02X", c.id, e.Name, e.ID)
			}
		}
	}
	// The derivation inherits Pause / Resume and their response.
	rvc := paritytest.ClusterSnapshot(t, rvcdef.ClusterID)
	for name, want := range map[string]string{"Stop": "X", "Start": "X", "GoHome": "O"} {
		if got := rvc.Command(t, name).Conformance; got != want {
			t.Errorf("RvcOperationalState %s conformance %q, want %q", name, got, want)
		}
	}
}

// commandNames maps the server's command set to the names matter.js's
// command conformance refers to.
func commandNames(c opstate.Command) map[string]bool {
	return map[string]bool{
		"Pause": c&opstate.CommandPause != 0, "Stop": c&opstate.CommandStop != 0,
		"Start": c&opstate.CommandStart != 0, "Resume": c&opstate.CommandResume != 0,
		"GoHome": c&opstate.CommandGoHome != 0,
	}
}

// TestParityMatterJS_OperationalStateCommandConformance builds every
// command set and checks that each cluster's constructor
// (NewOperationalState, NewRvcOperationalState) accepts exactly the sets
// matter.js's conformance allows ("Resume, O", "Start, O", "Pause, O", "O"; the
// derivation's "X" for Start / Stop) and that AcceptedCommandList /
// GeneratedCommandList follow ("Pause | Stop | Start | Resume").
func TestParityMatterJS_OperationalStateCommandConformance(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		id     uint32
		build  func(opstate.Config) (*opstate.Server, error)
		states []opstate.StateEntry
	}{
		{uint32(opdef.ClusterID), opstate.NewOperationalState, washerStates},
		{uint32(rvcdef.ClusterID), opstate.NewRvcOperationalState, rvcStates},
	} {
		js := paritytest.ClusterSnapshot(t, datatype.ClusterID(c.id))
		base := paritytest.ClusterSnapshot(t, opdef.ClusterID)
		conformanceOf := func(name string) string {
			// A derived command without its own conformance inherits the
			// base cluster's.
			for _, cmd := range js.Commands {
				if cmd.Name == name && cmd.Conformance != "" {
					return cmd.Conformance
				}
			}
			for _, cmd := range base.Commands {
				if cmd.Name == name {
					return cmd.Conformance
				}
			}
			return "X"
		}
		for set := range opstate.Command(1 << 5) {
			names := commandNames(set)
			legal := true
			for _, name := range []string{"Pause", "Stop", "Start", "Resume", "GoHome"} {
				_, allowed := paritytest.Conformance(t, conformanceOf(name), names)
				required, _ := paritytest.Conformance(t, conformanceOf(name), names)
				if names[name] && !allowed || !names[name] && required {
					legal = false
				}
			}
			var ids []datatype.CommandID
			for i, id := range []datatype.CommandID{opdef.CmdPause, opdef.CmdStop, opdef.CmdStart, opdef.CmdResume, rvcdef.CmdGoHome} {
				if set&(1<<i) != 0 {
					ids = append(ids, id)
				}
			}
			srv, err := c.build(opstate.Config{Version: versiontest.Profile(), Handler: &device{}, Commands: ids, States: c.states})
			if (err == nil) != legal {
				t.Errorf("0x%04X commands %05b: NewOperationalState err=%v, matter.js conformance legal=%v", c.id, set, err, legal)
				continue
			}
			if err != nil {
				continue
			}
			var accepted []datatype.CommandID
			for _, cmd := range js.Commands {
				if names[cmd.Name] {
					accepted = append(accepted, datatype.CommandID(cmd.ID))
				}
			}
			slices.Sort(accepted)
			if got := srv.MatterDescribe().AcceptedCommands; !slices.Equal(got, accepted) && len(got)+len(accepted) > 0 {
				t.Errorf("0x%04X commands %05b: AcceptedCommandList %v, want %v", c.id, set, got, accepted)
			}
			response := conformanceOf("OperationalCommandResponse")
			required, _ := paritytest.Conformance(t, response, names)
			if got := len(srv.MatterDescribe().GeneratedCommands) == 1; got != (required || set&opstate.CommandGoHome != 0) {
				t.Errorf("0x%04X commands %05b: GeneratedCommandList %v (%q)", c.id, set, srv.MatterDescribe().GeneratedCommands, response)
			}
		}
	}
}

// TestParityMatterJS_OperationalStateAttributeConformance checks the
// attribute list against each attribute's conformance, with and without
// the optional CountdownTime.
func TestParityMatterJS_OperationalStateAttributeConformance(t *testing.T) {
	t.Parallel()
	js := paritytest.ClusterSnapshot(t, opdef.ClusterID)
	for _, countdown := range []bool{false, true} {
		cfg := opstate.Config{Version: versiontest.Profile(), States: washerStates}
		if countdown {
			cfg.Attributes = []datatype.AttributeID{opdef.AttrCountdownTime}
		}
		srv, err := opstate.NewOperationalState(cfg)
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range js.Attributes {
			if a.ID >= 0xFFF0 {
				continue
			}
			required, allowed := paritytest.Conformance(t, a.Conformance, nil)
			has := slices.Contains(srv.MatterDescribe().Attributes, datatype.AttributeID(a.ID))
			if required && !has || has && !allowed {
				t.Errorf("countdown=%v: %s (%q) served=%v", countdown, a.Name, a.Conformance, has)
			}
		}
	}
}

// TestParityMatterJS_OperationalStateEventsAndPriorities checks EventList
// and each emitted priority against the snapshot.
func TestParityMatterJS_OperationalStateEventsAndPriorities(t *testing.T) {
	t.Parallel()
	js := paritytest.ClusterSnapshot(t, opdef.ClusterID)
	srv := newWasher(t, &device{}, func(c *opstate.Config) {
		c.Events = []datatype.EventID{opdef.EventOperationCompletion}
		c.State = opstate.StateRunning
	})
	rec := &recorder{}
	srv.SetMatterEventEmitter(rec)
	srv.SetEndpoint(1) // events go out on the endpoint the server is mounted on
	if err := srv.SetOperationalError(context.Background(), opstate.ErrorState{ID: opstate.ErrorUnableToCompleteOperation}); err != nil {
		t.Fatal(err)
	}
	if err := srv.EmitOperationCompletion(context.Background(), opstate.OperationCompletion{}); err != nil {
		t.Fatal(err)
	}
	ids := make([]datatype.EventID, 0, len(js.Events))
	for _, e := range js.Events {
		ids = append(ids, datatype.EventID(e.ID))
		want := contract.EventPriorityInfo
		if e.Priority == "critical" {
			want = contract.EventPriorityCritical
		}
		for _, got := range rec.all() {
			if got.event == datatype.EventID(e.ID) && got.priority != want {
				t.Errorf("%s priority %d, matter.js %q", e.Name, got.priority, e.Priority)
			}
		}
		if required, _ := paritytest.Conformance(t, e.Conformance, nil); required && !slices.Contains(newWasher(t, &device{}, nil).MatterDescribe().Events, datatype.EventID(e.ID)) {
			t.Errorf("mandatory event %s missing from EventList", e.Name)
		}
	}
	if got := srv.MatterDescribe().Events; !slices.Equal(got, ids) {
		t.Errorf("EventList %v, want %v", got, ids)
	}
}

// TestParityMatterJS_OperationalStateDeviceTypes pins the four device
// types: each mandates its OperationalState cluster in the snapshot, and
// the server built for it lists OperationCompletion.
func TestParityMatterJS_OperationalStateDeviceTypes(t *testing.T) {
	t.Parallel()
	cases := []struct {
		dt      datatype.DeviceTypeID
		name    string
		cluster datatype.ClusterID
	}{
		{opstate.DeviceTypeLaundryWasher, "LaundryWasher", opdef.ClusterID},
		{opstate.DeviceTypeDishwasher, "Dishwasher", opdef.ClusterID},
		{opstate.DeviceTypeLaundryDryer, "LaundryDryer", opdef.ClusterID},
		{opstate.DeviceTypeRoboticVacuumCleaner, "RoboticVacuumCleaner", rvcdef.ClusterID},
	}
	for _, tc := range cases {
		if name, _ := schema.DeviceTypeName(tc.dt); name != tc.name {
			t.Errorf("device type 0x%04X is %q, want %q", tc.dt, name, tc.name)
		}
		if !schema.DeviceTypeRequiresServerCluster(tc.dt, tc.cluster) {
			t.Errorf("%s does not mandate 0x%04X in the snapshot", tc.name, tc.cluster)
		}
		build := opstate.NewOperationalState
		states := washerStates
		if tc.cluster == rvcdef.ClusterID {
			build, states = opstate.NewRvcOperationalState, rvcStates
		}
		srv, err := build(opstate.Config{Version: versiontest.Profile(), States: states, DeviceType: tc.dt})
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		// <device>.element.ts: Requirement OperationCompletion "M".
		if !slices.Contains(srv.MatterDescribe().Events, opdef.EventOperationCompletion) {
			t.Errorf("%s: OperationCompletion is mandatory for the device type", tc.name)
		}
	}
}

// TestParityMatterJS_OperationalStateEnumValues pins the enum values
// against operational-state.element.ts and rvc-operational-state.element.ts.
func TestParityMatterJS_OperationalStateEnumValues(t *testing.T) {
	t.Parallel()
	states := []opstate.State{
		opstate.StateStopped, opstate.StateRunning, opstate.StatePaused, opstate.StateError,
		opstate.StateSeekingCharger, opstate.StateCharging, opstate.StateDocked, opstate.StateEmptyingDustBin,
		opstate.StateCleaningMop, opstate.StateFillingWaterTank, opstate.StateUpdatingMaps,
	}
	if want := []opstate.State{0, 1, 2, 3, 0x40, 0x41, 0x42, 0x43, 0x44, 0x45, 0x46}; !slices.Equal(states, want) {
		t.Errorf("OperationalStateEnum %v, want %v", states, want)
	}
	errs := []opstate.ErrorID{
		opstate.ErrorNoError, opstate.ErrorUnableToStartOrResume, opstate.ErrorUnableToCompleteOperation,
		opstate.ErrorCommandInvalidInState, opstate.ErrorFailedToFindChargingDock, opstate.ErrorStuck,
		opstate.ErrorDustBinMissing, opstate.ErrorDustBinFull, opstate.ErrorWaterTankEmpty, opstate.ErrorWaterTankMissing,
		opstate.ErrorWaterTankLidOpen, opstate.ErrorMopCleaningPadMissing, opstate.ErrorLowBattery,
		opstate.ErrorCannotReachTargetArea, opstate.ErrorDirtyWaterTankFull, opstate.ErrorDirtyWaterTankMissing,
		opstate.ErrorWheelsJammed, opstate.ErrorBrushJammed, opstate.ErrorNavigationSensorObscured,
	}
	want := []opstate.ErrorID{0, 1, 2, 3}
	for id := opstate.ErrorID(0x40); id <= 0x4E; id++ {
		want = append(want, id)
	}
	if !slices.Equal(errs, want) {
		t.Errorf("ErrorStateEnum %v, want %v", errs, want)
	}
}

// TestParityMatterJS_OperationalStateManufacturerRanges pins the host
// setters to the manufacturer ranges the snapshot carries as enum range
// members (OperationalStateEnum ManufacturerStates and ErrorStateEnum
// ManufacturerError, 128..191; matter.js 2fc8945be): a value inside is
// accepted, as createEnumValidator accepts it
// (packages/node/src/behavior/state/validation/ValueValidator.ts:162-185),
// and the first value past the range stays refused.
func TestParityMatterJS_OperationalStateManufacturerRanges(t *testing.T) {
	t.Parallel()
	base := []opstate.StateEntry{{ID: opstate.StateStopped}, {ID: opstate.StateError}}
	for _, c := range []struct {
		id   opstate.State
		want error
	}{{0x80, nil}, {0xBF, nil}, {0xC0, opstate.ErrUnknownState}, {0x7F, opstate.ErrUnknownState}} {
		states := append(slices.Clone(base), opstate.StateEntry{ID: c.id, Label: "mfg"})
		if _, err := opstate.NewOperationalState(opstate.Config{Version: versiontest.Profile(), States: states}); !errors.Is(err, c.want) {
			t.Errorf("state 0x%02X: err = %v, want %v", uint8(c.id), err, c.want)
		}
	}
	srv, err := opstate.NewOperationalState(opstate.Config{Version: versiontest.Profile(), States: base, State: opstate.StateStopped})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		id   opstate.ErrorID
		want error
	}{{0x80, nil}, {0xBF, nil}, {0xC0, opstate.ErrUnknownError}, {0x7F, opstate.ErrUnknownError}} {
		if err := srv.SetOperationalError(context.Background(), opstate.ErrorState{ID: c.id, Label: "mfg"}); !errors.Is(err, c.want) {
			t.Errorf("error 0x%02X: err = %v, want %v", uint8(c.id), err, c.want)
		}
	}
}
