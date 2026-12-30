// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package closure_test

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/contract"

	"thingfabric.dev/go-fabric/cluster/closure"
	"thingfabric.dev/go-fabric/cluster/spec"
	closuredef "thingfabric.dev/go-fabric/cluster/spec/closurecontrol"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/paritytest"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/tlv"
)

// closureMoveToPayload encodes a MoveTo command payload the way a
// controller sends it: an anonymous struct carrying context-tagged fields,
// Position on tag 0 (matter.js
// packages/model/src/standard/elements/closure-control.element.ts:79).
func closureMoveToPayload(t *testing.T, fields func(e *tlv.Encoder)) []byte {
	t.Helper()
	e := tlv.NewEncoder()
	e.StartStruct(tlv.AnonymousTag())
	fields(e)
	if err := e.EndContainer(); err != nil {
		t.Fatalf("EndContainer: %v", err)
	}
	b, err := e.Bytes()
	if err != nil {
		t.Fatalf("Bytes: %v", err)
	}
	return b
}

// TestClosureControlAdvertisesItsClusterIDAndFeatureMap pins the two
// values a controller uses to find the cluster at all: the ID 0x0104 and
// the advertised feature set. Positioning (bit 0) and Ventilation (bit 4)
// are the profile this server exists for — Ventilation carries
// conformance "[PS]" (`Ventilation`, closure-control.element.ts:29), so it is never
// advertised without Positioning.
func TestClosureControlAdvertisesItsClusterIDAndFeatureMap(t *testing.T) {
	t.Parallel()
	srv := mustServer(closure.NewControl((&recordingHandlers{}).config()))

	if got := srv.MatterDescribe().ID; got != closuredef.ClusterID {
		t.Errorf("description ID = 0x%04X, want 0x%04X", got, closuredef.ClusterID)
	}
	if got := srv.FeatureMap(); got != uint32(closure.PositioningVentilationFeatures) {
		t.Errorf("FeatureMap = 0x%X, want 0x%X", got, uint32(closure.PositioningVentilationFeatures))
	}
	// The same value must reach a controller through the global
	// attribute, not only through the Go accessor.
	raw, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), spec.AttrFeatureMap)
	if !ok {
		t.Fatal("MatterRead(FeatureMap): ok = false")
	}
	if raw != uint32(closure.PositioningVentilationFeatures) {
		t.Errorf("MatterRead(FeatureMap) = %v, want 0x%X", raw, uint32(closure.PositioningVentilationFeatures))
	}
}

// TestClosureControlMoveToAcceptsEveryPayloadShape drives MoveTo through
// each shape it arrives in: the generated request, a pointer to it, and
// the wire payload decoded through the definition as the bridge decodes
// it ([invokeWire]).
// Each must reach the device handler with the same target, because the
// shape a payload arrives in is a transport detail and must not change
// what the drive does.
func TestClosureControlMoveToAcceptsEveryPayloadShape(t *testing.T) {
	t.Parallel()
	pos := closuredef.TargetPositionMoveToVentilationPosition

	shapes := map[string]any{
		"typed value":    closuredef.MoveToRequest{Position: &pos},
		"typed pointer":  &closuredef.MoveToRequest{Position: &pos},
		"bridge tag map": map[uint8]any{0: uint64(pos)},
	}
	for name, fields := range shapes {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := &recordingHandlers{}
			srv := ready(mustServer(closure.NewControl(h.config())))
			if _, err := invokeWire(context.Background(), srv, closuredef.CmdMoveTo, fields); err != nil {
				t.Fatalf("MoveTo: %v", err)
			}
			if len(h.moved) != 1 || h.moved[0] != pos {
				t.Fatalf("device saw %v, want one move to %d", h.moved, pos)
			}
		})
	}
}

