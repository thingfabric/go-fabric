// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2026 Project CHIP Authors, Apache-2.0.

package levelcontrol_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/cluster/levelcontrol"
	"thingfabric.dev/go-fabric/cluster/spec"
	lvldef "thingfabric.dev/go-fabric/cluster/spec/levelcontrol"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/schema"
	"thingfabric.dev/go-fabric/tlv"
)

// fakeHost is the host port under test. It records which method the
// server called so a command can be shown to have reached the host —
// and, for the four coupled commands, to have reached the *coupled*
// method rather than its plain twin.
type fakeHost struct {
	level      uint8
	levelKnown bool
	options    uint8
	onLevel    uint8
	onKnown    bool

	optionSets  []uint8
	onLevelSets []*uint8

	// calls records the port method names in call order.
	calls []string
	// payloads records the request each command method received.
	payloads []any

	// refuse is returned by every command method when non-nil.
	refuse error
	// setErr is returned by both attribute writers when non-nil.
	setErr error

	// notify holds the callback the server registered, so a test can
	// simulate a device-side change.
	notify func()
}

func (h *fakeHost) CurrentLevel(context.Context) (uint8, bool) { return h.level, h.levelKnown }
func (h *fakeHost) Options(context.Context) lvldef.OptionsBitmap {
	return lvldef.OptionsBitmap(h.options)
}
func (h *fakeHost) OnLevel(context.Context) (uint8, bool) { return h.onLevel, h.onKnown }

func (h *fakeHost) SetOptions(_ context.Context, options lvldef.OptionsBitmap) error {
	if h.setErr != nil {
		return h.setErr
	}
	h.optionSets = append(h.optionSets, uint8(options))
	h.options = uint8(options)
	return nil
}

func (h *fakeHost) SetOnLevel(_ context.Context, level *uint8) error {
	if h.setErr != nil {
		return h.setErr
	}
	h.onLevelSets = append(h.onLevelSets, level)
	return nil
}

// record is the single body every command method shares.
func (h *fakeHost) record(name string, req any) error {
	if h.refuse != nil {
		return h.refuse
	}
	h.calls = append(h.calls, name)
	h.payloads = append(h.payloads, levelcontrol.PlainOf(req))
	return nil
}

func (h *fakeHost) MoveToLevel(_ context.Context, req lvldef.MoveToLevelRequest) error {
	return h.record("MoveToLevel", req)
}

func (h *fakeHost) MoveToLevelWithOnOff(_ context.Context, req lvldef.MoveToLevelWithOnOffRequest) error {
	return h.record("MoveToLevelWithOnOff", req)
}

func (h *fakeHost) Move(_ context.Context, req lvldef.MoveRequest) error {
	return h.record("Move", req)
}

func (h *fakeHost) MoveWithOnOff(_ context.Context, req lvldef.MoveWithOnOffRequest) error {
	return h.record("MoveWithOnOff", req)
}

func (h *fakeHost) Step(_ context.Context, req lvldef.StepRequest) error {
	return h.record("Step", req)
}

func (h *fakeHost) StepWithOnOff(_ context.Context, req lvldef.StepWithOnOffRequest) error {
	return h.record("StepWithOnOff", req)
}

func (h *fakeHost) Stop(_ context.Context, req lvldef.StopRequest) error {
	return h.record("Stop", req)
}

func (h *fakeHost) StopWithOnOff(_ context.Context, req lvldef.StopWithOnOffRequest) error {
	return h.record("StopWithOnOff", req)
}

// OnMatterValueChanged makes the fake a [contract.ChangeNotifier], which
// is the hop a device-side level change travels.
func (h *fakeHost) OnMatterValueChanged(ctxCB func(context.Context)) func() {
	cb := func() { ctxCB(context.Background()) }
	h.notify = cb
	return func() { h.notify = nil }
}

// observedHost is a host that has heard from its device.
func observedHost() *fakeHost {
	return &fakeHost{
		level:      128,
		levelKnown: true,
		options:    levelcontrol.OptionExecuteIfOff,
		onLevel:    200,
		onKnown:    true,
	}
}

// buildPayload encodes a context-tagged command struct, the wire payload a
// test decodes to the command's generated request.
func buildPayload(t *testing.T, fields func(e *tlv.Encoder)) []byte {
	t.Helper()
	e := tlv.NewEncoder()
	e.StartStruct(tlv.AnonymousTag())
	fields(e)
	if err := e.EndContainer(); err != nil {
		t.Fatalf("buildPayload EndContainer: %v", err)
	}
	b, err := e.Bytes()
	if err != nil {
		t.Fatalf("buildPayload Bytes: %v", err)
	}
	return b
}

// decodeByDefinition decodes payload as the request of cmd through the
// generated definition, the bridge's one decoding path.
func decodeByDefinition(t *testing.T, cmd datatype.CommandID, payload []byte) any {
	t.Helper()
	dec := tlv.NewDecoder(payload)
	el, err := dec.Next()
	if err != nil {
		t.Fatal(err)
	}
	n, err := spec.ReadContainer(dec, el)
	if err != nil {
		t.Fatal(err)
	}
	fields, err := lvldef.Definition(versiontest.Profile()).Command(cmd, spec.Request).DecodeRequest(n)
	if err != nil {
		t.Fatalf("decode 0x%02X: %v", cmd, err)
	}
	return fields
}

