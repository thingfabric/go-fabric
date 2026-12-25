// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// A port of matter.js packages/node/test/behaviors/door-lock/DoorLockServerTest.ts
// at effbe2151: the `it` cases directly in describe("DoorLockServer")
// (DoorLockServerTest.ts:315-845) — ClearCredential's undefined type,
// SetCredential's statuses, the next credential index, the use cases of
// § 5.2.10.20 and the programming PIN — on createLock
// (DoorLockServerTest.ts:96-100). matter.js sends the first two over an
// interaction (interaction.invoke) and calls the others, from "reports
// DUPLICATE when CredentialData duplicates another credential of the same
// CredentialType" (DoorLockServerTest.ts:388) on, on the lock's local agent
// (lock.node.online); the port invokes over the wire of a commissioned pair
// (doorlockserver_harness_test.go).

package lock_test

import (
	"errors"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/cluster/lock"
	"thingfabric.dev/go-fabric/cluster/spec"
	lockdef "thingfabric.dev/go-fabric/cluster/spec/doorlock"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
)

const (
	statusSuccess        = contract.StatusSuccess
	statusInvalidCommand = contract.StatusInvalidCommand
	statusDuplicate      = contract.Status(lockdef.StatusCodeDuplicate)
	statusOccupied       = contract.Status(lockdef.StatusCodeOccupied)
)

