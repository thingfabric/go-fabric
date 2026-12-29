// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package opstate_test

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/cluster/opstate"
	"thingfabric.dev/go-fabric/cluster/spec"
	opdef "thingfabric.dev/go-fabric/cluster/spec/operationalstate"
	rvcdef "thingfabric.dev/go-fabric/cluster/spec/rvcoperationalstate"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// device is a host appliance: it records the commands it receives and
// answers with reply; follow moves the server's state as the device
// would.
type device struct {
	mu     sync.Mutex
	cmds   []opstate.Command
	reply  opstate.ErrorState
	err    error
	srv    *opstate.Server
	follow map[opstate.Command]opstate.State
}

func (d *device) HandleOperationalCommand(ctx context.Context, cmd opstate.Command) (opstate.ErrorState, error) {
	d.mu.Lock()
	d.cmds = append(d.cmds, cmd)
	reply, err, srv, next := d.reply, d.err, d.srv, d.follow[cmd]
	d.mu.Unlock()
	if err == nil && reply.ID == opstate.ErrorNoError && srv != nil && next != 0 {
		_ = srv.SetOperationalState(ctx, next)
	}
	return reply, err
}

func (d *device) commands() []opstate.Command {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.cmds)
}

// recorder is an EventEmitter that keeps every event.
type recorder struct {
	mu     sync.Mutex
	events []emitted
}

type emitted struct {
	endpoint datatype.EndpointNumber
	cluster  datatype.ClusterID
	event    datatype.EventID
	data     any
	priority contract.EventPriority
}

func (r *recorder) MatterEmitEvent(_ context.Context, endpoint datatype.EndpointNumber, clusterID datatype.ClusterID, event datatype.EventID, data any, priority contract.EventPriority) {
	r.mu.Lock()
	r.events = append(r.events, emitted{endpoint, clusterID, event, data, priority})
	r.mu.Unlock()
}

func (r *recorder) all() []emitted {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.events)
}

// changes records every attribute-change notification.
type changes struct {
	mu   sync.Mutex
	seen [][]datatype.AttributeID
}

func (c *changes) record(_ context.Context, change contract.Change) {
	c.mu.Lock()
	c.seen = append(c.seen, change.Attributes)
	c.mu.Unlock()
}

func (c *changes) take() [][]datatype.AttributeID {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := c.seen
	c.seen = nil
	return out
}

var washerStates = []opstate.StateEntry{
	{ID: opstate.StateStopped},
	{ID: opstate.StateRunning},
	{ID: opstate.StatePaused},
	{ID: opstate.StateError},
	{ID: 0x80, Label: "Pre-soak"},
}

var rvcStates = []opstate.StateEntry{
	{ID: opstate.StateStopped},
	{ID: opstate.StateRunning},
	{ID: opstate.StatePaused},
	{ID: opstate.StateError},
	{ID: opstate.StateSeekingCharger},
	{ID: opstate.StateCharging},
	{ID: opstate.StateDocked},
}

var allBase = []datatype.CommandID{opdef.CmdPause, opdef.CmdStop, opdef.CmdStart, opdef.CmdResume}

func newWasher(t *testing.T, d *device, mutate func(*opstate.Config)) *opstate.Server {
	t.Helper()
	cfg := opstate.Config{Version: versiontest.Profile(), Handler: d, Commands: allBase, States: washerStates, State: opstate.StateStopped}
	if mutate != nil {
		mutate(&cfg)
	}
	srv, err := opstate.NewOperationalState(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if d != nil {
		d.srv = srv
	}
	return srv
}

func newRvc(t *testing.T, d *device, st opstate.State) *opstate.Server {
	t.Helper()
	srv, err := opstate.NewRvcOperationalState(opstate.Config{
		Version: versiontest.Profile(),
		Handler: d, Commands: []datatype.CommandID{opdef.CmdPause, opdef.CmdResume, rvcdef.CmdGoHome},
		States: rvcStates, State: st, DeviceType: opstate.DeviceTypeRoboticVacuumCleaner,
	})
	if err != nil {
		t.Fatal(err)
	}
	d.srv = srv
	return srv
}

func invoke(t *testing.T, srv *opstate.Server, cmd datatype.CommandID) opstate.ErrorID {
	t.Helper()
	resp, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), cmd, nil)
	if err != nil {
		t.Fatalf("invoke 0x%02X: %v", cmd, err)
	}
	// Each derivation answers with its own generated response, which
	// names its own cluster's response command.
	switch r := resp.(type) {
	case opdef.OperationalCommandResponse:
		return opstate.ErrorID(r.CommandResponseState.ErrorStateId)
	case rvcdef.OperationalCommandResponse:
		return opstate.ErrorID(r.CommandResponseState.ErrorStateId)
	}
	t.Fatalf("invoke 0x%02X answered %T", cmd, resp)
	return 0
}

