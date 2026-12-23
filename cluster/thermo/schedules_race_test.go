// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package thermo_test

import (
	"context"
	"testing"

	tdef "thingfabric.dev/go-fabric/cluster/spec/thermostat"
	"thingfabric.dev/go-fabric/contract"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/cluster/thermo"
)

// droppingSchedulePort stands for a device whose program changes while it
// switches: SetActiveSchedule stores a list without the handle through the
// host's SetSchedules.
type droppingSchedulePort struct {
	srv  *thermo.ThermostatServer
	keep []tdef.ScheduleStruct
}

func (d *droppingSchedulePort) SetActiveSchedule(context.Context, []byte) error {
	return d.srv.SetSchedules(context.Background(), d.keep)
}

func (d *droppingSchedulePort) CommitSchedules(context.Context, []tdef.ScheduleStruct) error {
	return nil
}

// TestSetActiveScheduleRequestDoesNotStoreAHandleDroppedMeanwhile: a
// schedule the host's SetSchedules dropped while the port switched the
// device is not stored as the active one; the command answers
// INVALID_COMMAND, as it does for a handle unknown at the start.
func TestSetActiveScheduleRequestDoesNotStoreAHandleDroppedMeanwhile(t *testing.T) {
	t.Parallel()
	port := &droppingSchedulePort{keep: []tdef.ScheduleStruct{builtInSchedule(2)}}
	// Schedule 1 is not built in: the host may drop it (a built-in
	// schedule cannot be removed, ThermostatServer.ts:3037-3043 at effbe2151).
	dropped := builtInSchedule(1)
	dropped.BuiltIn = spec.ValueOf(false)
	cfg := mschConfig(withSchedules(dropped, builtInSchedule(2)))
	cfg.SchedulePort = port
	srv := newMSCH(t, cfg)
	port.srv = srv
	err := invokeSetActiveSchedule(srv, []byte{1})
	if err == nil {
		t.Fatal("the request was accepted for a schedule the device dropped")
	}
	if got := statusOfErr(t, err); got != contract.StatusInvalidCommand {
		t.Errorf("status %v, want INVALID_COMMAND", got)
	}
	if h := srv.ActiveScheduleHandle(); h != nil {
		t.Errorf("ActiveScheduleHandle %x names a schedule the list no longer holds", h)
	}
}
