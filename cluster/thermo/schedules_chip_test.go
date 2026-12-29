// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2025-2026 Project CHIP Authors, Apache-2.0.

// MatterScheduleConfiguration, a port of connectedhomeip's cases of
// src/app/clusters/thermostat-server/tests/TestThermostatClusterSchedules.cpp
// at 043d5633: those the ports of matter.js's three Schedules suites
// (schedules_*_parity_matterjs_test.go) do not hold, or hold without a
// SchedulePort. They are the attributes
// and commands served, the counts and ScheduleTypes read, the SchedulePort's
// answers, the pending list a peer reads during its write, the field
// sizes, and a second peer's write. chip's fixture (:38-98) is a HEAT+MSCH
// thermostat with NumberOfSchedules 2, NumberOfScheduleTransitions 4,
// NumberOfScheduleTransitionPerDay 2 and one schedule type, Heat, of two
// schedules supporting names and setpoints; its delegate is the SchedulePort,
// its SeedBuiltInSchedule a configured schedule — with one transition, as the
// constraint of ScheduleStruct's Transitions ("1 to
// numberOfScheduleTransitions") asks of a schedule the device supplies.
//
// Not ported: SetActiveScheduleRequestPropagatesDelegateGetError
// (TestThermostatClusterSchedules.cpp:796) — the active handle is the
// server's state, not read through the port — and
// AppendPendingScheduleRejectsTooManyTransitionsHardCap (:646), chip's
// owned-storage capacity rather than a rule. Nor are the cases of a delegate
// whose lookup fails, as schedules, schedule types and presets are the
// server's own state here: PrecommitFailsWhenGetScheduleAtIndexErrors,
// PrecommitFailsWhenMatchingPendingScheduleLookupErrors,
// AppendPendingScheduleFailsWhenScheduleTypeLookupErrors,
// PrecommitPresetsFailsWhenScheduleInUseLookupErrors and the two
// AppendPendingSchedule cases of a failing name or preset lookup.
package thermo_test

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/cluster/spec"
	tdef "thingfabric.dev/go-fabric/cluster/spec/thermostat"
	"thingfabric.dev/go-fabric/cluster/thermo"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/fabrictestseam"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// mschConfig is chip's ThermostatSchedulesTestFixture
// (TestThermostatClusterSchedules.cpp:81-99) on the module's default limits.
func mschConfig(edit ...func(*thermo.ThermostatConfig)) thermo.ThermostatConfig {
	cfg := thermo.DefaultThermostatConfig(versiontest.Profile())
	cfg.Features = tdef.FeatureHeating | tdef.FeatureMatterScheduleConfiguration
	perDay := uint8(2)
	cfg.ScheduleTypes = []tdef.ScheduleTypeStruct{{
		SystemMode: tdef.SystemModeHeat, NumberOfSchedules: 2,
		ScheduleTypeFeatures: tdef.ScheduleTypeFeaturesSupportsNames | tdef.ScheduleTypeFeaturesSupportsSetpoints,
	}}
	cfg.NumberOfSchedules, cfg.NumberOfScheduleTransitions, cfg.NumberOfScheduleTransitionPerDay = 2, 4, &perDay
	for _, e := range edit {
		e(&cfg)
	}
	return cfg
}

// heatTransition is chip's MakeScheduleTransition
// (TestThermostatClusterSchedules.cpp:42-49): heating to 20.00 °C at minute
// on day.
func heatTransition(minute uint16, day tdef.ScheduleDayOfWeekBitmap) tdef.ScheduleTransitionStruct {
	heat := int16(2000)
	return tdef.ScheduleTransitionStruct{DayOfWeek: day, TransitionTime: minute, HeatingSetpoint: &heat}
}

// builtInSchedule is chip's SeedBuiltInSchedule (ThermostatTestCommon.h:712-722)
// with handle {b}, and one transition.
func builtInSchedule(b byte) tdef.ScheduleStruct {
	return tdef.ScheduleStruct{
		ScheduleHandle: spec.ValueOf([]byte{b}), SystemMode: tdef.SystemModeHeat,
		Transitions: []tdef.ScheduleTransitionStruct{heatTransition(0, tdef.ScheduleDayOfWeekMonday)},
		BuiltIn:     spec.ValueOf(true),
	}
}

