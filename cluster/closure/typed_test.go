// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package closure_test

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/cluster/closure"
	"thingfabric.dev/go-fabric/cluster/spec"
	closuredef "thingfabric.dev/go-fabric/cluster/spec/closurecontrol"
	cd "thingfabric.dev/go-fabric/cluster/spec/closuredimension"
	"thingfabric.dev/go-fabric/cluster/spec/spectest"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/internal/wrapseam"
)

// TestControlChangesOrigin is the origin audit of the ClosureControl
// server: the drive's own report (a typed Set) is OriginHostSet, a MoveTo
// OriginCommand, a controller's write of the read-only MainState nothing.
func TestControlChangesOrigin(t *testing.T) {
	t.Parallel()
	open := closuredef.TargetPositionMoveToFullyOpen
	spectest.CheckOrigins(t, func(tb testing.TB) contract.ClusterServer {
		tb.Helper()

		s := mustServer(closure.NewControl((&recordingHandlers{}).config()))
		s.SetMainState(context.Background(), 0) // Stopped: MoveTo is the drive's
		return s
	},
		spectest.OriginCase{Name: "host set", Want: contract.OriginHostSet, Act: func(tb testing.TB, srv contract.ClusterServer) {
			tb.Helper()
			moving := closuredef.MainStateMoving
			if err := wrapseam.Wrap[closuredef.Server](srv).Set(context.Background(), closuredef.Patch{MainState: &moving}); err != nil {
				tb.Fatal(err)
			}
		}},
		spectest.OriginCase{Name: "command", Want: contract.OriginCommand, Act: func(tb testing.TB, srv contract.ClusterServer) {
			tb.Helper()
			if _, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), closuredef.CmdMoveTo, closuredef.MoveToRequest{Position: &open}); err != nil {
				tb.Fatal(err)
			}
		}},
		spectest.OriginCase{Name: "controller write", Act: func(tb testing.TB, srv contract.ClusterServer) {
			tb.Helper()
			if _, err := srv.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), closuredef.AttrMainState, uint8(1)); err == nil {
				tb.Fatal("a write of the read-only MainState succeeded")
			}
		}},
	)
}

// TestControlTyped drives the ClosureControl server through the generated
// typed form: the drive's position and state, an error, the events.
func TestControlTyped(t *testing.T) {
	t.Parallel()
	srv := mustServer(closure.NewControl((&recordingHandlers{}).config()))
	rec := &eventLog{}
	srv.SetMatterEventEmitter(rec)
	typed := wrapseam.Wrap[closuredef.Server](srv)
	closed := closuredef.CurrentPositionFullyClosed
	stopped := closuredef.MainStateStopped
	if err := typed.Set(context.Background(), closuredef.Patch{
		MainState:           &stopped,
		OverallCurrentState: new(spec.ValueOf(closuredef.OverallCurrentStateStruct{Position: &spec.Nullable[closuredef.CurrentPositionEnum]{Value: closed}})),
	}); err != nil {
		t.Fatal(err)
	}
	st := typed.Get(context.Background())
	if st.MainState != stopped || st.OverallCurrentState.Position == nil || st.OverallCurrentState.Position.Value != closed ||
		st.OverallCurrentState.SecureState.Null || !st.OverallCurrentState.SecureState.Value {
		t.Errorf("state after the Set: %+v", st)
	}
	errState := closuredef.MainStateError
	blocked := []closuredef.ClosureErrorEnum{closuredef.ClosureErrorPhysicallyBlocked}
	if err := typed.Set(context.Background(), closuredef.Patch{MainState: &errState, CurrentErrorList: &blocked}); err != nil {
		t.Fatal(err)
	}
	if st := typed.Get(context.Background()); st.MainState != errState || len(st.CurrentErrorList) != 1 {
		t.Errorf("state after an error: %+v", st)
	}
	if ids := rec.ids(); len(ids) == 0 || ids[len(ids)-1] != closuredef.EventOperationalError {
		t.Errorf("events %v, want OperationalError last", ids)
	}
	if err := typed.Set(context.Background(), closuredef.Patch{CurrentErrorList: &[]closuredef.ClosureErrorEnum{}}); err != nil {
		t.Errorf("Set of an empty error list: %v", err)
	}
	target := closuredef.OverallTargetStateStruct{}
	if err := typed.Set(context.Background(), closuredef.Patch{OverallTargetState: new(spec.ValueOf(target))}); !errors.Is(err, specserver.ErrNotHeld) {
		t.Errorf("Set of OverallTargetState: %v, want ErrNotHeld", err)
	}
	srv.SetEndpoint(1) // Record<Event> emits on the endpoint the server is mounted on
	if err := typed.RecordMovementCompleted(context.Background(), closuredef.MovementCompletedEvent{}); err != nil {
		t.Errorf("EmitMovementCompleted: %v", err)
	}
	if err := typed.HandleStop(func(context.Context, closuredef.StopRequest) (struct{}, error) { return struct{}{}, nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), closuredef.CmdStop, closuredef.StopRequest{}); err != nil {
		t.Errorf("Stop through the host handler: %v", err)
	}
	if err := typed.OnWrite(func(context.Context, closuredef.State, datatype.AttributeID) error { return nil }); err != nil {
		t.Errorf("OnWrite: %v", err)
	}
}

