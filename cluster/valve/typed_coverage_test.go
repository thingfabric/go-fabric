// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package valve_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"

	valvedef "thingfabric.dev/go-fabric/cluster/spec/valveconfigurationandcontrol"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/cluster/valve"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/paritytest"
	"thingfabric.dev/go-fabric/internal/specbase"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// eventLog is an EventEmitter that keeps every event it is handed.
type eventLog struct {
	mu     sync.Mutex
	events []loggedEvent
}

type loggedEvent struct {
	endpoint datatype.EndpointNumber
	cluster  datatype.ClusterID
	event    datatype.EventID
	data     any
	priority contract.EventPriority
}

func (l *eventLog) MatterEmitEvent(_ context.Context, endpoint datatype.EndpointNumber, clusterID datatype.ClusterID, event datatype.EventID, data any, priority contract.EventPriority) {
	l.mu.Lock()
	l.events = append(l.events, loggedEvent{endpoint, clusterID, event, data, priority})
	l.mu.Unlock()
}

func (l *eventLog) all() []loggedEvent {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.events)
}

// refusingDefaultHost is a host whose DefaultOpenDuration write fails.
type refusingDefaultHost struct {
	*fakeHost
	err error
}

func (h *refusingDefaultHost) SetDefaultOpenDuration(context.Context, *uint32) error { return h.err }

// TestSetAttributesRefusesEveryValue: the state is the StateSource's.
func TestSetAttributesRefusesEveryValue(t *testing.T) {
	t.Parallel()

	srv := mustServer(valve.New(valve.Config{Version: versiontest.Profile(), Source: fullyObservedHost()}))
	if err := srv.SetAttributes(context.Background(), specbase.Values(nil)); err != nil {
		t.Errorf("SetAttributes(specbase.Values(nil)) = %v, want nil", err)
	}
	err := srv.SetAttributes(context.Background(), specbase.Values{valvedef.AttrCurrentState: uint8(valvedef.ValveStateOpen)})
	if !errors.Is(err, specserver.ErrNotHeld) {
		t.Fatalf("SetAttributes = %v, want ErrNotHeld", err)
	}
	if !strings.Contains(err.Error(), "0x") {
		t.Errorf("error %q does not name the attribute", err)
	}
}

// TestHandleReplacesTheCommands: a host handler takes Open, nil hands it
// back, and a command the cluster does not accept is refused.
func TestHandleReplacesTheCommands(t *testing.T) {
	t.Parallel()

	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	host := fullyObservedHost()
	srv := mustServer(valve.New(valve.Config{Version: versiontest.Profile(), Source: host}))
	calls := 0
	if err := srv.Handle(valvedef.CmdClose, func(context.Context, any) (any, error) {
		calls++
		return nil, errors.New("handler refused")
	}); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if _, err := srv.MatterInvoke(ctx, valvedef.CmdClose, nil); err == nil || calls != 1 || host.closeCalls != 0 {
		t.Errorf("host handler: err %v, calls %d, port closes %d; want the handler's error only", err, calls, host.closeCalls)
	}
	if err := srv.Handle(valvedef.CmdClose, nil); err != nil {
		t.Fatalf("Handle(nil): %v", err)
	}
	if _, err := srv.MatterInvoke(ctx, valvedef.CmdClose, nil); err != nil || host.closeCalls != 1 {
		t.Errorf("after nil: err %v, port closes %d; want the server's own handling", err, host.closeCalls)
	}
	if err := srv.Handle(0x42, func(context.Context, any) (any, error) { return nil, nil }); !errors.Is(err, specserver.ErrNotAccepted) {
		t.Errorf("Handle(0x42) = %v, want ErrNotAccepted", err)
	}
}

