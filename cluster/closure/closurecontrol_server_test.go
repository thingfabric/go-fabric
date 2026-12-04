// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package closure_test

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/cluster/closure"
	closuredef "thingfabric.dev/go-fabric/cluster/spec/closurecontrol"
	"thingfabric.dev/go-fabric/cluster/specserver"
	clusterwire "thingfabric.dev/go-fabric/cluster/wire"
	"thingfabric.dev/go-fabric/im"
)

// recordingHandlers captures what the server forwarded to the device.
type recordingHandlers struct {
	moved   []clusterwire.ClosureTargetPosition
	stopped int
	moveErr error
	stopErr error
}

func (h *recordingHandlers) config() closure.Config { return closure.Config{Mover: h} }

// MoveTo implements [closure.Mover].
func (h *recordingHandlers) MoveTo(_ context.Context, target closuredef.TargetPositionEnum) error {
	if h.moveErr != nil {
		return h.moveErr
	}
	h.moved = append(h.moved, clusterwire.ClosureTargetPosition(target))
	return nil
}

// Stop implements [closure.Mover].
func (h *recordingHandlers) Stop(context.Context) error {
	if h.stopErr != nil {
		return h.stopErr
	}
	h.stopped++
	return nil
}

// readOverallCurrent reads attribute 0x0003 as its struct.
func readOverallCurrent(t *testing.T, s *closure.ControlServer) *clusterwire.ClosureOverallCurrentState {
	t.Helper()
	v, ok := s.MatterRead(clusterwire.ClosureControlAttrOverallCurrentState)
	if !ok {
		t.Fatal("OverallCurrentState is not served")
	}
	st, ok := v.(*clusterwire.ClosureOverallCurrentState)
	if !ok {
		t.Fatalf("OverallCurrentState = %T, want *ClosureOverallCurrentState", v)
	}
	return st
}

// readOverallTarget reads attribute 0x0004 as its struct.
func readOverallTarget(t *testing.T, s *closure.ControlServer) *clusterwire.ClosureOverallTargetState {
	t.Helper()
	v, ok := s.MatterRead(clusterwire.ClosureControlAttrOverallTargetState)
	if !ok {
		t.Fatal("OverallTargetState is not served")
	}
	st, ok := v.(*clusterwire.ClosureOverallTargetState)
	if !ok {
		t.Fatalf("OverallTargetState = %T, want *ClosureOverallTargetState", v)
	}
	return st
}

