// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to support/chip-testing/src/cluster/IcdTestEventServer.ts (matter.js) — pin lifts are followed function by function.

package main

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	mattercore "thingfabric.dev/go-fabric/cluster/core"

	"thingfabric.dev/go-fabric/cluster/spec/icdmanagement"
	"thingfabric.dev/go-fabric/node"
)

// --icd-lit (TESTING ONLY) makes the daemon a Long Idle Time ICD after
// matter.js's lit-icd test app (support/chip-testing/src/IcdTestInstance.ts
// at effbe2151), for the ICD client certification cases the Go controller
// runs as the DUT (TC-ICDM-6.1, TC-ICDB-1.3): the root serves ICD
// Management with CheckInProtocolSupport, UserActiveModeTrigger,
// LongIdleTimeSupport and DynamicSitLitSupport (IcdTestInstance.ts:52-57) and
// the app's timings (IcdTestInstance.ts:92-93, :156-175). The daemon wakes in
// a fixed rhythm by itself, or a client without a subscription would hear
// nothing of it, and takes the ICD test event triggers
// (support/chip-testing/src/cluster/IcdTestEventServer.ts:15-20, :46-83). Off
// by default: the daemon's composition and its chip-tool goldens do not move.

// ICD test event triggers (IcdTestEventServer.ts:15-20): cluster 0x46 in
// the high 16 bits.
const (
	triggerICDAddActiveMode             = mattercore.TriggerICDAddActiveModeReq
	triggerICDRemoveActiveMode          = mattercore.TriggerICDRemoveActiveModeReq
	triggerICDInvalidateHalfCounterVals = mattercore.TriggerICDInvalidateHalfCounterValues
	triggerICDInvalidateAllCounterVals  = mattercore.TriggerICDInvalidateAllCounterValues
	triggerICDDSLSForceSIT              = mattercore.TriggerICDDSLSForceSitMode
	triggerICDDSLSWithdrawSIT           = mattercore.TriggerICDDSLSWithdrawSitMode
)

// The app's defaults (IcdTestInstance.ts:92-93): idle 3600 s, active
// 10000 ms; --icd-idle-mode-duration and --icd-active-mode-duration-ms
// override them as the app's --icdIdleModeDuration and
// --icdActiveModeDurationMs do (TC-ICDB-1.3 runs 5 s and 1000 ms).
const (
	defaultICDIdleSeconds  = 3600
	defaultICDActiveMillis = 10000
)

// icdConfig is the node's ICD configuration of the flags
// (IcdTestInstance.ts:52-57, :156-175): LIT with DynamicSitLit — registration
// driven, SIT until a client registers —, the LIT threshold of 5 s,
// two clients per fabric, no Check-In back-off beyond the idle duration,
// and the app's User Active Mode Trigger hint and instruction.
func icdConfig(idleSeconds, activeMillis uint) *node.ICDConfig {
	idle := time.Duration(idleSeconds) * time.Second //nolint:gosec // G115: checkFlags bounds it to 64800 s
	return &node.ICDConfig{
		Mode:                      node.ICDModeLIT,
		IdleModeDuration:          idle,
		ActiveModeDuration:        time.Duration(activeMillis) * time.Millisecond, //nolint:gosec // G115: checkFlags bounds it to the idle duration
		ActiveModeThreshold:       5 * time.Second,
		MaximumCheckInBackoff:     idle,
		ClientsSupportedPerFabric: 2,
		DynamicSITLIT:             true,
		UserActiveModeTrigger: &node.ICDUserActiveModeTrigger{
			Hint: icdmanagement.UserActiveModeTriggerPowerCycle | icdmanagement.UserActiveModeTriggerCustomInstruction |
				icdmanagement.UserActiveModeTriggerDeviceManual | icdmanagement.UserActiveModeTriggerActuateSensor |
				icdmanagement.UserActiveModeTriggerResetButton | icdmanagement.UserActiveModeTriggerSetupButton,
			Instruction: "Restart the application",
		},
	}
}

// demoICD drives the ICD node's mode machine on a fixed cadence and maps
// the ICD test event triggers onto it (IcdTestEventServer.ts): a node of
// this module never sleeps on its own (node.ICDConfig), so — as matter.js's
// test app does for its own — the active window and the idle window run on
// the daemon's timers, and an idle window's end wakes the device, which
// sends its Check-Ins.
type demoICD struct {
	log *slog.Logger

	mu  sync.Mutex
	icd *node.ICD
	// modes is the mode machine the windows drive: the node's ICD, a
	// fake in a test.
	modes      icdModes
	counter    func(by uint32) uint32
	active     time.Duration
	idle       time.Duration
	keepActive bool
	window     latestTimer
}

// icdModes is what the cadence asks of the node's ICD.
type icdModes interface {
	EnterIdleMode()
	RequestActiveMode()
}