// TestEmitReachesTheEmitterOfADeclaredEvent: an event Config.Events
// declares goes out at the definition's priority, one it does not is
// refused, and an id outside the definition declares nothing.
func TestEmitReachesTheEmitterOfADeclaredEvent(t *testing.T) {
	t.Parallel()

	srv := mustServer(valve.New(valve.Config{Version: versiontest.Profile(), Source: fullyObservedHost(), Events: []datatype.EventID{valvedef.EventValveFault}}))
	if got := srv.MatterDescribe().Events; !slices.Equal(got, []datatype.EventID{valvedef.EventValveFault}) {
		t.Fatalf("description Events = %v, want [ValveFault]", got)
	}
	// Without an emitter a declared event is not emitted: the server is not
	// in the topology.
	if err := srv.EmitEvent(context.Background(), valvedef.EventValveFault, nil); !errors.Is(err, specserver.ErrNotMounted) {
		t.Errorf("EmitEvent without an emitter = %v, want ErrNotMounted", err)
	}
	log := &eventLog{}
	srv.SetMatterEventEmitter(log)
	srv.SetEndpoint(4)
	data := valvedef.ValveFaultEvent{}
	if err := srv.EmitEvent(context.Background(), valvedef.EventValveFault, data); err != nil {
		t.Fatalf("Emit(ValveFault) = %v", err)
	}
	got := log.all()
	if len(got) != 1 || got[0].endpoint != 4 || got[0].event != valvedef.EventValveFault || got[0].cluster != valvedef.ClusterID {
		t.Errorf("emitted %+v, want one ValveFault of the valve cluster on endpoint 4", got)
	}
	if err := srv.EmitEvent(context.Background(), valvedef.EventValveStateChanged, nil); !errors.Is(err, specserver.ErrNotEmitted) {
		t.Errorf("Emit(ValveStateChanged) = %v, want ErrNotEmitted", err)
	}

	// An event id the definition lacks is refused with the valid ones
	// beside it, not dropped with them.
	if _, err := valve.New(valve.Config{Version: versiontest.Profile(), Source: fullyObservedHost(), Events: []datatype.EventID{valvedef.EventValveStateChanged, 0x99}}); !errors.Is(err, valve.ErrSelection) {
		t.Errorf("an unknown event id: %v, want ErrSelection", err)
	}
}

// TestSetBeforeWriteVetoesTheDefaultOpenDurationWrite: the veto refuses a
// controller's write before the source takes it, and nil removes it.
func TestSetBeforeWriteVetoesTheDefaultOpenDurationWrite(t *testing.T) {
	t.Parallel()

	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	host := fullyObservedHost()
	srv := mustServer(valve.New(valve.Config{Version: versiontest.Profile(), Source: host}))
	veto := errors.New("vetoed")
	var seen uint32
	srv.SetBeforeWrite(func(_ context.Context, attrID datatype.AttributeID, _ any) error {
		seen = uint32(attrID)
		return veto
	})
	if _, err := srv.MatterWrite(ctx, valvedef.AttrDefaultOpenDuration, uint64(90)); !errors.Is(err, veto) {
		t.Fatalf("MatterWrite = %v, want the veto", err)
	}
	if datatype.AttributeID(seen) != valvedef.AttrDefaultOpenDuration || len(host.defaultSets) != 0 {
		t.Errorf("veto saw 0x%04X, port saw %d writes; want the veto only", seen, len(host.defaultSets))
	}
	srv.SetBeforeWrite(nil)
	if _, err := srv.MatterWrite(ctx, valvedef.AttrDefaultOpenDuration, uint64(90)); err != nil || len(host.defaultSets) != 1 {
		t.Errorf("after removing the veto: err %v, port writes %d", err, len(host.defaultSets))
	}
}

// TestWriteNeedsAWorkingPort: without a port, or with one that refuses,
// the write fails and the data version stays.
func TestWriteNeedsAWorkingPort(t *testing.T) {
	t.Parallel()

	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	none := mustServer(valve.New(valve.Config{Version: versiontest.Profile()}))
	before := none.MatterDataVersion()
	if _, err := none.MatterWrite(ctx, valvedef.AttrDefaultOpenDuration, uint64(90)); err == nil || !strings.Contains(err.Error(), "no host port") {
		t.Errorf("write without a port = %v, want a missing-port error", err)
	}
	refused := errors.New("device offline")
	srv := mustServer(valve.New(valve.Config{Version: versiontest.Profile(), Source: &refusingDefaultHost{fakeHost: fullyObservedHost(), err: refused}}))
	srvBefore := srv.MatterDataVersion()
	if _, err := srv.MatterWrite(ctx, valvedef.AttrDefaultOpenDuration, uint64(90)); !errors.Is(err, refused) {
		t.Errorf("write to a refusing port = %v, want the port's error", err)
	}
	if none.MatterDataVersion() != before || srv.MatterDataVersion() != srvBefore {
		t.Error("a failed write moved the data version")
	}
}

