// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2025-2026 Project CHIP Authors, Apache-2.0.

package closure_test

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/internal/wrapseam"

	"thingfabric.dev/go-fabric/cluster/closure"
	"thingfabric.dev/go-fabric/cluster/spec"
	closuredef "thingfabric.dev/go-fabric/cluster/spec/closurecontrol"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/im"
)

// recordingHandlers captures what the server forwarded to the device.
type recordingHandlers struct {
	moved   []closuredef.TargetPositionEnum
	stopped int
	moveErr error
	stopErr error
}

func (h *recordingHandlers) config() closure.ControlConfig {
	return closure.ControlConfig{Version: versiontest.Profile(), Mover: h}
}

// MoveTo implements [closuredef.Mover].
func (h *recordingHandlers) MoveTo(_ context.Context, target closuredef.TargetPositionEnum) error {
	if h.moveErr != nil {
		return h.moveErr
	}
	h.moved = append(h.moved, target)
	return nil
}

// Stop implements [closuredef.Mover].
func (h *recordingHandlers) Stop(context.Context) error {
	if h.stopErr != nil {
		return h.stopErr
	}
	h.stopped++
	return nil
}

// currentView is OverallCurrentState read back with each nullable field
// as a pointer: nil for null. HasLatch is whether the Latch field is
// present at all (MotionLatching, conformance LT).
type currentView struct {
	Position    *closuredef.CurrentPositionEnum
	SecureState *bool
	Latch       *bool
	HasLatch    bool
	Speed       *closuredef.ThreeLevelAutoEnum
}

// targetView is OverallTargetState read back like [currentView].
type targetView struct {
	Position *closuredef.TargetPositionEnum
	Latch    *bool
	HasLatch bool
	Speed    *closuredef.ThreeLevelAutoEnum
}

// valueOf is a present nullable field's value, nil for null; the pointer
// reaches into the read struct, so a write through it tests aliasing.
func valueOf[T any](n *spec.Nullable[T]) *T {
	if n == nil || n.Null {
		return nil
	}
	return &n.Value
}

// readOverallCurrent reads attribute 0x0003 as its generated struct and
// returns it as a [currentView]. Position is always present (the server
// always serves Positioning) and SecureState is mandatory.
func readOverallCurrent(t *testing.T, s *closure.ControlServer) currentView {
	t.Helper()
	v, ok := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), closuredef.AttrOverallCurrentState)
	if !ok {
		t.Fatal("OverallCurrentState is not served")
	}
	st, ok := v.(*closuredef.OverallCurrentStateStruct)
	if !ok {
		t.Fatalf("OverallCurrentState = %T, want *closurecontrol.OverallCurrentStateStruct", v)
	}
	if st.Position == nil {
		t.Fatal("OverallCurrentState carries no Position")
	}
	return currentView{
		Position: valueOf(st.Position), SecureState: valueOf(&st.SecureState),
		Latch: valueOf(st.Latch), HasLatch: st.Latch != nil, Speed: st.Speed,
	}
}

// readOverallTarget reads attribute 0x0004 as its generated struct and
// returns it as a [targetView].
func readOverallTarget(t *testing.T, s *closure.ControlServer) targetView {
	t.Helper()
	v, ok := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), closuredef.AttrOverallTargetState)
	if !ok {
		t.Fatal("OverallTargetState is not served")
	}
	st, ok := v.(*closuredef.OverallTargetStateStruct)
	if !ok {
		t.Fatalf("OverallTargetState = %T, want *closurecontrol.OverallTargetStateStruct", v)
	}
	if st.Position == nil {
		t.Fatal("OverallTargetState carries no Position")
	}
	return targetView{
		Position: valueOf(st.Position), Latch: valueOf(st.Latch), HasLatch: st.Latch != nil, Speed: st.Speed,
	}
}

