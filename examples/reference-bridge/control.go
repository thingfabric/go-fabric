// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2023-2026 Project CHIP Authors, Apache-2.0.

package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"time"

	"thingfabric.dev/go-fabric/cluster/alarm"
	"thingfabric.dev/go-fabric/contract"

	smokedef "thingfabric.dev/go-fabric/cluster/spec/smokecoalarm"
	"thingfabric.dev/go-fabric/datatype"

	opdef "thingfabric.dev/go-fabric/cluster/spec/operationalstate"
	pumpdef "thingfabric.dev/go-fabric/cluster/spec/pumpconfigurationandcontrol"
	rvcopdef "thingfabric.dev/go-fabric/cluster/spec/rvcoperationalstate"
	valvedef "thingfabric.dev/go-fabric/cluster/spec/valveconfigurationandcontrol"
)

// Out-of-band test control, the two ways CHIP's own example apps take it:
//
//   - --app-pipe <path>: a named pipe carrying one JSON command per line,
//     {"Name": "SimulateLongPress", "EndpointId": 20, ...}. This is the
//     channel the CHIP Python certification cases drive a device through
//     (matter_testing.py write_to_app_pipe; the apps' NamedPipeCommands),
//     and the one matter.js serves for its own test apps
//     (support/chip-testing/src/NamedPipeCommandHandler.ts). The command
//     names CHIP defines are understood as CHIP defines them; the few this
//     daemon adds for its own fleet carry the same shape.
//   - --enable-key <hex>: arms GeneralDiagnostics TestEventTrigger with the
//     given 16-byte enable key (node.TestEventTriggers), the certification
//     mechanism for "make the device raise this condition". The trigger
//     codes are the module's (connectedhomeip's, exported by the cluster
//     packages); the fleet is the host handler that carries out what its
//     simulated devices do on one, and the servers that act on their own
//     (BooleanStateConfiguration) take theirs first.
//
// Both are off unless their flag is given; a real deployment has neither.
// Every applied command is logged as `apppipe.applied name=<Name>` (or
// `apppipe.error`), which is how a driver knows it landed — a FIFO has no
// answer channel.

// pipeCommand is one decoded app-pipe line. Field names follow CHIP's JSON.
type pipeCommand struct {
	Name       string                  `json:"Name"`
	EndpointID datatype.EndpointNumber `json:"EndpointId"`
	NewState   *bool                   `json:"NewState"`
	Occupancy  *uint8                  `json:"Occupancy"`
	Device     string                  `json:"Device"`
	Operation  string                  `json:"Operation"`
	Param      *uint8                  `json:"Param"`
	Error      string                  `json:"Error"`
	Value      float64                 `json:"Value"`
	Event      string                  `json:"Event"`
	Jammed     bool                    `json:"Jammed"`
	NumPresses *uint8                  `json:"MultiPressNumPresses"`
	// ButtonID and the four times are the switch simulation's
	// (SimulateLongPress, SimulateMultiPress; matter.js
	// packages/testing/src/device/backchannel.ts:37-64).
	ButtonID                *uint8 `json:"ButtonId"`
	LongPressDelayMillis    uint32 `json:"LongPressDelayMillis"`
	LongPressDurationMillis uint32 `json:"LongPressDurationMillis"`
	PressedTimeMillis       uint32 `json:"MultiPressPressedTimeMillis"`
	ReleasedTimeMillis      uint32 `json:"MultiPressReleasedTimeMillis"`
	Unmounted               *uint8 `json:"Unmounted"`
	DoorOpen                *uint8 `json:"DoorOpen"`
	// SoilMoistureValue is SetSimulatedSoilMoisture's new reading (percent).
	SoilMoistureValue *uint8 `json:"SoilMoistureValue"`
	// Action and the event fields are WiFiDiagnostics' (wifi.go); the
	// field names are the event fields' (wi-fi-network-diagnostics.element.ts
	// :70-82).
	Action                  string  `json:"Action"`
	ReasonCode              *uint16 `json:"ReasonCode"`
	AssociationFailureCause *uint8  `json:"AssociationFailureCause"`
	Status                  *uint16 `json:"Status"`
	ConnectionStatus        *uint8  `json:"ConnectionStatus"`
	// Command is SendOnOffToBindings' "on" or "off" (light_switch.go;
	// matter.js backchannel.ts:182-186 at 2fc8945be).
	Command string `json:"Command"`
	// SetupCode is the QR or manual code of FabricSyncPairDevice and
	// FabricSyncAddBridge (fabric_sync.go).
	SetupCode string `json:"SetupCode"`
	// Content is MediaPlayContent's "show" or "music" (media.go).
	Content string `json:"Content"`
	// Type is ModeChange's (ToggleFailTransition, TC-DISHM-2.1).
	Type string `json:"Type"`
	// AmbientContextType and ObjectCount are the ACS commands'
	// (fleet_acs.go).
	AmbientContextType *[]ambientTag `json:"AmbientContextType"`
	ObjectCount        *uint16       `json:"ObjectCount"`
}

