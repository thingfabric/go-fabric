// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2023-2026 Project CHIP Authors, Apache-2.0.

package closure_test

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/specbase"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/closure"
	"thingfabric.dev/go-fabric/cluster/spec"
	closuredef "thingfabric.dev/go-fabric/cluster/spec/closurecontrol"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
)

// The MotionLatching, Instantaneous, Speed and Calibration rules, by
// meaning a port of connectedhomeip
// src/app/clusters/closure-control-server/tests/TestClosureControlCluster.cpp
// at 043d5633. The server is ahead of matter.js, whose
// ClosureControlServer.ts:17 is the empty subclass
// (notes/parity/by_design.md BD-chip-ClosureControl-RulesInServer).

// fullMover is a Mover with every capability interface; calls records
// what the server forwarded, in order.
type fullMover struct {
	modes closuredef.LatchControlModesBitmap
	calls []string
	err   error
}

var (
	_ closuredef.Latcher    = (*fullMover)(nil)
	_ closuredef.SpeedMover = (*fullMover)(nil)
	_ closuredef.Calibrator = (*fullMover)(nil)
)

func (m *fullMover) record(call string) error {
	if m.err != nil {
		return m.err
	}
	m.calls = append(m.calls, call)
	return nil
}

func (m *fullMover) MoveTo(_ context.Context, p closuredef.TargetPositionEnum) error {
	return m.record("move" + string(rune('0'+p)))
}
func (m *fullMover) Stop(context.Context) error { return m.record("stop") }
func (m *fullMover) LatchControlModes() closuredef.LatchControlModesBitmap {
	return m.modes
}

func (m *fullMover) Latch(_ context.Context, latch bool) error {
	if latch {
		return m.record("latch")
	}
	return m.record("unlatch")
}

func (m *fullMover) SetSpeed(_ context.Context, sp closuredef.ThreeLevelAutoEnum) error {
	return m.record("speed" + string(rune('0'+sp)))
}
func (m *fullMover) Calibrate(context.Context) error { return m.record("calibrate") }

const (
	fPS = closuredef.FeaturePositioning
	fLT = closuredef.FeatureMotionLatching
	fIS = closuredef.FeatureInstantaneous
	fSP = closuredef.FeatureSpeed
	fCL = closuredef.FeatureCalibration
)

const bothLatchModes = closuredef.LatchControlModesRemoteLatching | closuredef.LatchControlModesRemoteUnlatching

func newFeatured(t *testing.T, fm closuredef.Feature, m *fullMover) *closure.ControlServer {
	t.Helper()
	s, err := closure.NewControl(closure.ControlConfig{Version: versiontest.Profile(), Features: fm, Mover: m})
	if err != nil {
		t.Fatalf("NewControl(0x%X): %v", fm, err)
	}
	return ready(s)
}

func invokeStatus(t *testing.T, s *closure.ControlServer, cmd datatype.CommandID, fields any) contract.Status {
	t.Helper()
	_, err := s.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), cmd, fields)
	if err == nil {
		return contract.StatusSuccess
	}
	if sce, ok := errors.AsType[im.StatusCodeError](err); ok {
		return sce.MatterStatusCode()
	}
	return contract.StatusFailure
}

func moveTo(pos *closuredef.TargetPositionEnum, latch *bool, speed *closuredef.ThreeLevelAutoEnum) closuredef.MoveToRequest {
	return closuredef.MoveToRequest{Position: pos, Latch: latch, Speed: speed}
}