// TestClosureControlReportsNullPositionBeforeTheDriveHasSpoken pins that
// an unobserved drive reads as null rather than as a position.
//
// FullyClosed is the zero value of CurrentPositionEnum, so a struct built
// without care reports a closed door for a drive that has said nothing —
// a reading, not a placeholder, and the controller cannot tell them apart.
func TestClosureControlReportsNullPositionBeforeTheDriveHasSpoken(t *testing.T) {
	t.Parallel()
	s := mustServer(closure.NewControl(closure.ControlConfig{Version: versiontest.Profile()}))

	if got := readOverallCurrent(t, s); got.Position != nil {
		t.Errorf("Position = %v before any observation, want null", *got.Position)
	}
	if got := readOverallTarget(t, s); got.Position != nil {
		t.Errorf("target Position = %v before any command, want null", *got.Position)
	}
	v, ok := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), closuredef.AttrMainState)
	if !ok {
		t.Fatal("MainState is not served")
	}
	if v != uint8(closuredef.MainStateSetupRequired) {
		t.Errorf("MainState = %v before any observation, want SetupRequired — "+
			"Stopped is a claim about a drive nothing has heard from", v)
	}
}

// TestClosureControlMoveToForwardsAndRecordsTheTarget pins the write path
// for each position the advertised feature set carries.
func TestClosureControlMoveToForwardsAndRecordsTheTarget(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		target closuredef.TargetPositionEnum
	}{
		{"fully closed", closuredef.TargetPositionMoveToFullyClosed},
		{"fully open", closuredef.TargetPositionMoveToFullyOpen},
		{"ventilation", closuredef.TargetPositionMoveToVentilationPosition},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := &recordingHandlers{}
			s := ready(mustServer(closure.NewControl(h.config())))

			_, err := invokeWire(context.Background(), s, closuredef.CmdMoveTo,
				closuredef.MoveToRequest{Position: new(tc.target)})
			if err != nil {
				t.Fatalf("MoveTo: %v", err)
			}
			if len(h.moved) != 1 || h.moved[0] != tc.target {
				t.Fatalf("handler saw %v, want [%v]", h.moved, tc.target)
			}
			got := readOverallTarget(t, s)
			if got.Position == nil || *got.Position != tc.target {
				t.Fatalf("OverallTargetState.Position = %v, want %v", got.Position, tc.target)
			}
		})
	}
}

// TestClosureControlMoveToRejectsAPositionOutsideTheFeatureSet pins that a
// target whose feature is not advertised is refused with ConstraintError.
//
// MoveToPedestrianPosition is conformance PD. Accepting it on a server
// that never advertised Pedestrian would move the drive somewhere the
// controller was never told the device could go.
func TestClosureControlMoveToRejectsAPositionOutsideTheFeatureSet(t *testing.T) {
	t.Parallel()
	h := &recordingHandlers{}
	s := ready(mustServer(closure.NewControl(h.config())))

	_, err := invokeWire(context.Background(), s, closuredef.CmdMoveTo,
		closuredef.MoveToRequest{Position: new(closuredef.TargetPositionMoveToPedestrianPosition)})
	if err == nil {
		t.Fatal("MoveTo to an unadvertised position must be refused")
	}
	var statusErr im.StatusCodeError
	if !errors.As(err, &statusErr) || statusErr.MatterStatusCode() != contract.StatusConstraintError {
		t.Errorf("err = %v, want a ConstraintError status", err)
	}
	if len(h.moved) != 0 {
		t.Errorf("a refused MoveTo must not reach the device, handler saw %v", h.moved)
	}
}

// TestClosureControlMoveToKeepsTheTargetUnchangedWhenTheDeviceRefuses pins
// that a failed write leaves no target behind.
//
// Recording a target the device never accepted leaves the controller
// reading a move that is not happening, with nothing to correct it.
func TestClosureControlMoveToKeepsTheTargetUnchangedWhenTheDeviceRefuses(t *testing.T) {
	t.Parallel()
	h := &recordingHandlers{moveErr: errors.New("ccu unreachable")}
	s := ready(mustServer(closure.NewControl(h.config())))

	_, err := invokeWire(context.Background(), s, closuredef.CmdMoveTo,
		closuredef.MoveToRequest{Position: new(closuredef.TargetPositionMoveToFullyOpen)})
	if specserver.StatusOf(err) != contract.StatusFailure {
		t.Fatalf("MoveTo the device refused: status %v (%v), want %v", specserver.StatusOf(err), err, contract.StatusFailure)
	}
	if got := readOverallTarget(t, s); got.Position != nil {
		t.Errorf("OverallTargetState.Position = %v after a refused move, want null", *got.Position)
	}
}