// withSchedules seeds the configured schedules.
func withSchedules(list ...tdef.ScheduleStruct) func(*thermo.ThermostatConfig) {
	return func(cfg *thermo.ThermostatConfig) { cfg.Schedules = list }
}

func newMSCH(t *testing.T, cfg thermo.ThermostatConfig) *thermo.ThermostatServer {
	t.Helper()
	srv, err := thermo.NewThermostat(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return srv
}

// recordingSchedulePort records the port's calls and refuses each with
// setErr / commitErr.
type recordingSchedulePort struct {
	mu        sync.Mutex
	active    [][]byte
	commits   [][]tdef.ScheduleStruct
	setErr    error
	commitErr error
}

func (r *recordingSchedulePort) SetActiveSchedule(_ context.Context, handle []byte) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.active = append(r.active, handle)
	return r.setErr
}

func (r *recordingSchedulePort) CommitSchedules(_ context.Context, schedules []tdef.ScheduleStruct) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.commits = append(r.commits, schedules)
	return r.commitErr
}

func (r *recordingSchedulePort) activeCalls() [][]byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.active)
}

func (r *recordingSchedulePort) commitCalls() [][]tdef.ScheduleStruct {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.commits)
}

// eventRecorder is a contract.EventEmitter that keeps every event.
type eventRecorder struct {
	mu     sync.Mutex
	events []uint32
}

func (e *eventRecorder) MatterEmitEvent(_ context.Context, _ datatype.EndpointNumber, _ datatype.ClusterID, event datatype.EventID, _ any, _ contract.EventPriority) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.events = append(e.events, uint32(event))
}

func invokeSetActiveSchedule(srv *thermo.ThermostatServer, handle []byte) error {
	ctx := im.WithCommandPath(context.Background(), im.ConcreteCommandPath{Endpoint: 1, Cluster: tdef.ClusterID, Command: tdef.CmdSetActiveScheduleRequest})
	_, err := srv.MatterInvoke(ctx, tdef.CmdSetActiveScheduleRequest, tdef.SetActiveScheduleRequestRequest{ScheduleHandle: handle})
	return err
}

func statusOfErr(t *testing.T, err error) contract.Status {
	t.Helper()
	var sc im.StatusCodeError
	if !errors.As(err, &sc) {
		t.Fatalf("error %v carries no IM status", err)
	}
	return sc.MatterStatusCode()
}

// TestChipSchedulesAttributePresentWhenFeatureEnabled ports
// SchedulesAttributePresentWhenFeatureEnabled
// (TestThermostatClusterSchedules.cpp:101-114), with the rest of the MSCH
// surface: the six attributes and SetActiveScheduleRequest and AtomicRequest
// accepted.
func TestChipSchedulesAttributePresentWhenFeatureEnabled(t *testing.T) {
	t.Parallel()
	srv := newMSCH(t, mschConfig())
	attrs := srv.MatterDescribe().Attributes
	for _, id := range []datatype.AttributeID{
		tdef.AttrScheduleTypes, tdef.AttrNumberOfSchedules, tdef.AttrNumberOfScheduleTransitions,
		tdef.AttrNumberOfScheduleTransitionPerDay, tdef.AttrActiveScheduleHandle, tdef.AttrSchedules,
	} {
		if !slices.Contains(attrs, id) {
			t.Errorf("attribute 0x%04X not in AttributeList", id)
		}
	}
	accepted := srv.MatterDescribe().AcceptedCommands
	for _, id := range []datatype.CommandID{tdef.CmdSetActiveScheduleRequest, tdef.CmdAtomicRequest} {
		if !slices.Contains(accepted, id) {
			t.Errorf("command 0x%02X not accepted: %v", id, accepted)
		}
	}
}