// TestClosureControlCapabilityRefusalNamesTheInterface: a declared LT, SP
// or CL on a mover without the interface is ErrFeatures naming it; Speed
// with Instantaneous is the definition's conformance refusal (chip's
// constructor dies on it, ClosureControlCluster.cpp:53-58).
func TestClosureControlCapabilityRefusalNamesTheInterface(t *testing.T) {
	t.Parallel()
	for fm, iface := range map[closuredef.Feature]string{
		fPS | fLT: "closurecontrol.Latcher",
		fPS | fSP: "closurecontrol.SpeedMover",
		fPS | fCL: "closurecontrol.Calibrator",
	} {
		_, err := closure.NewControl(closure.ControlConfig{Version: versiontest.Profile(), Features: fm, Mover: &recordingHandlers{}})
		if !errors.Is(err, closure.ErrFeatures) || !strings.Contains(err.Error(), iface) {
			t.Errorf("FeatureMap 0x%X on a plain Mover: %v, want ErrFeatures naming %s", fm, err, iface)
		}
	}
	if _, err := closure.NewControl(closure.ControlConfig{Version: versiontest.Profile(), Features: fPS | fSP | fIS, Mover: &fullMover{}}); err == nil {
		t.Error("Speed with Instantaneous accepted, want the conformance refusal")
	}
	s, err := closure.NewControl(closure.ControlConfig{Version: versiontest.Profile(), Features: fPS | fLT | fSP | fCL, Mover: &fullMover{}})
	if err != nil || s.FeatureMap() != uint32(fPS|fLT|fSP|fCL) {
		t.Fatalf("PS|LT|SP|CL on a full mover: %v, FeatureMap %v", err, s)
	}
}

// TestClosureControlFeatureLists ports TestCalibrationFeatureMapAndAcceptedCommands,
// TestInstantaneousFeatureMapAndAcceptedCommands and
// TestConformanceMotionLatchingExposesLatchControlModes (without
// GroupedMoveTo, which the matter.js snapshot does not carry).
func TestClosureControlFeatureLists(t *testing.T) {
	t.Parallel()
	cl := newFeatured(t, fPS|fCL, &fullMover{})
	if got := cl.MatterDescribe().AcceptedCommands; !slices.Equal(got, []datatype.CommandID{0x00, 0x01, 0x02}) {
		t.Errorf("PS|CL accepted = %v, want Stop, MoveTo, Calibrate", got)
	}
	is := newFeatured(t, fPS|fIS, &fullMover{})
	if got := is.MatterDescribe().AcceptedCommands; !slices.Equal(got, []datatype.CommandID{0x01}) {
		t.Errorf("PS|IS accepted = %v, want MoveTo alone", got)
	}
	if slices.Contains(is.MatterDescribe().Events, closuredef.EventMovementCompleted) {
		t.Error("PS|IS lists MovementCompleted")
	}
	lt := newFeatured(t, fPS|fLT, &fullMover{modes: closuredef.LatchControlModesRemoteLatching})
	if !slices.Contains(lt.MatterDescribe().Attributes, closuredef.AttrLatchControlModes) {
		t.Error("PS|LT does not list LatchControlModes")
	}
	if v, ok := lt.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), closuredef.AttrLatchControlModes); !ok || v != uint8(1) {
		t.Errorf("LatchControlModes = %v, %v; want 1 (the Latcher's, fixed)", v, ok)
	}
	if _, ok := cl.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), closuredef.AttrLatchControlModes); ok {
		t.Error("LatchControlModes answered without MotionLatching")
	}
}