func TestDoorLockServerParity(t *testing.T) {
	// DoorLockServerTest.ts:315-338 at effbe2151: ClearCredential's
	// onValidationError (DoorLockServer.ts:1512) answers a CredentialType
	// that is none of the enum's, nested in the Credential struct, with
	// INVALID_COMMAND.
	t.Run("answers ClearCredential with a CredentialType the enum does not define with INVALID_COMMAND", func(t *testing.T) {
		f := createLock(t, nil)
		req := lockdef.ClearCredentialRequest{Credential: spec.ValueOf(lockdef.CredentialStruct{CredentialType: lockdef.CredentialTypeEnum(9), CredentialIndex: 1})}
		if se := f.refused(lockdef.CmdClearCredential, req); se.Status != contract.StatusInvalidCommand {
			t.Errorf("interaction status 0x%02X, want INVALID_COMMAND", se.Status)
		}
	})

	t.Run("refuses SetCredential naming an OperationType its constraint omits", func(t *testing.T) {
		f := createLock(t, nil)
		// UserIndex null: SetCredential adds a user
		// (DoorLockServerTest.ts:343).
		req := addPin(2, "9876", noUser)

		req.OperationType = lockdef.DataOperationTypeClear
		if se := f.refused(lockdef.CmdSetCredential, req); se.Status != contract.StatusInvalidCommand {
			t.Errorf("Clear: interaction status 0x%02X, want INVALID_COMMAND and no payload", se.Status)
		}

		req.OperationType = lockdef.DataOperationTypeAdd
		if got := f.setCredential(req); got.Status != statusSuccess {
			t.Errorf("Add: payload status %d, want Success", got.Status)
		}
	})

	t.Run("reports DUPLICATE when CredentialData duplicates another credential of the same CredentialType", func(t *testing.T) {
		f := createLock(t, nil)
		if got := f.setCredential(addPin(1, "1234", user1)); got.Status != statusSuccess {
			t.Fatalf("first %d, want Success", got.Status)
		}
		if got := f.setCredential(addPin(2, "1234", user1)); got.Status != statusDuplicate {
			t.Errorf("duplicate %d, want DUPLICATE", got.Status)
		}
	})

	t.Run("reports OCCUPIED when an Add operation targets an occupied CredentialIndex", func(t *testing.T) {
		f := createLock(t, nil)
		if got := f.setCredential(addPin(1, "1234", user1)); got.Status != statusSuccess {
			t.Fatalf("first %d, want Success", got.Status)
		}
		if got := f.setCredential(addPin(1, "5678", user1)); got.Status != statusOccupied {
			t.Errorf("occupied %d, want OCCUPIED", got.Status)
		}
	})

	t.Run("creates the user alongside the credential when no user index is given", func(t *testing.T) {
		f := createLock(t, nil)
		added := f.setCredential(addPin(1, "1234", noUser))
		if added.Status != statusSuccess || added.UserIndex.Null || added.UserIndex.Value != 2 {
			t.Fatalf("added %+v, want Success for user 2", added)
		}
		user := f.getUser(2)
		if !user.UserUniqueId.Null {
			t.Errorf("userUniqueId %+v, want null", user.UserUniqueId)
		}
		if user.UserStatus.Null || user.UserStatus.Value != lockdef.UserStatusOccupiedEnabled {
			t.Errorf("userStatus %+v, want OccupiedEnabled", user.UserStatus)
		}
		if user.UserType.Null || user.UserType.Value != lockdef.UserTypeUnrestrictedUser {
			t.Errorf("userType %+v, want UnrestrictedUser", user.UserType)
		}
		want := []lockdef.CredentialStruct{credential(lockdef.CredentialTypePin, 1)}
		if user.Credentials.Null || !equalCredentials(user.Credentials.Value, want) {
			t.Errorf("credentials %+v, want %+v", user.Credentials, want)
		}
	})

	t.Run("reports OCCUPIED when no user slot remains for the new credential", func(t *testing.T) {
		f := createLock(t, func(c *lock.Config) { c.NumberOfTotalUsersSupported = 1 })
		if got := f.setCredential(addPin(1, "1234", noUser)); got.Status != statusOccupied {
			t.Errorf("exhausted %d, want OCCUPIED", got.Status)
		}
		status := response[lockdef.GetCredentialStatusResponse](t, f.must(lockdef.CmdGetCredentialStatus,
			lockdef.GetCredentialStatusRequest{Credential: credential(lockdef.CredentialTypePin, 1)}))
		if status.CredentialExists {
			t.Error("the credential exists, want it removed again")
		}
	})

	t.Run("refuses to create a programming user alongside a credential", func(t *testing.T) {
		f := createLock(t, nil)
		req := addPin(1, "1234", noUser)
		req.UserType = spec.ValueOf(lockdef.UserTypeProgrammingUser)
		if got := f.setCredential(req); got.Status != statusInvalidCommand {
			t.Errorf("refused %d, want INVALID_COMMAND", got.Status)
		}
	})

	t.Run("reports the next available credential index whatever the status", func(t *testing.T) {
		f := createLock(t, nil)
		f.setCredential(addPin(1, "1234", user1))
		duplicate := f.setCredential(addPin(2, "1234", user1))
		if duplicate.Status != statusDuplicate || !isIndex(duplicate.NextCredentialIndex, 3) {
			t.Errorf("duplicate %d next %v, want DUPLICATE next 3", duplicate.Status, nextIndex(duplicate.NextCredentialIndex))
		}
		tooShort := f.setCredential(addPin(2, "1", user1))
		if tooShort.Status != statusInvalidCommand || !isIndex(tooShort.NextCredentialIndex, 3) {
			t.Errorf("too short %d next %v, want INVALID_COMMAND next 3", tooShort.Status, nextIndex(tooShort.NextCredentialIndex))
		}
	})

	t.Run("refuses a credential index beyond the supported count", func(t *testing.T) {
		f := createLock(t, nil)
		refused := f.setCredential(addPin(11, "1234", user1))
		if refused.Status != statusInvalidCommand {
			t.Errorf("refused %d, want INVALID_COMMAND", refused.Status)
		}
		// The lock under test has 10 PIN users (DoorLockServerTest.ts:75-76).
		if n := nextIndex(refused.NextCredentialIndex); n != nil || refused.NextCredentialIndex == nil {
			t.Errorf("next %v (present %v), want null", n, refused.NextCredentialIndex != nil)
		}
	})

	t.Run("reports the next available credential index when modifying a credential", func(t *testing.T) {
		f := createLock(t, nil)
		f.setCredential(addPin(1, "1234", user1))
		req := addPin(1, "5678", user1)
		req.OperationType = lockdef.DataOperationTypeModify
		modified := f.setCredential(req)
		if modified.Status != statusSuccess || !isIndex(modified.NextCredentialIndex, 2) {
			t.Errorf("modified %d next %v, want Success next 2", modified.Status, nextIndex(modified.NextCredentialIndex))
		}
	})

	t.Run("refuses user fields when the credential joins an existing user", func(t *testing.T) {
		f := createLock(t, nil)
		req := addPin(1, "1234", user1)
		req.UserStatus = spec.ValueOf(lockdef.UserStatusOccupiedEnabled)
		if got := f.setCredential(req); got.Status != statusInvalidCommand {
			t.Errorf("refused %d, want INVALID_COMMAND", got.Status)
		}
	})

	t.Run("refuses user fields when modifying a credential", func(t *testing.T) {
		f := createLock(t, nil)
		f.setCredential(addPin(1, "1234", user1))
		withStatus := addPin(1, "5678", user1)
		withStatus.OperationType = lockdef.DataOperationTypeModify
		withStatus.UserStatus = spec.ValueOf(lockdef.UserStatusOccupiedEnabled)
		if got := f.setCredential(withStatus); got.Status != statusInvalidCommand {
			t.Errorf("with userStatus %d, want INVALID_COMMAND", got.Status)
		}
		withType := addPin(1, "5678", user1)
		withType.OperationType = lockdef.DataOperationTypeModify
		withType.UserType = spec.ValueOf(lockdef.UserTypeUnrestrictedUser)
		if got := f.setCredential(withType); got.Status != statusInvalidCommand {
			t.Errorf("with userType %d, want INVALID_COMMAND", got.Status)
		}
	})

	t.Run("stores the user status and type the request carries", func(t *testing.T) {
		f := createLock(t, nil)
		req := addPin(1, "1234", noUser)
		req.UserStatus = spec.ValueOf(lockdef.UserStatusOccupiedDisabled)
		req.UserType = spec.ValueOf(lockdef.UserTypeNonAccessUser)
		if got := f.setCredential(req); got.Status != statusSuccess {
			t.Fatalf("added %d, want Success", got.Status)
		}
		user := f.getUser(2)
		if user.UserStatus.Value != lockdef.UserStatusOccupiedDisabled || user.UserType.Value != lockdef.UserTypeNonAccessUser {
			t.Errorf("user status %+v type %+v, want OccupiedDisabled NonAccessUser", user.UserStatus, user.UserType)
		}
	})

	t.Run("modifies the programming PIN only as the specification states that use case", func(t *testing.T) {
		f := createLock(t, nil)
		programming := func(op lockdef.DataOperationTypeEnum, code string, userIndex spec.Nullable[uint16], userType spec.Nullable[lockdef.UserTypeEnum]) lockdef.SetCredentialRequest {
			req := addPin(0, code, userIndex)
			req.OperationType = op
			req.Credential = credential(lockdef.CredentialTypeProgrammingPin, 0)
			req.UserType = userType
			return req
		}
		none := spec.NullOf[lockdef.UserTypeEnum]()
		programmingUser := spec.ValueOf(lockdef.UserTypeProgrammingUser)
		if got := f.setCredential(programming(lockdef.DataOperationTypeAdd, "1234", user1, none)); got.Status != statusSuccess {
			t.Fatalf("seeded %d, want Success", got.Status)
		}
		if got := f.setCredential(programming(lockdef.DataOperationTypeModify, "5678", noUser, programmingUser)); got.Status != statusSuccess {
			t.Errorf("modified %d, want Success", got.Status)
		}
		if got := f.setCredential(programming(lockdef.DataOperationTypeModify, "9012", noUser, none)); got.Status != statusInvalidCommand {
			t.Errorf("without type %d, want INVALID_COMMAND", got.Status)
		}
		if got := f.setCredential(addPin(1, "3456", user1)); got.Status != statusSuccess {
			t.Fatalf("seeded PIN %d, want Success", got.Status)
		}
		wrongType := addPin(1, "7890", noUser)
		wrongType.OperationType = lockdef.DataOperationTypeModify
		wrongType.UserType = programmingUser
		if got := f.setCredential(wrongType); got.Status != statusInvalidCommand {
			t.Errorf("wrong credential type %d, want INVALID_COMMAND", got.Status)
		}
	})

	t.Run("reserves credential index 0 for the programming PIN", func(t *testing.T) {
		f := createLock(t, nil)
		if got := f.setCredential(addPin(0, "1234", user1)); got.Status != statusInvalidCommand {
			t.Errorf("PIN at 0 %d, want INVALID_COMMAND", got.Status)
		}
		if got := f.setCredential(addPin(10, "5678", user1)); got.Status != statusSuccess {
			t.Errorf("PIN at max %d, want Success", got.Status)
		}
		if got := f.setCredential(addPin(11, "6789", user1)); got.Status != statusInvalidCommand {
			t.Errorf("PIN past max %d, want INVALID_COMMAND", got.Status)
		}
		elsewhere := addPin(1, "1234", user1)
		elsewhere.Credential = credential(lockdef.CredentialTypeProgrammingPin, 1)
		if got := f.setCredential(elsewhere); got.Status != statusInvalidCommand {
			t.Errorf("programming PIN at 1 %d, want INVALID_COMMAND", got.Status)
		}
	})

	t.Run("reports no next index for the programming PIN", func(t *testing.T) {
		f := createLock(t, nil)
		req := addPin(0, "1234", user1)
		req.Credential = credential(lockdef.CredentialTypeProgrammingPin, 0)
		added := f.setCredential(req)
		if added.Status != statusSuccess {
			t.Fatalf("added %d, want Success", added.Status)
		}
		if n := nextIndex(added.NextCredentialIndex); n != nil || added.NextCredentialIndex == nil {
			t.Errorf("next %v (present %v), want null", n, added.NextCredentialIndex != nil)
		}
	})

	t.Run("reports DUPLICATE ahead of a malformed user field", func(t *testing.T) {
		f := createLock(t, nil)
		f.setCredential(addPin(1, "1234", user1))
		// Both rules are broken here (the setCredential
		// request DoorLockServerTest.ts:812-819).
		both := addPin(2, "1234", user1)
		both.UserStatus = spec.ValueOf(lockdef.UserStatusOccupiedEnabled)
		if got := f.setCredential(both); got.Status != statusDuplicate {
			t.Errorf("both %d, want DUPLICATE", got.Status)
		}
	})

	t.Run("refuses to store a user type Matter does not define", func(t *testing.T) {
		f := createLock(t, nil)
		// matter.js calls the local agent, whose request skips the command's
		// constraint, and refuses the user type 99 where the user is stored
		// (packages/node/test/behaviors/door-lock/DoorLockServerTest.ts:823-845
		// at effbe2151, its comment :829, the message :843).
		req := addPin(1, "1234", noUser)
		req.UserType = spec.ValueOf(lockdef.UserTypeEnum(99))
		_, err := f.srv.MatterInvoke(withPairFabric(), lockdef.CmdSetCredential, req)
		if err == nil || !strings.Contains(err.Error(), "99 is no value of") {
			t.Fatalf("local SetCredential: %v, want \"99 is no value of\"", err)
		}
		var se *spec.StatusError
		if !errors.As(err, &se) || se.Status != contract.StatusConstraintError || !errors.Is(err, specserver.ErrUnknownEnumValue) {
			t.Errorf("local SetCredential: %v, want CONSTRAINT_ERROR wrapping ErrUnknownEnumValue", err)
		}
		// Nothing is stored: neither the user nor the credential added
		// before it (the Go invoke is one transaction).
		// createLock holds user 1; the refused user would have been 2.
		if got := f.getUser(2); !got.UserStatus.Null {
			t.Errorf("user 2 stored with status %d", got.UserStatus.Value)
		}
		status := response[lockdef.GetCredentialStatusResponse](t, f.must(lockdef.CmdGetCredentialStatus,
			lockdef.GetCredentialStatusRequest{Credential: lockdef.CredentialStruct{CredentialType: lockdef.CredentialTypePin, CredentialIndex: 1}}))
		if status.CredentialExists {
			t.Error("credential 1 stored")
		}
		// A peer's request is refused by the command's constraint ahead of
		// the server (endpoint.TopologyDispatcher, as matter.js's
		// onValidationError, ProtocolService.ts:664-687 at effbe2151): INVALID_COMMAND, the
		// command's stated refusal.
		if se := f.refused(lockdef.CmdSetCredential, req); se.Status != contract.StatusInvalidCommand {
			t.Errorf("over the wire 0x%02X, want INVALID_COMMAND", se.Status)
		}
	})
}

func equalCredentials(a, b []lockdef.CredentialStruct) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func isIndex(n *spec.Nullable[uint16], want uint16) bool {
	v := nextIndex(n)
	return v != nil && *v == want
}