// newDemoICD is the cadence of the configured timings.
func newDemoICD(cfg *node.ICDConfig, log *slog.Logger) *demoICD {
	return &demoICD{log: log, active: cfg.ActiveModeDuration, idle: cfg.IdleModeDuration}
}

// attachICD hooks the cadence onto the node's mode events before the node
// starts, so the first ActiveModeEntered arms the first active window
// (IcdTestEventServer.ts:35-44).
func attachICD(d *demoICD, n *node.Node) {
	if d == nil || n.ICD() == nil {
		return
	}
	d.mu.Lock()
	d.icd = n.ICD()
	d.modes = d.icd
	if srv := n.Root().ICDManagement; srv != nil {
		// The counter exists from the node's start on.
		d.counter = func(by uint32) uint32 { return srv.Counter().Advance(by) }
	}
	d.mu.Unlock()
	d.icd.OnModeChange(func(ctx context.Context, e node.ICDModeEvent) {
		switch e {
		case node.ICDActiveModeEntered:
			d.arm(d.active, d.activeWindowDone)
		case node.ICDIdleModeEntered:
			d.arm(d.idle, d.idleWindowDone)
		case node.ICDMayEnterIdleMode:
		}
	})
}

// arm replaces the running window's timer (IcdTestEventServer.ts:89-98,
// :109-118, #armActiveWindow, #onIdleEntered). A window's end acts only
// while its arming is the latest (latestTimer): an end that fired
// before a newer window or stop replaced it does nothing.
func (d *demoICD) arm(after time.Duration, fn func(gen uint64)) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.window.armLocked(after, fn)
}

// activeWindowDone is #onActiveWindowDone (IcdTestEventServer.ts:100-107): AddActiveMode holds
// the device active, otherwise it goes idle.
//
// The mode request runs after d.mu is released: the node's ICD calls the
// mode-change hook inline, and the hook arms the next window under d.mu.
// A window armed between the take and the request — the node entering
// active mode on its own in that instant — is not covered.
func (d *demoICD) activeWindowDone(gen uint64) {
	d.mu.Lock()
	if !d.window.takeLocked(gen) {
		d.mu.Unlock()
		return
	}
	if d.keepActive {
		d.window.armLocked(d.active, d.activeWindowDone)
		d.mu.Unlock()
		return
	}
	modes := d.modes
	d.mu.Unlock()
	modes.EnterIdleMode()
}

// idleWindowDone is #onIdleWindowDone (IcdTestEventServer.ts:120-122): the device wakes. The
// request runs after d.mu is released, as activeWindowDone's.
func (d *demoICD) idleWindowDone(gen uint64) {
	d.mu.Lock()
	if !d.window.takeLocked(gen) {
		d.mu.Unlock()
		return
	}
	modes := d.modes
	d.mu.Unlock()
	modes.RequestActiveMode()
}

// stop ends the cadence (IcdTestEventServer.ts:124-129, #stopTimers).
func (d *demoICD) stop() {
	if d == nil {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.window.stopLocked()
}

// errICDCounter is a counter trigger on a node without the Check-In
// counter (IcdTestEventServer.ts:77-83).
var errICDCounter = errors.New("no Check-In counter on this node")

// testEventTrigger is triggerTestEvent (IcdTestEventServer.ts:46-75) for the
// ICD triggers; handled is false for any other, which the fleet's dispatch
// goes on with. Neither this nor matter.js's (IcdTestEventServer.ts:71-73)
// knows the trigger for the back-off (…05).
func (d *demoICD) testEventTrigger(ctx context.Context, trigger uint64) (handled bool, err error) {
	if d == nil {
		return false, nil
	}
	d.mu.Lock()
	icd, counter := d.icd, d.counter
	d.mu.Unlock()
	if icd == nil {
		return false, nil
	}
	switch trigger {
	case triggerICDAddActiveMode:
		d.mu.Lock()
		d.keepActive = true
		d.mu.Unlock()
		icd.RequestActiveMode()
	case triggerICDRemoveActiveMode:
		d.mu.Lock()
		d.keepActive = false
		d.mu.Unlock()
	// As chip's CheckInCounter: 2^31-1 forward puts the counter half a range
	// away, 2^32-1 forward one back, so that the next Check-In repeats a value
	// (IcdTestEventServer.ts:56-63).
	case triggerICDInvalidateHalfCounterVals, triggerICDInvalidateAllCounterVals:
		if counter == nil {
			return true, errICDCounter
		}
		by := uint32(0x7fffffff)
		if trigger == triggerICDInvalidateAllCounterVals {
			by = 0xffffffff
		}
		d.log.Info("icd.test_event.counter_advance", slog.Uint64("by", uint64(by)))
		counter(by)
		return true, nil
	case triggerICDDSLSForceSIT:
		return true, icd.SetOperatingMode(ctx, node.ICDModeSIT)
	case triggerICDDSLSWithdrawSIT:
		return true, icd.WithdrawForcedOperatingMode(ctx)
	default:
		return false, nil
	}
	return true, nil
}