// wantStatus asserts that err carries the named Matter status. A host
// refusal or a rejected payload must not reach a controller as Success,
// and must not reach it as the wrong status either.
func wantStatus(t *testing.T, err error, want contract.Status) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected an error carrying status 0x%02X, got nil", uint8(want))
	}
	var sc im.StatusCodeError
	if !errors.As(err, &sc) {
		t.Fatalf("error %v carries no Matter status, want 0x%02X", err, uint8(want))
	}
	if got := sc.MatterStatusCode(); got != want {
		t.Errorf("status = 0x%02X, want 0x%02X (%v)", uint8(got), uint8(want), err)
	}
}

// TestAttributesReadBackWhatThePortReports pins CurrentLevel, Options and
// OnLevel, and the globals FeatureMap and ClusterRevision.
func TestAttributesReadBackWhatThePortReports(t *testing.T) {
	t.Parallel()

	srv := mustServer(levelcontrol.New(levelcontrol.PortConfig{Version: versiontest.Profile(), Source: observedHost(), Features: lvldef.FeatureOnOff}))

	tests := []struct {
		name   string
		attrID datatype.AttributeID
		want   any
	}{
		{name: "CurrentLevel is the port's level", attrID: lvldef.AttrCurrentLevel, want: uint8(128)},
		{
			name:   "Options is the port's bitmap",
			attrID: lvldef.AttrOptions,
			want:   levelcontrol.OptionExecuteIfOff,
		},
		{name: "OnLevel is the port's on-level", attrID: lvldef.AttrOnLevel, want: uint8(200)},
		{
			name:   "FeatureMap advertises OO alone",
			attrID: spec.AttrFeatureMap,
			want:   uint32(lvldef.FeatureOnOff),
		},
		{
			name:   "ClusterRevision comes from the generated snapshot",
			attrID: spec.AttrClusterRevision,
			want:   snapshotRevision(lvldef.ClusterID),
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tc.attrID)
			if !ok {
				t.Fatalf("MatterRead(0x%04X) returned ok=false", tc.attrID)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("MatterRead(0x%04X) = %#v, want %#v", tc.attrID, got, tc.want)
			}
		})
	}
}

// TestUnobservedQualityXAttributesReadAsNull pins the X quality on
// CurrentLevel and OnLevel: a device that has not reported reads as TLV
// null, not as level 0 — which is a level a controller would act on.
func TestUnobservedQualityXAttributesReadAsNull(t *testing.T) {
	t.Parallel()

	srv := mustServer(levelcontrol.New(levelcontrol.PortConfig{Version: versiontest.Profile(), Source: &fakeHost{}}))
	for _, attrID := range []datatype.AttributeID{lvldef.AttrCurrentLevel, lvldef.AttrOnLevel} {
		got, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), attrID)
		if !ok {
			t.Fatalf("MatterRead(0x%04X) returned ok=false", attrID)
		}
		if got != nil {
			t.Errorf("MatterRead(0x%04X) = %#v, want nil (null) while the device has not reported", attrID, got)
		}
	}
}

// TestUnservedAttributesAreNotResolved pins that the feature-gated and
// optional attributes are absent rather than answered with a zero.
func TestUnservedAttributesAreNotResolved(t *testing.T) {
	t.Parallel()

	srv := mustServer(levelcontrol.New(levelcontrol.PortConfig{Version: versiontest.Profile(), Source: observedHost()}))
	// RemainingTime (LT), CurrentFrequency (FQ), OnOffTransitionTime (O),
	// DefaultMoveRate (O), StartUpCurrentLevel (LT). MinLevel / MaxLevel
	// are served — see TestMinAndMaxLevelAreServed.
	for _, attrID := range []uint32{0x0001, 0x0004, 0x0010, 0x0014, 0x4000} {
		if _, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), datatype.AttributeID(attrID)); ok {
			t.Errorf("MatterRead(0x%04X) resolved, but the attribute is not conformance M here", attrID)
		}
	}
}

// TestMinAndMaxLevelAreServed pins MinLevel and MaxLevel, conformance
// "Rev >= v7, O" — mandatory at revision 7, which matter.js serves on every
// LevelControl (initialize, LevelControlServer.ts:114-121): 0 without LT,
// and 254.
func TestMinAndMaxLevelAreServed(t *testing.T) {
	t.Parallel()
	srv := mustServer(levelcontrol.New(levelcontrol.PortConfig{Version: versiontest.Profile(), Source: observedHost()}))
	if v, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), lvldef.AttrMinLevel); !ok || v != lvldef.LevelMin {
		t.Errorf("MinLevel = %v, %v; want %d", v, ok, lvldef.LevelMin)
	}
	if v, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), lvldef.AttrMaxLevel); !ok || v != lvldef.LevelMax {
		t.Errorf("MaxLevel = %v, %v; want %d", v, ok, lvldef.LevelMax)
	}
}