func state(t *testing.T, srv *opstate.Server) opstate.State {
	t.Helper()
	v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), opdef.AttrOperationalState)
	return opstate.State(v.(uint8))
}

func TestNewServerRefusesInvalidConfigurations(t *testing.T) {
	t.Parallel()
	d := &device{}
	noErr := []opstate.StateEntry{{ID: opstate.StateStopped}}
	cases := []struct {
		name string
		rvc  bool
		cfg  opstate.Config
		want error
	}{
		{"GoHome on OperationalState", false, opstate.Config{Version: versiontest.Profile(), Handler: d, Commands: []datatype.CommandID{rvcdef.CmdGoHome}, States: washerStates}, opstate.ErrCommandNotAllowed},
		{"Start on RvcOperationalState", true, opstate.Config{Version: versiontest.Profile(), Handler: d, Commands: []datatype.CommandID{opdef.CmdStart, opdef.CmdStop}, States: rvcStates}, opstate.ErrCommandNotAllowed},
		{"commands without handler", false, opstate.Config{Version: versiontest.Profile(), Commands: []datatype.CommandID{opdef.CmdStop}, States: washerStates}, opstate.ErrNoHandler},
		{"Pause without Resume", false, opstate.Config{Version: versiontest.Profile(), Handler: d, Commands: []datatype.CommandID{opdef.CmdPause}, States: washerStates}, opstate.ErrPauseResume},
		{"Resume without Pause", false, opstate.Config{Version: versiontest.Profile(), Handler: d, Commands: []datatype.CommandID{opdef.CmdResume}, States: washerStates}, opstate.ErrPauseResume},
		{"Start without Stop", false, opstate.Config{Version: versiontest.Profile(), Handler: d, Commands: []datatype.CommandID{opdef.CmdStart}, States: washerStates}, opstate.ErrStartNeedsStop},
		{"no Error state", false, opstate.Config{Version: versiontest.Profile(), States: noErr}, opstate.ErrNoErrorState},
		{"RVC state on OperationalState", false, opstate.Config{Version: versiontest.Profile(), States: append(slices.Clone(washerStates), opstate.StateEntry{ID: opstate.StateDocked})}, opstate.ErrUnknownState},
		{"reserved state", true, opstate.Config{Version: versiontest.Profile(), States: append(slices.Clone(rvcStates), opstate.StateEntry{ID: 0x47})}, opstate.ErrUnknownState},
		{"duplicate state", false, opstate.Config{Version: versiontest.Profile(), States: append(slices.Clone(washerStates), opstate.StateEntry{ID: opstate.StateRunning})}, opstate.ErrDuplicateState},
		{"long label", false, opstate.Config{Version: versiontest.Profile(), States: append(slices.Clone(washerStates), opstate.StateEntry{ID: 0x81, Label: string(make([]byte, 65))})}, opstate.ErrTooLong},
		{"Stop without Stopped", false, opstate.Config{Version: versiontest.Profile(), Handler: d, Commands: []datatype.CommandID{opdef.CmdStop}, States: []opstate.StateEntry{{ID: opstate.StateError}}, State: opstate.StateError}, opstate.ErrStateMissing},
		{"GoHome without SeekingCharger", true, opstate.Config{Version: versiontest.Profile(), Handler: d, Commands: []datatype.CommandID{rvcdef.CmdGoHome}, States: washerStates[:4]}, opstate.ErrStateMissing},
		{"initial state not listed", false, opstate.Config{Version: versiontest.Profile(), States: washerStates, State: opstate.StateError + 1}, opstate.ErrStateNotListed},
		{"too many phases", false, opstate.Config{Version: versiontest.Profile(), States: washerStates, Phases: make([]string, 33), CurrentPhase: new(uint8)}, opstate.ErrPhaseList},
		{"long phase", false, opstate.Config{Version: versiontest.Profile(), States: washerStates, Phases: []string{string(make([]byte, 65))}, CurrentPhase: new(uint8)}, opstate.ErrTooLong},
		{"phases without current", false, opstate.Config{Version: versiontest.Profile(), States: washerStates, Phases: []string{"wash"}}, opstate.ErrCurrentPhase},
		{"current beyond phases", false, opstate.Config{Version: versiontest.Profile(), States: washerStates, Phases: []string{"wash"}, CurrentPhase: ptr(uint8(1))}, opstate.ErrCurrentPhase},
		{"RVC device type on OperationalState", false, opstate.Config{Version: versiontest.Profile(), States: washerStates, DeviceType: opstate.DeviceTypeRoboticVacuumCleaner}, opstate.ErrDeviceType},
		{"washer device type on RVC", true, opstate.Config{Version: versiontest.Profile(), States: rvcStates, DeviceType: opstate.DeviceTypeLaundryWasher}, opstate.ErrDeviceType},
	}
	for _, tc := range cases {
		build := opstate.NewOperationalState
		if tc.rvc {
			build = opstate.NewRvcOperationalState
		}
		if _, err := build(tc.cfg); !errors.Is(err, tc.want) {
			t.Errorf("%s: err = %v, want %v", tc.name, err, tc.want)
		}
	}
}

