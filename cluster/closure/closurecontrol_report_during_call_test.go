// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package closure_test

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/contract"

	"thingfabric.dev/go-fabric/cluster/closure"
	closuredef "thingfabric.dev/go-fabric/cluster/spec/closurecontrol"
	"thingfabric.dev/go-fabric/datatype"
)

// reportingMover reports through report while its MoveTo, Latch, Stop or
// Calibrate runs: inline, as a fast or Instantaneous drive does before it
// returns, or from another goroutine the call waits for, as a bridged
// drive's event loop does while its RPC is in flight.
type reportingMover struct {
	report func()
	async  bool
	moves  int // MoveTo calls
}

func (m *reportingMover) during() {
	if m.report == nil {
		return
	}
	if !m.async {
		m.report()
		return
	}
	done := make(chan struct{})
	go func() { m.report(); close(done) }()
	<-done
}

func (m *reportingMover) MoveTo(context.Context, closuredef.TargetPositionEnum) error {
	m.moves++
	m.during()
	return nil
}

func (m *reportingMover) Stop(context.Context) error {
	m.during()
	return nil
}

func (m *reportingMover) Calibrate(context.Context) error {
	m.during()
	return nil
}

func (m *reportingMover) LatchControlModes() closuredef.LatchControlModesBitmap {
	return closuredef.LatchControlModesRemoteLatching | closuredef.LatchControlModesRemoteUnlatching
}

func (m *reportingMover) Latch(context.Context, bool) error {
	m.during()
	return nil
}