// TestEveryCommandReachesThePort pins all eight conformance-M commands,
// each through the payload shape it actually arrives in, and pins that
// the four coupled variants land on their own port method rather than on
// the plain twin.
func TestEveryCommandReachesThePort(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		cmdID  datatype.CommandID
		fields any
		want   string
	}{
		{
			name:   "MoveToLevel via the typed request",
			cmdID:  lvldef.CmdMoveToLevel,
			fields: lvldef.MoveToLevelRequest{Level: 40, TransitionTime: spec.NullOf[uint16]()},
			want:   "MoveToLevel",
		},
		{
			name:   "MoveToLevelWithOnOff via the typed request",
			cmdID:  lvldef.CmdMoveToLevelWithOnOff,
			fields: lvldef.MoveToLevelRequest{Level: 40, TransitionTime: spec.NullOf[uint16]()},
			want:   "MoveToLevelWithOnOff",
		},
		{
			name:   "Move via the typed request",
			cmdID:  lvldef.CmdMove,
			fields: lvldef.MoveRequest{MoveMode: lvldef.MoveModeUp, Rate: spec.ValueOf(uint8(20))},
			want:   "Move",
		},
		{
			name:   "MoveWithOnOff via the typed request",
			cmdID:  lvldef.CmdMoveWithOnOff,
			fields: lvldef.MoveWithOnOffRequest{MoveMode: lvldef.MoveModeDown, Rate: spec.NullOf[uint8]()},
			want:   "MoveWithOnOff",
		},
		{
			name:   "Step via the typed request",
			cmdID:  lvldef.CmdStep,
			fields: lvldef.StepRequest{StepMode: lvldef.StepModeUp, StepSize: 5, TransitionTime: spec.ValueOf(uint16(10))},
			want:   "Step",
		},
		{
			name:   "StepWithOnOff via the typed request",
			cmdID:  lvldef.CmdStepWithOnOff,
			fields: lvldef.StepRequest{StepMode: lvldef.StepModeDown, StepSize: 5, TransitionTime: spec.NullOf[uint16]()},
			want:   "StepWithOnOff",
		},
		{
			name:   "Stop via the typed request",
			cmdID:  lvldef.CmdStop,
			fields: lvldef.StopRequest{},
			want:   "Stop",
		},
		{
			name:   "StopWithOnOff via the typed request",
			cmdID:  lvldef.CmdStopWithOnOff,
			fields: lvldef.StopRequest{},
			want:   "StopWithOnOff",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			host := observedHost()
			srv := mustServer(levelcontrol.New(levelcontrol.PortConfig{Version: versiontest.Profile(), Source: host}))
			reports := countChanges(t, srv)
			before := currentLevel(srv)

			resp, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), tc.cmdID, forCommand(tc.cmdID, tc.fields))
			if err != nil {
				t.Fatalf("MatterInvoke(0x%02X): %v", tc.cmdID, err)
			}
			if resp != nil {
				t.Errorf("response = %#v, want nil — every LevelControl command is status-only", resp)
			}
			if !reflect.DeepEqual(host.calls, []string{tc.want}) {
				t.Errorf("port saw %v, want [%s]", host.calls, tc.want)
			}
			// The port recorded the command and moved nothing: no
			// attribute changed, so nothing is reported
			// (TestReportsOnlyAChange).
			if got := currentLevel(srv); got != before || reports.count() != 0 {
				t.Errorf("CurrentLevel %v -> %v and %d change reports across an accepted %s that changed nothing", before, got, reports.count(), tc.want)
			}
		})
	}
}

// TestRawPayloadGoesThroughTheWireDecoders pins the wire payload of all
// four payload types on the one decoding path: the generated definition
// decodes it (as the bridge does, bridge/fields_definition.go) and the
// server takes the generated request it returns.
func TestRawPayloadGoesThroughTheWireDecoders(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		cmdID  datatype.CommandID
		build  func(e *tlv.Encoder)
		verify func(t *testing.T, got any)
	}{
		{
			name:  "MoveToLevel",
			cmdID: lvldef.CmdMoveToLevel,
			build: func(e *tlv.Encoder) {
				e.PutUint(tlv.ContextTag(0), 77)
				e.PutUint(tlv.ContextTag(1), 10)
				e.PutUint(tlv.ContextTag(2), 0) // OptionsMask, mandatory
				e.PutUint(tlv.ContextTag(3), 0) // OptionsOverride
			},
			verify: func(t *testing.T, got any) {
				t.Helper()
				req, ok := got.(lvldef.MoveToLevelRequest)
				if !ok {
					t.Fatalf("port saw %T, want MoveToLevelRequest", got)
				}
				if req.Level != 77 || req.TransitionTime.Null || req.TransitionTime.Value != 10 {
					t.Errorf("port saw %#v, want Level 77 and TransitionTime 10", req)
				}
			},
		},
		{
			name:  "Move",
			cmdID: lvldef.CmdMoveWithOnOff,
			build: func(e *tlv.Encoder) {
				e.PutUint(tlv.ContextTag(0), uint64(lvldef.MoveModeDown))
				e.PutNull(tlv.ContextTag(1))
				e.PutUint(tlv.ContextTag(2), 0) // OptionsMask, mandatory
				e.PutUint(tlv.ContextTag(3), 0) // OptionsOverride
			},
			verify: func(t *testing.T, got any) {
				t.Helper()
				req, ok := got.(lvldef.MoveRequest)
				if !ok {
					t.Fatalf("port saw %T, want MoveRequest", got)
				}
				if req.MoveMode != lvldef.MoveModeDown || !req.Rate.Null {
					t.Errorf("port saw %#v, want MoveMode Down and a null Rate", req)
				}
			},
		},
		{
			name:  "Step",
			cmdID: lvldef.CmdStep,
			build: func(e *tlv.Encoder) {
				e.PutUint(tlv.ContextTag(0), uint64(lvldef.StepModeUp))
				e.PutUint(tlv.ContextTag(1), 3)
				e.PutUint(tlv.ContextTag(2), 25)
				e.PutUint(tlv.ContextTag(3), 0) // OptionsMask, mandatory
				e.PutUint(tlv.ContextTag(4), 0) // OptionsOverride
			},
			verify: func(t *testing.T, got any) {
				t.Helper()
				req, ok := got.(lvldef.StepRequest)
				if !ok {
					t.Fatalf("port saw %T, want StepRequest", got)
				}
				if req.StepSize != 3 || req.TransitionTime.Null || req.TransitionTime.Value != 25 {
					t.Errorf("port saw %#v, want StepSize 3 and TransitionTime 25", req)
				}
			},
		},
		{
			name:  "Stop",
			cmdID: lvldef.CmdStopWithOnOff,
			build: func(e *tlv.Encoder) {
				e.PutUint(tlv.ContextTag(0), uint64(levelcontrol.OptionExecuteIfOff))
				e.PutUint(tlv.ContextTag(1), uint64(levelcontrol.OptionExecuteIfOff))
			},
			verify: func(t *testing.T, got any) {
				t.Helper()
				req, ok := got.(lvldef.StopRequest)
				if !ok {
					t.Fatalf("port saw %T, want StopRequest", got)
				}
				if uint8(req.OptionsMask) != levelcontrol.OptionExecuteIfOff {
					t.Errorf("port saw %#v, want OptionsMask ExecuteIfOff", req)
				}
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			host := observedHost()
			srv := mustServer(levelcontrol.New(levelcontrol.PortConfig{Version: versiontest.Profile(), Source: host}))
			if _, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), tc.cmdID, decodeByDefinition(t, tc.cmdID, buildPayload(t, tc.build))); err != nil {
				t.Fatalf("MatterInvoke: %v", err)
			}
			if len(host.payloads) != 1 {
				t.Fatalf("port saw %d payloads, want 1", len(host.payloads))
			}
			tc.verify(t, host.payloads[0])
		})
	}
}