// TestChipReadNumberOfSchedulesAndTransitions ports
// ReadNumberOfSchedulesAndTransitions
// (TestThermostatClusterSchedules.cpp:116-137); a null per-day limit reads
// null.
func TestChipReadNumberOfSchedulesAndTransitions(t *testing.T) {
	t.Parallel()
	srv := newMSCH(t, mschConfig())
	for id, want := range map[datatype.AttributeID]any{
		tdef.AttrNumberOfSchedules: uint8(2), tdef.AttrNumberOfScheduleTransitions: uint8(4), tdef.AttrNumberOfScheduleTransitionPerDay: uint8(2),
	} {
		if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), id); v != want {
			t.Errorf("attribute 0x%04X = %v, want %v", id, v, want)
		}
	}
	unlimited := newMSCH(t, mschConfig(func(cfg *thermo.ThermostatConfig) { cfg.NumberOfScheduleTransitionPerDay = nil }))
	if v, ok := unlimited.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tdef.AttrNumberOfScheduleTransitionPerDay); !ok || v != nil {
		t.Errorf("NumberOfScheduleTransitionPerDay = %v, %v; want null", v, ok)
	}
}

// TestChipActiveScheduleHandleDefaultsToNull ports
// ActiveScheduleHandleDefaultsToNull
// (TestThermostatClusterSchedules.cpp:139-151).
func TestChipActiveScheduleHandleDefaultsToNull(t *testing.T) {
	t.Parallel()
	srv := newMSCH(t, mschConfig())
	if v, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tdef.AttrActiveScheduleHandle); !ok || v != nil {
		t.Errorf("ActiveScheduleHandle = %v, %v; want null", v, ok)
	}
}

// TestChipSetActiveScheduleRequestSucceedsAndGeneratesEvent ports
// SetActiveScheduleRequestSucceedsAndGeneratesEvent
// (TestThermostatClusterSchedules.cpp:170-197): the port switches the device,
// the handle is stored and reported (chip's IsAttributeDirty). chip's test
// enables Events (TEVT), this case does not: without it chip generates no
// event either (ThermostatClusterEvents.cpp:189-195), so ActiveScheduleChange
// stays out of the EventList and nothing is emitted.
func TestChipSetActiveScheduleRequestSucceedsAndGeneratesEvent(t *testing.T) {
	t.Parallel()
	port := &recordingSchedulePort{}
	srv := newMSCH(t, mschConfig(withSchedules(builtInSchedule(0x01)), func(cfg *thermo.ThermostatConfig) { cfg.SchedulePort = port }))
	events := &eventRecorder{}
	srv.SetMatterEventEmitter(events)
	rec := recordHoldChanges(t, srv)
	if err := invokeSetActiveSchedule(srv, []byte{0x01}); err != nil {
		t.Fatal(err)
	}
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tdef.AttrActiveScheduleHandle); !bytes.Equal(v.([]byte), []byte{0x01}) {
		t.Errorf("ActiveScheduleHandle = %v, want 01", v)
	}
	if got := port.activeCalls(); len(got) != 1 || !bytes.Equal(got[0], []byte{0x01}) {
		t.Errorf("port calls %v, want [01]", got)
	}
	if got := rec.attrs(contract.OriginHostSet); !slices.Contains(got, tdef.AttrActiveScheduleHandle) {
		t.Errorf("ActiveScheduleHandle not reported: %v", got)
	}
	events.mu.Lock()
	n := len(events.events)
	events.mu.Unlock()
	if n != 0 {
		t.Errorf("%d events emitted without TEVT", n)
	}
}

