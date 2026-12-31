// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2025-2026 Project CHIP Authors, Apache-2.0.

package closure_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/cluster/closure"
	closuredef "thingfabric.dev/go-fabric/cluster/spec/closurecontrol"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/tlv"
)

type emitted struct {
	endpoint datatype.EndpointNumber
	event    datatype.EventID
	data     any
	priority contract.EventPriority
}

type recordingEmitter struct{ events []emitted }

func (r *recordingEmitter) MatterEmitEvent(_ context.Context, endpoint datatype.EndpointNumber, _ datatype.ClusterID, event datatype.EventID, data any, priority contract.EventPriority) {
	r.events = append(r.events, emitted{endpoint, event, data, priority})
}

func (r *recordingEmitter) ids() []datatype.EventID {
	out := make([]datatype.EventID, 0, len(r.events))
	for _, e := range r.events {
		out = append(out, e.event)
	}
	return out
}

func newEmittingServer(t *testing.T, featureMap closuredef.Feature) (*closure.ControlServer, *recordingEmitter, *recordingHandlers) {
	t.Helper()
	h := &recordingHandlers{}
	cfg := h.config()
	cfg.Features = featureMap
	srv := ready(mustServer(closure.NewControl(cfg)))
	rec := &recordingEmitter{}
	srv.SetMatterEventEmitter(rec)
	srv.SetEndpoint(7)
	return srv, rec, h
}

// The event, command and attribute surface follows the advertised features
// (closure-control.element.ts): OperationalError and SecureStateChanged are
// M, MovementCompleted is !IS, EngageStateChanged MO; Stop is !IS, MoveTo
// M, Calibrate CL.
func TestClosureControlListsFollowTheFeatures(t *testing.T) {
	t.Parallel()
	pv := mustServer(closure.NewControl(closure.ControlConfig{Version: versiontest.Profile()}))
	if got := pv.MatterDescribe().Events; !slices.Equal(got, []datatype.EventID{0x00, 0x01, 0x03}) {
		t.Errorf("PS+VT events = %v", got)
	}
	if got := pv.MatterDescribe().AcceptedCommands; !slices.Equal(got, []datatype.CommandID{0x00, 0x01}) {
		t.Errorf("PS+VT accepted commands = %v", got)
	}
	if got := pv.MatterDescribe().GeneratedCommands; len(got) != 0 {
		t.Errorf("generated commands = %v, want none", got)
	}
	// ManuallyOperable adds EngageStateChanged and nothing else.
	mo := mustServer(closure.NewControl(closure.ControlConfig{Version: versiontest.Profile(), Features: closuredef.FeaturePositioning |
		closuredef.FeatureManuallyOperable}))
	if got := mo.MatterDescribe().Events; !slices.Equal(got, []datatype.EventID{0x00, 0x01, 0x02, 0x03}) {
		t.Errorf("PS+MO events = %v", got)
	}
	if got := mo.MatterDescribe().AcceptedCommands; !slices.Equal(got, []datatype.CommandID{0x00, 0x01}) {
		t.Errorf("PS+MO accepted commands = %v", got)
	}
	// Calibration and MotionLatching need a Mover with the Calibrator and
	// the Latcher interface; without one the server derives a FeatureMap
	// that lacks them and refuses the selection (ADR 0013: the server
	// derives FeatureMap from what it serves).
	for _, fm := range []closuredef.Feature{
		closuredef.FeaturePositioning | closuredef.FeatureCalibration | closuredef.FeatureManuallyOperable,
		closuredef.FeatureMotionLatching | closuredef.FeatureInstantaneous,
	} {
		if _, err := closure.NewControl(closure.ControlConfig{Version: versiontest.Profile(), Features: fm}); !errors.Is(err, closure.ErrFeatures) {
			t.Errorf("FeatureMap 0x%X: New error %v, want ErrFeatures", fm, err)
		}
	}
}