// TestHostRefusalIsNotSuccess pins the rule the whole port exists for:
// a host that refuses must not have its refusal reported as Success, and
// must not report a change either.
func TestHostRefusalIsNotSuccess(t *testing.T) {
	t.Parallel()

	refusal := errors.New("device unreachable")

	tests := []struct {
		name   string
		cmdID  datatype.CommandID
		fields any
	}{
		{name: "MoveToLevel", cmdID: lvldef.CmdMoveToLevel, fields: lvldef.MoveToLevelRequest{Level: 1, TransitionTime: spec.NullOf[uint16]()}},
		{name: "Move", cmdID: lvldef.CmdMove, fields: lvldef.MoveRequest{MoveMode: lvldef.MoveModeUp, Rate: spec.NullOf[uint8]()}},
		{name: "Step", cmdID: lvldef.CmdStep, fields: lvldef.StepRequest{StepSize: 1, TransitionTime: spec.NullOf[uint16]()}},
		{name: "Stop", cmdID: lvldef.CmdStop, fields: lvldef.StopRequest{}},
		{
			name:   "MoveToLevelWithOnOff",
			cmdID:  lvldef.CmdMoveToLevelWithOnOff,
			fields: lvldef.MoveToLevelRequest{Level: 1, TransitionTime: spec.NullOf[uint16]()},
		},
		{
			name:   "MoveWithOnOff",
			cmdID:  lvldef.CmdMoveWithOnOff,
			fields: lvldef.MoveRequest{MoveMode: lvldef.MoveModeUp, Rate: spec.NullOf[uint8]()},
		},
		{name: "StepWithOnOff", cmdID: lvldef.CmdStepWithOnOff, fields: lvldef.StepWithOnOffRequest{StepSize: 1, TransitionTime: spec.NullOf[uint16]()}},
		{name: "StopWithOnOff", cmdID: lvldef.CmdStopWithOnOff, fields: lvldef.StopWithOnOffRequest{}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			host := observedHost()
			host.refuse = refusal
			srv := mustServer(levelcontrol.New(levelcontrol.PortConfig{Version: versiontest.Profile(), Source: host}))
			reports := countChanges(t, srv)
			before := currentLevel(srv)

			_, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), tc.cmdID, forCommand(tc.cmdID, tc.fields))
			if specserver.StatusOf(err) != contract.StatusFailure {
				t.Fatalf("%s although the host refused: status %v (%v), want %v", tc.name, specserver.StatusOf(err), err, contract.StatusFailure)
			}
			if !errors.Is(err, refusal) {
				t.Errorf("error %v does not wrap the host's refusal", err)
			}
			if got := currentLevel(srv); got != before || reports.count() != 0 {
				t.Errorf("CurrentLevel %v -> %v and %d change reports on a refused command", before, got, reports.count())
			}
		})
	}
}

// TestNoHostPortIsNotSuccess pins the same rule for a server with no
// port at all: it never claims a device moved.
func TestNoHostPortIsNotSuccess(t *testing.T) {
	t.Parallel()

	srv := mustServer(levelcontrol.New(levelcontrol.PortConfig{Version: versiontest.Profile()}))
	if _, err := srv.MatterInvoke(
		context.Background(), lvldef.CmdMoveToLevel, lvldef.MoveToLevelRequest{Level: 1, TransitionTime: spec.NullOf[uint16]()},
	); specserver.StatusOf(err) != contract.StatusFailure {
		t.Errorf("MoveToLevel with no host port: status %v (%v), want %v", specserver.StatusOf(err), err, contract.StatusFailure)
	}
	if _, err := srv.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), lvldef.AttrOnLevel, uint64(10)); specserver.StatusOf(err) != contract.StatusFailure {
		t.Errorf("OnLevel write with no host port: status %v (%v), want %v", specserver.StatusOf(err), err, contract.StatusFailure)
	}
}

