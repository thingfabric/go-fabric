// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package cluster_test

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/cluster/closure"
	"thingfabric.dev/go-fabric/cluster/modebase"
	"thingfabric.dev/go-fabric/cluster/opstate"
	"thingfabric.dev/go-fabric/cluster/servicearea"
	"thingfabric.dev/go-fabric/cluster/spec"
	closuredef "thingfabric.dev/go-fabric/cluster/spec/closurecontrol"
	cd "thingfabric.dev/go-fabric/cluster/spec/closuredimension"
	opdef "thingfabric.dev/go-fabric/cluster/spec/operationalstate"
	"thingfabric.dev/go-fabric/cluster/spec/rvcrunmode"
	sa "thingfabric.dev/go-fabric/cluster/spec/servicearea"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/paritytest"
	"thingfabric.dev/go-fabric/internal/specbase"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// chainOperationalState is an OperationalState changed by each of its setters.
func chainOperationalState(t *testing.T) (_ paritytest.ChainServer, act func(i int) error) {
	t.Helper()
	srv, err := opstate.NewOperationalState(opstate.Config{
		Version: versiontest.Profile(), Attributes: []datatype.AttributeID{opdef.AttrCountdownTime},
		States: []opstate.StateEntry{{ID: opstate.StateError}, {ID: opstate.StateStopped}, {ID: opstate.StatePaused}, {ID: opstate.StateRunning}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return srv, func(i int) error {
		n := uint32(i)
		switch i % 5 {
		case 0:
			return srv.SetOperationalState(t.Context(), opstate.State(i%3))
		case 1:
			return srv.SetOperationalError(t.Context(), opstate.ErrorState{ID: opstate.ErrorID(i % 4)})
		case 2:
			return srv.SetCountdownTime(t.Context(), &n)
		case 3:
			phase := uint8(i % 2)
			return srv.SetPhaseList(t.Context(), []string{"wash", "rinse", "spin"}[:2+i%2], &phase)
		}
		return srv.SetAttributes(t.Context(), specbase.Values{opdef.AttrCountdownTime: n, opdef.AttrOperationalState: uint8(i % 3)})
	}
}

// willing takes every mode, selection, movement and target.
type willing struct{}

func (willing) ChangeToMode(context.Context, uint8) (status modebase.Status, text string, err error) {
	return 0, "", nil
}

func (willing) SelectAreas(context.Context, []uint32) (status sa.SelectAreasStatus, text string, err error) {
	return 0, "", nil
}

func (willing) MoveTo(context.Context, closuredef.TargetPositionEnum) error { return nil }

func (willing) Stop(context.Context) error { return nil }

func (willing) SetTarget(context.Context, *uint16, *bool, *cd.ThreeLevelAutoEnum) error { return nil }

func (willing) Step(context.Context, cd.StepDirectionEnum, uint16, *cd.ThreeLevelAutoEnum) error {
	return nil
}

// chainMode is a mode server changed by its setter and by a command.
func chainMode(t *testing.T) (_ paritytest.ChainServer, act func(i int) error) {
	t.Helper()
	modes := []modebase.ModeOption{
		{Label: "Clean", Mode: 1, Tags: []modebase.ModeTag{{Value: modebase.RvcRunTagCleaning}}},
		{Label: "Idle", Mode: 0, Tags: []modebase.ModeTag{{Value: modebase.RvcRunTagIdle}}},
	}
	srv, err := modebase.NewRvcRunMode(modebase.Config{Version: versiontest.Profile(), Changer: willing{}, SupportedModes: modes})
	if err != nil {
		t.Fatal(err)
	}
	peer := contract.WithSubject(t.Context(), contract.InternalSubject())
	return srv, func(i int) error {
		mode := uint8(i / 2 % 2)
		if i%3 == 0 {
			_, err := srv.MatterInvoke(peer, rvcrunmode.CmdChangeToMode, rvcrunmode.ChangeToModeRequest{NewMode: mode})
			return err
		}
		return srv.SetCurrentMode(t.Context(), mode)
	}
}

// chainServiceArea is a ServiceArea changed by each of its setters, both
// removals and a selection.
func chainServiceArea(t *testing.T) (_ paritytest.ChainServer, act func(i int) error) {
	t.Helper()
	ground := []sa.MapStruct{{MapId: 0, Name: "Ground"}}
	area := func(id uint32, name string) sa.AreaStruct {
		return sa.AreaStruct{AreaId: id, MapId: spec.ValueOf(uint32(0)), AreaInfo: sa.AreaInfoStruct{
			LocationInfo: spec.ValueOf(sa.Locationdesc{LocationName: name, FloorNumber: spec.NullOf[int16](), AreaType: spec.NullOf[uint8]()}),
			LandmarkInfo: spec.NullOf[sa.LandmarkInfoStruct](),
		}}
	}
	areas := []sa.AreaStruct{area(1, "Kitchen"), area(2, "Hall"), area(3, "Bath")}
	srv, err := servicearea.New(servicearea.Config{
		Version: versiontest.Profile(), Features: sa.FeatureMaps | sa.FeatureProgressReporting, Selector: willing{},
		SupportedMaps: ground, SupportedAreas: areas, CurrentArea: true, EstimatedEndTime: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	peer := contract.WithSubject(t.Context(), contract.InternalSubject())
	return srv, func(i int) error {
		n := uint32(i)
		// The areas come and go meanwhile, so a setter may refuse one.
		switch i % 9 {
		case 0:
			_ = srv.SetAttributes(t.Context(), specbase.Values{sa.AttrSupportedMaps: ground, sa.AttrSupportedAreas: areas})
		case 1:
			_ = srv.SetSelectedAreas(t.Context(), []uint32{1 + n%3})
		case 2:
			_ = srv.SetCurrentArea(t.Context(), &[]uint32{1 + n%3}[0])
		case 3:
			return srv.SetEstimatedEndTime(t.Context(), &n)
		case 4:
			_ = srv.SetProgress(t.Context(), []sa.ProgressStruct{{AreaId: 1 + n%3, Status: sa.OperationalStatusOperating}})
		case 5:
			_, _ = srv.MatterInvoke(peer, sa.CmdSelectAreas, sa.SelectAreasRequest{NewAreas: []uint32{1, 2}})
		case 6:
			srv.RemoveSupportedAreasEntry(t.Context(), 1+n%3)
		case 7:
			return srv.SetCurrentArea(t.Context(), nil)
		case 8:
			srv.RemoveSupportedMapsEntry(t.Context(), 0)
		}
		return nil
	}
}

// chainClosureControl is a ClosureControl changed by its setters and commands.
func chainClosureControl(t *testing.T) (_ paritytest.ChainServer, act func(i int) error) {
	t.Helper()
	srv, err := closure.NewControl(closure.ControlConfig{Version: versiontest.Profile(), Mover: willing{}})
	if err != nil {
		t.Fatal(err)
	}
	peer := contract.WithSubject(t.Context(), contract.InternalSubject())
	return srv, func(i int) error {
		position := closuredef.CurrentPositionEnum(i / 7 % 2) // FullyClosed, FullyOpened
		target := closuredef.TargetPositionEnum(i / 7 % 2)
		switch i % 7 {
		case 0:
			return srv.SetCurrentPosition(t.Context(), &position)
		case 1:
			return srv.SetMainState(t.Context(), closuredef.MainStateStopped)
		case 2:
			return srv.SetErrorList(t.Context(), []closuredef.ClosureErrorEnum{closuredef.ClosureErrorEnum(i / 7 % 2)})
		case 3:
			return srv.ReportError(t.Context(), []closuredef.ClosureErrorEnum{closuredef.ClosureErrorPhysicallyBlocked})
		case 4:
			return srv.SetAttributes(t.Context(), specbase.Values{
				closuredef.AttrMainState:           uint8(closuredef.MainStateMoving),
				closuredef.AttrOverallCurrentState: closuredef.OverallCurrentStateStruct{SecureState: spec.NullOf[bool]()},
			})
		case 5: // INVALID_IN_STATE after an error
			_, _ = srv.MatterInvoke(peer, closuredef.CmdMoveTo, closuredef.MoveToRequest{Position: &target})
		case 6:
			_, _ = srv.MatterInvoke(peer, closuredef.CmdStop, nil)
		}
		return nil
	}
}

// chainClosureDimension is a ClosureDimension changed by its setters and
// commands.
func chainClosureDimension(t *testing.T) (_ paritytest.ChainServer, act func(i int) error) {
	t.Helper()
	srv, err := closure.NewDimension(closure.DimensionConfig{
		Version: versiontest.Profile(), Features: cd.FeaturePositioning | cd.FeatureLimitation | cd.FeatureTranslation,
		Handler: willing{}, Resolution: 1, StepValue: 1, LimitRange: cd.RangePercent100thsStruct{Max: closure.Percent100thsMax},
	})
	if err != nil {
		t.Fatal(err)
	}
	peer := contract.WithSubject(t.Context(), contract.InternalSubject())
	return srv, func(i int) error {
		n := uint16(i % 5000)
		state := cd.DimensionStateStruct{Position: &spec.Nullable[uint16]{Value: n}}
		switch i % 6 {
		case 0:
			return srv.SetCurrentState(t.Context(), &state)
		case 1:
			return srv.SetTargetState(t.Context(), &state)
		case 2:
			return srv.SetLimitRange(t.Context(), cd.RangePercent100thsStruct{Min: n, Max: closure.Percent100thsMax})
		case 3:
			return srv.SetAttributes(t.Context(), specbase.Values{cd.AttrCurrentState: state, cd.AttrTargetState: state})
		case 4: // refused while the current position is unknown
			_, _ = srv.MatterInvoke(peer, cd.CmdSetTarget, cd.SetTargetRequest{Position: &n})
		case 5:
			_, _ = srv.MatterInvoke(peer, cd.CmdStep, cd.StepRequest{NumberOfSteps: 1 + n%7})
		}
		return nil
	}
}