// TestControlEngage covers the ManuallyOperable closure: a typed Set of
// Disengaged and back moves the engage state and emits EngageStateChanged.
func TestControlEngage(t *testing.T) {
	t.Parallel()
	srv, err := closure.NewControl(closure.ControlConfig{Version: versiontest.Profile(), Features: closure.PositioningVentilationFeatures | closuredef.FeatureManuallyOperable})
	if err != nil {
		t.Fatal(err)
	}
	rec := &eventLog{}
	srv.SetMatterEventEmitter(rec)
	typed := wrapseam.Wrap[closuredef.Server](srv)
	off, moving := closuredef.MainStateDisengaged, closuredef.MainStateMoving
	if err := typed.Set(context.Background(), closuredef.Patch{MainState: &off}); err != nil {
		t.Fatal(err)
	}
	if err := typed.Set(context.Background(), closuredef.Patch{MainState: &moving}); err != nil {
		t.Fatal(err)
	}
	if st := typed.Get(context.Background()); st.MainState != moving {
		t.Errorf("MainState %v, want Moving", st.MainState)
	}
	if n := len(rec.ids()); n != 2 {
		t.Errorf("events %v, want two EngageStateChanged", rec.ids())
	}
}

// TestDimensionChangesOrigin is the origin audit of the ClosureDimension
// server.
func TestDimensionChangesOrigin(t *testing.T) {
	t.Parallel()
	spectest.CheckOrigins(t, func(tb testing.TB) contract.ClusterServer {
		tb.Helper()

		s, err := closure.NewDimension(chipPanel(&panel{}))
		if err != nil {
			tb.Fatal(err)
		}
		return s
	},
		spectest.OriginCase{Name: "host set", Want: contract.OriginHostSet, Act: func(tb testing.TB, srv contract.ClusterServer) {
			tb.Helper()
			st := cd.DimensionStateStruct{Position: pos(0), Latch: latch(true)}
			if err := wrapseam.Wrap[cd.Server](srv).Set(context.Background(), cd.Patch{CurrentState: new(spec.ValueOf(st))}); err != nil {
				tb.Fatal(err)
			}
		}},
		spectest.OriginCase{Name: "command", Want: contract.OriginCommand, Act: func(tb testing.TB, srv contract.ClusterServer) {
			tb.Helper()
			if _, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), cd.CmdSetTarget, cd.SetTargetRequest{Position: ptr[uint16](5000), Latch: ptr(false)}); err != nil {
				tb.Fatal(err)
			}
		}},
		spectest.OriginCase{Name: "controller write", Act: func(tb testing.TB, srv contract.ClusterServer) {
			tb.Helper()
			if _, err := srv.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), cd.AttrResolution, uint16(1)); err == nil {
				tb.Fatal("a write of the read-only Resolution succeeded")
			}
		}},
	)
}

// TestDimensionTyped drives the ClosureDimension server through the
// generated typed form.
func TestDimensionTyped(t *testing.T) {
	t.Parallel()
	srv := newDimension(t, chipPanel(&panel{}))
	typed := wrapseam.Wrap[cd.Server](srv)
	st := cd.DimensionStateStruct{Position: pos(2000), Latch: latch(false)}
	units := cd.UnitRangeStruct{Min: 0, Max: 5000}
	limits := cd.RangePercent100thsStruct{Min: 1000, Max: 9000}
	if err := typed.Set(context.Background(), cd.Patch{TargetState: new(spec.ValueOf(st)), UnitRange: new(spec.ValueOf(units)), LimitRange: &limits}); err != nil {
		t.Fatal(err)
	}
	got := typed.Get(context.Background())
	if got.TargetState.Position.Value != 2000 || got.UnitRange.Max != 5000 || got.LimitRange.Min != 1000 {
		t.Errorf("state after the Set: %+v", got)
	}
	if err := typed.Set(context.Background(), cd.Patch{CurrentState: new(spec.NullOf[cd.DimensionStateStruct]())}); err != nil {
		t.Errorf("Set CurrentState null: %v", err)
	}
	bad := cd.RangePercent100thsStruct{Min: 9000, Max: 1000}
	if err := typed.Set(context.Background(), cd.Patch{LimitRange: &bad, TargetState: new(spec.ValueOf(st))}); err == nil {
		t.Error("a LimitRange with Min above Max was set")
	}
	res := uint16(5)
	if err := typed.Set(context.Background(), cd.Patch{Resolution: &res}); !errors.Is(err, specserver.ErrNotHeld) {
		t.Errorf("Set of Resolution: %v, want ErrNotHeld", err)
	}
	if err := typed.HandleStep(func(context.Context, cd.StepRequest) (struct{}, error) { return struct{}{}, nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), cd.CmdStep, cd.StepRequest{NumberOfSteps: 1}); err != nil {
		t.Errorf("Step through the host handler: %v", err)
	}
	if err := typed.OnWrite(func(context.Context, cd.State, datatype.AttributeID) error { return nil }); err != nil {
		t.Errorf("OnWrite: %v", err)
	}
	if err := srv.EmitEvent(context.Background(), 0, nil); !errors.Is(err, specserver.ErrNotEmitted) {
		t.Errorf("EmitEvent: %v, want ErrNotEmitted", err)
	}
}

// eventLog records the ids of the events emitted.
type eventLog struct{ events []datatype.EventID }

func (l *eventLog) MatterEmitEvent(_ context.Context, _ datatype.EndpointNumber, _ datatype.ClusterID, event datatype.EventID, _ any, _ contract.EventPriority) {
	l.events = append(l.events, event)
}

func (l *eventLog) ids() []datatype.EventID { return l.events }