// TestClosureControlMoveToWithoutAPositionIsRefused pins the "O.a+"
// conformance: at least one field must be present, and Latch and Speed
// belong to features this server does not advertise.
func TestClosureControlMoveToWithoutAPositionIsRefused(t *testing.T) {
	t.Parallel()
	h := &recordingHandlers{}
	s := ready(mustServer(closure.NewControl(h.config())))

	_, err := invokeWire(context.Background(), s, closuredef.CmdMoveTo,
		closuredef.MoveToRequest{})
	if specserver.StatusOf(err) != contract.StatusInvalidCommand {
		t.Fatalf("MoveTo carrying no supported field: status %v (%v), want %v", specserver.StatusOf(err), err, contract.StatusInvalidCommand)
	}
	if len(h.moved) != 0 {
		t.Errorf("a refused MoveTo must not reach the device, handler saw %v", h.moved)
	}
}

// TestClosureControlStopKeepsTheTarget pins that a stop changes MainState
// only and keeps OverallTargetState, as connectedhomeip's HandleStop does
// (ClosureControlCluster.cpp:536-556 at 043d5633); a position on the way
// keeps it too, the target's own position clears it.
func TestClosureControlStopKeepsTheTarget(t *testing.T) {
	t.Parallel()
	h := &recordingHandlers{}
	s := ready(mustServer(closure.NewControl(h.config())))

	if _, err := invokeWire(context.Background(), s, closuredef.CmdMoveTo,
		closuredef.MoveToRequest{Position: new(closuredef.TargetPositionMoveToFullyOpen)}); err != nil {
		t.Fatalf("MoveTo: %v", err)
	}
	if got := readOverallTarget(t, s); got.Position == nil {
		t.Fatal("setup: the move did not record a target")
	}

	if _, err := s.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), closuredef.CmdStop,
		nil); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if h.stopped != 1 {
		t.Errorf("handler saw %d stops, want 1", h.stopped)
	}
	if got := readOverallTarget(t, s); got.Position == nil || *got.Position != closuredef.TargetPositionMoveToFullyOpen {
		t.Errorf("OverallTargetState.Position = %v after Stop, want MoveToFullyOpen kept", got.Position)
	}
	partial, opened := closuredef.CurrentPositionPartiallyOpened, closuredef.CurrentPositionFullyOpened
	s.SetCurrentPosition(context.Background(), &partial)
	if got := readOverallTarget(t, s); got.Position == nil {
		t.Error("PartiallyOpened on the way cleared the target")
	}
	s.SetCurrentPosition(context.Background(), &opened)
	if got := readOverallTarget(t, s); got.Position != nil {
		t.Errorf("OverallTargetState.Position = %v after arriving FullyOpened, want null", *got.Position)
	}
}

// TestClosureControlCalibrateIsUnsupported pins that a command belonging
// to an unadvertised feature reports UnsupportedCommand rather than
// succeeding silently.
func TestClosureControlCalibrateIsUnsupported(t *testing.T) {
	t.Parallel()
	s := mustServer(closure.NewControl(closure.ControlConfig{Version: versiontest.Profile()}))

	_, err := s.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), closuredef.CmdCalibrate,
		nil)
	if err == nil {
		t.Fatal("Calibrate must be refused without the Calibration feature")
	}
	var statusErr im.StatusCodeError
	if !errors.As(err, &statusErr) || statusErr.MatterStatusCode() != contract.StatusUnsupportedCommand {
		t.Errorf("err = %v, want an UnsupportedCommand status", err)
	}
}

// TestClosureControlSecureStateTracksFullyClosed pins the SecureState
// derivation: the closure secures the opening only when fully closed.
func TestClosureControlSecureStateTracksFullyClosed(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		pos        *closuredef.CurrentPositionEnum
		wantSecure *bool
	}{
		{"fully closed secures", new(closuredef.CurrentPositionFullyClosed), new(true)},
		{"fully open does not", new(closuredef.CurrentPositionFullyOpened), new(false)},
		{"ventilation does not", new(closuredef.CurrentPositionOpenedForVentilation), new(false)},
		{"unknown position is null", nil, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := mustServer(closure.NewControl(closure.ControlConfig{Version: versiontest.Profile()}))
			s.SetCurrentPosition(context.Background(), tc.pos)
			got := readOverallCurrent(t, s).SecureState
			switch {
			case tc.wantSecure == nil && got != nil:
				t.Fatalf("SecureState = %v, want null", *got)
			case tc.wantSecure != nil && got == nil:
				t.Fatalf("SecureState = null, want %v", *tc.wantSecure)
			case tc.wantSecure != nil && *got != *tc.wantSecure:
				t.Fatalf("SecureState = %v, want %v", *got, *tc.wantSecure)
			}
		})
	}
}