// TestClosureControlReportsNullPositionBeforeTheDriveHasSpoken pins that
// an unobserved drive reads as null rather than as a position.
//
// FullyClosed is the zero value of CurrentPositionEnum, so a struct built
// without care reports a closed door for a drive that has said nothing —
// a reading, not a placeholder, and the controller cannot tell them apart.
func TestClosureControlReportsNullPositionBeforeTheDriveHasSpoken(t *testing.T) {
	t.Parallel()
	s := closure.NewControlServer(closure.Config{})

	if got := readOverallCurrent(t, s); got.Position != nil {
		t.Errorf("Position = %v before any observation, want null", *got.Position)
	}
	if got := readOverallTarget(t, s); got.Position != nil {
		t.Errorf("target Position = %v before any command, want null", *got.Position)
	}
	v, ok := s.MatterRead(clusterwire.ClosureControlAttrMainState)
	if !ok {
		t.Fatal("MainState is not served")
	}
	if v != uint8(clusterwire.ClosureMainStateSetupRequired) {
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
		target clusterwire.ClosureTargetPosition
	}{
		{"fully closed", clusterwire.ClosureTargetPositionMoveToFullyClosed},
		{"fully open", clusterwire.ClosureTargetPositionMoveToFullyOpen},
		{"ventilation", clusterwire.ClosureTargetPositionMoveToVentilationPosition},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := &recordingHandlers{}
			s := ready(closure.NewControlServer(h.config()))

			_, err := s.MatterInvoke(context.Background(), clusterwire.ClosureControlCmdMoveTo,
				closuredef.MoveToRequest{Position: (*closuredef.TargetPositionEnum)(new(tc.target))})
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
	s := ready(closure.NewControlServer(h.config()))

	_, err := s.MatterInvoke(context.Background(), clusterwire.ClosureControlCmdMoveTo,
		closuredef.MoveToRequest{Position: (*closuredef.TargetPositionEnum)(new(clusterwire.ClosureTargetPositionMoveToPedestrianPosition))})
	if err == nil {
		t.Fatal("MoveTo to an unadvertised position must be refused")
	}
	var statusErr im.StatusCodeError
	if !errors.As(err, &statusErr) || statusErr.MatterStatusCode() != im.StatusConstraintError {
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
	s := ready(closure.NewControlServer(h.config()))

	_, err := s.MatterInvoke(context.Background(), clusterwire.ClosureControlCmdMoveTo,
		closuredef.MoveToRequest{Position: (*closuredef.TargetPositionEnum)(new(clusterwire.ClosureTargetPositionMoveToFullyOpen))})
	if specserver.StatusOf(err) != im.StatusFailure {
		t.Fatalf("MoveTo the device refused: status %v (%v), want %v", specserver.StatusOf(err), err, im.StatusFailure)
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
	s := ready(closure.NewControlServer(h.config()))

	_, err := s.MatterInvoke(context.Background(), clusterwire.ClosureControlCmdMoveTo,
		closuredef.MoveToRequest{})
	if specserver.StatusOf(err) != im.StatusInvalidCommand {
		t.Fatalf("MoveTo carrying no supported field: status %v (%v), want %v", specserver.StatusOf(err), err, im.StatusInvalidCommand)
	}
	if len(h.moved) != 0 {
		t.Errorf("a refused MoveTo must not reach the device, handler saw %v", h.moved)
	}
}

// TestClosureControlStopKeepsTheTarget pins that a stop changes MainState
// only and keeps OverallTargetState, as connectedhomeip's HandleStop does
// (ClosureControlCluster.cpp:531-551 at 6170af84; W3-club1-05); a
// position on the way keeps it too, the target's own position clears it.
func TestClosureControlStopKeepsTheTarget(t *testing.T) {
	t.Parallel()
	h := &recordingHandlers{}
	s := ready(closure.NewControlServer(h.config()))

	if _, err := s.MatterInvoke(context.Background(), clusterwire.ClosureControlCmdMoveTo,
		closuredef.MoveToRequest{Position: (*closuredef.TargetPositionEnum)(new(clusterwire.ClosureTargetPositionMoveToFullyOpen))}); err != nil {
		t.Fatalf("MoveTo: %v", err)
	}
	if got := readOverallTarget(t, s); got.Position == nil {
		t.Fatal("setup: the move did not record a target")
	}

	if _, err := s.MatterInvoke(context.Background(), clusterwire.ClosureControlCmdStop,
		nil); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if h.stopped != 1 {
		t.Errorf("handler saw %d stops, want 1", h.stopped)
	}
	if got := readOverallTarget(t, s); got.Position == nil || *got.Position != clusterwire.ClosureTargetPositionMoveToFullyOpen {
		t.Errorf("OverallTargetState.Position = %v after Stop, want MoveToFullyOpen kept", got.Position)
	}
	partial, opened := clusterwire.ClosureCurrentPositionPartiallyOpened, clusterwire.ClosureCurrentPositionFullyOpened
	s.SetCurrentPosition(&partial)
	if got := readOverallTarget(t, s); got.Position == nil {
		t.Error("PartiallyOpened on the way cleared the target")
	}
	s.SetCurrentPosition(&opened)
	if got := readOverallTarget(t, s); got.Position != nil {
		t.Errorf("OverallTargetState.Position = %v after arriving FullyOpened, want null", *got.Position)
	}
}

// TestClosureControlCalibrateIsUnsupported pins that a command belonging
// to an unadvertised feature reports UnsupportedCommand rather than
// succeeding silently.
func TestClosureControlCalibrateIsUnsupported(t *testing.T) {
	t.Parallel()
	s := closure.NewControlServer(closure.Config{})

	_, err := s.MatterInvoke(context.Background(), clusterwire.ClosureControlCmdCalibrate,
		nil)
	if err == nil {
		t.Fatal("Calibrate must be refused without the Calibration feature")
	}
	var statusErr im.StatusCodeError
	if !errors.As(err, &statusErr) || statusErr.MatterStatusCode() != im.StatusUnsupportedCommand {
		t.Errorf("err = %v, want an UnsupportedCommand status", err)
	}
}

// TestClosureControlSecureStateTracksFullyClosed pins the SecureState
// derivation: the closure secures the opening only when fully closed.
func TestClosureControlSecureStateTracksFullyClosed(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		pos        *clusterwire.ClosureCurrentPosition
		wantSecure *bool
	}{
		{"fully closed secures", new(clusterwire.ClosureCurrentPositionFullyClosed), new(true)},
		{"fully open does not", new(clusterwire.ClosureCurrentPositionFullyOpened), new(false)},
		{"ventilation does not", new(clusterwire.ClosureCurrentPositionOpenedForVentilation), new(false)},
		{"unknown position is null", nil, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := closure.NewControlServer(closure.Config{})
			s.SetCurrentPosition(tc.pos)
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
// A null Position means the drive's position is unknown — the spec says so
// directly (matter.js closure-control.resource.ts:429-439: "If the closure
// doesn't know accurately its current state the value null shall be used").
// Whether the drive is MOVING is a separate attribute with a separate source:
// the model's own motion signal, delivered through SetMainState.
//
// This used to assert that a null position implied Moving, which made a stuck
// or unreferenced door report as perpetually in motion to Apple and Google
// Home, with nothing able to correct it.
func TestClosureControlUnknownPositionIsNotMotion(t *testing.T) {
	t.Parallel()
	s := closure.NewControlServer(closure.Config{})

	s.SetCurrentPosition(new(clusterwire.ClosureCurrentPositionFullyClosed))
	s.SetMainState(clusterwire.ClosureMainStateStopped)
	s.SetCurrentPosition(nil)

	if got := readOverallCurrent(t, s).Position; got != nil {
		t.Errorf("Position = %v with an unknown position, want null", *got)
	}
	if v, _ := s.MatterRead(clusterwire.ClosureControlAttrMainState); v != uint8(clusterwire.ClosureMainStateStopped) {
		t.Errorf("MainState = %v, want the state the model last reported (Stopped) — position must not overwrite it", v)
	}

	// And the model's answer is what moves it.
	s.SetMainState(clusterwire.ClosureMainStateMoving)
	if v, _ := s.MatterRead(clusterwire.ClosureControlAttrMainState); v != uint8(clusterwire.ClosureMainStateMoving) {
		t.Errorf("MainState = %v after the model reported motion, want Moving", v)
	}
}

// TestClosureControlErrorListHonoursTheSpecConstraint pins the
// "max 10[all]" constraint on CurrentErrorList: a longer list is
// truncated rather than sent, since a controller reading a
// constraint-violating list may reject the whole report.
func TestClosureControlErrorListHonoursTheSpecConstraint(t *testing.T) {
	t.Parallel()
	s := closure.NewControlServer(closure.Config{})

	long := make(clusterwire.ClosureErrorList, 0, 15)
	for range 15 {
		long = append(long, clusterwire.ClosureErrorPhysicallyBlocked)
	}
	s.SetErrorList(long)

	v, ok := s.MatterRead(clusterwire.ClosureControlAttrCurrentErrorList)
	if !ok {
		t.Fatal("CurrentErrorList is not served")
	}
	list, ok := v.(clusterwire.ClosureErrorList)
	if !ok {
		t.Fatalf("CurrentErrorList = %T, want ClosureErrorList — a bare []uint8 would be "+
			"encoded as an octet string by the attribute writer", v)
	}
	if len(list) != clusterwire.ClosureErrorListMax {
		t.Errorf("len = %d, want %d (matter.js constraint \"max 10[all]\")", len(list), clusterwire.ClosureErrorListMax)
	}
}

// TestClosureControlErrorListReadIsACopy pins that a caller cannot mutate
// cluster state through a value it read.
func TestClosureControlErrorListReadIsACopy(t *testing.T) {
	t.Parallel()
	s := closure.NewControlServer(closure.Config{})
	s.SetErrorList(clusterwire.ClosureErrorList{clusterwire.ClosureErrorPhysicallyBlocked})

	v, _ := s.MatterRead(clusterwire.ClosureControlAttrCurrentErrorList)
	list, _ := v.(clusterwire.ClosureErrorList)
	list[0] = clusterwire.ClosureErrorInternalInterference

	v2, _ := s.MatterRead(clusterwire.ClosureControlAttrCurrentErrorList)
	again, _ := v2.(clusterwire.ClosureErrorList)
	if again[0] != clusterwire.ClosureErrorPhysicallyBlocked {
		t.Error("mutating a read value changed cluster state")
	}
}

// TestClosureControlNoAttributeIsWritable pins that every attribute
// carries access "R V": state travels through the commands.
func TestClosureControlNoAttributeIsWritable(t *testing.T) {
	t.Parallel()
	s := closure.NewControlServer(closure.Config{})
	for _, id := range s.MatterAttributes() {
		err := s.MatterWrite(context.Background(), id, uint8(0))
		if err == nil {
			t.Errorf("attribute 0x%04X accepted a write; every ClosureControl attribute is R V", id)
			continue
		}
		// UNSUPPORTED_WRITE, not FAILURE: TC-ACE-2.2's write-access
		// checker accepts nothing else for a read-only attribute.
		if sce, ok := errors.AsType[im.StatusCodeError](err); !ok || sce.MatterStatusCode() != im.StatusUnsupportedWrite {
			t.Errorf("attribute 0x%04X write refused with %v, want UNSUPPORTED_WRITE", id, err)
		}
	}
}

// TestClosureControlMoveToAcceptsTheBridgeTagMap pins the shape a real
// controller's MoveTo arrives in. The bridge has no typed decoder for
// ClosureControl, so its generic salvage path (bridge/fields_reader.go
// decodeGenericTagMap) hands the server a map keyed by context tag with
// unsigned integers surfaced as uint64. A server that only accepts the
// typed struct answers every MoveTo from chip-tool or Apple Home with
// Failure while its own struct-driven tests stay green.
func TestClosureControlMoveToAcceptsTheBridgeTagMap(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		fields map[uint8]any
		want   clusterwire.ClosureTargetPosition
	}{
		{
			"position only",
			map[uint8]any{0: uint64(clusterwire.ClosureTargetPositionMoveToFullyOpen)},
			clusterwire.ClosureTargetPositionMoveToFullyOpen,
		},
		{
			"position with explicit null latch",
			map[uint8]any{0: uint64(clusterwire.ClosureTargetPositionMoveToVentilationPosition), 1: nil},
			clusterwire.ClosureTargetPositionMoveToVentilationPosition,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := &recordingHandlers{}
			s := ready(closure.NewControlServer(h.config()))

			_, err := s.MatterInvoke(context.Background(), clusterwire.ClosureControlCmdMoveTo, tc.fields)
			if err != nil {
				t.Fatalf("MoveTo(map[uint8]any): %v", err)
			}
			if len(h.moved) != 1 || h.moved[0] != tc.want {
				t.Fatalf("handler saw %v, want [%v]", h.moved, tc.want)
			}
		})
	}
}

// TestClosureControlMoveToTagMapWithoutAnyFieldIsMalformed pins that an
// empty tag map (what the generic decoder returns for an empty command
// structure) is refused the same way the TLV decoder refuses it: the
// "O.a+" conformance makes at least one field mandatory.
func TestClosureControlMoveToTagMapWithoutAnyFieldIsMalformed(t *testing.T) {
	t.Parallel()
	h := &recordingHandlers{}
	s := ready(closure.NewControlServer(h.config()))

	var empty map[uint8]any
	_, err := s.MatterInvoke(context.Background(), clusterwire.ClosureControlCmdMoveTo, empty)
	if !errors.Is(err, clusterwire.ErrClosureControlMalformed) {
		t.Fatalf("MoveTo(empty map) error = %v, want ErrClosureControlMalformed", err)
	}
	if len(h.moved) != 0 {
		t.Fatalf("handler moved %v for an empty request", h.moved)
	}
}
