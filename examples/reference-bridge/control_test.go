// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2022-2023 Project CHIP Authors, Apache-2.0.

package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
	"testing/synctest"
	"time"

	smokedef "thingfabric.dev/go-fabric/cluster/spec/smokecoalarm"
	"thingfabric.dev/go-fabric/datatype"

	opdef "thingfabric.dev/go-fabric/cluster/spec/operationalstate"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/device"
)

// TestAppPipeCommandsReachTheDevices drives every app-pipe command the
// daemon documents through the same parser the FIFO feeds, against a
// mounted fleet, and checks each lands on its device. An unknown command
// is refused, never ignored.
func TestAppPipeCommandsReachTheDevices(t *testing.T) {
	f, _ := startFleetBridge(t)
	lines := []string{
		`{"Name":"SimulateMultiPress","EndpointId":20,"MultiPressNumPresses":1}`,
		`{"Name":"SimulateLongPress","EndpointId":20}`,
		`{"Name":"SimulateMultiPress","EndpointId":20,"ButtonId":1,"MultiPressPressedTimeMillis":1,"MultiPressReleasedTimeMillis":1,"MultiPressNumPresses":3}`,
		`{"Name":"SimulateSwitchIdle","EndpointId":20}`,
		`{"Name":"SetBooleanState","EndpointId":19,"NewState":false}`,
		`{"Name":"SetOccupancy","EndpointId":18,"Occupancy":1}`,
		`{"Name":"SetSensorValue","Device":"humidity","Value":61.5}`,
		`{"Name":"SetSensorValue","Device":"flow","Value":2.25}`,
		`{"Name":"SetLocalTemperature","Value":2230}`,
		`{"Name":"SetLockJammed","Jammed":true}`,
		`{"Name":"PumpEvent","Event":"DryRunning"}`,
		`{"Name":"SetValveState","Value":1}`,
		`{"Name":"SetSelectorMode","Value":2}`,
		`{"Name":"SetSpeakerLevel","Value":42}`,
		`{"Name":"SetUnmounted","EndpointId":9,"Unmounted":1}`,
		`{"Name":"LongPress","EndpointId":9,"NewPosition":0}`,
		`{"Name":"OperationalStateChange","Device":"Generic","Operation":"Start"}`,
		`{"Name":"OperationalStateChange","Device":"Generic","Operation":"OnFault","Param":1}`,
		`{"Name":"OperationCompletion"}`,
		`{"Name":"ErrorEvent","Error":"Stuck"}`,
		`{"Name":"Docked"}`,
		`{"Name":"NotACommand"}`,
		`not json`,
	}
	var logs bytes.Buffer
	readPipe(t.Context(), f, strings.NewReader(strings.Join(lines, "\n")), slog.New(slog.NewTextHandler(&logs, nil)))
	out := logs.String()
	if got := strings.Count(out, "apppipe.applied"); got != len(lines)-2 {
		t.Errorf("%d commands applied, want %d\n%s", got, len(lines)-2, out)
	}
	if got := strings.Count(out, "apppipe.error"); got != 2 {
		t.Errorf("%d commands refused, want 2 (the unknown name and the malformed line)\n%s", got, out)
	}
	if v := f.humidity.reading(); v != 61.5 {
		t.Errorf("humidity = %v", v)
	}
	if f.contact.state() {
		t.Error("contact still closed")
	}
	if st := f.smoke.SmokeCOState(t.Context()); !st.Unmounted || st.ExpressedState != smokedef.ExpressedStateInoperative || !st.TestInProgress {
		t.Errorf("smoke alarm after SetUnmounted and LongPress = %+v, want unmounted, inoperative and testing", st)
	}
	if !f.lock.IsJammed(t.Context()) {
		t.Error("lock not jammed")
	}
	if lvl, _ := f.speaker.CurrentLevel(t.Context()); lvl != 42 {
		t.Errorf("speaker level = %d", lvl)
	}
	if err := f.applyPipeCommand(t.Context(), pipeCommand{Name: "Bogus"}); !errors.Is(err, errUnknownPipeCommand) {
		t.Errorf("unknown command error = %v", err)
	}
}