// TestClosureControlHandleCalibrateChip ports TestHandleCalibrate and
// TestHandleCalibrateDelegateFailure (TestClosureControlCluster.cpp:495-519,
// :521-529; HandleCalibrate, ClosureControlCluster.cpp:647-670).
func TestClosureControlHandleCalibrateChip(t *testing.T) {
	t.Parallel()
	if got := invokeStatus(t, newFeatured(t, fPS, &fullMover{}), closuredef.CmdCalibrate, nil); got != contract.StatusUnsupportedCommand {
		t.Errorf("Calibrate without CL = %v, want UNSUPPORTED_COMMAND", got)
	}
	m := &fullMover{}
	s := newFeatured(t, fPS|fCL, m)
	s.SetMainState(context.Background(), closuredef.MainStateMoving)
	if got := invokeStatus(t, s, closuredef.CmdCalibrate, nil); got != contract.StatusInvalidInState {
		t.Errorf("Calibrate while Moving = %v, want INVALID_IN_STATE", got)
	}
	s.SetMainState(context.Background(), closuredef.MainStateStopped)
	if got := invokeStatus(t, s, closuredef.CmdCalibrate, nil); got != contract.StatusSuccess {
		t.Errorf("Calibrate while Stopped = %v", got)
	}
	if st, _ := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), closuredef.AttrMainState); st != uint8(closuredef.MainStateCalibrating) {
		t.Errorf("MainState after Calibrate = %v, want Calibrating", st)
	}
	// Already Calibrating: SUCCESS without another call (chip
	// ClosureControlCluster.cpp:655).
	if got := invokeStatus(t, s, closuredef.CmdCalibrate, nil); got != contract.StatusSuccess || !slices.Equal(m.calls, []string{"calibrate"}) {
		t.Errorf("Calibrate while Calibrating = %v, calls %v; want SUCCESS and one call", got, m.calls)
	}
	// SetupRequired is a starting state too (chip
	// ClosureControlCluster.cpp:660).
	sr := &fullMover{}
	s2, _ := closure.NewControl(closure.ControlConfig{Version: versiontest.Profile(), Features: fPS | fCL, Mover: sr})
	if got := invokeStatus(t, s2, closuredef.CmdCalibrate, nil); got != contract.StatusSuccess {
		t.Errorf("Calibrate in SetupRequired = %v", got)
	}
	failing := &fullMover{err: errors.New("busy")}
	s3 := newFeatured(t, fPS|fCL, failing)
	if got := invokeStatus(t, s3, closuredef.CmdCalibrate, nil); got == contract.StatusSuccess {
		t.Error("a failing Calibrator answered SUCCESS")
	}
	if st, _ := s3.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), closuredef.AttrMainState); st != uint8(closuredef.MainStateStopped) {
		t.Errorf("MainState after a refused Calibrate = %v, want Stopped", st)
	}
	// Stop ends a calibration (chip ClosureControlCluster.cpp:546).
	s.SetMainState(context.Background(), closuredef.MainStateCalibrating)
	if got := invokeStatus(t, s, closuredef.CmdStop, nil); got != contract.StatusSuccess {
		t.Errorf("Stop while Calibrating = %v", got)
	}
}

// TestClosureControlInstantaneousStopChip ports
// TestHandleStopFeatureAndDelegateFailure's first half (chip
// ClosureControlCluster.cpp:540).
func TestClosureControlInstantaneousStopChip(t *testing.T) {
	t.Parallel()
	m := &fullMover{}
	s := newFeatured(t, fPS|fIS, m)
	s.SetMainState(context.Background(), closuredef.MainStateMoving)
	if got := invokeStatus(t, s, closuredef.CmdStop, nil); got != contract.StatusUnsupportedCommand || len(m.calls) != 0 {
		t.Errorf("Stop with IS = %v, calls %v; want UNSUPPORTED_COMMAND and no call", got, m.calls)
	}
}

// TestClosureControlMoveToAllFeaturesChip ports TestHandleMoveToAllFeatures:
// Position, Latch false and Speed High on a latched closure are accepted,
// all three land in OverallTargetState, MainState is Moving; the mover
// hears unlatch, speed, motion in that order.
func TestClosureControlMoveToAllFeaturesChip(t *testing.T) {
	t.Parallel()
	m := &fullMover{modes: bothLatchModes}
	s := newFeatured(t, fPS|fLT|fSP, m)
	partial := closuredef.CurrentPositionPartiallyOpened
	s.SetCurrentPosition(context.Background(), &partial)
	s.SetCurrentLatch(context.Background(), ptr(true))
	s.SetCurrentSpeed(context.Background(), closuredef.ThreeLevelAutoLow)
	req := moveTo(ptr(closuredef.TargetPositionMoveToFullyOpen), ptr(false), ptr(closuredef.ThreeLevelAutoHigh))
	if got := invokeStatus(t, s, closuredef.CmdMoveTo, req); got != contract.StatusSuccess {
		t.Fatalf("MoveTo = %v", got)
	}
	if want := []string{"unlatch", "speed3", "move1"}; !slices.Equal(m.calls, want) {
		t.Errorf("mover calls = %v, want %v", m.calls, want)
	}
	tgt := readOverallTarget(t, s)
	if tgt.Position == nil || *tgt.Position != closuredef.TargetPositionMoveToFullyOpen ||
		!tgt.HasLatch || tgt.Latch == nil || *tgt.Latch || tgt.Speed == nil || *tgt.Speed != closuredef.ThreeLevelAutoHigh {
		t.Errorf("OverallTargetState = %+v", tgt)
	}
	if st, _ := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), closuredef.AttrMainState); st != uint8(closuredef.MainStateMoving) {
		t.Errorf("MainState = %v, want Moving", st)
	}
	cur := readOverallCurrent(t, s)
	if !cur.HasLatch || cur.Latch == nil || !*cur.Latch || cur.Speed == nil || *cur.Speed != closuredef.ThreeLevelAutoLow {
		t.Errorf("OverallCurrentState = %+v", cur)
	}
	// A latch after the motion: latch last.
	m.calls = nil
	s.SetCurrentLatch(context.Background(), ptr(false))
	if got := invokeStatus(t, s, closuredef.CmdMoveTo, moveTo(ptr(closuredef.TargetPositionMoveToFullyClosed), ptr(true), nil)); got != contract.StatusSuccess {
		t.Fatalf("MoveTo close+latch = %v", got)
	}
	if want := []string{"move0", "latch"}; !slices.Equal(m.calls, want) {
		t.Errorf("mover calls = %v, want %v", m.calls, want)
	}
}