func ptr[T any](v T) *T { return &v }

func TestAttributesListsAndGlobals(t *testing.T) {
	t.Parallel()
	srv := newWasher(t, &device{}, nil)
	if got := srv.MatterDescribe().Attributes; !slices.Equal(got, []datatype.AttributeID{0, 1, 3, 4, 5}) {
		t.Errorf("AttributeList without CountdownTime = %v", got)
	}
	if got := srv.MatterDescribe().AcceptedCommands; !slices.Equal(got, []datatype.CommandID{0, 1, 2, 3}) {
		t.Errorf("AcceptedCommandList = %v", got)
	}
	if got := srv.MatterDescribe().GeneratedCommands; !slices.Equal(got, []datatype.CommandID{4}) {
		t.Errorf("GeneratedCommandList = %v", got)
	}
	if got := srv.MatterDescribe().Events; !slices.Equal(got, []datatype.EventID{0}) {
		t.Errorf("EventList = %v", got)
	}
	if got := srv.MatterDescribe().Reportable; slices.Contains(got, opdef.AttrCountdownTime) {
		t.Errorf("CountdownTime is reportable: %v", got)
	}
	if fm, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), spec.AttrFeatureMap); fm != uint32(0) {
		t.Errorf("FeatureMap = %v", fm)
	}
	if rev, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), spec.AttrClusterRevision); rev != opdef.Definition(versiontest.Profile()).Revision || opdef.Definition(versiontest.Profile()).Revision == 0 {
		t.Errorf("ClusterRevision = %v", rev)
	}
	if v, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), opdef.AttrCountdownTime); ok || v != nil {
		t.Errorf("CountdownTime read without the attribute: %v, %v", v, ok)
	}
	if _, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0F00); ok {
		t.Error("unknown attribute read")
	}
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), opdef.AttrPhaseList); v != nil {
		t.Errorf("PhaseList = %v, want null", v)
	}
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), opdef.AttrCurrentPhase); v != nil {
		t.Errorf("CurrentPhase = %v, want null", v)
	}
	v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), opdef.AttrOperationalStateList)
	list := v.([]opdef.OperationalStateStruct)
	if len(list) != 5 || list[0].OperationalStateLabel != nil ||
		!reflect.DeepEqual(list[4], opdef.OperationalStateStruct{OperationalStateId: 0x80, OperationalStateLabel: ptr("Pre-soak")}) {
		t.Errorf("OperationalStateList = %+v", list)
	}
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), opdef.AttrOperationalError); v != (opdef.ErrorStateStruct{}) {
		t.Errorf("OperationalError = %+v, want NoError", v)
	}

	// A status-only cluster without commands, with CountdownTime, a
	// washer device type that makes OperationCompletion mandatory.
	quiet, err := opstate.NewOperationalState(opstate.Config{
		Version: versiontest.Profile(),
		States:  washerStates, Attributes: []datatype.AttributeID{opdef.AttrCountdownTime}, DeviceType: opstate.DeviceTypeLaundryWasher,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := quiet.MatterDescribe().Attributes; !slices.Equal(got, []datatype.AttributeID{0, 1, 2, 3, 4, 5}) {
		t.Errorf("AttributeList with CountdownTime = %v", got)
	}
	if got := quiet.MatterDescribe().AcceptedCommands; len(got) != 0 {
		t.Errorf("AcceptedCommandList = %v", got)
	}
	if got := quiet.MatterDescribe().GeneratedCommands; len(got) != 0 {
		t.Errorf("GeneratedCommandList = %v", got)
	}
	if got := quiet.MatterDescribe().Events; !slices.Equal(got, []datatype.EventID{0, 1}) {
		t.Errorf("EventList for a LaundryWasher = %v", got)
	}
	if v, ok := quiet.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), opdef.AttrCountdownTime); !ok || v != nil {
		t.Errorf("CountdownTime = %v, %v, want null", v, ok)
	}
	if quiet.MatterDescribe().ID != opdef.ClusterID || quiet.MatterDataVersion() == 0 {
		t.Error("cluster id or data version")
	}
}