// TestChipSetActiveScheduleRequestPropagatesDelegateSetError ports
// SetActiveScheduleRequestPropagatesDelegateSetError
// (TestThermostatClusterSchedules.cpp:776-794): the port's refusal answers
// the command (its status, FAILURE without one) and the handle stays.
func TestChipSetActiveScheduleRequestPropagatesDelegateSetError(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		err  error
		want contract.Status
	}{
		{"plain error is FAILURE", errors.New("radio timeout"), contract.StatusFailure},
		{"status passes through", spec.Errorf(contract.StatusBusy, "device busy"), contract.StatusBusy},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			port := &recordingSchedulePort{setErr: c.err}
			srv := newMSCH(t, mschConfig(withSchedules(builtInSchedule(0x01)), func(cfg *thermo.ThermostatConfig) { cfg.SchedulePort = port }))
			if got := statusOfErr(t, invokeSetActiveSchedule(srv, []byte{0x01})); got != c.want {
				t.Errorf("status %s, want %s", got, c.want)
			}
			if h := srv.ActiveScheduleHandle(); h != nil {
				t.Errorf("ActiveScheduleHandle = %x after a refusal, want null", h)
			}
		})
	}
}

// TestChipReadScheduleTypesReturnsConfiguredTypes ports
// ReadScheduleTypesReturnsConfiguredTypes
// (TestThermostatClusterSchedules.cpp:515-531).
func TestChipReadScheduleTypesReturnsConfiguredTypes(t *testing.T) {
	t.Parallel()
	srv := newMSCH(t, mschConfig())
	v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tdef.AttrScheduleTypes)
	types, _ := v.(spec.List[tdef.ScheduleTypeStruct])
	if len(types) != 1 || types[0].SystemMode != tdef.SystemModeHeat {
		t.Errorf("ScheduleTypes = %+v, want one Heat type", v)
	}
}

// chipSchedule is chip's MakeSchedule
// (TestThermostatClusterSchedules.cpp:57-68) with a null handle and BuiltIn:
// a new Heat schedule with one transition.
func chipSchedule(transitions ...tdef.ScheduleTransitionStruct) tdef.ScheduleStruct {
	if len(transitions) == 0 {
		transitions = []tdef.ScheduleTransitionStruct{heatTransition(0, tdef.ScheduleDayOfWeekMonday)}
	}
	return tdef.ScheduleStruct{
		ScheduleHandle: spec.NullOf[[]byte](), SystemMode: tdef.SystemModeHeat,
		Transitions: transitions, BuiltIn: spec.NullOf[bool](),
	}
}

// chipThermostat commissions the chip fixture with cfg's edits.
func chipThermostat(t *testing.T, edit ...func(*thermo.ThermostatConfig)) *thermostatPair {
	t.Helper()
	return commissionedThermostat(t, func(*fabrictest.Site) thermo.ThermostatConfig { return mschConfig(edit...) })
}