// TestSmokeTestEventTriggers maps CHIP's SmokeCoAlarm trigger codes onto
// the alarm the way CHIP's smoke-co-alarm app does, and refuses a code it
// does not implement.
func TestSmokeTestEventTriggers(t *testing.T) {
	f, _ := startFleetBridge(t)
	cases := []struct {
		trigger uint64
		check   func(smokedef.State) bool
	}{
		{triggerForceSmokeCritical, func(s smokedef.State) bool { return s.SmokeState == smokedef.AlarmStateCritical }},
		{triggerClearSmoke, func(s smokedef.State) bool { return s.SmokeState == smokedef.AlarmStateNormal }},
		{triggerForceCOWarning, func(s smokedef.State) bool { return s.CoState == smokedef.AlarmStateWarning }},
		{triggerForceLowBatteryCrit, func(s smokedef.State) bool { return s.BatteryAlert == smokedef.AlarmStateCritical }},
		{triggerClearBatteryLevelLow, func(s smokedef.State) bool { return s.BatteryAlert == smokedef.AlarmStateNormal }},
		{triggerForceSilence, func(s smokedef.State) bool { return s.DeviceMuted == smokedef.MuteStateMuted }},
		{triggerClearSilence, func(s smokedef.State) bool { return s.DeviceMuted == smokedef.MuteStateNotMuted }},
		// A critical alarm cannot be muted (TC-SMOKECO-2.5 step 55).
		{triggerForceSmokeCritical, func(s smokedef.State) bool { return s.SmokeState == smokedef.AlarmStateCritical }},
		{triggerForceSilence, func(s smokedef.State) bool { return s.DeviceMuted == smokedef.MuteStateNotMuted }},
		{triggerClearSmoke, func(s smokedef.State) bool { return s.SmokeState == smokedef.AlarmStateNormal }},
		{triggerForceMalfunction, func(s smokedef.State) bool { return s.HardwareFaultAlert }},
		{triggerForceEndOfLife, func(s smokedef.State) bool { return s.EndOfServiceAlert == smokedef.EndOfServiceExpired }},
		{triggerForceContaminationHigh, func(s smokedef.State) bool { return s.ContaminationState == smokedef.ContaminationStateCritical }},
		{triggerForceSensitivityLow, func(s smokedef.State) bool { return s.SmokeSensitivityLevel == smokedef.SensitivityLow }},
		{triggerForceUnmounted, func(s smokedef.State) bool { return s.Unmounted }},
		// The endpoint bits CHIP clears (clearEndpointInEventTrigger).
		{triggerForceSmokeInterconnect | 0x0000_0009_0000_0000, func(s smokedef.State) bool { return s.InterconnectSmokeAlarm == smokedef.AlarmStateWarning }},
	}
	for _, tc := range cases {
		if err := f.testEventTrigger(context.Background(), tc.trigger); err != nil {
			t.Errorf("trigger 0x%016X: %v", tc.trigger, err)
			continue
		}
		if !tc.check(f.smoke.SmokeCOState(t.Context())) {
			t.Errorf("trigger 0x%016X left %+v", tc.trigger, f.smoke.SmokeCOState(t.Context()))
		}
	}
	for _, generic := range []uint64{triggerGeneric, triggerGenericAlias} {
		if err := f.testEventTrigger(context.Background(), generic); err != nil {
			t.Errorf("generic trigger 0x%016X: %v", generic, err)
		}
	}
	if err := f.testEventTrigger(context.Background(), 0x1234); err == nil {
		t.Error("an unknown trigger was accepted")
	}
	if err := f.washer.reportError(t.Context(), opdef.ErrorStateUnableToStartOrResume); err != nil {
		t.Errorf("washer error: %v", err)
	}
}