// serveAppPipe creates the FIFO (when absent) and applies every command
// written to it until ctx ends. Each writer's close is an EOF; the pipe is
// reopened for the next one.
func serveAppPipe(ctx context.Context, f *fleet, path string, logger *slog.Logger) error {
	if err := makeFIFO(path); err != nil {
		return err
	}
	go func() {
		for ctx.Err() == nil {
			fh, err := openFIFOReader(path)
			if err != nil {
				logger.Warn("apppipe.open", slog.Any("err", err))
				return
			}
			readPipe(ctx, f, fh, logger) //nolint:contextcheck // each command is applied to completion; ctx only ends the reading loop
			_ = fh.Close()
		}
	}()
	go func() {
		<-ctx.Done()
		// Unblock a pending open by opening the write end once.
		unblockFIFO(path)
	}()
	return nil
}

// maxPipeLine is the longest app-pipe line readPipe applies, in bytes; a
// longer one is logged as apppipe.error and skipped, and the writer's next
// lines are read on.
const maxPipeLine = 64 << 10

// readPipe applies the commands of one writer, line by line. A read error
// other than the writer's close ends the writer and is logged as
// apppipe.error, the driver's only signal.
func readPipe(ctx context.Context, f *fleet, r io.Reader, logger *slog.Logger) {
	br := bufio.NewReader(r)
	for {
		line, n, err := readPipeLine(br)
		switch {
		case n > maxPipeLine:
			logger.Warn("apppipe.error", slog.Int("bytes", n), slog.String("err", fmt.Sprintf("line longer than %d bytes, skipped", maxPipeLine)))
		case line != "":
			applyPipeLine(ctx, f, line, logger)
		}
		if err != nil {
			if !errors.Is(err, io.EOF) {
				logger.Warn("apppipe.error", slog.Any("err", err))
			}
			return
		}
	}
}