func TestWritesAreRefused(t *testing.T) {
	t.Parallel()
	srv := newWasher(t, &device{}, nil)
	var sce im.StatusCodeError
	if _, err := srv.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), opdef.AttrOperationalState, uint64(1)); !errors.As(err, &sce) || sce.MatterStatusCode() != contract.StatusUnsupportedWrite {
		t.Errorf("OperationalState write: %v", err)
	}
	if _, err := srv.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), opdef.AttrCountdownTime, uint64(1)); !errors.As(err, &sce) || sce.MatterStatusCode() != contract.StatusUnsupportedAttribute {
		t.Errorf("CountdownTime write without the attribute: %v", err)
	}
}

// TestCommandsFollowOperationalStateUtils walks matter.js's
// OperationalStateUtils.assertPause / assertResume and the
// specification's "already in that state" rule.
func TestCommandsFollowOperationalStateUtils(t *testing.T) {
	t.Parallel()
	cases := []struct {
		from     opstate.State
		cmd      datatype.CommandID
		want     opstate.ErrorID
		toDevice bool
	}{
		{opstate.StateStopped, opdef.CmdPause, opstate.ErrorCommandInvalidInState, false},
		{opstate.StateError, opdef.CmdPause, opstate.ErrorCommandInvalidInState, false},
		{opstate.StatePaused, opdef.CmdPause, opstate.ErrorNoError, false},
		{opstate.StateRunning, opdef.CmdPause, opstate.ErrorNoError, true},
		{0x80, opdef.CmdPause, opstate.ErrorNoError, true},
		{opstate.StateStopped, opdef.CmdResume, opstate.ErrorCommandInvalidInState, false},
		{opstate.StateError, opdef.CmdResume, opstate.ErrorCommandInvalidInState, false},
		{opstate.StateRunning, opdef.CmdResume, opstate.ErrorNoError, false},
		{opstate.StatePaused, opdef.CmdResume, opstate.ErrorNoError, true},
		{opstate.StateStopped, opdef.CmdStop, opstate.ErrorNoError, false},
		{opstate.StateRunning, opdef.CmdStop, opstate.ErrorNoError, true},
		{opstate.StateError, opdef.CmdStop, opstate.ErrorNoError, true},
		{opstate.StateRunning, opdef.CmdStart, opstate.ErrorNoError, false},
		{opstate.StateStopped, opdef.CmdStart, opstate.ErrorNoError, true},
	}
	for _, tc := range cases {
		d := &device{}
		srv := newWasher(t, d, func(c *opstate.Config) { c.State = tc.from })
		if got := invoke(t, srv, tc.cmd); got != tc.want {
			t.Errorf("command 0x%02X in state 0x%02X answered 0x%02X, want 0x%02X", tc.cmd, uint8(tc.from), uint8(got), uint8(tc.want))
		}
		if reached := len(d.commands()) == 1; reached != tc.toDevice {
			t.Errorf("command 0x%02X in state 0x%02X reached the device: %v, want %v", tc.cmd, uint8(tc.from), reached, tc.toDevice)
		}
	}
}