// TestCommandsNeedAPort: Close and Open without a port are refused.
func TestCommandsNeedAPort(t *testing.T) {
	t.Parallel()

	srv := mustServer(valve.New(valve.Config{Version: versiontest.Profile()}))
	for _, cmd := range []datatype.CommandID{valvedef.CmdOpen, valvedef.CmdClose} {
		if _, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), cmd, nil); err == nil || !strings.Contains(err.Error(), "no host port") {
			t.Errorf("command 0x%02X without a port = %v", cmd, err)
		}
	}
}

// TestUnobservedPortReadsNull: without a port every attribute reads null.
func TestNoPortReadsNull(t *testing.T) {
	t.Parallel()

	srv := mustServer(valve.New(valve.Config{Version: versiontest.Profile()}))
	for _, id := range []datatype.AttributeID{
		valvedef.AttrOpenDuration, valvedef.AttrDefaultOpenDuration, valvedef.AttrRemainingDuration,
		valvedef.AttrCurrentState, valvedef.AttrTargetState,
	} {
		if v, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), id); !ok || v != nil {
			t.Errorf("MatterRead(0x%04X) = %v, %v; want null", id, v, ok)
		}
	}
}

// TestOpenReadsTheTagMapsDurations: the wire payload carries the duration
// in whatever unsigned width the controller chose, which the definition
// decodes ([invokeWire]); a value that is no uint32 is refused there, the
// zero one by the "min 1" constraint. The tag map handed over as it is no
// longer read.
func TestOpenReadsTheTagMapsDurations(t *testing.T) {
	t.Parallel()

	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	for _, tc := range []struct {
		name string
		in   any
		want uint32
	}{
		{"uint8", uint8(5), 5},
		{"uint16", uint16(500), 500},
		{"uint32", uint32(70000), 70000},
		{"uint64", uint64(80000), 80000},
	} {
		host := fullyObservedHost()
		srv := mustServer(valve.New(valve.Config{Version: versiontest.Profile(), Source: host}))
		if _, err := invokeWire(ctx, srv, valvedef.CmdOpen, map[uint8]any{0: tc.in}); err != nil {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		if len(host.openCalls) != 1 || host.openCalls[0].OpenDuration == nil || host.openCalls[0].OpenDuration.Value != tc.want {
			t.Errorf("%s: the port saw %+v, want OpenDuration %d", tc.name, host.openCalls, tc.want)
		}
	}

	for _, tc := range []struct {
		name string
		in   any
	}{
		{"negative", int8(-1)},
		{"beyond uint32", uint64(1) << 40},
		{"a string", "ten"},
		{"zero", uint8(0)},
	} {
		host := fullyObservedHost()
		srv := mustServer(valve.New(valve.Config{Version: versiontest.Profile(), Source: host}))
		if _, err := invokeWire(ctx, srv, valvedef.CmdOpen, map[uint8]any{0: tc.in}); err == nil || len(host.openCalls) != 0 {
			t.Errorf("%s: %v, port saw %+v; want a refusal", tc.name, err, host.openCalls)
		}
	}

	// A payload without the duration is the default opening; a payload of
	// another type is refused.
	host := fullyObservedHost()
	srv := mustServer(valve.New(valve.Config{Version: versiontest.Profile(), Source: host}))
	if _, err := invokeWire(ctx, srv, valvedef.CmdOpen, map[uint8]any{}); err != nil || len(host.openCalls) != 1 || host.openCalls[0].OpenDuration != nil {
		t.Errorf("an empty payload: err %v, port saw %+v", err, host.openCalls)
	}
	for _, fields := range []any{"fast", map[uint8]any{0: uint64(5)}} {
		if _, err := srv.MatterInvoke(ctx, valvedef.CmdOpen, fields); statusOf(t, err) != contract.StatusInvalidCommand || !strings.Contains(err.Error(), "map") && !strings.Contains(err.Error(), "string") {
			t.Errorf("a %T payload: %v, want INVALID_COMMAND naming the type", fields, err)
		}
	}
}

// invokeWire invokes cmd on srv as the bridge does: a tag map stands for
// the payload a controller sends, decoded through the
// ValveConfigurationAndControl definition first
// ([paritytest.WireRequest]), whose refusal answers the command; any
// other value is handed over as it is.
func invokeWire(ctx context.Context, srv *valve.Server, cmd datatype.CommandID, fields any) (any, error) {
	if m, ok := fields.(map[uint8]any); ok {
		req, err := paritytest.WireRequest(valvedef.Definition(versiontest.Profile()), cmd, m)
		if err != nil {
			return nil, err
		}
		fields = req
	}
	return srv.MatterInvoke(ctx, cmd, fields)
}

// TestCommandAdvancesTheDataVersion: a Close advances the server's own
// data version.
func TestCommandAdvancesTheDataVersion(t *testing.T) {
	t.Parallel()

	srv := mustServer(valve.New(valve.Config{Version: versiontest.Profile(), Source: fullyObservedHost()}))
	before := srv.MatterDataVersion()
	if _, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), valvedef.CmdClose, nil); err != nil {
		t.Fatal(err)
	}
	if srv.MatterDataVersion() == before {
		t.Errorf("server version %d (was %d)", srv.MatterDataVersion(), before)
	}
}