// TestClosureControlMoveToLatchedNeedsUnlatchChip ports
// TestHandleMoveToLatchedPositionChangeRequiresUnlatch (chip
// TestClosureControlCluster.cpp:614-628); the rule is
// ClosureControlCluster.cpp:612-625.
func TestClosureControlMoveToLatchedNeedsUnlatchChip(t *testing.T) {
	t.Parallel()
	m := &fullMover{modes: bothLatchModes}
	s := newFeatured(t, fPS|fLT, m)
	s.SetCurrentLatch(context.Background(), ptr(true))
	open := ptr(closuredef.TargetPositionMoveToFullyOpen)
	for _, c := range []struct {
		latch *bool
		want  contract.Status
	}{{nil, contract.StatusInvalidInState}, {ptr(true), contract.StatusInvalidInState}, {ptr(false), contract.StatusSuccess}} {
		if got := invokeStatus(t, s, closuredef.CmdMoveTo, moveTo(open, c.latch, nil)); got != c.want {
			t.Errorf("MoveTo FullyOpen latch %v on a latched closure = %v, want %v", c.latch, got, c.want)
		}
	}
}

// TestClosureControlMoveToRemoteLatchingChip ports
// TestHandleMoveToRemoteLatchingConformanceChecks (chip
// TestClosureControlCluster.cpp:630-649): a Latch the LatchControlModes do not
// allow remotely is INVALID_IN_STATE
// (ClosureControlCluster.cpp:584-595) and reaches no mover.
func TestClosureControlMoveToRemoteLatchingChip(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		modes closuredef.LatchControlModesBitmap
		latch bool
		want  contract.Status
	}{
		{closuredef.LatchControlModesRemoteLatching, false, contract.StatusInvalidInState},
		{closuredef.LatchControlModesRemoteLatching, true, contract.StatusSuccess},
		{closuredef.LatchControlModesRemoteUnlatching, true, contract.StatusInvalidInState},
		{closuredef.LatchControlModesRemoteUnlatching, false, contract.StatusSuccess},
		{0, true, contract.StatusInvalidInState},
		{0, false, contract.StatusInvalidInState},
	} {
		m := &fullMover{modes: c.modes}
		s := newFeatured(t, fPS|fLT, m)
		got := invokeStatus(t, s, closuredef.CmdMoveTo, moveTo(nil, ptr(c.latch), nil))
		if got != c.want || (got != contract.StatusSuccess && len(m.calls) != 0) {
			t.Errorf("modes %d latch %t = %v, calls %v; want %v", c.modes, c.latch, got, m.calls, c.want)
		}
	}
}