// TestClosureControlMoveToRejectsAPayloadItCannotRead covers the refusal
// paths of the payload normaliser. Every one of them must fail the
// command: a MoveTo the server cannot read is not a MoveTo it may guess
// at, because the guess moves a real drive.
func TestClosureControlMoveToRejectsAPayloadItCannotRead(t *testing.T) {
	t.Parallel()
	cases := map[string]any{
		// A nil typed pointer carries no fields at all.
		"nil typed pointer": (*closuredef.MoveToRequest)(nil),
		// The raw TLV is the bridge's to decode (through the generated
		// definition); the server takes the decoded request only.
		"raw TLV": closureMoveToPayload(t, func(e *tlv.Encoder) {
			e.PutUint(tlv.ContextTag(0), uint64(closuredef.TargetPositionMoveToFullyOpen))
		}),
		// Position is TargetPositionEnum, an enum8
		// (closure-control.element.ts:79,97): a wider integer is a
		// malformed field, not a large position.
		"position wider than enum8": map[uint8]any{0: uint64(256)},
		"position not an integer":   map[uint8]any{0: "open"},
		// Latch is type bool (closure-control.element.ts:80).
		"latch not a bool": map[uint8]any{1: uint64(1)},
		// Speed is ThreeLevelAutoEnum, also enum8
		// (closure-control.element.ts:81).
		"speed wider than enum8": map[uint8]any{2: uint64(300)},
		"speed not an integer":   map[uint8]any{2: true},
		// Every field explicitly null reads as absent, and all three
		// fields are "O.a+" — at least one is mandatory.
		"all fields null": map[uint8]any{0: nil, 1: nil, 2: nil},
		// A shape the server has no case for.
		"unknown Go type": "MoveToFullyOpen",
		// The tag map handed over as it is: the server does not read it.
		"tag map handed over": closureTagMap{0: uint64(closuredef.TargetPositionMoveToFullyOpen)},
	}
	for name, fields := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := &recordingHandlers{}
			srv := ready(mustServer(closure.NewControl(h.config())))
			_, err := invokeWire(context.Background(), srv, closuredef.CmdMoveTo, fields)
			if err == nil {
				t.Fatal("MoveTo accepted a payload it cannot read")
			}
			if len(h.moved) != 0 {
				t.Fatalf("device was moved to %v on a rejected payload", h.moved)
			}
		})
	}
}

// TestClosureControlMoveToTagMapCarriesLatchAndSpeed verifies the two
// fields that cannot act on their own. Latch (tag 1) and Speed (tag 2)
// belong to MotionLatching and Speed (closure-control.element.ts:80-81),
// which this server does not advertise. The specification text matter.js
// carries (closure-control.resource.ts, MoveTo) says a field of an
// unsupported feature is ignored, not refused, and with Positioning an
// absent Position falls back to OverallTargetState.Position — null here,
// so nothing moves and the command succeeds. The tag map must still decode
// both fields: a decoder that dropped them would make the request look
// empty, which is INVALID_COMMAND.
func TestClosureControlMoveToTagMapCarriesLatchAndSpeed(t *testing.T) {
	t.Parallel()
	h := &recordingHandlers{}
	srv := ready(mustServer(closure.NewControl(h.config())))

	_, err := invokeWire(context.Background(), srv, closuredef.CmdMoveTo, map[uint8]any{
		1: true,
		2: uint64(2),
	})
	if err != nil {
		t.Fatalf("MoveTo with only Latch and Speed: %v, want the fields ignored", err)
	}
	if len(h.moved) != 0 {
		t.Errorf("MoveTo with no Position and no target moved the drive: %v", h.moved)
	}
}