// TestClosureControlUnknownPositionIsNotMotion pins the two apart.
//
// A null Position means the drive's position is unknown (matter.js
// closure-control.resource.ts:429-439).
// Whether the drive is MOVING is a separate attribute with a separate source:
// the model's own motion signal, delivered through SetMainState.
//
// A server that derived Moving from a null position would report a stuck
// or unreferenced door as perpetually in motion.
func TestClosureControlUnknownPositionIsNotMotion(t *testing.T) {
	t.Parallel()
	s := mustServer(closure.NewControl(closure.ControlConfig{Version: versiontest.Profile()}))

	s.SetCurrentPosition(context.Background(), new(closuredef.CurrentPositionFullyClosed))
	s.SetMainState(context.Background(), closuredef.MainStateStopped)
	s.SetCurrentPosition(context.Background(), nil)

	if got := readOverallCurrent(t, s).Position; got != nil {
		t.Errorf("Position = %v with an unknown position, want null", *got)
	}
	if v, _ := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), closuredef.AttrMainState); v != uint8(closuredef.MainStateStopped) {
		t.Errorf("MainState = %v, want the state the model last reported (Stopped) — position must not overwrite it", v)
	}

	// And the model's answer is what moves it.
	s.SetMainState(context.Background(), closuredef.MainStateMoving)
	if v, _ := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), closuredef.AttrMainState); v != uint8(closuredef.MainStateMoving) {
		t.Errorf("MainState = %v after the model reported motion, want Moving", v)
	}
}

// TestClosureControlErrorListHonoursTheSpecConstraint pins the
// "max 10[all]" constraint on CurrentErrorList: a longer list is refused
// (not cut down in silence) and the list served stays within the
// constraint, since a controller reading a constraint-violating list may
// reject the whole report.
func TestClosureControlErrorListHonoursTheSpecConstraint(t *testing.T) {
	t.Parallel()
	s := mustServer(closure.NewControl(closure.ControlConfig{Version: versiontest.Profile()}))

	long := make([]closuredef.ClosureErrorEnum, 0, 15)
	for range 15 {
		long = append(long, closuredef.ClosureErrorPhysicallyBlocked)
	}
	if err := s.SetErrorList(context.Background(), long); !errors.Is(err, specserver.ErrInvalidValue) {
		t.Fatalf("SetErrorList of 15: %v, want ErrInvalidValue", err)
	}
	if err := s.SetErrorList(context.Background(), long[:10]); err != nil {
		t.Fatal(err)
	}

	v, ok := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), closuredef.AttrCurrentErrorList)
	if !ok {
		t.Fatal("CurrentErrorList is not served")
	}
	list, ok := v.([]closuredef.ClosureErrorEnum)
	if !ok {
		t.Fatalf("CurrentErrorList = %T, want ClosureErrorList — a bare []uint8 would be "+
			"encoded as an octet string by the attribute writer", v)
	}
	// The bound of the definition's CurrentErrorList constraint.
	errorListMax := int(closuredef.Definition(versiontest.Profile()).Attribute(closuredef.AttrCurrentErrorList).Constraint.Max.Int)
	if len(list) != errorListMax {
		t.Errorf("len = %d, want %d (matter.js constraint \"max 10[all]\")", len(list), errorListMax)
	}
}

// TestClosureControlErrorListReadIsACopy pins that a caller cannot mutate
// cluster state through a value it read.
func TestClosureControlErrorListReadIsACopy(t *testing.T) {
	t.Parallel()
	s := mustServer(closure.NewControl(closure.ControlConfig{Version: versiontest.Profile()}))
	s.SetErrorList(context.Background(), []closuredef.ClosureErrorEnum{closuredef.ClosureErrorPhysicallyBlocked})

	v, _ := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), closuredef.AttrCurrentErrorList)
	list, _ := v.([]closuredef.ClosureErrorEnum)
	list[0] = closuredef.ClosureErrorInternalInterference

	v2, _ := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), closuredef.AttrCurrentErrorList)
	again, _ := v2.([]closuredef.ClosureErrorEnum)
	if again[0] != closuredef.ClosureErrorPhysicallyBlocked {
		t.Error("mutating a read value changed cluster state")
	}
}