// TestClosureControlReportDuringTheCallIsKept: a report the drive makes
// while MoveTo, Calibrate or Stop is with the mover — inline or from another
// goroutine — is not overwritten by the command's outcome written after
// the mover returned. A MainState the drive reported stays (Stopped after
// a fast motion or calibration, Error); a target the drive reported
// reaching is not outstanding. Without a report MainState becomes Moving
// or Calibrating, as before; Stop keeps a report as they do
// (R2-C2-fsm-1550). The command still answers SUCCESS (review II,
// R2-P1-clu-01).
func TestClosureControlReportDuringTheCallIsKept(t *testing.T) {
	t.Parallel()
	for _, async := range []bool{false, true} {
		name := "inline"
		if async {
			name = "another goroutine"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			newServer := func(t *testing.T, features closuredef.Feature) (*closure.ControlServer, *reportingMover) {
				t.Helper()
				m := &reportingMover{async: async}
				srv, err := closure.NewControl(closure.ControlConfig{Features: closuredef.FeaturePositioning | features, Mover: m})
				if err != nil {
					t.Fatal(err)
				}
				srv.SetMainState(context.Background(), closuredef.MainStateStopped)
				return srv, m
			}
			mainState := func(t *testing.T, srv *closure.ControlServer) closuredef.MainStateEnum {
				t.Helper()
				v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), closuredef.AttrMainState)
				return closuredef.MainStateEnum(v.(uint8))
			}
			target := func(t *testing.T, srv *closure.ControlServer) *closuredef.OverallTargetStateStruct {
				t.Helper()
				v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), closuredef.AttrOverallTargetState)
				return v.(*closuredef.OverallTargetStateStruct)
			}
			invoke := func(t *testing.T, srv *closure.ControlServer, cmd datatype.CommandID, fields any) {
				t.Helper()
				if _, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), cmd, fields); err != nil {
					t.Fatalf("command 0x%02X: %v, want SUCCESS", cmd, err)
				}
			}
			fullyOpen := closuredef.TargetPositionMoveToFullyOpen
			opened := closuredef.CurrentPositionFullyOpened

			t.Run("MoveTo: arrival and Stopped", func(t *testing.T) {
				t.Parallel()
				srv, m := newServer(t, 0)
				m.report = func() {
					srv.SetCurrentPosition(context.Background(), &opened)
					srv.SetMainState(context.Background(), closuredef.MainStateStopped)
				}
				invoke(t, srv, closuredef.CmdMoveTo, closuredef.MoveToRequest{Position: &fullyOpen})
				if got := mainState(t, srv); got != closuredef.MainStateStopped {
					t.Errorf("MainState %d, want Stopped (0) as the drive reported", got)
				}
				if got := target(t, srv).Position; got == nil || !got.Null {
					t.Errorf("OverallTargetState.Position %v, want null: the drive reported arriving", got)
				}
			})
			t.Run("MoveTo: Error", func(t *testing.T) {
				t.Parallel()
				srv, m := newServer(t, 0)
				m.report = func() { srv.SetMainState(context.Background(), closuredef.MainStateError) }
				invoke(t, srv, closuredef.CmdMoveTo, closuredef.MoveToRequest{Position: &fullyOpen})
				if got := mainState(t, srv); got != closuredef.MainStateError {
					t.Errorf("MainState %d, want Error (3) as the drive reported", got)
				}
			})
			// Every host writer of MainState is a report (R2-P6-fsm-1580):
			// ReportError and SetEngaged as SetMainState.
			for _, rc := range []struct {
				name     string
				cmd      datatype.CommandID
				features closuredef.Feature
				report   func(*closure.ControlServer)
				want     closuredef.MainStateEnum
			}{
				{"MoveTo: ReportError", closuredef.CmdMoveTo, 0, func(s *closure.ControlServer) {
					s.ReportError(context.Background(), []closuredef.ClosureErrorEnum{closuredef.ClosureErrorBlockedBySensor})
				}, closuredef.MainStateError},
				{"MoveTo: SetEngaged(false)", closuredef.CmdMoveTo, closuredef.FeatureManuallyOperable, func(s *closure.ControlServer) {
					s.SetEngaged(context.Background(), false)
				}, closuredef.MainStateDisengaged},
				{"Calibrate: ReportError", closuredef.CmdCalibrate, closuredef.FeatureCalibration, func(s *closure.ControlServer) {
					s.ReportError(context.Background(), []closuredef.ClosureErrorEnum{closuredef.ClosureErrorBlockedBySensor})
				}, closuredef.MainStateError},
				{"Calibrate: SetEngaged(false)", closuredef.CmdCalibrate, closuredef.FeatureCalibration | closuredef.FeatureManuallyOperable, func(s *closure.ControlServer) {
					s.SetEngaged(context.Background(), false)
				}, closuredef.MainStateDisengaged},
			} {
				t.Run(rc.name, func(t *testing.T) {
					t.Parallel()
					srv, m := newServer(t, rc.features)
					m.report = func() { rc.report(srv) }
					var fields any
					if rc.cmd == closuredef.CmdMoveTo {
						fields = closuredef.MoveToRequest{Position: &fullyOpen}
					}
					invoke(t, srv, rc.cmd, fields)
					if got := mainState(t, srv); got != rc.want {
						t.Errorf("MainState %d, want %d as the drive reported", got, rc.want)
					}
				})
			}
			t.Run("MoveTo: a position on the way keeps Moving and the target", func(t *testing.T) {
				t.Parallel()
				srv, m := newServer(t, 0)
				partly := closuredef.CurrentPositionPartiallyOpened
				m.report = func() { srv.SetCurrentPosition(context.Background(), &partly) }
				invoke(t, srv, closuredef.CmdMoveTo, closuredef.MoveToRequest{Position: &fullyOpen})
				if got := mainState(t, srv); got != closuredef.MainStateMoving {
					t.Errorf("MainState %d, want Moving (1)", got)
				}
				if got := target(t, srv).Position; got == nil || got.Null || got.Value != closuredef.TargetPositionMoveToFullyOpen {
					t.Errorf("OverallTargetState.Position %v, want FullyOpen outstanding", got)
				}
			})
			t.Run("MoveTo Latch: the latch reported", func(t *testing.T) {
				t.Parallel()
				srv, m := newServer(t, closuredef.FeatureMotionLatching)
				latched := true
				m.report = func() { srv.SetCurrentLatch(context.Background(), &latched) }
				invoke(t, srv, closuredef.CmdMoveTo, closuredef.MoveToRequest{Latch: &latched})
				if got := target(t, srv).Latch; got == nil || !got.Null {
					t.Errorf("OverallTargetState.Latch %v, want null: the drive reported latched", got)
				}
			})
			t.Run("MoveTo: no report", func(t *testing.T) {
				t.Parallel()
				srv, _ := newServer(t, 0)
				invoke(t, srv, closuredef.CmdMoveTo, closuredef.MoveToRequest{Position: &fullyOpen})
				if got := mainState(t, srv); got != closuredef.MainStateMoving {
					t.Errorf("MainState %d, want Moving (1)", got)
				}
				if got := target(t, srv).Position; got == nil || got.Null || got.Value != closuredef.TargetPositionMoveToFullyOpen {
					t.Errorf("OverallTargetState.Position %v, want FullyOpen", got)
				}
			})
			t.Run("Calibrate: Stopped", func(t *testing.T) {
				t.Parallel()
				srv, m := newServer(t, closuredef.FeatureCalibration)
				m.report = func() {
					srv.SetMainState(context.Background(), closuredef.MainStateCalibrating)
					srv.SetMainState(context.Background(), closuredef.MainStateStopped)
				}
				invoke(t, srv, closuredef.CmdCalibrate, nil)
				if got := mainState(t, srv); got != closuredef.MainStateStopped {
					t.Errorf("MainState %d, want Stopped (0) as the drive reported", got)
				}
				// Not stuck in Calibrating: a MoveTo is accepted.
				m.report = nil
				invoke(t, srv, closuredef.CmdMoveTo, closuredef.MoveToRequest{Position: &fullyOpen})
			})
			// Stop keeps the report too (R2-C2-fsm-1550): a drive that
			// reports Error while it handles the Stop reads Error, not
			// Stopped.
			t.Run("Stop: Error", func(t *testing.T) {
				t.Parallel()
				srv, m := newServer(t, 0)
				srv.SetMainState(context.Background(), closuredef.MainStateMoving)
				m.report = func() { srv.SetMainState(context.Background(), closuredef.MainStateError) }
				invoke(t, srv, closuredef.CmdStop, nil)
				if got := mainState(t, srv); got != closuredef.MainStateError {
					t.Errorf("MainState %d, want Error (3) as the drive reported", got)
				}
			})
			t.Run("Stop: no report", func(t *testing.T) {
				t.Parallel()
				srv, _ := newServer(t, 0)
				srv.SetMainState(context.Background(), closuredef.MainStateMoving)
				invoke(t, srv, closuredef.CmdStop, nil)
				if got := mainState(t, srv); got != closuredef.MainStateStopped {
					t.Errorf("MainState %d, want Stopped (0)", got)
				}
			})
			t.Run("Calibrate: no report", func(t *testing.T) {
				t.Parallel()
				srv, _ := newServer(t, closuredef.FeatureCalibration)
				invoke(t, srv, closuredef.CmdCalibrate, nil)
				if got := mainState(t, srv); got != closuredef.MainStateCalibrating {
					t.Errorf("MainState %d, want Calibrating (4)", got)
				}
			})
		})
	}
}