// TestWasherFaultBlocksStart: a fault reported through the app pipe blocks
// Start and Resume with UnableToStartOrResume until a NoError fault clears
// it and resumes the cycle — matter.js AllClustersTestInstance.ts OnFault
// with TestOperationalStateServer's startBlocked (TC-OPSTATE-2.2 step 17).
func TestWasherFaultBlocksStart(t *testing.T) {
	f, _ := startFleetBridge(t)
	one, zero := uint8(2), uint8(0)
	if err := f.applyPipeCommand(t.Context(), pipeCommand{Name: "OperationalStateChange", Device: "Generic", Operation: "OnFault", Param: &one}); err != nil {
		t.Fatalf("OnFault 2: %v", err)
	}
	got, err := f.washer.Start(context.Background())
	if err != nil || got.ErrorStateId != opdef.ErrorStateUnableToStartOrResume {
		t.Fatalf("Start after a fault = %+v, %v; want UnableToStartOrResume", got, err)
	}
	if err := f.applyPipeCommand(t.Context(), pipeCommand{Name: "OperationalStateChange", Device: "Generic", Operation: "OnFault", Param: &zero}); err != nil {
		t.Fatalf("OnFault 0: %v", err)
	}
	got, err = f.washer.Start(context.Background())
	if err != nil || got.ErrorStateId != opdef.ErrorStateNoError {
		t.Fatalf("Start after the fault cleared = %+v, %v; want NoError", got, err)
	}
	f.washer.stopCountdown()
}

// TestSmokeSelfTestEndsOnItsOwn: the self-test a SelfTestRequest or the
// test button starts ends after smokeSelfTestDuration (TC-SMOKECO-2.4).
func TestSmokeSelfTestEndsOnItsOwn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := newDemoSmokeAlarm("selftest")
		if err := a.SelfTest(context.Background()); err != nil {
			t.Fatal(err)
		}
		if !a.SmokeCOState(t.Context()).TestInProgress {
			t.Fatal("self-test did not start")
		}
		time.Sleep(smokeSelfTestDuration)
		synctest.Wait()
		if a.SmokeCOState(t.Context()).TestInProgress {
			t.Fatal("self-test still in progress after its duration")
		}
	})
}

// TestWasherStopReportsTheCycleTimes: the countdown stops at zero with the
// cycle still running, and the Stop that ends it emits OperationCompletion
// with the running and paused seconds (TC-OPSTATE-2.5 steps 11-13).
func TestWasherStopReportsTheCycleTimes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newDemoWasher("cycle")
		if _, err := w.device(t.Context(), bridged("washer", w.name)); err != nil {
			t.Fatal(err)
		}
		events := &eventCapture{}
		w.ops.Underlying().(contract.EventReceiver).SetMatterEventEmitter(events)
		w.ops.Underlying().(contract.EndpointReceiver).SetEndpoint(1) // mounted, as the bridge mounts it
		ctx := context.Background()
		if got, err := w.Start(ctx); err != nil || got.ErrorStateId != opdef.ErrorStateNoError {
			t.Fatalf("Start = %+v, %v", got, err)
		}
		time.Sleep(washCycleSeconds*time.Second + time.Second)
		synctest.Wait()
		if v := w.ops.Get(ctx).OperationalState; v != opdef.OperationalStateRunning {
			t.Errorf("OperationalState after the countdown = %v, want still Running", v)
		}
		// A pause of 10 s counts into the total and into PausedTime.
		if _, err := w.Pause(ctx); err != nil {
			t.Fatal(err)
		}
		time.Sleep(10 * time.Second)
		if _, err := w.Resume(ctx); err != nil {
			t.Fatal(err)
		}
		if got, err := w.Stop(ctx); err != nil || got.ErrorStateId != opdef.ErrorStateNoError {
			t.Fatalf("Stop = %+v, %v", got, err)
		}
		if v := w.ops.Get(ctx).OperationalState; v != opdef.OperationalStateStopped {
			t.Errorf("OperationalState after Stop = %v, want Stopped", v)
		}
		var done *opdef.OperationCompletionEvent
		for _, e := range events.all() {
			if ev, ok := e.(opdef.OperationCompletionEvent); ok {
				done = &ev
			}
		}
		if done == nil || done.TotalOperationalTime == nil || done.PausedTime == nil {
			t.Fatalf("OperationCompletion = %+v, want one with both times", done)
		}
		if got := done.TotalOperationalTime.Value; got != washCycleSeconds+11 || done.PausedTime.Value != 10 {
			t.Errorf("OperationCompletion times = %d total / %d paused, want %d / 10", got, done.PausedTime.Value, washCycleSeconds+11)
		}
	})
}

// eventCapture records the event payloads a server emits.
type eventCapture struct {
	mu   sync.Mutex
	data []any
}