// TestClosureControlNoAttributeIsWritable pins that every attribute
// carries access "R V": state travels through the commands.
func TestClosureControlNoAttributeIsWritable(t *testing.T) {
	t.Parallel()
	s := mustServer(closure.NewControl(closure.ControlConfig{Version: versiontest.Profile()}))
	for _, id := range s.MatterDescribe().Attributes {
		_, err := s.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), id, uint8(0))
		if err == nil {
			t.Errorf("attribute 0x%04X accepted a write; every ClosureControl attribute is R V", id)
			continue
		}
		// UNSUPPORTED_WRITE, not FAILURE: connectedhomeip's TC-ACE-2.2
		// takes only UnsupportedWrite or UnsupportedAccess for a write to
		// a read-only attribute (`Status.UnsupportedWrite`,
		// TC_AccessChecker.py:460).
		if sce, ok := errors.AsType[im.StatusCodeError](err); !ok || sce.MatterStatusCode() != contract.StatusUnsupportedWrite {
			t.Errorf("attribute 0x%04X write refused with %v, want UNSUPPORTED_WRITE", id, err)
		}
	}
}

// TestClosureControlMoveToAcceptsTheBridgeTagMap pins the path a real
// controller's MoveTo takes: the bridge decodes the payload through the
// generated definition and hands the server the generated request
// ([invokeWire]); a server refusing it would answer every controller's
// MoveTo with Failure while its own struct-driven tests stay green.
func TestClosureControlMoveToAcceptsTheBridgeTagMap(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		fields map[uint8]any
		want   closuredef.TargetPositionEnum
	}{
		{
			"position only",
			map[uint8]any{0: uint64(closuredef.TargetPositionMoveToFullyOpen)},
			closuredef.TargetPositionMoveToFullyOpen,
		},
		{
			"position with latch false",
			map[uint8]any{0: uint64(closuredef.TargetPositionMoveToVentilationPosition), 1: false},
			closuredef.TargetPositionMoveToVentilationPosition,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := &recordingHandlers{}
			s := ready(mustServer(closure.NewControl(h.config())))

			_, err := invokeWire(context.Background(), s, closuredef.CmdMoveTo, tc.fields)
			if err != nil {
				t.Fatalf("MoveTo(map[uint8]any): %v", err)
			}
			if len(h.moved) != 1 || h.moved[0] != tc.want {
				t.Fatalf("handler saw %v, want [%v]", h.moved, tc.want)
			}
		})
	}
}

// TestClosureControlMoveToTagMapWithoutAnyFieldIsMalformed pins that a
// MoveTo carrying none of its fields — an empty structure on the wire, an
// empty generated request in process — is INVALID_COMMAND: the "O.a+"
// conformance makes at least one field mandatory.
func TestClosureControlMoveToTagMapWithoutAnyFieldIsMalformed(t *testing.T) {
	t.Parallel()
	h := &recordingHandlers{}
	s := ready(mustServer(closure.NewControl(h.config())))

	for _, fields := range []any{map[uint8]any{}, closuredef.MoveToRequest{}} {
		_, err := invokeWire(context.Background(), s, closuredef.CmdMoveTo, fields)
		var st im.StatusCodeError
		if !errors.As(err, &st) || st.MatterStatusCode() != contract.StatusInvalidCommand {
			t.Fatalf("MoveTo(%T without fields) error = %v, want INVALID_COMMAND", fields, err)
		}
	}
	if len(h.moved) != 0 {
		t.Fatalf("handler moved %v for an empty request", h.moved)
	}
}