// readPipeLine reads one line: its text, trimmed, and its length in bytes.
// A line longer than maxPipeLine is read through but not kept (its text
// empty).
func readPipeLine(br *bufio.Reader) (line string, n int, err error) {
	var buf []byte
	for {
		var chunk []byte
		chunk, err = br.ReadSlice('\n')
		n += len(chunk)
		if n <= maxPipeLine {
			buf = append(buf, chunk...)
		} else {
			buf = nil
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if n > maxPipeLine {
			return "", n, err
		}
		return strings.TrimSpace(string(buf)), n, err
	}
}

// applyPipeLine applies one command line.
func applyPipeLine(ctx context.Context, f *fleet, line string, logger *slog.Logger) {
	// The camera-app's commands carry fields of other types than the
	// generic command's (a bool Value, a ZoneId that may be a list).
	if name, ok := pipeCommandName(line); ok && isCameraPipeCommand(name) {
		if err := f.applyCameraPipeCommand(ctx, line); err != nil {
			logger.Warn("apppipe.error", slog.String("name", name), slog.Any("err", err))
			return
		}
		logger.Info("apppipe.applied", slog.String("name", name))
		return
	}
	var cmd pipeCommand
	if err := json.Unmarshal([]byte(line), &cmd); err != nil {
		// The line is not logged: it may hold a setup code.
		logger.Warn("apppipe.error", slog.Int("bytes", len(line)), slog.Any("err", err))
		return
	}
	if err := f.applyPipeCommand(ctx, cmd); err != nil {
		logger.Warn("apppipe.error", slog.String("name", cmd.Name), slog.Any("err", err))
		return
	}
	logger.Info("apppipe.applied", slog.String("name", cmd.Name))
}

// pipeCommandName is a command line's Name.
func pipeCommandName(line string) (string, bool) {
	var head struct {
		Name string `json:"Name"`
	}
	if err := json.Unmarshal([]byte(line), &head); err != nil {
		return "", false
	}
	return head.Name, true
}

// applyCameraPipeCommand applies a camera-app command (camera.go) to the
// --camera-sim camera.
func (f *fleet) applyCameraPipeCommand(ctx context.Context, line string) error {
	if f.camera == nil {
		return errors.New("the daemon runs without --camera-sim")
	}
	var cmd cameraPipeCommand
	if err := json.Unmarshal([]byte(line), &cmd); err != nil {
		return err
	}
	return f.camera.apply(ctx, cmd)
}

// userIntentWindowTimeout bounds UserIntentCommissioningStart's opening
// of the window (its DNS-SD announcement included).
const userIntentWindowTimeout = 10 * time.Second

// errUnknownPipeCommand reports a command this daemon does not implement.
var errUnknownPipeCommand = errors.New("not a command this daemon implements")

// applyPipeCommand applies one command.
//
//nolint:gocyclo,cyclop,funlen // a flat dispatch table: one case per command
func (f *fleet) applyPipeCommand(ctx context.Context, cmd pipeCommand) error {
	switch cmd.Name {
	// --- CHIP's own names ---
	case "SimulateLongPress":
		return f.button.simulateLongPress(ctx, cmd.buttonPosition(), millis(cmd.LongPressDelayMillis), millis(cmd.LongPressDurationMillis))
	case "SimulateMultiPress":
		n := 1
		if cmd.NumPresses != nil {
			n = int(*cmd.NumPresses)
		}
		return f.button.simulateMultiPress(ctx, cmd.buttonPosition(), n, millis(cmd.PressedTimeMillis), millis(cmd.ReleasedTimeMillis))
	case "SimulateSwitchIdle":
		return f.button.simulateIdle(ctx)
	case "LongPress":
		// The self-test started at the device (TC-SMOKECO-2.4 step 37), by
		// the daemon's choice on LongPress: CHIP's all-clusters app takes
		// that name for its switch (AllClustersCommandDelegate.cpp:443-447
		// at 043d5633).
		return f.smoke.pressTestButton(ctx)
	case "SetUnmounted":
		// CHIP's all-clusters app (AllClustersCommandDelegate.cpp:644-658 at
		// 043d5633; TC-SMOKECO-2.7).
		if cmd.Unmounted == nil {
			return errors.New("SetUnmounted needs Unmounted")
		}
		// An unmounted alarm cannot detect: it expresses Inoperative until it
		// is mounted again (TC-SMOKECO-2.7 step 8).
		unmounted := *cmd.Unmounted != 0
		f.smoke.update(ctx, func(s *smokedef.State) {
			s.Unmounted, s.ExpressedState = unmounted, smokedef.ExpressedStateNormal
			if unmounted {
				s.ExpressedState = smokedef.ExpressedStateInoperative
			}
		})
		return nil
	case "SimulateConfigurationVersionChange":
		// CHIP's name (TC-BRBINFO-3.2): the bridged devices' functionality
		// changed. Every bridged device's version is raised, and the node's.
		if f.configChange == nil {
			return errors.New("SimulateConfigurationVersionChange: no bridge wired")
		}
		return f.configChange()
	case "UserIntentCommissioningStart":
		// The user action of the User-Intent flow (--custom-flow 1): the
		// node's own commissioning window opens with the configured
		// credentials, CM=1, for its default duration (node.OpenOwnWindow
		// with timeout 0); while a window is open it restarts the own
		// window. An administrator's open window, a commissioning block or
		// a stopped node is the error OpenOwnWindow returns.
		if f.openWindow == nil {
			return errors.New("UserIntentCommissioningStart: no node wired")
		}
		ctx, cancel := context.WithTimeout(ctx, userIntentWindowTimeout)
		defer cancel()
		return f.openWindow(ctx)
	case "SetBooleanState":
		if cmd.NewState == nil {
			return errors.New("SetBooleanState needs NewState")
		}
		f.contact.reportFromDevice(*cmd.NewState)
		return nil
	case "SetOccupancy":
		if cmd.Occupancy == nil {
			return errors.New("SetOccupancy needs Occupancy")
		}
		f.occupancy.reportFromDevice(*cmd.Occupancy&1 != 0)
		return nil
	case "SetRefrigeratorDoorStatus":
		// CHIP's all-clusters app (TC-REFALM-2.2), for the fridge.
		if cmd.DoorOpen == nil {
			return errors.New("SetRefrigeratorDoorStatus needs DoorOpen")
		}
		return f.fridge.reportDoor(ctx, *cmd.DoorOpen != 0)
	case "SetSimulatedSoilMoisture":
		// CHIP's all-clusters app, for the soil sensor (TC-SOIL-2.2).
		return f.setSimulatedSoilMoisture(ctx, cmd.EndpointID, cmd.SoilMoistureValue)
	case "OperationalStateChange":
		// CHIP's all-clusters app routes by Device
		// (AllClustersCommandDelegate.cpp:939-945 at 043d5633):
		// "Generic" is its OperationalState instance, "Oven" its
		// OvenCavityOperationalState one.
		if cmd.Device == "Oven" {
			return f.ovenOperation(ctx, cmd)
		}
		return f.washerOperation(ctx, cmd)
	case "SetAmbientContextSupport", "AddAmbientContextDetect", "SetObjectCount", "SetSensorFusionSupported":
		// CHIP's all-devices ambient-context-sensor (fleet_acs.go).
		return f.applyAmbient(ctx, cmd)
	case "ModeChange":
		// CHIP's all-clusters app routes by Device and Type
		// (AllClustersCommandDelegate.cpp:494-509, :883-935 at 043d5633);
		// this daemon has the dishwasher's ToggleFailTransition
		// (TC-DISHM-2.1).
		if cmd.Device != "DishWasher" || cmd.Type != "ToggleFailTransition" {
			return fmt.Errorf("ModeChange: Device %q Type %q is not one this daemon implements (DishWasher ToggleFailTransition)", cmd.Device, cmd.Type)
		}
		f.dishwasher.toggleFailModeChange()
		return nil
	case "ErrorEvent":
		id, ok := rvcErrors[cmd.Error]
		if !ok {
			return fmt.Errorf("ErrorEvent %q is not an RVC error this daemon knows", cmd.Error)
		}
		return f.vacuum.reportError(ctx, id)
	case "Docked":
		return f.vacuum.reportDocked(ctx)
	case "Reset":
		// matter.js RvcTestInstance "reset" also clears the selected areas.
		if err := f.vacuum.reset(ctx); err != nil {
			return err
		}
		return f.vacuumArea.reset(ctx)
	case "ChargerFound", "Charging":
		return f.vacuum.reportState(ctx, rvcopdef.OperationalStateCharging)
	case "Charged":
		return f.vacuum.reportState(ctx, rvcopdef.OperationalStateDocked)

	// --- this daemon's own fleet ---
	case "OperationCompletion":
		return f.washer.reportCompletion(ctx)
	case "SetSensorValue":
		switch cmd.Device {
		case "humidity":
			f.humidity.reportFromDevice(cmd.Value)
		case "flow":
			f.flow.reportFromDevice(cmd.Value)
		case "illuminance":
			f.lightLevel.reportFromDevice(cmd.Value)
		case "pressure":
			f.barometer.reportFromDevice(cmd.Value)
		default:
			return fmt.Errorf("SetSensorValue: no sensor %q (humidity, flow, illuminance, pressure)", cmd.Device)
		}
		return nil
	case "SetLocalTemperature":
		f.thermostat.reportTemperature(ctx, int16(cmd.Value))
		return nil
	case "SetLockJammed":
		f.lock.reportJam(ctx, cmd.Jammed)
		return nil
	case "PumpEvent":
		ev, ok := map[string]datatype.EventID{"DryRunning": pumpdef.EventDryRunning, "PumpBlocked": pumpdef.EventPumpBlocked}[cmd.Event]
		if !ok {
			return fmt.Errorf("PumpEvent %q is not DryRunning or PumpBlocked", cmd.Event)
		}
		return f.pump.reportEvent(ctx, ev)
	case "SetValveState":
		st := valvedef.ValveStateClosed
		if cmd.Value != 0 {
			st = valvedef.ValveStateOpen
		}
		f.valve.reportFromDevice(ctx, st)
		return nil
	case "SetSelectorMode":
		return f.selector.reportFromDevice(ctx, uint8(cmd.Value))
	case "SetSpeakerLevel":
		f.speaker.reportFromDevice(ctx, uint8(cmd.Value))
		return nil
	case "WiFiDiagnostics":
		// The simulated Wi-Fi link of --wifi (wifi.go): CHIP's apps have no
		// pipe command for it, only the TestEventTrigger codes.
		return f.wifi.pipeCommand(ctx, cmd)
	case "MediaPlaybackState":
		// The player's transport (--media, media.go); Operation names the
		// PlaybackStateEnum value.
		if f.media == nil {
			return errors.New("MediaPlaybackState: the daemon runs without --media")
		}
		return f.media.setPlaybackState(ctx, cmd.Operation)
	case "MediaPlayContent":
		// A content started at the player (--media, media.go).
		if f.media == nil {
			return errors.New("MediaPlayContent: the daemon runs without --media")
		}
		return f.media.playContent(ctx, cmd.Content)
	case "SendOnOffToBindings":
		// The light switch of --light-switch (light_switch.go).
		ctx, cancel := context.WithTimeout(ctx, 2*lightSwitchResolutionTimeout)
		defer cancel()
		return f.lightSwitch.sendOnOff(ctx, cmd.EndpointID, cmd.Command)
	// --- matter.js's bridge backchannel (--bridge-sim, bridge_sim.go) ---
	case "toggleBridgedLights":
		return f.bridgeSim.toggle(ctx)
	case "warmBridgedTemperatureSensors":
		return f.bridgeSim.warm(ctx)
	case "renameBridgedLights":
		return f.bridgeSim.rename(ctx)
	case "addBridgedLight":
		return f.bridgeSim.add(ctx)
	case "removeBridgedLight":
		return f.bridgeSim.remove(ctx)
	// --- the fabric-synchronizing administrator (--fabric-sync-sim, fabric_sync.go) ---
	case "FabricSyncApprove", "FabricSyncPairDevice", "FabricSyncAddBridge", "FabricSyncSyncFrom", "FabricSyncRemoveDevice":
		return f.fabricSync.pipe(ctx, cmd)
	case "OtaProviderConsent":
		// The test OTA provider of --ota-provider (ota_provider.go).
		return f.otaImages.pipeCommand(cmd)
	}
	return fmt.Errorf("%q: %w", cmd.Name, errUnknownPipeCommand)
}

// buttonPosition is the pressed position a switch command names (ButtonId),
// 1 when it names none.
func (cmd pipeCommand) buttonPosition() uint8 {
	if cmd.ButtonID == nil {
		return 1
	}
	return *cmd.ButtonID
}

// millis is a command's millisecond field as a duration.
func millis(ms uint32) time.Duration { return time.Duration(ms) * time.Millisecond }

// washerOperation is CHIP's OperationalStateChange for the "Generic"
// operational-state device — the washer here. Operations and the OnFault
// parameter follow the all-clusters app (and matter.js's
// AllClustersTestInstance.ts operationalStateChange).
func (f *fleet) washerOperation(ctx context.Context, cmd pipeCommand) error {
	if cmd.Device != "" && cmd.Device != "Generic" {
		return fmt.Errorf("OperationalStateChange for device %q: only Generic (the washer)", cmd.Device)
	}
	w := f.washer
	switch cmd.Operation {
	case "Start", "Resume":
		return w.reportState(ctx, opdef.OperationalStateRunning)
	case "Pause":
		return w.reportState(ctx, opdef.OperationalStatePaused)
	case "Stop":
		return w.reportState(ctx, opdef.OperationalStateStopped)
	case "OnFault":
		if cmd.Param == nil {
			return errors.New("OnFault needs Param (an ErrorStateEnum value)")
		}
		if err := w.reportError(ctx, opdef.ErrorStateEnum(*cmd.Param)); err != nil {
			return err
		}
		if opdef.ErrorStateEnum(*cmd.Param) == opdef.ErrorStateNoError {
			// Clearing the fault resumes the cycle (matter.js
			// AllClustersTestInstance.ts OnFault 0).
			return w.reportState(ctx, opdef.OperationalStateRunning)
		}
		return nil
	}
	return fmt.Errorf("OperationalStateChange operation %q: %w", cmd.Operation, errUnknownPipeCommand)
}

// ovenOperation is CHIP's OperationalStateChange for the "Oven" device —
// the oven's cavity here (TC-OVENOPSTATE-2.x drive it through the pipe,
// opstate_common.py:102 at 043d5633). It mirrors
// AllClustersAppCommandHandler::OnOvenOperationalStateChange
// (AllClustersCommandDelegate.cpp:995-1028 at 043d5633): Start and
// Resume set Running, Pause sets Paused, Stop sets Stopped, each directly
// on the cluster instance; OnFault raises the error of Param, or
// UnableToCompleteOperation without one, through OnOperationalErrorDetected
// — which sets OperationalState to Error and emits OperationalError
// (OperationalStateCluster.cpp:108-127).
func (f *fleet) ovenOperation(ctx context.Context, cmd pipeCommand) error {
	c := f.oven.cavity
	switch cmd.Operation {
	case "Start", "Resume":
		return c.setState(ctx, opdef.OperationalStateRunning)
	case "Pause":
		return c.setState(ctx, opdef.OperationalStatePaused)
	case "Stop":
		return c.setState(ctx, opdef.OperationalStateStopped)
	case "OnFault":
		id := opdef.ErrorStateUnableToCompleteOperation
		if cmd.Param != nil {
			id = opdef.ErrorStateEnum(*cmd.Param)
		}
		return c.setError(ctx, id)
	}
	return fmt.Errorf("OperationalStateChange operation %q: %w", cmd.Operation, errUnknownPipeCommand)
}

// rvcErrors maps CHIP's ErrorEvent names to ErrorStateEnum values
// (SimulatedRoboticVacuumCleaner::HandleErrorEvent,
// SimulatedRoboticVacuumCleaner.cpp:888-935 at 043d5633); NoError is the
// daemon's own.
var rvcErrors = map[string]rvcopdef.ErrorStateEnum{
	"NoError":                   rvcopdef.ErrorStateNoError,
	"UnableToStartOrResume":     rvcopdef.ErrorStateUnableToStartOrResume,
	"UnableToCompleteOperation": rvcopdef.ErrorStateUnableToCompleteOperation,
	"CommandInvalidInState":     rvcopdef.ErrorStateCommandInvalidInState,
	"FailedToFindChargingDock":  rvcopdef.ErrorStateFailedToFindChargingDock,
	"Stuck":                     rvcopdef.ErrorStateStuck,
	"DustBinMissing":            rvcopdef.ErrorStateDustBinMissing,
	"DustBinFull":               rvcopdef.ErrorStateDustBinFull,
	"WaterTankEmpty":            rvcopdef.ErrorStateWaterTankEmpty,
	"WaterTankMissing":          rvcopdef.ErrorStateWaterTankMissing,
	"WaterTankLidOpen":          rvcopdef.ErrorStateWaterTankLidOpen,
	"MopCleaningPadMissing":     rvcopdef.ErrorStateMopCleaningPadMissing,
}

// --- TestEventTrigger --------------------------------------------------------

// SmokeCoAlarm test event triggers, the module's (cluster/alarm). The low
// 16 bits of the upper half may carry an endpoint
// (contract.TestEventTriggerEndpointMask); this daemon has one alarm.
const (
	triggerGeneric                uint64 = 0x00000000_00000003
	triggerGenericAlias           uint64 = 0xFFFFFFFF_FFF10000
	smokeTriggerMask                     = ^contract.TestEventTriggerEndpointMask
	triggerForceSmokeWarning             = alarm.TriggerSmokeCOForceSmokeWarning
	triggerForceCOWarning                = alarm.TriggerSmokeCOForceCOWarning
	triggerForceSmokeInterconnect        = alarm.TriggerSmokeCOForceSmokeInterconnect
	triggerForceMalfunction              = alarm.TriggerSmokeCOForceMalfunction
	triggerForceCOInterconnect           = alarm.TriggerSmokeCOForceCOInterconnect
	triggerForceLowBatteryWarning        = alarm.TriggerSmokeCOForceLowBatteryWarning
	triggerForceContaminationHigh        = alarm.TriggerSmokeCOForceSmokeContaminationHigh
	triggerForceContaminationLow         = alarm.TriggerSmokeCOForceSmokeContaminationLow
	triggerForceSensitivityHigh          = alarm.TriggerSmokeCOForceSmokeSensitivityHigh
	triggerForceSensitivityLow           = alarm.TriggerSmokeCOForceSmokeSensitivityLow
	triggerForceEndOfLife                = alarm.TriggerSmokeCOForceEndOfLife
	triggerForceSilence                  = alarm.TriggerSmokeCOForceSilence
	triggerForceSmokeCritical            = alarm.TriggerSmokeCOForceSmokeCritical
	triggerForceCOCritical               = alarm.TriggerSmokeCOForceCOCritical
	triggerForceLowBatteryCrit           = alarm.TriggerSmokeCOForceLowBatteryCritical
	triggerForceUnmounted                = alarm.TriggerSmokeCOForceUnmountedState
	triggerClearSmoke                    = alarm.TriggerSmokeCOClearSmoke
	triggerClearCO                       = alarm.TriggerSmokeCOClearCO
	triggerClearSmokeInterconnect        = alarm.TriggerSmokeCOClearSmokeInterconnect
	triggerClearMalfunction              = alarm.TriggerSmokeCOClearMalfunction
	triggerClearCOInterconnect           = alarm.TriggerSmokeCOClearCOInterconnect
	triggerClearBatteryLevelLow          = alarm.TriggerSmokeCOClearBatteryLevelLow
	triggerClearContamination            = alarm.TriggerSmokeCOClearContamination
	triggerClearSensitivity              = alarm.TriggerSmokeCOClearSensitivity
	triggerClearEndOfLife                = alarm.TriggerSmokeCOClearEndOfLife
	triggerClearSilence                  = alarm.TriggerSmokeCOClearSilence
	triggerClearUnmounted                = alarm.TriggerSmokeCOClearUnmountedState
)

// HandleTestEventTrigger implements [contract.TestEventTriggerHandler]: the
// fleet is the node's host handler (node.TestEventTriggers.Handlers).
func (f *fleet) HandleTestEventTrigger(ctx context.Context, trigger uint64) error {
	return f.testEventTrigger(ctx, trigger)
}

// testEventTrigger is the daemon's GeneralDiagnostics TestEventTrigger
// handler. It mirrors what CHIP's all-clusters app does for each trigger
// (HandleSmokeCOTestEventTrigger, smco-stub.cpp:78 at 043d5633): set one condition,
// or clear it.
func (f *fleet) testEventTrigger(ctx context.Context, trigger uint64) error { //nolint:gocyclo,cyclop,funlen // a flat dispatch table: one case per trigger
	set := func(change func(*smokedef.State)) error {
		f.smoke.update(ctx, change)
		return nil
	}
	// The generic trigger the DGGEN cases send, and the alias matter.js's
	// test node maps onto it (TestGeneralDiagnosticsServer.ts
	// triggerTestEvent): accepted, nothing to do (TC-DGGEN-2.1 step 9c).
	if trigger == triggerGeneric || trigger == triggerGenericAlias {
		return nil
	}
	if f.garage.testEventTrigger(ctx, trigger) || f.heater.testEventTrigger(ctx, trigger) || //nolint:contextcheck // thermo.NewThermostat takes no context; its PresetStore load runs once, at construction
		f.meter.testEventTrigger(ctx, trigger) ||
		f.esa.testEventTrigger(ctx, trigger) || f.evse.testEventTrigger(ctx, trigger) || f.energyMarketTestEventTrigger(ctx, trigger) {
		return nil
	}
	if handled, err := f.wifi.testEventTrigger(ctx, trigger); handled {
		return err
	}
	if handled, err := f.icd.testEventTrigger(ctx, trigger); handled {
		return err
	}
	switch trigger & smokeTriggerMask {
	case triggerForceSmokeWarning:
		return set(func(s *smokedef.State) { s.SmokeState = smokedef.AlarmStateWarning })
	case triggerForceSmokeCritical:
		return set(func(s *smokedef.State) { s.SmokeState = smokedef.AlarmStateCritical })
	case triggerClearSmoke:
		return set(func(s *smokedef.State) { s.SmokeState = smokedef.AlarmStateNormal })
	case triggerForceCOWarning:
		return set(func(s *smokedef.State) { s.CoState = smokedef.AlarmStateWarning })
	case triggerForceCOCritical:
		return set(func(s *smokedef.State) { s.CoState = smokedef.AlarmStateCritical })
	case triggerClearCO:
		return set(func(s *smokedef.State) { s.CoState = smokedef.AlarmStateNormal })
	case triggerForceSmokeInterconnect:
		return set(func(s *smokedef.State) { s.InterconnectSmokeAlarm = smokedef.AlarmStateWarning })
	case triggerClearSmokeInterconnect:
		return set(func(s *smokedef.State) { s.InterconnectSmokeAlarm = smokedef.AlarmStateNormal })
	case triggerForceCOInterconnect:
		return set(func(s *smokedef.State) { s.InterconnectCoAlarm = smokedef.AlarmStateWarning })
	case triggerClearCOInterconnect:
		return set(func(s *smokedef.State) { s.InterconnectCoAlarm = smokedef.AlarmStateNormal })
	case triggerForceMalfunction:
		return set(func(s *smokedef.State) { s.HardwareFaultAlert = true })
	case triggerClearMalfunction:
		return set(func(s *smokedef.State) { s.HardwareFaultAlert = false })
	case triggerForceLowBatteryWarning:
		return set(func(s *smokedef.State) { s.BatteryAlert = smokedef.AlarmStateWarning })
	case triggerForceLowBatteryCrit:
		return set(func(s *smokedef.State) { s.BatteryAlert = smokedef.AlarmStateCritical })
	case triggerClearBatteryLevelLow:
		return set(func(s *smokedef.State) { s.BatteryAlert = smokedef.AlarmStateNormal })
	case triggerForceContaminationHigh:
		return set(func(s *smokedef.State) { s.ContaminationState = smokedef.ContaminationStateCritical })
	case triggerForceContaminationLow:
		return set(func(s *smokedef.State) { s.ContaminationState = smokedef.ContaminationStateLow })
	case triggerClearContamination:
		return set(func(s *smokedef.State) { s.ContaminationState = smokedef.ContaminationStateNormal })
	case triggerForceSensitivityHigh:
		return set(func(s *smokedef.State) { s.SmokeSensitivityLevel = smokedef.SensitivityHigh })
	case triggerForceSensitivityLow:
		return set(func(s *smokedef.State) { s.SmokeSensitivityLevel = smokedef.SensitivityLow })
	case triggerClearSensitivity:
		return set(func(s *smokedef.State) { s.SmokeSensitivityLevel = smokedef.SensitivityStandard })
	case triggerForceEndOfLife:
		return set(func(s *smokedef.State) { s.EndOfServiceAlert = smokedef.EndOfServiceExpired })
	case triggerClearEndOfLife:
		return set(func(s *smokedef.State) { s.EndOfServiceAlert = smokedef.EndOfServiceNormal })
	case triggerForceSilence:
		// The alarm refuses it while one of its alarms is critical
		// ([demoSmokeAlarm.update]; TC-SMOKECO-2.5 step 55).
		return set(func(s *smokedef.State) { s.DeviceMuted = smokedef.MuteStateMuted })
	case triggerClearSilence:
		return set(func(s *smokedef.State) { s.DeviceMuted = smokedef.MuteStateNotMuted })
	case triggerForceUnmounted:
		return set(func(s *smokedef.State) { s.Unmounted = true })
	case triggerClearUnmounted:
		return set(func(s *smokedef.State) { s.Unmounted = false })
	}
	return fmt.Errorf("%w: 0x%016X is not one this daemon implements", contract.ErrUnknownTestEventTrigger, trigger)
}