// TestDeviceSideChangeIsReported pins the ChangeNotifier hop: a level the
// device changed on its own reaches the bridge's callback once and is
// served at once, which is what makes a subscribed controller see the new
// value before its next read.
func TestDeviceSideChangeIsReported(t *testing.T) {
	t.Parallel()

	host := observedHost()
	srv := mustServer(levelcontrol.New(levelcontrol.PortConfig{Version: versiontest.Profile(), Source: host}))

	var fired int
	unsubscribe := srv.OnMatterValueChanged(func(context.Context) { fired++ })
	if host.notify == nil {
		t.Fatal("the server did not subscribe to the host port's notifier")
	}
	if got := currentLevel(srv); got != uint8(128) {
		t.Fatalf("CurrentLevel %v before the change, want 128", got)
	}

	host.level = 200
	host.notify()

	if fired != 1 {
		t.Errorf("the bridge callback fired %d times, want 1", fired)
	}
	if got := currentLevel(srv); got != uint8(200) {
		t.Errorf("CurrentLevel %v after a device-side change to 200", got)
	}

	unsubscribe()
	if host.notify != nil {
		t.Error("unsubscribe did not release the host port's notifier")
	}
}

// movingHost is a port that moves to the level a MoveToLevel names and,
// with notifies, reports the change through its notifier while the
// command runs, as a host whose device pushes every change does.
type movingHost struct {
	*fakeHost
	notifies bool
}

func (h movingHost) MoveToLevel(ctx context.Context, req lvldef.MoveToLevelRequest) error {
	if err := h.fakeHost.MoveToLevel(ctx, req); err != nil {
		return err
	}
	h.level, h.levelKnown = req.Level, true
	if h.notifies && h.notify != nil {
		h.notify()
	}
	return nil
}

// TestHandOffCommandReportsTheMoveOnce: on the hand-off path a command —
// or a scene recall handed to the port — that moved CurrentLevel reports
// the change once to the server's change listeners, whether the host's
// notifier reports the move while the port runs it or not; the bridge
// makes the command one commit, one advance of the endpoint's DataVersion.
func TestHandOffCommandReportsTheMoveOnce(t *testing.T) {
	t.Parallel()
	for _, notifies := range []bool{true, false} {
		for _, scene := range []bool{false, true} {
			t.Run(fmt.Sprintf("notifies=%v scene=%v", notifies, scene), func(t *testing.T) {
				t.Parallel()
				host := movingHost{observedHost(), notifies}
				srv := mustServer(levelcontrol.New(levelcontrol.PortConfig{Version: versiontest.Profile(), Source: host}))
				fired := 0
				defer srv.OnMatterValueChanged(func(context.Context) { fired++ })()
				reports := countChanges(t, srv)
				if got := currentLevel(srv); got != uint8(128) {
					t.Fatalf("CurrentLevel %v before the move, want 128", got)
				}
				if scene {
					srv.MatterApplySceneValues(context.Background(), map[datatype.AttributeID]uint64{lvldef.AttrCurrentLevel: 60}, 0)
				} else if _, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), lvldef.CmdMoveToLevel, lvldef.MoveToLevelRequest{Level: 60, TransitionTime: spec.NullOf[uint16]()}); err != nil {
					t.Fatal(err)
				}
				if lvl, _ := host.CurrentLevel(context.Background()); lvl != 60 {
					t.Fatalf("the port is at %d, want 60", lvl)
				}
				if got := currentLevel(srv); got != uint8(60) {
					t.Errorf("CurrentLevel %v after the move, want 60", got)
				}
				if got := reports.count(); got != 1 {
					t.Errorf("the move was reported %d times, want once", got)
				}
				if want := map[bool]int{true: 1, false: 0}[notifies]; fired != want {
					t.Errorf("the subscriber fired %d times, want %d", fired, want)
				}
			})
		}
	}
}

// earlyNotifyHost reports, inside MoveToLevel, a change of something else
// of the same source before it moves the level, and moves it silently.
type earlyNotifyHost struct{ *fakeHost }

func (h earlyNotifyHost) MoveToLevel(ctx context.Context, req lvldef.MoveToLevelRequest) error {
	if err := h.fakeHost.MoveToLevel(ctx, req); err != nil {
		return err
	}
	if h.notify != nil {
		h.notify()
	}
	h.level, h.levelKnown = req.Level, true
	return nil
}

// readNotifyHost is a device that changes its level by itself to 100, and
// notifies, while the server reads the level a command starts from; the
// command's own move is silent.
type readNotifyHost struct {
	*fakeHost
	pending *bool // the device's own change is still to come
}

func (h readNotifyHost) CurrentLevel(context.Context) (uint8, bool) {
	if *h.pending && h.notify != nil {
		*h.pending = false
		h.level, h.levelKnown = 100, true
		h.notify()
	}
	return h.fakeHost.CurrentLevel(context.Background())
}

func (h readNotifyHost) MoveToLevel(ctx context.Context, req lvldef.MoveToLevelRequest) error {
	if err := h.fakeHost.MoveToLevel(ctx, req); err != nil {
		return err
	}
	h.level, h.levelKnown = req.Level, true
	return nil
}