// TestClosureControlMoveToConstraintChip ports
// TestHandleMoveToConstraintValidation (chip
// TestClosureControlCluster.cpp:659-673) and the rule that a field of an
// unadvertised feature is ignored (chip
// ClosureControlCluster.cpp:584, :597).
func TestClosureControlMoveToConstraintChip(t *testing.T) {
	t.Parallel()
	m := &fullMover{}
	s := newFeatured(t, fPS|fLT|fSP, m)
	if got := invokeStatus(t, s, closuredef.CmdMoveTo, moveTo(ptr(closuredef.TargetPositionEnum(9)), nil, nil)); got != contract.StatusConstraintError {
		t.Errorf("unknown Position = %v, want CONSTRAINT_ERROR", got)
	}
	if got := invokeStatus(t, s, closuredef.CmdMoveTo, moveTo(nil, nil, ptr(closuredef.ThreeLevelAutoEnum(4)))); got != contract.StatusConstraintError {
		t.Errorf("unknown Speed = %v, want CONSTRAINT_ERROR", got)
	}
	// Speed alone: accepted, recorded, Moving (chip
	// ClosureControlCluster.cpp:597-602, :627-635).
	if got := invokeStatus(t, s, closuredef.CmdMoveTo, moveTo(nil, nil, ptr(closuredef.ThreeLevelAutoMedium))); got != contract.StatusSuccess || !slices.Equal(m.calls, []string{"speed2"}) {
		t.Errorf("Speed alone = %v, calls %v", got, m.calls)
	}
	// Latch and Speed without their features: ignored; the request falls
	// back to OverallTargetState.Position, null here, so nothing moves.
	plain := &fullMover{}
	ps := newFeatured(t, fPS, plain)
	if got := invokeStatus(t, ps, closuredef.CmdMoveTo, moveTo(nil, ptr(true), ptr(closuredef.ThreeLevelAutoHigh))); got != contract.StatusSuccess || len(plain.calls) != 0 {
		t.Errorf("unserved Latch/Speed = %v, calls %v; want SUCCESS and nothing forwarded", got, plain.calls)
	}
	if tgt := readOverallTarget(t, ps); tgt.HasLatch || tgt.Speed != nil {
		t.Errorf("PS-only OverallTargetState carries Latch/Speed: %+v", tgt)
	}
}

// TestClosureControlSecureStateWithLatchChip ports
// TestSetOverallCurrentStateSecureStateValidation's rule as a derivation:
// with MotionLatching SecureState is true only FullyClosed and latched (chip
// ClosureControlCluster.cpp:369-391), unknown with an unknown latch.
func TestClosureControlSecureStateWithLatchChip(t *testing.T) {
	t.Parallel()
	s := newFeatured(t, fPS|fLT, &fullMover{modes: bothLatchModes})
	closed := closuredef.CurrentPositionFullyClosed
	s.SetCurrentPosition(context.Background(), &closed)
	if cur := readOverallCurrent(t, s); cur.SecureState != nil {
		t.Errorf("SecureState with an unknown latch = %v, want null", *cur.SecureState)
	}
	s.SetCurrentLatch(context.Background(), ptr(false))
	if cur := readOverallCurrent(t, s); cur.SecureState == nil || *cur.SecureState {
		t.Errorf("SecureState closed, unlatched = %v, want false", cur.SecureState)
	}
	s.SetCurrentLatch(context.Background(), ptr(true))
	if cur := readOverallCurrent(t, s); cur.SecureState == nil || !*cur.SecureState {
		t.Errorf("SecureState closed, latched = %v, want true", cur.SecureState)
	}
}

// TestClosureControlSetAttributesLatchSpeedChip ports
// TestSetOverallCurrentStateFeatureValidation (chip
// TestClosureControlCluster.cpp:453-476): the drive's report carries Latch and
// Speed only with their features (ClosureControlCluster.cpp:347-365); a reached latch clears OverallTargetState's
// Latch.
func TestClosureControlSetAttributesLatchSpeedChip(t *testing.T) {
	t.Parallel()
	ps := newFeatured(t, fPS, &fullMover{})
	for _, st := range []closuredef.OverallCurrentStateStruct{
		{Latch: &spec.Nullable[bool]{Value: true}},
		{Speed: ptr(closuredef.ThreeLevelAutoLow)},
	} {
		if err := ps.SetAttributes(context.Background(), specbase.Values{closuredef.AttrOverallCurrentState: st}); !errors.Is(err, specserver.ErrInvalidValue) {
			t.Errorf("PS-only report %+v: %v, want ErrInvalidValue", st, err)
		}
	}
	m := &fullMover{modes: bothLatchModes}
	s := newFeatured(t, fPS|fLT|fSP, m)
	if got := invokeStatus(t, s, closuredef.CmdMoveTo, moveTo(nil, ptr(true), nil)); got != contract.StatusSuccess {
		t.Fatalf("MoveTo latch = %v", got)
	}
	err := s.SetAttributes(context.Background(), specbase.Values{closuredef.AttrOverallCurrentState: closuredef.OverallCurrentStateStruct{
		Position: &spec.Nullable[closuredef.CurrentPositionEnum]{Value: closuredef.CurrentPositionFullyClosed},
		Latch:    &spec.Nullable[bool]{Value: true},
		Speed:    ptr(closuredef.ThreeLevelAutoHigh),
	}})
	if err != nil {
		t.Fatal(err)
	}
	cur, tgt := readOverallCurrent(t, s), readOverallTarget(t, s)
	if cur.Latch == nil || !*cur.Latch || cur.Speed == nil || *cur.Speed != closuredef.ThreeLevelAutoHigh || cur.SecureState == nil || !*cur.SecureState {
		t.Errorf("OverallCurrentState = %+v", cur)
	}
	if tgt.Latch != nil {
		t.Errorf("OverallTargetState.Latch = %v after the latch was reached, want null", *tgt.Latch)
	}
	// SetCurrentLatch and SetCurrentSpeed change nothing without their
	// features.
	ps.SetCurrentLatch(context.Background(), ptr(true))
	ps.SetCurrentSpeed(context.Background(), closuredef.ThreeLevelAutoHigh)
	if cur := readOverallCurrent(t, ps); cur.Latch != nil || cur.Speed != nil {
		t.Errorf("PS-only current state = %+v", cur)
	}
}