// TestRvcCommandsFollowOperationalStateUtils covers assertRvcPause,
// assertRvcResume and assertRvcGoHome.
func TestRvcCommandsFollowOperationalStateUtils(t *testing.T) {
	t.Parallel()
	cases := []struct {
		from     opstate.State
		cmd      datatype.CommandID
		want     opstate.ErrorID
		toDevice bool
	}{
		{opstate.StateCharging, opdef.CmdPause, opstate.ErrorCommandInvalidInState, false},
		{opstate.StateDocked, opdef.CmdPause, opstate.ErrorCommandInvalidInState, false},
		{opstate.StateStopped, opdef.CmdPause, opstate.ErrorCommandInvalidInState, false},
		{opstate.StateSeekingCharger, opdef.CmdPause, opstate.ErrorNoError, true},
		{opstate.StateSeekingCharger, opdef.CmdResume, opstate.ErrorCommandInvalidInState, false},
		{opstate.StateError, opdef.CmdResume, opstate.ErrorCommandInvalidInState, false},
		{opstate.StateCharging, opdef.CmdResume, opstate.ErrorNoError, true},
		{opstate.StateDocked, rvcdef.CmdGoHome, opstate.ErrorCommandInvalidInState, false},
		{opstate.StateCharging, rvcdef.CmdGoHome, opstate.ErrorCommandInvalidInState, false},
		{opstate.StateSeekingCharger, rvcdef.CmdGoHome, opstate.ErrorNoError, false},
		{opstate.StateRunning, rvcdef.CmdGoHome, opstate.ErrorNoError, true},
	}
	for _, tc := range cases {
		d := &device{}
		srv := newRvc(t, d, tc.from)
		if got := invoke(t, srv, tc.cmd); got != tc.want {
			t.Errorf("RVC command 0x%02X in state 0x%02X answered 0x%02X, want 0x%02X", tc.cmd, uint8(tc.from), uint8(got), uint8(tc.want))
		}
		if reached := len(d.commands()) == 1; reached != tc.toDevice {
			t.Errorf("RVC command 0x%02X in state 0x%02X reached the device: %v, want %v", tc.cmd, uint8(tc.from), reached, tc.toDevice)
		}
	}
	srv := newRvc(t, &device{}, opstate.StateRunning)
	if got := srv.MatterDescribe().AcceptedCommands; !slices.Equal(got, []datatype.CommandID{0x00, 0x03, 0x80}) {
		t.Errorf("RVC AcceptedCommandList = %v", got)
	}
	if got := srv.MatterDescribe().Events; !slices.Equal(got, []datatype.EventID{0, 1}) {
		t.Errorf("RVC EventList = %v, want OperationCompletion mandatory", got)
	}
	if srv.MatterDescribe().ID != rvcdef.ClusterID {
		t.Error("RVC cluster id")
	}
	if rev, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), spec.AttrClusterRevision); rev != rvcdef.Definition(versiontest.Profile()).Revision {
		t.Errorf("RVC revision %v", rev)
	}
}

func TestDeviceRepliesAndFailures(t *testing.T) {
	t.Parallel()
	d := &device{follow: map[opstate.Command]opstate.State{opstate.CommandStart: opstate.StateRunning}}
	srv := newWasher(t, d, nil)
	if got := invoke(t, srv, opdef.CmdStart); got != opstate.ErrorNoError || state(t, srv) != opstate.StateRunning {
		t.Fatalf("Start = 0x%02X, state 0x%02X", uint8(got), uint8(state(t, srv)))
	}
	// The device refuses: its ErrorState goes out as the response.
	d.reply = opstate.ErrorState{ID: opstate.ErrorUnableToStartOrResume, Details: "door open"}
	if err := srv.SetOperationalState(context.Background(), opstate.StateStopped); err != nil {
		t.Fatal(err)
	}
	resp, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), opdef.CmdStart, nil)
	if err != nil || !reflect.DeepEqual(resp.(opdef.OperationalCommandResponse).CommandResponseState,
		opdef.ErrorStateStruct{ErrorStateId: 1, ErrorStateDetails: ptr("door open")}) {
		t.Fatalf("refused Start = %+v, %v", resp, err)
	}
	// An undefined error state is the host's bug: FAILURE.
	d.reply = opstate.ErrorState{ID: opstate.ErrorStuck}
	var sce im.StatusCodeError
	if _, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), opdef.CmdStart, nil); !errors.As(err, &sce) || sce.MatterStatusCode() != contract.StatusFailure {
		t.Errorf("RVC error from a washer: %v", err)
	}
	// A device error fails the invoke.
	d.reply, d.err = opstate.ErrorState{}, errors.New("offline")
	if _, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), opdef.CmdStart, nil); err == nil {
		t.Error("a device error answered")
	}
	// Unknown and unsupported commands.
	for _, cmd := range []uint32{uint32(rvcdef.CmdGoHome), uint32(opdef.CmdOperationalCommandResponse), 0x42} {
		if _, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), datatype.CommandID(cmd), nil); !errors.As(err, &sce) || sce.MatterStatusCode() != contract.StatusUnsupportedCommand {
			t.Errorf("command 0x%02X: %v", cmd, err)
		}
	}
	stopOnly, err := opstate.NewOperationalState(opstate.Config{Version: versiontest.Profile(), Handler: d, Commands: []datatype.CommandID{opdef.CmdStop}, States: washerStates})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := stopOnly.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), opdef.CmdStart, nil); !errors.As(err, &sce) || sce.MatterStatusCode() != contract.StatusUnsupportedCommand {
		t.Errorf("Start on a Stop-only server: %v", err)
	}
}