// TestClosureControlMoveToAndStopFailWithoutAHandler covers the two
// unhandled-command paths. A server mounted without handlers must report
// Failure: answering Success would tell the controller a drive moved
// when nothing was wired to move it.
func TestClosureControlMoveToAndStopFailWithoutAHandler(t *testing.T) {
	t.Parallel()
	srv := mustServer(closure.NewControl(closure.ControlConfig{Version: versiontest.Profile()}))
	pos := closuredef.TargetPositionMoveToFullyOpen

	if _, err := srv.MatterInvoke(
		context.Background(), closuredef.CmdMoveTo,
		closuredef.MoveToRequest{Position: &pos},
	); specserver.StatusOf(err) != contract.StatusInvalidInState {
		t.Errorf("MoveTo on an unready closure without a handler: status %v (%v), want %v", specserver.StatusOf(err), err, contract.StatusInvalidInState)
	}
	// The state must not claim a move that never left the process.
	if raw, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), closuredef.AttrMainState); !ok ||
		raw.(uint8) != uint8(closuredef.MainStateSetupRequired) {
		t.Errorf("MainState = %v, want SetupRequired after a failed MoveTo", raw)
	}
	// Stop acts only on a closure in motion (cluster§5.4.8.1); in
	// SetupRequired it changes nothing and answers SUCCESS, handler or not.
	if _, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), closuredef.CmdStop, nil); err != nil {
		t.Errorf("Stop outside a motion: %v, want SUCCESS", err)
	}
	srv.SetMainState(context.Background(), closuredef.MainStateMoving)
	if _, err := srv.MatterInvoke(
		context.Background(), closuredef.CmdStop, nil,
	); specserver.StatusOf(err) != contract.StatusFailure {
		t.Errorf("Stop of a moving closure without a handler: status %v (%v), want %v", specserver.StatusOf(err), err, contract.StatusFailure)
	}
}

// TestClosureControlStopReportsADeviceRefusal pins the failing-Stop path:
// the device error is wrapped and reaches the caller, and the cluster
// keeps the state it had rather than recording a stop that did not
// happen.
func TestClosureControlStopReportsADeviceRefusal(t *testing.T) {
	t.Parallel()
	sentinel := errors.New("drive is jammed")
	h := &recordingHandlers{stopErr: sentinel}
	srv := ready(mustServer(closure.NewControl(h.config())))
	srv.SetMainState(context.Background(), closuredef.MainStateMoving) // Stop acts on a closure in motion only

	_, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), closuredef.CmdStop, nil)
	if !errors.Is(err, sentinel) {
		t.Fatalf("err = %v, want it to wrap %v", err, sentinel)
	}
	if raw, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), closuredef.AttrMainState); !ok ||
		raw.(uint8) != uint8(closuredef.MainStateMoving) {
		t.Errorf("MainState = %v, want Moving — a refused Stop is not a stop", raw)
	}
}

// TestClosureControlUnknownCommandIsRefused covers the default arm of the
// command dispatch. The cluster carries exactly three commands — Stop
// 0x0, MoveTo 0x1, Calibrate 0x2 (closure-control.element.ts:75-84) — so
// anything else is an error, not a no-op.
func TestClosureControlUnknownCommandIsRefused(t *testing.T) {
	t.Parallel()
	h := &recordingHandlers{}
	srv := ready(mustServer(closure.NewControl(h.config())))

	if _, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x7F, nil); err == nil {
		t.Fatal("an unknown command reported success")
	}
	if h.stopped != 0 || len(h.moved) != 0 {
		t.Fatal("an unknown command reached a device handler")
	}
}

// closureTagMap is a tag map [invokeWire] hands over as it is.
type closureTagMap map[uint8]any

// invokeWire invokes cmd on srv as the bridge does: a tag map stands for
// the payload a controller sends, decoded through the ClosureControl
// definition first ([paritytest.WireRequest]), whose refusal answers the
// command; a [closureTagMap] is handed over as a tag map, any other value
// as it is.
func invokeWire(ctx context.Context, srv *closure.ControlServer, cmd datatype.CommandID, fields any) (any, error) {
	switch m := fields.(type) {
	case closureTagMap:
		fields = map[uint8]any(m)
	case map[uint8]any:
		req, err := paritytest.WireRequest(closuredef.Definition(versiontest.Profile()), cmd, m)
		if err != nil {
			return nil, err
		}
		fields = req
	}
	return srv.MatterInvoke(ctx, cmd, fields)
}