// TestClosureControlStateReadsByValue: the state structs read as values —
// a fresh struct per read, equal in content while the state is, and not
// aliasing the server's state. The bridge decides what a command changed by
// comparing two readings by value (bridge attributeReading), so a command
// that moves only the target leaves OverallCurrentState unchanged:
// connectedhomeip's TC-CLCTRL-5.1 step 4e reads the latch still True after
// a MoveTo with Latch false and a Stop (TC_CLCTRL_5_1.py:435-442).
func TestClosureControlStateReadsByValue(t *testing.T) {
	t.Parallel()
	s := newFeatured(t, fPS|fLT|fSP, &fullMover{modes: bothLatchModes})
	s.SetCurrentLatch(context.Background(), ptr(false))
	latch := true
	beforeCmd, _ := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), closuredef.AttrOverallCurrentState)
	if _, err := s.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), closuredef.CmdMoveTo, moveTo(nil, &latch, nil)); err != nil {
		t.Fatal(err)
	}
	if afterCmd, _ := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), closuredef.AttrOverallCurrentState); !reflect.DeepEqual(beforeCmd, afterCmd) {
		t.Errorf("a MoveTo of the latch alone moved OverallCurrentState: %+v / %+v", beforeCmd, afterCmd)
	}
	before, _ := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), closuredef.AttrOverallCurrentState)
	s.SetCurrentLatch(context.Background(), ptr(true))
	if after, _ := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), closuredef.AttrOverallCurrentState); reflect.DeepEqual(before, after) {
		t.Error("a changed OverallCurrentState reads as before")
	}
	// An equal state set again — fresh pointers from the drive — reads as
	// the state before.
	again, _ := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), closuredef.AttrOverallCurrentState)
	s.SetCurrentLatch(context.Background(), ptr(true))
	s.SetCurrentSpeed(context.Background(), closuredef.ThreeLevelAutoAuto)
	if now, _ := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), closuredef.AttrOverallCurrentState); !reflect.DeepEqual(again, now) {
		t.Errorf("an equal state reads differently: %+v / %+v", again, now)
	}
	// A read does not alias the state: writing through it changes nothing.
	read := readOverallCurrent(t, s)
	*read.Latch = false
	if cur := readOverallCurrent(t, s); cur.Latch == nil || !*cur.Latch {
		t.Errorf("a write through a read value reached the state: %+v", cur)
	}
	tgt, _ := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), closuredef.AttrOverallTargetState)
	tgtState, ok := tgt.(*closuredef.OverallTargetStateStruct)
	if !ok || tgtState.Speed == nil {
		t.Fatalf("OverallTargetState = %#v", tgt)
	}
	*tgtState.Speed = closuredef.ThreeLevelAutoHigh
	if again, _ := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), closuredef.AttrOverallTargetState); *again.(*closuredef.OverallTargetStateStruct).Speed == closuredef.ThreeLevelAutoHigh {
		t.Error("a write through a read OverallTargetState reached the state")
	}
}