// TestStateAndErrorReactors mirrors OperationalStateServer's reactors.
func TestStateAndErrorReactors(t *testing.T) {
	t.Parallel()
	srv := newWasher(t, &device{}, func(c *opstate.Config) { c.State = opstate.StateRunning })
	rec := &recorder{}
	srv.SetMatterEventEmitter(rec)
	srv.SetEndpoint(7)
	ch := &changes{}
	srv.OnAttributeChange(ch.record)

	if err := srv.SetOperationalState(context.Background(), opstate.StateDocked); !errors.Is(err, opstate.ErrStateNotListed) {
		t.Errorf("unlisted state: %v", err)
	}
	if err := srv.SetOperationalState(context.Background(), opstate.StateRunning); err != nil || len(ch.take()) != 0 {
		t.Errorf("setting the same state: %v", err)
	}
	if err := srv.SetOperationalError(context.Background(), opstate.ErrorState{ID: opstate.ErrorStuck}); !errors.Is(err, opstate.ErrUnknownError) {
		t.Errorf("RVC error on a washer: %v", err)
	}
	if err := srv.SetOperationalError(context.Background(), opstate.ErrorState{ID: 1, Details: string(make([]byte, 65))}); !errors.Is(err, opstate.ErrTooLong) {
		t.Errorf("long details: %v", err)
	}

	// An error moves the state to Error and emits the event, once.
	jam := opstate.ErrorState{ID: opstate.ErrorUnableToCompleteOperation, Details: "drain blocked"}
	if err := srv.SetOperationalError(context.Background(), jam); err != nil {
		t.Fatal(err)
	}
	if state(t, srv) != opstate.StateError {
		t.Errorf("state after an error = 0x%02X, want Error", uint8(state(t, srv)))
	}
	if got := ch.take(); len(got) != 1 || !slices.Equal(got[0], []datatype.AttributeID{opdef.AttrOperationalState, opdef.AttrOperationalError}) {
		t.Errorf("changes after an error = %v", got)
	}
	if err := srv.SetOperationalError(context.Background(), jam); err != nil {
		t.Fatal(err)
	}
	evs := rec.all()
	if len(evs) != 1 || evs[0].event != opdef.EventOperationalError || evs[0].priority != contract.EventPriorityCritical ||
		evs[0].endpoint != 7 || evs[0].cluster != opdef.ClusterID ||
		!reflect.DeepEqual(evs[0].data, opdef.OperationalErrorEvent{ErrorState: opdef.ErrorStateStruct{ErrorStateId: 2, ErrorStateDetails: ptr("drain blocked")}}) {
		t.Errorf("events = %+v, want one critical OperationalError", evs)
	}
	// Leaving Error clears the error.
	if err := srv.SetOperationalState(context.Background(), opstate.StateStopped); err != nil {
		t.Fatal(err)
	}
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), opdef.AttrOperationalError); v != (opdef.ErrorStateStruct{}) {
		t.Errorf("OperationalError after leaving Error = %+v", v)
	}
	if got := ch.take(); len(got) != 1 || !slices.Equal(got[0], []datatype.AttributeID{opdef.AttrOperationalState, opdef.AttrOperationalError}) {
		t.Errorf("changes after leaving Error = %v", got)
	}
	// Setting NoError does not move the state and emits nothing.
	if err := srv.SetOperationalError(context.Background(), opstate.ErrorState{ID: 0x80, Label: "Lid"}); err != nil {
		t.Fatal(err)
	}
	if err := srv.SetOperationalError(context.Background(), opstate.ErrorState{}); err != nil {
		t.Fatal(err)
	}
	if state(t, srv) != opstate.StateError || len(rec.all()) != 2 {
		t.Errorf("state 0x%02X, %d events", uint8(state(t, srv)), len(rec.all()))
	}
	// An Error state entered with NoError, then left: nothing to clear.
	if err := srv.SetOperationalState(context.Background(), opstate.StateRunning); err != nil {
		t.Fatal(err)
	}
	if got := ch.take(); !slices.Equal(got[len(got)-1], []datatype.AttributeID{opdef.AttrOperationalState}) {
		t.Errorf("last change = %v", got)
	}
}