// chipWrite writes Schedules from q and returns the first status other
// than SUCCESS, SUCCESS when every chunk succeeded.
func (p *thermostatPair) chipWrite(t *testing.T, q *fabrictest.Pair, list []tdef.ScheduleStruct) contract.Status {
	t.Helper()
	ctx := parityCtx(t)
	ia, err := fabrictestseam.PairOf(q).Connect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var statuses interaction.WriteStatuses
	err = p.site.Run(ctx, func(ctx context.Context) error {
		var werr error
		statuses, werr = ia.Write(ctx, []interaction.WriteRequest{{Path: p.attrPath(tdef.AttrSchedules), Value: spec.List[tdef.ScheduleStruct](list)}}, interaction.WriteOptions{})
		return werr
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range statuses {
		if s.Status != contract.StatusSuccess {
			return s.Status
		}
	}
	return contract.StatusSuccess
}

func wantWrite(t *testing.T, got, want contract.Status) {
	t.Helper()
	if got != want {
		t.Errorf("write status %s, want %s", got, want)
	}
}

func wantCommit(t *testing.T, got tdef.AtomicResponse, command, attr contract.Status) {
	t.Helper()
	if got.StatusCode != command || len(got.AttributeStatus) != 1 || got.AttributeStatus[0].StatusCode != attr {
		t.Errorf("AtomicResponse %+v, want command %d, Schedules %d", got, command, attr)
	}
}

// TestChipThermostatSchedulesWrite holds the write cases of chip's suite,
// with the SchedulePort where the case is about the delegate.
func TestChipThermostatSchedulesWrite(t *testing.T) {
	t.Run("BeginWriteSeedsPendingSchedulesFromExistingList (:214)", func(t *testing.T) {
		// The peer holding the write reads the stored list until it writes
		// (matter.js's schedules getter falls back to the stored value
		// without a pending one, ThermostatServer.ts:3222-3243 at 2fc8945be).
		p := chipThermostat(t, withSchedules(builtInSchedule(0x01)))
		p.atomic(t, p.pair, beginWrite, schedulesAttribute)
		pending := p.readSchedules(t, p.pair)
		if len(pending) != 1 || pending[0].SystemMode != tdef.SystemModeHeat || !bytes.Equal(pending[0].ScheduleHandle.Value, []byte{0x01}) {
			t.Errorf("pending %+v, want the built-in schedule 01", pending)
		}
	})

	t.Run("PrecommitSucceedsWhenBuiltInScheduleIsPreserved (:254)", func(t *testing.T) {
		p := chipThermostat(t, withSchedules(builtInSchedule(0x01)))
		p.atomic(t, p.pair, beginWrite, schedulesAttribute)
		wantCommit(t, p.atomic(t, p.pair, commitWrite, schedulesAttribute), contract.StatusSuccess, contract.StatusSuccess)
		if got := p.srv.Schedules(); len(got) != 1 {
			t.Errorf("schedules %+v, want the built-in one", got)
		}
	})

	for _, c := range []struct {
		name string
		edit func(*tdef.ScheduleStruct)
	}{
		{"AppendPendingScheduleRejectsOversizedHandle (:293)", func(s *tdef.ScheduleStruct) { s.ScheduleHandle = spec.ValueOf(make([]byte, 17)) }},
		{"AppendPendingScheduleRejectsOversizedPresetHandle (:603)", func(s *tdef.ScheduleStruct) { h := make([]byte, 17); s.PresetHandle = &h }},
		{"AppendPendingScheduleRejectsOversizedTransitionPresetHandle (:624)", func(s *tdef.ScheduleStruct) {
			h := make([]byte, 17)
			s.Transitions[0].PresetHandle = &h
		}},
		{"AppendPendingScheduleRejectsInvalidSystemMode (:672)", func(s *tdef.ScheduleStruct) { s.SystemMode = 0xFF }},
		{"AppendPendingScheduleRejectsMissingOrOutOfRangeSetpoint (:998) missing", func(s *tdef.ScheduleStruct) { s.Transitions[0].HeatingSetpoint = nil }},
		{"AppendPendingScheduleRejectsMissingOrOutOfRangeSetpoint (:998) out of range", func(s *tdef.ScheduleStruct) {
			v := int16(5000)
			s.Transitions[0].HeatingSetpoint = &v
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := chipThermostat(t)
			p.atomic(t, p.pair, beginWrite, schedulesAttribute)
			sc := chipSchedule()
			c.edit(&sc)
			wantWrite(t, p.chipWrite(t, p.pair, []tdef.ScheduleStruct{sc}), contract.StatusConstraintError)
		})
	}

	t.Run("FullAtomicWriteRoundTripAppendsAndCommitsNewSchedule (:471)", func(t *testing.T) {
		port := &recordingSchedulePort{}
		p := chipThermostat(t, func(cfg *thermo.ThermostatConfig) { cfg.SchedulePort = port })
		p.atomic(t, p.pair, beginWrite, schedulesAttribute)
		wantWrite(t, p.chipWrite(t, p.pair, []tdef.ScheduleStruct{chipSchedule()}), contract.StatusSuccess)
		wantCommit(t, p.atomic(t, p.pair, commitWrite, schedulesAttribute), contract.StatusSuccess, contract.StatusSuccess)
		got := p.srv.Schedules()
		if len(got) != 1 || len(got[0].ScheduleHandle.Value) != 16 {
			t.Fatalf("schedules %+v, want one with an issued 16-byte handle", got)
		}
		if commits := port.commitCalls(); len(commits) != 1 || !bytes.Equal(commits[0][0].ScheduleHandle.Value, got[0].ScheduleHandle.Value) {
			t.Errorf("port commits %+v, want the stored list", commits)
		}
	})

	t.Run("RollbackWriteClearsPendingScheduleList (:495)", func(t *testing.T) {
		port := &recordingSchedulePort{}
		p := chipThermostat(t, withSchedules(builtInSchedule(0x01)), func(cfg *thermo.ThermostatConfig) { cfg.SchedulePort = port })
		p.atomic(t, p.pair, beginWrite, schedulesAttribute)
		wantWrite(t, p.chipWrite(t, p.pair, []tdef.ScheduleStruct{builtInSchedule(0x01), chipSchedule()}), contract.StatusSuccess)
		if r := p.atomic(t, p.pair, rollbackWrite, schedulesAttribute); r.StatusCode != contract.StatusSuccess {
			t.Fatalf("RollbackWrite answered %+v", r)
		}
		if got := p.srv.Schedules(); len(got) != 1 {
			t.Errorf("schedules %+v after the rollback, want the stored one", got)
		}
		if n := len(port.commitCalls()); n != 0 {
			t.Errorf("the rollback reached the port %d times", n)
		}
	})

	t.Run("ReadSchedulesDuringAtomicWriteReturnsPendingList (:533)", func(t *testing.T) {
		p := chipThermostat(t)
		p.atomic(t, p.pair, beginWrite, schedulesAttribute)
		wantWrite(t, p.chipWrite(t, p.pair, []tdef.ScheduleStruct{chipSchedule()}), contract.StatusSuccess)
		if pending := p.readSchedules(t, p.pair); len(pending) != 1 {
			t.Errorf("pending %+v, want one schedule", pending)
		}
		if got := p.srv.Schedules(); len(got) != 0 {
			t.Errorf("stored schedules %+v during the write, want none", got)
		}
	})

	t.Run("WriteToSchedulesFromDifferentNodeDuringAtomicWriteIsInvalidInState (:558)", func(t *testing.T) {
		// matter.js answers another peer's Schedules write INVALID_IN_STATE
		// (AtomicWriteHandler.ts:54-56, :474-479).
		p := chipThermostat(t)
		p.atomic(t, p.pair, beginWrite, schedulesAttribute)
		q := p.secondPeer(t)
		wantWrite(t, p.chipWrite(t, q, []tdef.ScheduleStruct{chipSchedule()}), contract.StatusInvalidInState)
	})

	t.Run("AppendItemListOperationAppendsSingleSchedule (:581)", func(t *testing.T) {
		p := chipThermostat(t)
		p.atomic(t, p.pair, beginWrite, schedulesAttribute)
		wantWrite(t, p.chipWrite(t, p.pair, []tdef.ScheduleStruct{}), contract.StatusSuccess)
		wantWrite(t, p.chipWrite(t, p.pair, []tdef.ScheduleStruct{chipSchedule(), chipSchedule()}), contract.StatusSuccess)
		if pending := p.readSchedules(t, p.pair); len(pending) != 2 {
			t.Errorf("pending %+v, want two schedules", pending)
		}
	})

	t.Run("CommitFailsWhenDelegateCommitReturnsError (:821)", func(t *testing.T) {
		port := &recordingSchedulePort{commitErr: errors.New("device storage full")}
		p := chipThermostat(t, func(cfg *thermo.ThermostatConfig) { cfg.SchedulePort = port })
		changes := recordThermostatChanges(p.srv)
		p.atomic(t, p.pair, beginWrite, schedulesAttribute)
		wantWrite(t, p.chipWrite(t, p.pair, []tdef.ScheduleStruct{chipSchedule()}), contract.StatusSuccess)
		wantCommit(t, p.atomic(t, p.pair, commitWrite, schedulesAttribute), contract.StatusFailure, contract.StatusFailure)
		if got := p.srv.Schedules(); len(got) != 0 {
			t.Errorf("schedules %+v after a refused commit", got)
		}
		if changes.count(tdef.AttrSchedules) != 0 {
			t.Error("Schedules reported after a refused commit")
		}
	})
}