// A motion that ends at its target emits MovementCompleted; the closure
// reaching FullyClosed — SecureState true — and leaving it emits
// SecureStateChanged each time; an error emits OperationalError (critical)
// with the errors.
func TestClosureControlEvents(t *testing.T) {
	t.Parallel()
	srv, rec, _ := newEmittingServer(t, 0)
	closed := closuredef.CurrentPositionFullyClosed
	opened := closuredef.CurrentPositionFullyOpened
	srv.SetCurrentPosition(context.Background(), &closed)
	srv.SetMainState(context.Background(), closuredef.MainStateStopped)
	open := closuredef.TargetPositionMoveToFullyOpen
	if _, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), closuredef.CmdMoveTo, closuredef.MoveToRequest{Position: &open}); err != nil {
		t.Fatal(err)
	}
	srv.SetCurrentPosition(context.Background(), &opened)
	srv.SetMainState(context.Background(), closuredef.MainStateStopped)
	srv.SetCurrentPosition(context.Background(), &opened) // no change, no event
	srv.ReportError(context.Background(), []closuredef.ClosureErrorEnum{closuredef.ClosureErrorEnum(0)})
	if err := srv.ReportError(context.Background(), nil); !errors.Is(err, specserver.ErrInvalidValue) { // an error event carries at least one error
		t.Errorf("ReportError(nil): %v, want ErrInvalidValue", err)
	}
	want := []datatype.EventID{0x03, 0x03, 0x01, 0x00}
	if got := rec.ids(); !slices.Equal(got, want) {
		t.Fatalf("events %v, want SecureStateChanged(true), SecureStateChanged(false), MovementCompleted, OperationalError", got)
	}
	if v := rec.events[0].data.(closuredef.SecureStateChangedEvent); !v.SecureValue {
		t.Errorf("first SecureStateChanged %+v, want true", v)
	}
	if v := rec.events[1].data.(closuredef.SecureStateChangedEvent); v.SecureValue {
		t.Errorf("second SecureStateChanged %+v, want false", v)
	}
	if e := rec.events[3]; e.priority != contract.EventPriorityCritical || e.endpoint != 7 {
		t.Errorf("OperationalError %+v, want critical on endpoint 7", e)
	}
	if raw, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), closuredef.AttrMainState); raw.(uint8) != uint8(closuredef.MainStateError) {
		t.Errorf("MainState after an error = %v, want Error", raw)
	}
	if raw, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), closuredef.AttrCurrentErrorList); len(raw.([]closuredef.ClosureErrorEnum)) != 1 {
		t.Errorf("CurrentErrorList = %v, want the reported error", raw)
	}

	enc := tlv.NewEncoder()
	closure.OperationalErrorEvent{ErrorState: []closuredef.ClosureErrorEnum{1, 3}}.EncodeTLV(enc, tlv.AnonymousTag())
	if b, _ := enc.Bytes(); len(b) == 0 {
		t.Error("OperationalError encodes to nothing")
	}
}

// EngageStateChanged needs ManuallyOperable; a change of the engaged state
// emits it and moves MainState in and out of Disengaged.
func TestClosureControlEngageState(t *testing.T) {
	t.Parallel()
	srv, rec, _ := newEmittingServer(t, closuredef.FeaturePositioning|closuredef.FeatureManuallyOperable)
	srv.SetEngaged(context.Background(), false)
	srv.SetEngaged(context.Background(), false)
	srv.SetEngaged(context.Background(), true)
	if got := rec.ids(); !slices.Equal(got, []datatype.EventID{0x02, 0x02}) {
		t.Fatalf("events %v, want two EngageStateChanged", got)
	}
	if raw, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), closuredef.AttrMainState); raw.(uint8) != uint8(closuredef.MainStateStopped) {
		t.Errorf("MainState after re-engaging = %v, want Stopped", raw)
	}
	plain, prec, _ := newEmittingServer(t, 0)
	plain.SetEngaged(context.Background(), false)
	if len(prec.events) != 0 {
		t.Error("EngageStateChanged without the ManuallyOperable feature")
	}
}