// TestHandOffCommandReportsEveryLevelOnItsOwn: on the hand-off path every
// level the server takes on while a command runs is reported to its change
// listeners on its own, whenever the host's notifier fires — after the
// move, before it for a change of something else, or for a change of the
// device's own while the server reads the level — so the bridge never
// serves two levels under one DataVersion.
func TestHandOffCommandReportsEveryLevelOnItsOwn(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		src      func(*fakeHost) lvldef.LevelSource
		reported []any // the levels the change reports carry, in order
	}{
		{"the notifier reports the move", func(h *fakeHost) lvldef.LevelSource { return movingHost{h, true} }, []any{uint8(60)}},
		{"the notifier fires before the move", func(h *fakeHost) lvldef.LevelSource { return earlyNotifyHost{h} }, []any{uint8(60)}},
		{"the device moves while the command reads its level", func(h *fakeHost) lvldef.LevelSource {
			pending := true
			return readNotifyHost{h, &pending}
		}, []any{uint8(100), uint8(60)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			host := observedHost()
			srv := mustServer(levelcontrol.New(levelcontrol.PortConfig{Version: versiontest.Profile(), Source: tc.src(host)}))
			if got := currentLevel(srv); got != uint8(128) {
				t.Fatalf("CurrentLevel %v before the command, want 128", got)
			}
			var reported []any
			defer srv.OnMatterValueChanged(func(context.Context) {})()
			defer srv.OnAttributeChange(func(_ context.Context, c contract.Change) {
				if slices.Contains(c.Attributes, lvldef.AttrCurrentLevel) {
					reported = append(reported, currentLevel(srv))
				}
			})()
			if _, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), lvldef.CmdMoveToLevel, lvldef.MoveToLevelRequest{Level: 60, TransitionTime: spec.NullOf[uint16]()}); err != nil {
				t.Fatal(err)
			}
			if got := currentLevel(srv); got != uint8(60) {
				t.Fatalf("CurrentLevel is %v, want 60", got)
			}
			if !reflect.DeepEqual(reported, tc.reported) {
				t.Errorf("the change reports carried CurrentLevel %v, want %v", reported, tc.reported)
			}
		})
	}
}

// TestChangeNotifierIsOptional pins that a port which cannot notify
// still yields a usable, releasable subscription.
func TestChangeNotifierIsOptional(t *testing.T) {
	t.Parallel()

	srv := mustServer(levelcontrol.New(levelcontrol.PortConfig{Version: versiontest.Profile(), Source: silentHost{observedHost()}}))
	unsubscribe := srv.OnMatterValueChanged(func(context.Context) { t.Error("a silent port fired a change") })
	if unsubscribe == nil {
		t.Fatal("OnMatterValueChanged returned a nil unsubscribe")
	}
	unsubscribe()
}

// silentHost is a port with no notifier — every host that only answers
// reads and takes commands. Embedding the interface rather than the fake
// is what hides the fake's own notifier from the type assertion.
type silentHost struct{ lvldef.LevelSource }

// TestWritesReachThePort pins the two "RW VO" attributes, including the
// null write that clears OnLevel.
func TestWritesReachThePort(t *testing.T) {
	t.Parallel()

	t.Run("Options", func(t *testing.T) {
		t.Parallel()
		host := observedHost()
		srv := mustServer(levelcontrol.New(levelcontrol.PortConfig{Version: versiontest.Profile(), Source: host}))
		e := serve(t, srv)
		before := e.version()
		// The host starts with ExecuteIfOff; the write clears it.
		if _, err := e.write(context.Background(), lvldef.AttrOptions, uint64(0)); err != nil {
			t.Fatalf("write(Options): %v", err)
		}
		if !reflect.DeepEqual(host.optionSets, []uint8{0}) {
			t.Errorf("port saw %v, want [0]", host.optionSets)
		}
		if got := e.version(); got != before+1 {
			t.Errorf("an accepted Options write advanced the endpoint's DataVersion %d -> %d, want one advance", before, got)
		}
	})

	t.Run("OnLevel", func(t *testing.T) {
		t.Parallel()
		host := observedHost()
		srv := mustServer(levelcontrol.New(levelcontrol.PortConfig{Version: versiontest.Profile(), Source: host}))
		if _, err := srv.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), lvldef.AttrOnLevel, uint64(64)); err != nil {
			t.Fatalf("MatterWrite(OnLevel): %v", err)
		}
		if _, err := srv.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), lvldef.AttrOnLevel, nil); err != nil {
			t.Fatalf("MatterWrite(OnLevel, null): %v", err)
		}
		if len(host.onLevelSets) != 2 {
			t.Fatalf("port saw %d OnLevel writes, want 2", len(host.onLevelSets))
		}
		if host.onLevelSets[0] == nil || *host.onLevelSets[0] != 64 {
			t.Errorf("first write = %v, want a pointer to 64", host.onLevelSets[0])
		}
		if host.onLevelSets[1] != nil {
			t.Errorf("second write = %v, want nil — a null OnLevel means it has no effect", host.onLevelSets[1])
		}
	})
}

// TestRejectedPayloadsCarryTheRightStatus pins the validation the server
// applies before anything reaches the host. Each row would otherwise
// forward a value the cluster has no meaning for.
func TestRejectedPayloadsCarryTheRightStatus(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		cmdID  datatype.CommandID
		fields any
		want   contract.Status
	}{
		{
			name:   "Level above the max-254 constraint",
			cmdID:  lvldef.CmdMoveToLevel,
			fields: lvldef.MoveToLevelRequest{Level: 255, TransitionTime: spec.NullOf[uint16]()},
			want:   contract.StatusConstraintError,
		},
		{
			name:   "MoveMode outside MoveModeEnum",
			cmdID:  lvldef.CmdMove,
			fields: lvldef.MoveRequest{MoveMode: 7, Rate: spec.NullOf[uint8]()},
			want:   contract.StatusConstraintError,
		},
		{
			name:   "StepMode outside StepModeEnum",
			cmdID:  lvldef.CmdStepWithOnOff,
			fields: lvldef.StepRequest{StepMode: 9, TransitionTime: spec.NullOf[uint16]()},
			want:   contract.StatusConstraintError,
		},
		{
			name:   "a move rate of zero",
			cmdID:  lvldef.CmdMove,
			fields: map[uint8]any{0: uint64(lvldef.MoveModeUp), 1: uint64(0)},
			want:   contract.StatusInvalidCommand,
		},
		{
			name:   "MoveToLevel with no fields at all",
			cmdID:  lvldef.CmdMoveToLevel,
			fields: nil,
			want:   contract.StatusInvalidCommand,
		},
		{
			name:   "Step missing its mandatory StepSize",
			cmdID:  lvldef.CmdStep,
			fields: map[uint8]any{0: uint64(lvldef.StepModeUp)},
			want:   contract.StatusInvalidCommand,
		},
		{
			name:   "a payload shape the server cannot read",
			cmdID:  lvldef.CmdStop,
			fields: "not a command",
			want:   contract.StatusInvalidCommand,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			host := observedHost()
			srv := mustServer(levelcontrol.New(levelcontrol.PortConfig{Version: versiontest.Profile(), Source: host}))
			_, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), tc.cmdID, forCommand(tc.cmdID, tc.fields))
			wantStatus(t, err, tc.want)
			if len(host.calls) != 0 {
				t.Errorf("the port saw %v, but the command should not have reached it", host.calls)
			}
		})
	}
}