func TestPhases(t *testing.T) {
	t.Parallel()
	srv := newWasher(t, &device{}, func(c *opstate.Config) {
		c.Phases, c.CurrentPhase = []string{"pre-soak", "rinse"}, ptr(uint8(1))
	})
	ch := &changes{}
	srv.OnAttributeChange(ch.record)
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), opdef.AttrPhaseList); !slices.Equal(v.([]string), []string{"pre-soak", "rinse"}) {
		t.Errorf("PhaseList = %v", v)
	}
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), opdef.AttrCurrentPhase); v != uint8(1) {
		t.Errorf("CurrentPhase = %v", v)
	}
	if err := srv.SetCurrentPhase(context.Background(), ptr(uint8(2))); !errors.Is(err, opstate.ErrCurrentPhase) {
		t.Errorf("out-of-bounds phase: %v", err)
	}
	if err := srv.SetCurrentPhase(context.Background(), nil); !errors.Is(err, opstate.ErrCurrentPhase) {
		t.Errorf("null phase with a list: %v", err)
	}
	if err := srv.SetCurrentPhase(context.Background(), ptr(uint8(1))); err != nil || len(ch.take()) != 0 {
		t.Errorf("same phase: %v", err)
	}
	if err := srv.SetCurrentPhase(context.Background(), ptr(uint8(0))); err != nil {
		t.Fatal(err)
	}
	if got := ch.take(); len(got) != 1 || !slices.Equal(got[0], []datatype.AttributeID{opdef.AttrCurrentPhase}) {
		t.Errorf("changes = %v", got)
	}
	// A new list and phase together.
	if err := srv.SetPhaseList(context.Background(), []string{"wash", "rinse", "spin"}, ptr(uint8(2))); err != nil {
		t.Fatal(err)
	}
	if got := ch.take(); len(got) != 1 || !slices.Equal(got[0], []datatype.AttributeID{opdef.AttrPhaseList, opdef.AttrCurrentPhase}) {
		t.Errorf("changes = %v", got)
	}
	if err := srv.SetPhaseList(context.Background(), []string{"wash"}, ptr(uint8(1))); !errors.Is(err, opstate.ErrCurrentPhase) {
		t.Errorf("phase beyond the new list: %v", err)
	}
	// An empty list nulls CurrentPhase, whatever was asked.
	if err := srv.SetPhaseList(context.Background(), []string{}, ptr(uint8(0))); err != nil {
		t.Fatal(err)
	}
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), opdef.AttrCurrentPhase); v != nil {
		t.Errorf("CurrentPhase with an empty list = %v", v)
	}
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), opdef.AttrPhaseList); v == nil || len(v.([]string)) != 0 {
		t.Errorf("PhaseList = %#v, want an empty list", v)
	}
	if err := srv.SetCurrentPhase(context.Background(), ptr(uint8(0))); !errors.Is(err, opstate.ErrCurrentPhase) {
		t.Errorf("phase with an empty list: %v", err)
	}
	// Empty to null: the list changes, the phase does not.
	if err := srv.SetPhaseList(context.Background(), nil, nil); err != nil {
		t.Fatal(err)
	}
	if got := ch.take(); len(got) != 2 || !slices.Equal(got[1], []datatype.AttributeID{opdef.AttrPhaseList}) {
		t.Errorf("changes = %v", got)
	}
	if err := srv.SetPhaseList(context.Background(), nil, nil); err != nil || len(ch.take()) != 0 {
		t.Errorf("same null list: %v", err)
	}
	if err := srv.SetPhaseList(context.Background(), make([]string, 33), nil); !errors.Is(err, opstate.ErrPhaseList) {
		t.Errorf("33 phases: %v", err)
	}
}

func TestOperationCompletion(t *testing.T) {
	t.Parallel()
	srv := newWasher(t, &device{}, nil)
	if err := srv.EmitOperationCompletion(context.Background(), opstate.OperationCompletion{}); !errors.Is(err, opstate.ErrEventNotDeclared) {
		t.Errorf("undeclared event: %v", err)
	}
	srv = newWasher(t, &device{}, func(c *opstate.Config) { c.Events = []datatype.EventID{opdef.EventOperationCompletion} })
	if err := srv.EmitOperationCompletion(context.Background(), opstate.OperationCompletion{}); !errors.Is(err, specserver.ErrNotMounted) {
		t.Errorf("without an emitter: %v, want ErrNotMounted", err)
	}
	rec := &recorder{}
	srv.SetMatterEventEmitter(rec)
	srv.SetEndpoint(1) // events go out on the endpoint the server is mounted on
	if err := srv.EmitOperationCompletion(context.Background(), opstate.OperationCompletion{Code: opstate.ErrorStuck}); !errors.Is(err, opstate.ErrUnknownError) {
		t.Errorf("RVC code on a washer: %v", err)
	}
	total := &spec.Nullable[uint32]{Value: 3600}
	if err := srv.EmitOperationCompletion(context.Background(), opstate.OperationCompletion{Code: opstate.ErrorNoError, TotalOperationalTime: total}); err != nil {
		t.Fatal(err)
	}
	evs := rec.all()
	if len(evs) != 1 || evs[0].event != opdef.EventOperationCompletion || evs[0].priority != contract.EventPriorityInfo ||
		evs[0].data.(opdef.OperationCompletionEvent).TotalOperationalTime != total {
		t.Errorf("events = %+v", evs)
	}
}