// MoveTo and Stop: no field at all is INVALID_COMMAND (HandleMoveTo,
// ClosureControlCluster.cpp:559-563); as the specification text matter.js
// carries describes them (closure-control.resource.ts), an absent Position
// falls back to OverallTargetState.Position, and Stop changes only a closure
// in motion and always answers SUCCESS.
func TestClosureControlMoveToAndStopRules(t *testing.T) {
	t.Parallel()
	srv, _, h := newEmittingServer(t, 0)
	_, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), closuredef.CmdMoveTo, map[uint8]any{})
	if sce, ok := errors.AsType[im.StatusCodeError](err); !ok || sce.MatterStatusCode() != contract.StatusInvalidCommand {
		t.Errorf("MoveTo with no field: %v, want INVALID_COMMAND", err)
	}
	vent := closuredef.TargetPositionMoveToVentilationPosition
	if _, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), closuredef.CmdMoveTo, closuredef.MoveToRequest{Position: &vent}); err != nil {
		t.Fatal(err)
	}
	latch := true
	if _, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), closuredef.CmdMoveTo, closuredef.MoveToRequest{Latch: &latch}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(h.moved, []closuredef.TargetPositionEnum{vent, vent}) {
		t.Errorf("moves %v, want the ventilation target twice (the second from the OverallTargetState fallback)", h.moved)
	}
	srv.SetMainState(context.Background(), closuredef.MainStateSetupRequired)
	if _, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), closuredef.CmdStop, nil); err != nil || h.stopped != 0 {
		t.Errorf("Stop in SetupRequired: err %v, stopped %d — want SUCCESS and no action", err, h.stopped)
	}
	if raw, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), closuredef.AttrMainState); raw.(uint8) != uint8(closuredef.MainStateSetupRequired) {
		t.Errorf("MainState after Stop in SetupRequired = %v", raw)
	}
}

// The server tells the bridge which attributes a state change moved, so an
// arrival or an error the drive reports between commands reaches
// subscribers (connectedhomeip's TC-CLCTRL-4.1 waits for MainState Stopped
// after a MoveTo, step 7d, TC_CLCTRL_4_1.py:640-645).
func TestClosureControlNotifiesChangedAttributes(t *testing.T) {
	t.Parallel()
	srv, _, _ := newEmittingServer(t, 0)
	var got [][]datatype.AttributeID
	unsub := srv.OnAttributeChange(func(_ context.Context, change contract.Change) {
		ids := change.Attributes
		got = append(got, slices.Clone(ids))
	})
	defer unsub()
	open := closuredef.TargetPositionMoveToFullyOpen
	if _, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), closuredef.CmdMoveTo, closuredef.MoveToRequest{Position: &open}); err != nil {
		t.Fatal(err)
	}
	opened := closuredef.CurrentPositionFullyOpened
	srv.SetCurrentPosition(context.Background(), &opened)
	srv.SetMainState(context.Background(), closuredef.MainStateStopped)
	srv.SetMainState(context.Background(), closuredef.MainStateStopped) // unchanged: no notification
	srv.ReportError(context.Background(), []closuredef.ClosureErrorEnum{closuredef.ClosureErrorEnum(1)})
	want := [][]datatype.AttributeID{
		{closuredef.AttrMainState, closuredef.AttrOverallTargetState},
		{closuredef.AttrOverallCurrentState, closuredef.AttrOverallTargetState},
		{closuredef.AttrMainState},
		{closuredef.AttrMainState, closuredef.AttrCurrentErrorList},
	}
	if len(got) != len(want) {
		t.Fatalf("notifications %v, want %v", got, want)
	}
	for i := range want {
		if !slices.Equal(got[i], want[i]) {
			t.Errorf("notification %d = %v, want %v", i, got[i], want[i])
		}
	}
}