func (c *eventCapture) MatterEmitEvent(_ context.Context, _ datatype.EndpointNumber, _ datatype.ClusterID, _ datatype.EventID, data any, _ contract.EventPriority) {
	c.mu.Lock()
	c.data = append(c.data, data)
	c.mu.Unlock()
}

func (c *eventCapture) all() []any {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]any(nil), c.data...)
}

// TestSmokeTestButtonIsIgnoredWhileAlarming: the test button starts no
// self-test while the alarm sounds, the rule a SelfTestRequest answers with
// BUSY (TC-SMOKECO-2.2 steps 9-10).
func TestSmokeTestButtonIsIgnoredWhileAlarming(t *testing.T) {
	a := newDemoSmokeAlarm("busy")
	d, err := device.NewSmokeCoAlarm(context.Background(), bridged("smoke", a.name), a.declaration())
	if err != nil {
		t.Fatal(err)
	}
	a.bind(d)
	a.update(t.Context(), func(s *smokedef.State) { s.SmokeState = smokedef.AlarmStateWarning })
	if err := a.pressTestButton(context.Background()); err != nil {
		t.Fatalf("press while alarming: %v", err)
	}
	if a.SmokeCOState(t.Context()).TestInProgress {
		t.Fatal("a self-test started while the alarm sounds")
	}
}

// TestOvenPipeDrivesTheCavity: OperationalStateChange for Device "Oven" is
// CHIP's OnOvenOperationalStateChange (AllClustersCommandDelegate.cpp:995
// at the harness pin) on the oven's cavity: Start, Pause and Stop set the
// state directly, OnFault puts the cavity in Error with the error of Param,
// and the list the cavity advertises holds Paused although it offers no
// Pause command (TC-OVENOPSTATE-2.1 steps 6a-6h, 2.2 step 3, 2.4 step 3).
func TestOvenPipeDrivesTheCavity(t *testing.T) {
	f, _ := startFleetBridge(t)
	cavity := f.oven.cavity
	state := func() opdef.OperationalStateEnum { return cavity.server().Get(t.Context()).OperationalState }
	for _, step := range []struct {
		op   string
		want opdef.OperationalStateEnum
	}{
		{"Start", opdef.OperationalStateRunning},
		{"Pause", opdef.OperationalStatePaused},
		{"Resume", opdef.OperationalStateRunning},
		{"Stop", opdef.OperationalStateStopped},
	} {
		if err := f.applyPipeCommand(t.Context(), pipeCommand{Name: "OperationalStateChange", Device: "Oven", Operation: step.op}); err != nil {
			t.Fatalf("%s: %v", step.op, err)
		}
		if got := state(); got != step.want {
			t.Fatalf("after %s: OperationalState = %d, want %d", step.op, got, step.want)
		}
	}
	fault := uint8(opdef.ErrorStateUnableToStartOrResume)
	if err := f.applyPipeCommand(t.Context(), pipeCommand{Name: "OperationalStateChange", Device: "Oven", Operation: "OnFault", Param: &fault}); err != nil {
		t.Fatalf("OnFault: %v", err)
	}
	if got := state(); got != opdef.OperationalStateError {
		t.Fatalf("after OnFault: OperationalState = %d, want Error", got)
	}
	if e := cavity.server().Get(t.Context()).OperationalError; e.ErrorStateId != opdef.ErrorStateUnableToStartOrResume {
		t.Fatalf("OperationalError = %#v, want UnableToStartOrResume", e)
	}
	// Start while the fault stands is UnableToStartOrResume, as CHIP's oven
	// delegate answers (HandleStartStateCallback oven-operational-state-delegate.cpp:139-146; TC-OVENOPSTATE-2.2
	// step 17); clearing it with OnFault 0 lets Start through.
	got, err := cavity.cycle(t.Context()).Start(context.Background())
	if err != nil || got.ErrorStateId != opdef.ErrorStateUnableToStartOrResume {
		t.Fatalf("Start under a fault = %+v, %v; want UnableToStartOrResume", got, err)
	}
	zero := uint8(opdef.ErrorStateNoError)
	if err := f.applyPipeCommand(t.Context(), pipeCommand{Name: "OperationalStateChange", Device: "Oven", Operation: "OnFault", Param: &zero}); err != nil {
		t.Fatalf("OnFault 0: %v", err)
	}
	got, err = cavity.cycle(t.Context()).Start(context.Background())
	if err != nil || got.ErrorStateId != opdef.ErrorStateNoError {
		t.Fatalf("Start after the fault cleared = %+v, %v; want NoError", got, err)
	}
	if err := f.applyPipeCommand(t.Context(), pipeCommand{Name: "OperationalStateChange", Device: "Oven", Operation: "Bake"}); !errors.Is(err, errUnknownPipeCommand) {
		t.Fatalf("unknown operation: %v, want errUnknownPipeCommand", err)
	}
}