// TestWriteStatuses pins the attribute-write refusals: a read-only
// attribute, an attribute this server does not carry, and an Options bit
// whose feature is not advertised.
func TestWriteStatuses(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		attrID datatype.AttributeID
		value  any
		want   contract.Status
	}{
		{
			name:   "CurrentLevel is R V",
			attrID: lvldef.AttrCurrentLevel,
			value:  uint64(10),
			want:   contract.StatusUnsupportedWrite,
		},
		{
			name:   "OnOffTransitionTime is not served here",
			attrID: 0x0010,
			value:  uint64(10),
			want:   contract.StatusUnsupportedAttribute,
		},
		{
			name:   "CoupleColorTempToLevel needs the LT feature",
			attrID: lvldef.AttrOptions,
			value:  uint64(levelcontrol.OptionCoupleColorTempToLevel),
			want:   contract.StatusConstraintError,
		},
		{
			name:   "Options is not nullable",
			attrID: lvldef.AttrOptions,
			value:  nil,
			want:   contract.StatusConstraintError,
		},
		{
			name:   "OnLevel above maxLevel",
			attrID: lvldef.AttrOnLevel,
			value:  uint64(255),
			want:   contract.StatusConstraintError,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			host := observedHost()
			srv := mustServer(levelcontrol.New(levelcontrol.PortConfig{Version: versiontest.Profile(), Source: host}))
			wantStatus(t, func() error {
				_, err := srv.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), tc.attrID, tc.value)
				return err
			}(), tc.want)
			if len(host.optionSets) != 0 || len(host.onLevelSets) != 0 {
				t.Error("a rejected write still reached the port")
			}
		})
	}
}

// TestUnknownCommandIsUnsupported pins that an id outside the eight is
// refused rather than absorbed.
func TestUnknownCommandIsUnsupported(t *testing.T) {
	t.Parallel()

	srv := mustServer(levelcontrol.New(levelcontrol.PortConfig{Version: versiontest.Profile(), Source: observedHost()}))
	// 0x8 is MoveToClosestFrequency, which carries conformance "FQ".
	_, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x08, forCommand(0x08, nil))
	if specserver.StatusOf(err) != contract.StatusUnsupportedCommand {
		t.Fatalf("MoveToClosestFrequency without FQ: status %v (%v), want %v", specserver.StatusOf(err), err, contract.StatusUnsupportedCommand)
	}
}

// TestEffectiveOptions pins the temporary-bitmap rule: a set mask bit
// takes the bit from the override, a clear mask bit keeps the
// attribute's own bit.
func TestEffectiveOptions(t *testing.T) {
	t.Parallel()

	const on = levelcontrol.OptionExecuteIfOff

	tests := []struct {
		name                       string
		attr, mask, override, want uint8
	}{
		{name: "no mask keeps the attribute", attr: on, mask: 0, override: 0, want: on},
		{name: "mask takes the override on", attr: 0, mask: on, override: on, want: on},
		{name: "mask takes the override off", attr: on, mask: on, override: 0, want: 0},
		{
			name:     "an unadvertised bit never survives",
			attr:     levelcontrol.OptionCoupleColorTempToLevel,
			mask:     levelcontrol.OptionCoupleColorTempToLevel,
			override: levelcontrol.OptionCoupleColorTempToLevel,
			want:     0,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := levelcontrol.EffectiveOptions(tc.attr, tc.mask, tc.override); got != tc.want {
				t.Errorf("EffectiveOptions(%d, %d, %d) = %d, want %d", tc.attr, tc.mask, tc.override, got, tc.want)
			}
		})
	}
}

// TestSurfaceLists pins the three global lists the dispatcher builds
// from this server.
func TestSurfaceLists(t *testing.T) {
	t.Parallel()

	srv := mustServer(levelcontrol.New(levelcontrol.PortConfig{Version: versiontest.Profile(), Source: observedHost()}))

	wantAttrs := []datatype.AttributeID{lvldef.AttrCurrentLevel, lvldef.AttrMinLevel, lvldef.AttrMaxLevel, lvldef.AttrOptions, lvldef.AttrOnLevel}
	if got := srv.MatterDescribe().Attributes; !reflect.DeepEqual(got, wantAttrs) {
		t.Errorf("description Attributes = %v, want %v", got, wantAttrs)
	}

	wantCmds := []datatype.CommandID{0x00, 0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07}
	if got := srv.MatterDescribe().AcceptedCommands; !reflect.DeepEqual(got, wantCmds) {
		t.Errorf("description AcceptedCommands = %v, want %v", got, wantCmds)
	}
	if got := srv.MatterDescribe().GeneratedCommands; got != nil {
		t.Errorf("description GeneratedCommands = %v, want nil — every command is status-only", got)
	}
	if got := srv.MatterDescribe().Reportable; !reflect.DeepEqual(got, []datatype.AttributeID{lvldef.AttrCurrentLevel}) {
		t.Errorf("description Reportable = %v, want [CurrentLevel]", got)
	}
	if got := srv.MatterDescribe().ID; got != 0x0008 {
		t.Errorf("description ID = 0x%04X, want 0x0008", got)
	}
	if got := lvldef.Definition(versiontest.Profile()).Revision; got != snapshotRevision(lvldef.ClusterID) {
		t.Errorf("Revision() = %d, want the snapshot's %d", got, snapshotRevision(lvldef.ClusterID))
	}
}