// TestReportableAttributes: the four that move while the valve runs.
func TestReportableAttributes(t *testing.T) {
	t.Parallel()

	got := mustServer(valve.New(valve.Config{Version: versiontest.Profile()})).MatterDescribe().Reportable
	want := []datatype.AttributeID{valvedef.AttrOpenDuration, valvedef.AttrRemainingDuration, valvedef.AttrCurrentState, valvedef.AttrTargetState}
	if !slices.Equal(got, want) {
		t.Errorf("description Reportable = %v, want %v", got, want)
	}
}

// TestChangeNotifierWithoutASource: a source that notifies nothing, or no
// source, gives a no-op unsubscribe and never calls back; a nil callback
// still moves the data version.
func TestChangeNotifierWithoutASource(t *testing.T) {
	t.Parallel()

	for _, srv := range []*valve.Server{
		mustServer(valve.New(valve.Config{Version: versiontest.Profile()})),
		mustServer(valve.New(valve.Config{Version: versiontest.Profile(), Source: fullyObservedHost()})),
	} {
		called := false
		unsub := srv.OnMatterValueChanged(func(context.Context) { called = true })
		if unsub == nil {
			t.Fatal("nil unsubscribe")
		}
		unsub()
		if called {
			t.Error("callback ran for a source without a notifier")
		}
	}

	src := &notifyingHost{fakeHost: fullyObservedHost()}
	srv := mustServer(valve.New(valve.Config{Version: versiontest.Profile(), Source: src}))
	before := srv.MatterDataVersion()
	srv.OnMatterValueChanged(nil)
	src.cb(context.Background())
	if srv.MatterDataVersion() == before {
		t.Error("a change with no callback did not move the data version")
	}
}

// TestOpenWithAnUnservedTargetLevelNamesTheConstraint: a TargetLevel on a
// valve without Level is a CONSTRAINT_ERROR whose message says why, and a
// valve without TimeSync needs no Matter time.
func TestOpenWithAnUnservedTargetLevelNamesTheConstraint(t *testing.T) {
	t.Parallel()
	srv := mustServer(valve.New(valve.Config{Version: versiontest.Profile(), Source: fullyObservedHost()}))
	level := uint8(50)
	_, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), valvedef.CmdOpen, valvedef.OpenRequest{TargetLevel: &level})
	if err == nil || statusOf(t, err) != contract.StatusConstraintError || !strings.Contains(err.Error(), "TargetLevel") {
		t.Errorf("Open TargetLevel without LVL = %v, want a CONSTRAINT_ERROR naming TargetLevel", err)
	}
	if srv.RequiresMatterTime() {
		t.Error("RequiresMatterTime = true for a valve without TimeSync")
	}
}