// TestAppPipeSkipsAnOverlongLine: a line longer than maxPipeLine is
// logged as apppipe.error and skipped, and the writer's next command
// still applies; a read error ends the writer with an apppipe.error.
func TestAppPipeSkipsAnOverlongLine(t *testing.T) {
	f := newFleet()
	long := `{"Name":"SetSensorValue","Device":"humidity","Pad":"` + strings.Repeat("x", 70<<10) + `"}`
	in := long + "\n" + `{"Name":"SetSensorValue","Device":"humidity","Value":61.5}` + "\n"
	var logs bytes.Buffer
	readPipe(t.Context(), f, strings.NewReader(in), slog.New(slog.NewTextHandler(&logs, nil)))
	out := logs.String()
	if strings.Count(out, "apppipe.error") != 1 || !strings.Contains(out, "longer than") || strings.Count(out, "apppipe.applied") != 1 {
		t.Fatalf("log:\n%s", out)
	}
	if v := f.humidity.reading(); v != 61.5 {
		t.Errorf("humidity = %v after the overlong line", v)
	}
	logs.Reset()
	readPipe(t.Context(), f, io.MultiReader(strings.NewReader(`{"Name":"Set`), iotest.ErrReader(errors.New("pipe broke"))), slog.New(slog.NewTextHandler(&logs, nil)))
	if !strings.Contains(logs.String(), "pipe broke") {
		t.Errorf("the read error was not logged:\n%s", logs.String())
	}
}

// TestSmokeMuteAndCriticalAlarms: with any of the five alarms critical the
// alarm refuses a mute, and an alarm that becomes critical ends one
// ([demoSmokeAlarm.update]).
func TestSmokeMuteAndCriticalAlarms(t *testing.T) {
	f, _ := startFleetBridge(t)
	trigger := func(t *testing.T, code uint64) {
		t.Helper()
		if err := f.testEventTrigger(t.Context(), code); err != nil {
			t.Fatal(err)
		}
	}
	for name, alarm := range map[string]func(*smokedef.State) *smokedef.AlarmStateEnum{
		"SmokeState":             func(s *smokedef.State) *smokedef.AlarmStateEnum { return &s.SmokeState },
		"COState":                func(s *smokedef.State) *smokedef.AlarmStateEnum { return &s.CoState },
		"BatteryAlert":           func(s *smokedef.State) *smokedef.AlarmStateEnum { return &s.BatteryAlert },
		"InterconnectSmokeAlarm": func(s *smokedef.State) *smokedef.AlarmStateEnum { return &s.InterconnectSmokeAlarm },
		"InterconnectCOAlarm":    func(s *smokedef.State) *smokedef.AlarmStateEnum { return &s.InterconnectCoAlarm },
	} {
		t.Run(name, func(t *testing.T) {
			set := func(v smokedef.AlarmStateEnum) {
				f.smoke.update(t.Context(), func(s *smokedef.State) { *alarm(s) = v })
			}
			muted := func() smokedef.MuteStateEnum { return f.smoke.SmokeCOState(t.Context()).DeviceMuted }
			set(smokedef.AlarmStateWarning)
			trigger(t, triggerForceSilence)
			if muted() != smokedef.MuteStateMuted {
				t.Fatal("a warning was not muted")
			}
			set(smokedef.AlarmStateCritical)
			if muted() != smokedef.MuteStateNotMuted {
				t.Error("still muted once critical")
			}
			trigger(t, triggerClearSilence)
			trigger(t, triggerForceSilence)
			if muted() != smokedef.MuteStateNotMuted {
				t.Error("muted while critical")
			}
			set(smokedef.AlarmStateNormal)
			trigger(t, triggerClearSilence)
		})
	}
}