func TestCountdownTimeLimits(t *testing.T) {
	t.Parallel()
	srv := newWasher(t, &device{}, nil)
	if err := srv.SetCountdownTime(context.Background(), ptr(uint32(1))); !errors.Is(err, opstate.ErrCountdownTime) {
		t.Errorf("CountdownTime not served: %v", err)
	}
	srv = newWasher(t, &device{}, func(c *opstate.Config) { c.Attributes = []datatype.AttributeID{opdef.AttrCountdownTime} })
	if err := srv.SetCountdownTime(context.Background(), ptr(opstate.CountdownTimeMax+1)); !errors.Is(err, opstate.ErrCountdownTime) {
		t.Errorf("above 259200: %v", err)
	}
	if err := srv.SetCountdownTime(context.Background(), ptr(opstate.CountdownTimeMax)); err != nil {
		t.Fatal(err)
	}
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), opdef.AttrCountdownTime); v != opstate.CountdownTimeMax {
		t.Errorf("CountdownTime = %v", v)
	}
}

// TestMatterWriteRefusesEveryWrite: the server stores no written
// value, so a write reports no change and answers the definition's refusal.
func TestMatterWriteRefusesEveryWrite(t *testing.T) {
	t.Parallel()
	srv := newWasher(t, &device{}, nil)
	changedIDs, err := srv.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), opdef.AttrOperationalState, uint8(0))
	changed := len(changedIDs) > 0
	if changed || err == nil {
		t.Errorf("MatterWrite = %v, %v; want false and a refusal", changed, err)
	}
}

// TestOneEmitPathWhileUnmounted: both public ways to the
// OperationCompletion event answer an unmounted server with
// specserver.ErrNotMounted, and SetOperationalError — a setter — keeps its
// attributes and drops the event it cannot emit yet, through the same
// path. Once mounted, all three emit on the server's endpoint.
func TestOneEmitPathWhileUnmounted(t *testing.T) {
	t.Parallel()
	srv := newWasher(t, &device{}, func(c *opstate.Config) { c.Events = []datatype.EventID{opdef.EventOperationCompletion} })
	rec := &recorder{}
	srv.SetMatterEventEmitter(rec)
	if err := srv.EmitOperationCompletion(context.Background(), opstate.OperationCompletion{}); !errors.Is(err, specserver.ErrNotMounted) {
		t.Errorf("EmitOperationCompletion unmounted: %v, want ErrNotMounted", err)
	}
	if err := srv.EmitEvent(context.Background(), opdef.EventOperationCompletion, opdef.OperationCompletionEvent{}); !errors.Is(err, specserver.ErrNotMounted) {
		t.Errorf("EmitEvent unmounted: %v, want ErrNotMounted", err)
	}
	if err := srv.SetOperationalError(context.Background(), opstate.ErrorState{ID: opstate.ErrorUnableToStartOrResume}); err != nil {
		t.Errorf("SetOperationalError unmounted: %v", err)
	}
	if v, _ := srv.MatterRead(context.Background(), opdef.AttrOperationalState); v != uint8(opstate.StateError) {
		t.Errorf("OperationalState after the error = %v, want Error", v)
	}
	if evs := rec.all(); len(evs) != 0 {
		t.Errorf("events while unmounted: %+v, want none", evs)
	}
	srv.SetEndpoint(4)
	if err := srv.SetOperationalError(context.Background(), opstate.ErrorState{ID: opstate.ErrorNoError}); err != nil {
		t.Fatal(err)
	}
	if err := srv.SetOperationalError(context.Background(), opstate.ErrorState{ID: opstate.ErrorUnableToCompleteOperation}); err != nil {
		t.Fatal(err)
	}
	if err := srv.EmitOperationCompletion(context.Background(), opstate.OperationCompletion{}); err != nil {
		t.Fatal(err)
	}
	if err := srv.EmitEvent(context.Background(), opdef.EventOperationCompletion, opdef.OperationCompletionEvent{}); err != nil {
		t.Fatal(err)
	}
	evs := rec.all()
	if len(evs) != 3 || evs[0].event != opdef.EventOperationalError {
		t.Fatalf("events once mounted: %+v, want OperationalError and two OperationCompletion", evs)
	}
	for _, e := range evs {
		if e.endpoint != 4 {
			t.Errorf("event %+v not on the mounted endpoint 4", e)
		}
	}
}