// The event payloads encode as closure-control.element.ts defines them:
// OperationalError {0: list<enum8>}, MovementCompleted {}, EngageStateChanged
// {0: bool}, SecureStateChanged {0: bool}.
func TestClosureControlEventPayloadBytes(t *testing.T) {
	t.Parallel()
	enc := func(e interface {
		EncodeTLV(*tlv.Encoder, tlv.Tag)
	},
	) []byte {
		x := tlv.NewEncoder()
		e.EncodeTLV(x, tlv.AnonymousTag())
		b, err := x.Bytes()
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	for name, tc := range map[string]struct {
		got, want []byte
	}{
		"OperationalError":   {enc(closure.OperationalErrorEvent{ErrorState: []closuredef.ClosureErrorEnum{1, 3}}), []byte{0x15, 0x36, 0x00, 0x04, 0x01, 0x04, 0x03, 0x18, 0x18}},
		"MovementCompleted":  {enc(closuredef.MovementCompletedEvent{}), []byte{0x15, 0x18}},
		"EngageStateChanged": {enc(closuredef.EngageStateChangedEvent{EngageValue: true}), []byte{0x15, 0x29, 0x00, 0x18}},
		"SecureStateChanged": {enc(closuredef.SecureStateChangedEvent{SecureValue: false}), []byte{0x15, 0x28, 0x00, 0x18}},
	} {
		if !slices.Equal(tc.got, tc.want) {
			t.Errorf("%s = % X, want % X", name, tc.got, tc.want)
		}
	}
}

// ReportError refuses more than ten errors (CurrentErrorList "max
// 10[all]") instead of cutting the list down: the refusal is
// ErrInvalidValue, changes nothing and emits nothing; ten are taken.
func TestClosureControlReportErrorRefusesPastTen(t *testing.T) {
	t.Parallel()
	srv, rec, _ := newEmittingServer(t, 0)
	if err := srv.ReportError(context.Background(), make([]closuredef.ClosureErrorEnum, 12)); !errors.Is(err, specserver.ErrInvalidValue) {
		t.Errorf("ReportError of 12: %v, want ErrInvalidValue", err)
	}
	if len(rec.events) != 0 {
		t.Fatalf("a refused ReportError emitted %d events", len(rec.events))
	}
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), closuredef.AttrMainState); v == uint8(closuredef.MainStateError) {
		t.Error("a refused ReportError set MainState Error")
	}
	if err := srv.ReportError(context.Background(), make([]closuredef.ClosureErrorEnum, 10)); err != nil {
		t.Fatal(err)
	}
	if v := rec.events[0].data.(closure.OperationalErrorEvent); len(v.ErrorState) != 10 {
		t.Errorf("event carries %d errors, want 10", len(v.ErrorState))
	}
	pd := closuredef.TargetPositionMoveToPedestrianPosition
	_, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), closuredef.CmdMoveTo, closuredef.MoveToRequest{Position: &pd})
	if sce, ok := errors.AsType[im.StatusCodeError](err); !ok || sce.MatterStatusCode() != contract.StatusConstraintError || err.Error() == "" {
		t.Errorf("MoveTo Pedestrian without PD: %v, want CONSTRAINT_ERROR", err)
	}
	_, err = srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), closuredef.CmdMoveTo, map[uint8]any{})
	if err == nil || err.Error() == "" {
		t.Error("an empty MoveTo carries no message")
	}
	_, err = srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), closuredef.CmdCalibrate, nil)
	if err == nil || err.Error() == "" {
		t.Error("Calibrate without CL carries no message")
	}
}

// orderedEvents notes an event in the order it comes with the changes.
type orderedEvents struct{ trace *[]string }

func (o orderedEvents) MatterEmitEvent(_ context.Context, _ datatype.EndpointNumber, _ datatype.ClusterID, event datatype.EventID, _ any, _ contract.EventPriority) {
	*o.trace = append(*o.trace, fmt.Sprintf("event %d", event))
}

// TestClosureControlEventsFollowTheChange: a state the drive reports is told
// before the event it raises, so a listener of the event that reads the state, or
// one that keeps what the changes stated, finds it there.
func TestClosureControlEventsFollowTheChange(t *testing.T) {
	t.Parallel()
	srv, _, _ := newEmittingServer(t, closuredef.FeaturePositioning|closuredef.FeatureManuallyOperable)
	ctx := t.Context()
	if err := srv.SetMainState(ctx, closuredef.MainStateMoving); err != nil {
		t.Fatal(err)
	}
	var trace []string
	srv.SetMatterEventEmitter(orderedEvents{&trace})
	srv.OnAttributeChange(func(_ context.Context, c contract.Change) {
		trace = append(trace, fmt.Sprintf("change %d", c.Attributes[0]))
	})
	for _, step := range []struct {
		name  string
		act   func() error
		attr  datatype.AttributeID
		event datatype.EventID
	}{
		{"arrived", func() error { return srv.SetMainState(ctx, closuredef.MainStateStopped) }, closuredef.AttrMainState, closuredef.EventMovementCompleted},
		{"disengaged", func() error { srv.SetEngaged(ctx, false); return nil }, closuredef.AttrMainState, closuredef.EventEngageStateChanged},
		{"failed", func() error { return srv.ReportError(ctx, []closuredef.ClosureErrorEnum{1}) }, closuredef.AttrMainState, closuredef.EventOperationalError},
	} {
		trace = nil
		if err := step.act(); err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		if want := []string{fmt.Sprintf("change %d", step.attr), fmt.Sprintf("event %d", step.event)}; !slices.Equal(trace, want) {
			t.Errorf("%s: %q, want %q", step.name, trace, want)
		}
	}
}
