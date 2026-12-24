// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package lock_test

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	lockdef "thingfabric.dev/go-fabric/cluster/spec/doorlock"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

// TestRefusedRequestNeverReachesTheHostHandler: SetUser is one of the
// fifteen commands whose definition states INVALID_COMMAND as its refusal
// (throwInvalidCommand, DoorLockServer.ts:1494-1515); a request with a
// UserType the cluster does not define is refused with it before the host's
// handler runs, and so is a SetHolidaySchedule with an undefined
// OperatingMode.
func TestRefusedRequestNeverReachesTheHostHandler(t *testing.T) {
	srv, _ := newLocal(t, nil)
	calls := 0
	host := func(context.Context, any) (any, error) { calls++; return nil, nil }
	for _, cmd := range []datatype.CommandID{lockdef.CmdSetUser, lockdef.CmdSetHolidaySchedule} {
		if err := srv.Handle(cmd, host); err != nil {
			t.Fatal(err)
		}
	}
	setUser := lockdef.SetUserRequest{
		OperationType: lockdef.DataOperationTypeAdd, UserIndex: 1,
		UserName: spec.NullOf[string](), UserUniqueId: spec.NullOf[uint32](),
		UserStatus: spec.NullOf[lockdef.UserStatusEnum](), UserType: spec.ValueOf(lockdef.UserTypeEnum(99)),
		CredentialRule: spec.NullOf[lockdef.CredentialRuleEnum](),
	}
	holiday := lockdef.SetHolidayScheduleRequest{HolidayIndex: 1, OperatingMode: lockdef.OperatingModeEnum(42)}
	clearOp := setUser // OperationType outside the constraint's "add, modify"
	clearOp.OperationType, clearOp.UserType = lockdef.DataOperationTypeClear, spec.NullOf[lockdef.UserTypeEnum]()
	for name, c := range map[string]struct {
		cmd datatype.CommandID
		req any
	}{
		"SetUser UserType 99":         {lockdef.CmdSetUser, setUser},
		"SetUser OperationType clear": {lockdef.CmdSetUser, clearOp},
		"SetHolidaySchedule mode 42":  {lockdef.CmdSetHolidaySchedule, holiday},
	} {
		if _, st := invokeStatus(t, srv, withPairFabric(), c.cmd, c.req); st != contract.StatusInvalidCommand {
			t.Errorf("%s: %v, want INVALID_COMMAND", name, st)
		}
	}
	if calls != 0 {
		t.Errorf("the host's handler ran %d times for a refused request", calls)
	}
	setUser.UserType = spec.ValueOf(lockdef.UserTypeUnrestrictedUser)
	if _, st := invokeStatus(t, srv, withPairFabric(), lockdef.CmdSetUser, setUser); st != contract.StatusSuccess || calls != 1 {
		t.Errorf("a request that fits: %v, %d handler calls", st, calls)
	}
}

// TestRefusedRequestOfTheFiveNewRefusalCommandsNeverReachesTheHostHandler:
// GetWeekDaySchedule, GetYearDaySchedule, GetHolidaySchedule,
// ClearCredential and GetCredentialStatus answer a validation error with
// INVALID_COMMAND too ("getWeekDaySchedule" to "getCredentialStatus",
// DoorLockServer.ts:1509-1513 at effbe2151): a CredentialType
// the enum does not define and a request without fields (validated as {},
// validateCommandPayload, ProtocolService.ts:617-618) are refused before
// the host's handler runs.
func TestRefusedRequestOfTheFiveNewRefusalCommandsNeverReachesTheHostHandler(t *testing.T) {
	srv, _ := newLocal(t, nil)
	calls := 0
	host := func(context.Context, any) (any, error) { calls++; return nil, nil }
	for _, cmd := range []datatype.CommandID{lockdef.CmdClearCredential, lockdef.CmdGetCredentialStatus, lockdef.CmdGetWeekDaySchedule} {
		if err := srv.Handle(cmd, host); err != nil {
			t.Fatal(err)
		}
	}
	undefined := lockdef.CredentialStruct{CredentialType: lockdef.CredentialTypeEnum(9), CredentialIndex: 1}
	for name, c := range map[string]struct {
		cmd datatype.CommandID
		req any
	}{
		"ClearCredential CredentialType 9":     {lockdef.CmdClearCredential, lockdef.ClearCredentialRequest{Credential: spec.ValueOf(undefined)}},
		"GetCredentialStatus CredentialType 9": {lockdef.CmdGetCredentialStatus, lockdef.GetCredentialStatusRequest{Credential: undefined}},
		"GetWeekDaySchedule without fields":    {lockdef.CmdGetWeekDaySchedule, nil},
	} {
		if _, st := invokeStatus(t, srv, withPairFabric(), c.cmd, c.req); st != contract.StatusInvalidCommand {
			t.Errorf("%s: %v, want INVALID_COMMAND", name, st)
		}
	}
	if calls != 0 {
		t.Errorf("the host's handler ran %d times for a refused request", calls)
	}
}