// TestClosureControlHostSettersReturnTheirRefusal: an input a
// ClosureControl host setter cannot serve is its error, and changes
// nothing.
func TestClosureControlHostSettersReturnTheirRefusal(t *testing.T) {
	t.Parallel()
	s := mustServer(closure.NewControl(closure.ControlConfig{Version: versiontest.Profile(), Features: fPS})) // Positioning alone: no VT, PD, CL, PT, MO
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	before, _ := s.MatterRead(ctx, closuredef.AttrOverallCurrentState)
	mainBefore, _ := s.MatterRead(ctx, closuredef.AttrMainState)
	beyond := closuredef.CurrentPositionOpenedAtSignature + 1
	latched := true
	for _, c := range []struct {
		name string
		set  func() error
		want error
	}{
		{"SetCurrentPosition outside the enum", func() error { return s.SetCurrentPosition(context.Background(), &beyond) }, specserver.ErrInvalidValue},
		{"SetCurrentLatch without MotionLatching", func() error { return s.SetCurrentLatch(context.Background(), &latched) }, specserver.ErrNotServed},
		{"SetCurrentSpeed without Speed", func() error { return s.SetCurrentSpeed(context.Background(), closuredef.ThreeLevelAutoLow) }, specserver.ErrNotServed},
		{"SetMainState outside the enum", func() error { return s.SetMainState(context.Background(), closuredef.MainStateSetupRequired+1) }, specserver.ErrInvalidValue},
		{"SetMainState Calibrating without CL", func() error { return s.SetMainState(context.Background(), closuredef.MainStateCalibrating) }, specserver.ErrInvalidValue},
		{"SetMainState Protected without PT", func() error { return s.SetMainState(context.Background(), closuredef.MainStateProtected) }, specserver.ErrInvalidValue},
		{"SetMainState Disengaged without MO", func() error { return s.SetMainState(context.Background(), closuredef.MainStateDisengaged) }, specserver.ErrInvalidValue},
		{"SetCurrentPosition OpenedForPedestrian without PD", func() error {
			return s.SetCurrentPosition(context.Background(), ptrTo(closuredef.CurrentPositionOpenedForPedestrian))
		}, specserver.ErrInvalidValue},
		{"SetCurrentPosition OpenedForVentilation without VT", func() error {
			return s.SetCurrentPosition(context.Background(), ptrTo(closuredef.CurrentPositionOpenedForVentilation))
		}, specserver.ErrInvalidValue},
	} {
		if err := c.set(); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", c.name, err, c.want)
		}
	}
	if after, _ := s.MatterRead(ctx, closuredef.AttrOverallCurrentState); !reflect.DeepEqual(after, before) {
		t.Errorf("refused setters moved OverallCurrentState from %+v to %+v", before, after)
	}
	if v, _ := s.MatterRead(ctx, closuredef.AttrMainState); v != mainBefore {
		t.Errorf("a refused SetMainState moved MainState from %v to %v", mainBefore, v)
	}
	// The same reports are taken where the closure serves their feature,
	// and closuredef.Wrap's Set refuses what the setter refuses.
	full := mustServer(closure.NewControl(closure.ControlConfig{Version: versiontest.Profile(), Features: fPS | fCL | closuredef.FeaturePedestrian | closuredef.FeatureVentilation | closuredef.FeatureProtection | closuredef.FeatureManuallyOperable, Mover: &fullMover{}}))
	for _, st := range []closuredef.MainStateEnum{closuredef.MainStateCalibrating, closuredef.MainStateProtected, closuredef.MainStateDisengaged} {
		if err := full.SetMainState(context.Background(), st); err != nil {
			t.Errorf("SetMainState(%d) with its feature: %v", st, err)
		}
	}
	for _, p := range []closuredef.CurrentPositionEnum{closuredef.CurrentPositionOpenedForPedestrian, closuredef.CurrentPositionOpenedForVentilation} {
		if err := full.SetCurrentPosition(context.Background(), &p); err != nil {
			t.Errorf("SetCurrentPosition(%d) with its feature: %v", p, err)
		}
	}
	calibrating := closuredef.MainStateCalibrating
	if err := wrapseam.Wrap[closuredef.Server](s).Set(context.Background(), closuredef.Patch{MainState: &calibrating}); !errors.Is(err, specserver.ErrInvalidValue) {
		t.Errorf("Wrap.Set MainState Calibrating without CL: %v, want ErrInvalidValue", err)
	}
	speedy := mustServer(closure.NewControl(closure.ControlConfig{Version: versiontest.Profile(), Features: closuredef.FeaturePositioning | closuredef.FeatureSpeed, Mover: &fullMover{}}))
	if err := speedy.SetCurrentSpeed(context.Background(), closuredef.ThreeLevelAutoHigh+1); !errors.Is(err, specserver.ErrInvalidValue) {
		t.Errorf("SetCurrentSpeed outside the enum: %v, want ErrInvalidValue", err)
	}
}