// TestReportsOnlyAChange holds the server to matter.js
// packages/node/src/behavior/state/managed/Datasource.ts:1692-1696 at
// 2fc8945be (#noteIfChanged notes no change for an equal value) and the
// endpoint's DataVersion to :1672-1673 (a commit advances the version only
// `if (changes)`): a command that changes no attribute leaves CurrentLevel
// and reports nothing, one that changes it moves it and reports it once;
// a write that changes no attribute leaves the endpoint's version, one
// that changes an attribute advances it once.
func TestReportsOnlyAChange(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	lvl := uint8(100)
	srv, err := levelcontrol.New(levelcontrol.HeldConfig{
		Version:  versiontest.Profile(),
		Features: lvldef.FeatureOnOff | lvldef.FeatureLighting, CurrentLevel: &lvl,
		OnOff: offSwitch{},
	})
	if err != nil {
		t.Fatal(err)
	}
	reports := countChanges(t, srv)
	unchanged := func(what string, act func() error) {
		t.Helper()
		before, n := currentLevel(srv), reports.count()
		if err := act(); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		if got := currentLevel(srv); got != before || reports.count() != n {
			t.Errorf("%s changed nothing but moved CurrentLevel %v -> %v and reported %d changes", what, before, got, reports.count()-n)
		}
	}
	moved := func(what string, to uint8, act func() error) {
		t.Helper()
		n := reports.count()
		if err := act(); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		if got := currentLevel(srv); got != to || reports.count() != n+1 {
			t.Errorf("%s: CurrentLevel %v and %d change reports, want %d and one", what, got, reports.count()-n, to)
		}
	}
	invoke := func(cmd datatype.CommandID, fields any) func() error {
		return func() error { _, err := srv.MatterInvoke(ctx, cmd, forCommand(cmd, fields)); return err }
	}
	// A write goes through the dispatcher and is judged by the endpoint's
	// DataVersion, the one a controller is served ([serve]).
	e := serve(t, srv)
	writeUnchanged := func(what string, attr datatype.AttributeID, v any) {
		t.Helper()
		before := e.version()
		if changed, err := e.write(ctx, attr, v); err != nil || changed {
			t.Fatalf("%s: changed %v, %v; want unchanged", what, changed, err)
		}
		if got := e.version(); got != before {
			t.Errorf("%s changed nothing but advanced the endpoint's DataVersion %d -> %d", what, before, got)
		}
	}
	writeAdvanced := func(what string, attr datatype.AttributeID, v any) {
		t.Helper()
		before := e.version()
		if changed, err := e.write(ctx, attr, v); err != nil || !changed {
			t.Fatalf("%s: changed %v, %v; want changed", what, changed, err)
		}
		if got := e.version(); got != before+1 {
			t.Errorf("%s changed an attribute and advanced the endpoint's DataVersion %d -> %d, want one advance", what, before, got)
		}
	}
	unchanged("MoveToLevel the ExecuteIfOff gate refused", invoke(lvldef.CmdMoveToLevel, lvldef.MoveToLevelRequest{Level: 200, TransitionTime: spec.NullOf[uint16]()}))
	unchanged("Stop the ExecuteIfOff gate refused", invoke(lvldef.CmdStop, lvldef.StopRequest{}))
	execute := lvldef.MoveToLevelRequest{Level: 100, OptionsMask: lvldef.OptionsBitmap(levelcontrol.OptionExecuteIfOff), OptionsOverride: lvldef.OptionsBitmap(levelcontrol.OptionExecuteIfOff), TransitionTime: spec.NullOf[uint16]()}
	unchanged("MoveToLevel to the current level", invoke(lvldef.CmdMoveToLevel, execute))
	execute.Level = 150
	moved("MoveToLevel to a new level", 150, invoke(lvldef.CmdMoveToLevel, execute))

	writeAdvanced("an Options write of a new value", lvldef.AttrOptions, uint64(levelcontrol.OptionExecuteIfOff))
	writeUnchanged("an Options write of the same value", lvldef.AttrOptions, uint64(levelcontrol.OptionExecuteIfOff))
	writeAdvanced("an OnLevel write of a new value", lvldef.AttrOnLevel, uint64(64))
	writeUnchanged("an OnLevel write of the same value", lvldef.AttrOnLevel, uint64(64))
	writeAdvanced("a StartUpCurrentLevel write of a new value", lvldef.AttrStartUpCurrentLevel, uint64(20))
	writeUnchanged("a StartUpCurrentLevel write of the same value", lvldef.AttrStartUpCurrentLevel, uint64(20))
}

// offSwitch is an On/Off cluster that stays off.
type offSwitch struct{}

func (offSwitch) OnOff() bool                          { return false }
func (offSwitch) SetOnOff(context.Context, bool) error { return nil }

// snapshotRevision is the cluster's revision in the generated schema
// snapshot, 0 for a cluster it does not hold.
func snapshotRevision(id datatype.ClusterID) uint16 {
	rev, _ := schema.ClusterRevision(id)
	return rev
}
