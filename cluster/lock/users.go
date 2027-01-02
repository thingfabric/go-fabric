// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/node/src/behaviors/door-lock/DoorLockServer.ts (matter.js) — pin lifts are followed function by function.

// Structure: parallel to packages/node/src/behaviors/door-lock/LockAuth.ts (matter.js) — pin lifts are followed function by function.

package lock

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"thingfabric.dev/go-fabric/contract"

	"thingfabric.dev/go-fabric/cluster/spec"
	lockdef "thingfabric.dev/go-fabric/cluster/spec/doorlock"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/observe"
	"thingfabric.dev/go-fabric/store"
)

// clearAll is the index that names every entry of ClearUser and
// ClearCredential (0xFFFE), clearAllSchedules that of the Clear…Schedule
// commands (0xFE).
const (
	clearAll          uint16 = 0xFFFE
	clearAllSchedules uint8  = 0xFE
)

// maxExpiryDelay is the longest a server waits before it compares
// ExpiringUserExpiresAt with its clock again (DoorLockServer.ts:48-49).
const maxExpiryDelay = 24 * time.Hour

// requestAs reads a command's decoded fields as T.
func requestAs[T any](fields any) (T, error) {
	switch v := fields.(type) {
	case *T:
		if v != nil {
			return *v, nil
		}
	case T:
		return v, nil
	}
	var zero T
	return zero, spec.Errorf(contract.StatusInvalidCommand, "lock: command fields %T, want %T", fields, zero)
}

// requestFabric is matter.js #fabricIndex (DoorLockServer.ts:935-941):
// the accessing fabric, UNSUPPORTED_ACCESS without one.
func requestFabric(ctx context.Context) (datatype.FabricIndex, error) {
	if fabricIndex, _ := contract.SubjectOf(ctx).AccessingFabric(); fabricIndex != 0 {
		return fabricIndex, nil
	}
	return 0, spec.Errorf(contract.StatusUnsupportedAccess, "lock: fabric required")
}

// ── User database (USR) ─────────────────────────────────────────────────

func (s *DoorLockServer) handleSetUser(ctx context.Context, fields any) (any, error) {
	req, err := requestAs[lockdef.SetUserRequest](fields)
	if err != nil {
		return nil, err
	}
	if err := s.enter(ctx); err != nil {
		return nil, err
	}
	defer s.op.Unlock()
	if err := s.commit(ctx, func() error { return s.setUserLocked(ctx, req) }); err != nil {
		return nil, err
	}
	s.warnIfExpiryUnbounded(ctx, req.UserType)
	return nil, nil //nolint:nilnil // SetUser answers a status alone
}

// warnIfExpiryUnbounded warns that the user a command provisioned as an
// ExpiringUser is denied until ExpiringUserTimeout is served. Mirrors
// matter.js DoorLockServer.ts:1233-1239 at 2fc8945be (#warnIfExpiryUnbounded), which asks for the type
// the request names: a Modify that keeps an ExpiringUser's type is silent.
func (s *DoorLockServer) warnIfExpiryUnbounded(ctx context.Context, userType spec.Nullable[lockdef.UserTypeEnum]) {
	if userType.Null || userType.Value != lockdef.UserTypeExpiringUser || s.Serves(lockdef.AttrExpiringUserTimeout) {
		return
	}
	s.logger().WarnContext(ctx, "matter.doorlock.expiring_user_denied",
		slog.String("reason", "ExpiringUserTimeout is not served"))
}

// setUserLocked mirrors matter.js DoorLockServer.ts:261-339 (setUser).
func (s *DoorLockServer) setUserLocked(ctx context.Context, req lockdef.SetUserRequest) error {
	userIndex := req.UserIndex
	maxUsers, _ := s.uint16Attr(lockdef.AttrNumberOfTotalUsersSupported)
	fabricIndex, err := requestFabric(ctx)
	if err != nil {
		return err
	}
	if userIndex < 1 || userIndex > maxUsers {
		return spec.Errorf(contract.StatusInvalidCommand, "lock: invalid user index %d", userIndex)
	}
	existing := s.findUser(userIndex)
	switch req.OperationType {
	case lockdef.DataOperationTypeAdd:
		if existing != nil {
			// DoorLock.OccupiedError is FAILURE with the cluster status
			// Occupied (matter.js ClusterType.ts:283-293 builds every
			// cluster status error on Status.Failure).
			return spec.ClusterErrorf(contract.StatusFailure, uint8(lockdef.StatusCodeOccupied), "lock: user slot %d is occupied", userIndex)
		}
		user := store.DoorLockUser{
			UserIndex:               userIndex,
			UserStatus:              uint8(lockdef.UserStatusOccupiedEnabled),
			UserType:                uint8(lockdef.UserTypeUnrestrictedUser),
			CredentialRule:          uint8(lockdef.CredentialRuleSingle),
			Credentials:             []store.DoorLockCredentialRef{},
			CreatorFabricIndex:      fabricIndex,
			LastModifiedFabricIndex: fabricIndex,
			CreatedThroughMatter:    true,
			ModifiedThroughMatter:   true,
		}
		if !req.UserName.Null {
			user.UserName = req.UserName.Value
		}
		if !req.UserUniqueId.Null {
			id := req.UserUniqueId.Value
			user.UserUniqueID = &id
		}
		if !req.UserStatus.Null {
			user.UserStatus = uint8(req.UserStatus.Value)
		}
		if !req.UserType.Null {
			user.UserType = uint8(req.UserType.Value)
		}
		if !req.CredentialRule.Null {
			user.CredentialRule = uint8(req.CredentialRule.Value)
		}
		if err := s.checkUserRecord(&user); err != nil {
			return err
		}
		s.addUserLocked(user)
		s.emitLockUserChangeLocked(ctx, lockdef.LockDataTypeUserIndex, lockdef.DataOperationTypeAdd, &userIndex, &userIndex)
	case lockdef.DataOperationTypeModify:
		return s.modifyUserLocked(ctx, req, existing, fabricIndex)
	default:
		return spec.Errorf(contract.StatusInvalidCommand, "lock: invalid operation type %d", req.OperationType)
	}
	return nil
}

// modifyUserLocked is the Modify branch of setUserLocked: mirrors matter.js
// packages/node/src/behaviors/door-lock/DoorLockServer.ts:293-335 at
// 2fc8945be (setUser, DataOperationType.Modify).
func (s *DoorLockServer) modifyUserLocked(ctx context.Context, req lockdef.SetUserRequest, existing *store.DoorLockUser, fabricIndex datatype.FabricIndex) error {
	userIndex := req.UserIndex
	if existing == nil {
		return spec.Errorf(contract.StatusInvalidCommand, "lock: user slot %d is available", userIndex)
	}
	if !req.UserName.Null && fabricIndex != existing.CreatorFabricIndex {
		return spec.Errorf(contract.StatusInvalidCommand, "lock: cannot modify userName from a different fabric")
	}
	if !req.UserUniqueId.Null && fabricIndex != existing.CreatorFabricIndex {
		return spec.Errorf(contract.StatusInvalidCommand, "lock: cannot modify userUniqueId from a different fabric")
	}
	status, userType := existing.UserStatus, existing.UserType
	if !req.UserStatus.Null {
		status = uint8(req.UserStatus.Value)
	}
	if !req.UserType.Null {
		userType = uint8(req.UserType.Value)
	}
	candidate := *existing
	candidate.UserStatus, candidate.UserType = status, userType
	if !req.CredentialRule.Null {
		candidate.CredentialRule = uint8(req.CredentialRule.Value)
	}
	// Checked before the expiry timer or the record changes. matter.js stops
	// the timer first (DoorLockServer.ts:311-315) and refuses in replaceUser
	// (:317-326), so a refused Modify leaves its timer stopped until the
	// PIN's next use or a restart; here a refused command changes nothing
	// (by_design BD-Matter-DoorLock-RefusedModifyKeepsExpiryTimer). commit
	// could not undo it either: it restores the records, not the timers.
	if err := s.checkUserRecord(&candidate); err != nil {
		return err
	}
	// ExpiringUserExpiresAt belongs to the old status and type;
	// [DoorLockServer.armExpiringUserOnFirstUseLocked] sets the next one
	// (DoorLockServer.ts:311-315).
	restartsExpiry := status != existing.UserStatus || userType != existing.UserType
	if restartsExpiry {
		s.stopExpiryTimerLocked(userIndex)
		existing.ExpiringUserExpiresAt = nil
	}
	if !req.UserName.Null {
		existing.UserName = req.UserName.Value
	}
	if !req.UserUniqueId.Null {
		id := req.UserUniqueId.Value
		existing.UserUniqueID = &id
	}
	existing.UserStatus, existing.UserType = status, userType
	if !req.CredentialRule.Null {
		existing.CredentialRule = uint8(req.CredentialRule.Value)
	}
	existing.LastModifiedFabricIndex, existing.ModifiedThroughMatter = fabricIndex, true
	s.dirty = true
	s.emitLockUserChangeLocked(ctx, lockdef.LockDataTypeUserIndex, lockdef.DataOperationTypeModify, &userIndex, &userIndex)
	return nil
}

func (s *DoorLockServer) handleGetUser(ctx context.Context, fields any) (any, error) {
	req, err := requestAs[lockdef.GetUserRequest](fields)
	if err != nil {
		return nil, err
	}
	if err := s.enter(ctx); err != nil {
		return nil, err
	}
	defer s.op.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.getUserLocked(req)
}

// getUserLocked mirrors matter.js DoorLockServer.ts:341-379 (getUser).
func (s *DoorLockServer) getUserLocked(req lockdef.GetUserRequest) (any, error) {
	maxUsers, _ := s.uint16Attr(lockdef.AttrNumberOfTotalUsersSupported)
	if req.UserIndex < 1 || req.UserIndex > maxUsers {
		return nil, spec.Errorf(contract.StatusInvalidCommand, "lock: invalid user index %d", req.UserIndex)
	}
	user := s.findUser(req.UserIndex)
	resp := lockdef.GetUserResponse{
		UserIndex:               req.UserIndex,
		UserName:                spec.NullOf[string](),
		UserUniqueId:            spec.NullOf[uint32](),
		UserStatus:              spec.NullOf[lockdef.UserStatusEnum](),
		UserType:                spec.NullOf[lockdef.UserTypeEnum](),
		CredentialRule:          spec.NullOf[lockdef.CredentialRuleEnum](),
		Credentials:             spec.NullOf[[]lockdef.CredentialStruct](),
		CreatorFabricIndex:      spec.NullOf[datatype.FabricIndex](),
		LastModifiedFabricIndex: spec.NullOf[datatype.FabricIndex](),
		NextUserIndex:           nullable(s.findNextOccupiedUserIndex(req.UserIndex)),
	}
	if user == nil {
		return resp, nil
	}
	resp.UserName = spec.ValueOf(user.UserName)
	resp.UserUniqueId = nullable(user.UserUniqueID)
	resp.UserStatus = spec.ValueOf(lockdef.UserStatusEnum(user.UserStatus))
	resp.UserType = spec.ValueOf(lockdef.UserTypeEnum(user.UserType))
	resp.CredentialRule = spec.ValueOf(lockdef.CredentialRuleEnum(user.CredentialRule))
	creds := make([]lockdef.CredentialStruct, 0, len(user.Credentials))
	for _, c := range user.Credentials {
		creds = append(creds, lockdef.CredentialStruct{CredentialType: lockdef.CredentialTypeEnum(c.Type), CredentialIndex: c.Index})
	}
	resp.Credentials = spec.ValueOf(creds)
	resp.CreatorFabricIndex = fabricThroughMatter(user.CreatedThroughMatter, user.CreatorFabricIndex)
	resp.LastModifiedFabricIndex = fabricThroughMatter(user.ModifiedThroughMatter, user.LastModifiedFabricIndex)
	return resp, nil
}

// fabricThroughMatter is a record's creator or last-modifier fabric as
// GetUser and GetCredentialStatus answer it: the index when a Matter
// command made the creation or the change, null for a record the host
// seeded (Config.Initial), which no fabric made. Each index follows its
// own source: connectedhomeip sets the creator only when the creation, and
// the last modifier only when the last modification, came through Matter
// IM (src/app/clusters/door-lock-server/CodegenIntegration.cpp:570-578,
// CodegenIntegration.cpp:975-982 at 043d5633).
func fabricThroughMatter(throughMatter bool, fabricIndex datatype.FabricIndex) spec.Nullable[datatype.FabricIndex] {
	if !throughMatter {
		return spec.NullOf[datatype.FabricIndex]()
	}
	return spec.ValueOf(fabricIndex)
}

func (s *DoorLockServer) handleClearUser(ctx context.Context, fields any) (any, error) {
	req, err := requestAs[lockdef.ClearUserRequest](fields)
	if err != nil {
		return nil, err
	}
	if err := s.enter(ctx); err != nil {
		return nil, err
	}
	defer s.op.Unlock()
	return nil, s.commit(ctx, func() error { return s.clearUserLocked(ctx, req.UserIndex) })
}

// clearUserLocked mirrors matter.js DoorLockServer.ts:381-415 (clearUser).
func (s *DoorLockServer) clearUserLocked(ctx context.Context, userIndex uint16) error {
	maxUsers, _ := s.uint16Attr(lockdef.AttrNumberOfTotalUsersSupported)
	if _, err := requestFabric(ctx); err != nil {
		return err
	}
	if userIndex == clearAll {
		for _, u := range s.data.Users {
			s.clearCredentialsForUserLocked(u.UserIndex)
			s.clearSchedulesForUserLocked(u.UserIndex)
			s.stopExpiryTimerLocked(u.UserIndex)
		}
		s.data.Users = nil
		s.dirty = true
		idx := clearAll
		s.emitLockUserChangeLocked(ctx, lockdef.LockDataTypeUserIndex, lockdef.DataOperationTypeClear, &idx, &idx)
		return nil
	}
	if userIndex < 1 || userIndex > maxUsers {
		return spec.Errorf(contract.StatusInvalidCommand, "lock: invalid user index %d", userIndex)
	}
	if s.findUser(userIndex) == nil {
		// matter.js clears a user that does not exist without an error and
		// without an event (DoorLockServer.ts:403-407 at 2fc8945be);
		// connectedhomeip answers SUCCESS too (CodegenIntegration.cpp:627-637
		// at 043d5633), and tells its subscribers of the removal
		// (sendRemoteLockUserChange, CodegenIntegration.cpp:2173-2187).
		return nil
	}
	s.clearCredentialsForUserLocked(userIndex)
	s.clearSchedulesForUserLocked(userIndex)
	s.stopExpiryTimerLocked(userIndex)
	s.removeUserLocked(userIndex)
	s.emitLockUserChangeLocked(ctx, lockdef.LockDataTypeUserIndex, lockdef.DataOperationTypeClear, &userIndex, &userIndex)
	return nil
}

// ── ExpiringUser timeout (§ 5.2.6.18.8) ─────────────────────────────────
//
// ExpiringUserExpiresAt is stored with the user record; the expiry timer and
// every operation of the user compare it with the clock
// (DoorLockServer.ts:1203-1206).

// hasExpired mirrors matter.js DoorLockServer.ts:1600-1603.
func (s *DoorLockServer) hasExpired(user *store.DoorLockUser) bool {
	return lockdef.UserTypeEnum(user.UserType) == lockdef.UserTypeExpiringUser &&
		user.ExpiringUserExpiresAt != nil && *user.ExpiringUserExpiresAt <= s.clock.Now().UnixMilli()
}

// armExpiringUserOnFirstUseLocked mirrors matter.js DoorLockServer.ts:1208-1221.
func (s *DoorLockServer) armExpiringUserOnFirstUseLocked(ctx context.Context, user store.DoorLockUser) {
	if lockdef.UserTypeEnum(user.UserType) != lockdef.UserTypeExpiringUser || user.ExpiringUserExpiresAt != nil {
		return
	}
	minutes, ok := s.uint16Attr(lockdef.AttrExpiringUserTimeout)
	if !ok {
		return
	}
	expiresAt := s.clock.Now().UnixMilli() + int64(minutes)*int64(time.Minute/time.Millisecond)
	if live := s.findUser(user.UserIndex); live != nil {
		live.ExpiringUserExpiresAt = &expiresAt
		s.dirty = true
	}
	s.armExpiryTimer(ctx, user.UserIndex, expiresAt)
}

// armExpiryTimer mirrors matter.js DoorLockServer.ts:1223-1231: the timer
// waits for the remaining time, at most [maxExpiryDelay], at once for a
// deadline that has passed; the expiry runs under ctx's values
// ([timerContext]). The caller holds mu (or is New).
func (s *DoorLockServer) armExpiryTimer(ctx context.Context, userIndex uint16, expiresAt int64) {
	s.stopExpiryTimerLocked(userIndex)
	remaining := time.Duration(expiresAt-s.clock.Now().UnixMilli()) * time.Millisecond
	delay := min(max(remaining, 0), maxExpiryDelay)
	t := &serverTimer{ctx: timerContext(ctx)}
	// The action takes op: it runs in a goroutine of its own, as matter.js's
	// callback waits for the lock (DoorLockServer.ts:166, `{ lock: true }`).
	t.t = s.clock.AfterFunc(delay, func() { s.goTimerAction(t, func(ctx context.Context) { s.runExpireUser(ctx, userIndex, t) }) }) //nolint:contextcheck // the action runs under t.ctx, the arming call's values (timerContext), never cancelled
	s.expiryTimers[userIndex] = t
}

// stopExpiryTimerLocked mirrors matter.js DoorLockServer.ts:1241-1244.
func (s *DoorLockServer) stopExpiryTimerLocked(userIndex uint16) {
	if t, ok := s.expiryTimers[userIndex]; ok {
		t.stop()
		delete(s.expiryTimers, userIndex)
	}
}

// runExpireUser mirrors matter.js DoorLockServer.ts:1246-1268 (#expireUser):
// the deadline is checked again; one not reached yet re-arms the timer.
func (s *DoorLockServer) runExpireUser(ctx context.Context, userIndex uint16, t *serverTimer) {
	s.op.Lock()
	defer s.op.Unlock()
	err := s.commit(ctx, func() error { //nolint:contextcheck // a timer action runs under its own context (goTimerAction): no request stands behind it
		if s.expiryTimers[userIndex] == t {
			delete(s.expiryTimers, userIndex)
		}
		user := s.findUser(userIndex)
		if user == nil || lockdef.UserTypeEnum(user.UserType) != lockdef.UserTypeExpiringUser ||
			lockdef.UserStatusEnum(user.UserStatus) == lockdef.UserStatusOccupiedDisabled || user.ExpiringUserExpiresAt == nil {
			return nil
		}
		if !s.hasExpired(user) {
			s.armExpiryTimer(ctx, userIndex, *user.ExpiringUserExpiresAt)
			return nil
		}
		s.disableUserLocked(userIndex)
		return nil
	})
	observe.Raise(err)
}

// disableUserLocked mirrors matter.js DoorLockServer.ts:1270-1285: the
// user is OccupiedDisabled, reported as a change of no fabric and no
// source node.
func (s *DoorLockServer) disableUserLocked(userIndex uint16) {
	if s.setUserStatusLocked(userIndex, lockdef.UserStatusOccupiedDisabled) {
		s.queueUserModifiedLocked(userIndex)
	}
}

// setUserStatusLocked sets a user's status without telling of it; false when
// there is no such user.
func (s *DoorLockServer) setUserStatusLocked(userIndex uint16, status lockdef.UserStatusEnum) bool {
	user := s.findUser(userIndex)
	if user == nil {
		return false
	}
	user.UserStatus = uint8(status)
	s.dirty = true
	return true
}

// beyondCapacity reports whether the lock has no index for a user: one above
// NumberOfTotalUsersSupported, stored before the host lowered it. GetUser,
// SetUser and ClearUser refuse that index, so the user could not be read,
// disabled or cleared alone. It asks a lock with users (USR) alone.
func (s *DoorLockServer) beyondCapacity(userIndex uint16) bool {
	supported, ok := s.uint16Attr(lockdef.AttrNumberOfTotalUsersSupported)
	return ok && userIndex > supported
}

// queueUserModifiedLocked queues LockUserChange for a user the lock itself
// changed.
func (s *DoorLockServer) queueUserModifiedLocked(userIndex uint16) {
	s.queue = append(s.queue, queuedEvent{lockdef.EventLockUserChange, lockdef.LockUserChangeEvent{
		LockDataType:      lockdef.LockDataTypeUserIndex,
		DataOperationType: lockdef.DataOperationTypeModify,
		OperationSource:   lockdef.OperationSourceUnspecified,
		UserIndex:         spec.ValueOf(userIndex),
		FabricIndex:       spec.NullOf[datatype.FabricIndex](),
		SourceNode:        spec.NullOf[datatype.NodeID](),
		DataIndex:         spec.ValueOf(userIndex),
	}})
}

// ── The user and credential store (LockAuth.Store, LockAuth.ts:129-278) ──

// findUser is LockAuth.Store.findUser (LockAuth.ts:140-142): the live record.
func (s *DoorLockServer) findUser(userIndex uint16) *store.DoorLockUser {
	for i := range s.data.Users {
		if s.data.Users[i].UserIndex == userIndex {
			return &s.data.Users[i]
		}
	}
	return nil
}

// findNextOccupiedUserIndex is LockAuth.Store's (LockAuth.ts:144-152).
func (s *DoorLockServer) findNextOccupiedUserIndex(after uint16) *uint16 {
	var next *uint16
	for _, u := range s.data.Users {
		if u.UserIndex > after && (next == nil || u.UserIndex < *next) {
			idx := u.UserIndex
			next = &idx
		}
	}
	return next
}

// findAvailableUserIndex is LockAuth.Store's (LockAuth.ts:154-160).
func (s *DoorLockServer) findAvailableUserIndex(maxUsers uint16) (uint16, bool) {
	for i := uint16(1); i <= maxUsers && i != 0; i++ {
		if s.findUser(i) == nil {
			return i, true
		}
	}
	return 0, false
}

// findUserIndexForCredential is LockAuth.Store's (LockAuth.ts:162-169).
func (s *DoorLockServer) findUserIndexForCredential(credType uint8, index uint16) (uint16, bool) {
	for _, u := range s.data.Users {
		for _, c := range u.Credentials {
			if c.Type == credType && c.Index == index {
				return u.UserIndex, true
			}
		}
	}
	return 0, false
}

// checkUserRecord refuses a user record that carries a value its enum does
// not define: UserStatus, UserType, CredentialRule and each credential's
// CredentialType. It runs where a user is stored, before any change, so
// a local MatterInvoke — which no request gate judges — is held to the
// same values a peer's request is.
//
// A defined value whose own conformance the lock's features do not meet
// is refused as well (checkEnumValue), as matter.js's store validation
// does by the lines cited there (derived, not run against a DoorLock).
// A record loaded from the configuration or the store with such a value is
// taken ([DoorLockServer.checkRecords] refuses an undefined value alone), so a
// later Modify of that user — a peer's too — is refused until the value is
// changed.
//
// Mirrors matter.js
// packages/node/src/behavior/state/managed/values/StructManager.ts:278-297
// at 2fc8945be (a managed property set is validated; a throw undoes the
// set and reaches the caller) and
// packages/node/src/behavior/state/validation/ValueValidator.ts:162-185
// at 2fc8945be (createEnumValidator: UnknownEnumValueError, status
// CONSTRAINT_ERROR). The state lists are
// packages/node/src/behaviors/door-lock/DoorLockServer.ts:1547-1554 at
// 2fc8945be (State.users, State.credentials). A credential reference's
// type is
// packages/node/src/behaviors/door-lock/LockAuth.ts:34-35 at 2fc8945be
// (CredentialRef). The user's enum fields are
// packages/node/src/behaviors/door-lock/LockAuth.ts:55-62 at 2fc8945be
// (userStatus, userType, credentialRule). A stored credential's type is
// packages/node/src/behaviors/door-lock/LockAuth.ts:88-89 at 2fc8945be
// (Credential). Users are stored by
// packages/node/src/behaviors/door-lock/LockAuth.ts:173-179 at 2fc8945be
// (addUser, replaceUser). Credentials are stored by
// packages/node/src/behaviors/door-lock/LockAuth.ts:229-238 at 2fc8945be
// (addCredential).
//
// matter.js refuses inside the assignment and leaves the rest of the
// transaction to its caller: an error that leaves the act rolls back the
// credential setCredential added before the user
// (packages/node/src/behavior/context/server/LocalActorContext.ts:60-65
// at 2fc8945be, act: a thrown actor rejects the transaction;
// packages/general/src/transaction/Tx.ts:399-451 at 2fc8945be, reject:
// rollback), one a local caller catches inside the act is committed with
// the act
// (packages/node/src/behavior/context/server/LocalActorContext.ts:84 at
// 2fc8945be, resolve). Here every invoke is one commit, so a refused user
// always takes the credential added before it with it — this module's
// transaction boundary, not a matter.js line.
func (s *DoorLockServer) checkUserRecord(u *store.DoorLockUser) error {
	for _, v := range s.userEnums(u) {
		if err := s.checkEnumValue(v.field, v.enum, v.value); err != nil {
			return err
		}
	}
	return nil
}

// recordEnum is one enum field of a record with its value.
type recordEnum struct {
	field string
	enum  *spec.Enum
	value uint8
}

// userEnums are the enum fields of a user record.
func (s *DoorLockServer) userEnums(u *store.DoorLockUser) []recordEnum {
	out := make([]recordEnum, 0, 3+len(u.Credentials))
	out = append(out,
		recordEnum{"UserStatus", lockdef.UserStatusEnumDef(s.profile), u.UserStatus},
		recordEnum{"UserType", lockdef.UserTypeEnumDef(s.profile), u.UserType},
		recordEnum{"CredentialRule", lockdef.CredentialRuleEnumDef(s.profile), u.CredentialRule})
	for _, c := range u.Credentials {
		out = append(out, recordEnum{"Credentials.CredentialType", lockdef.CredentialTypeEnumDef(s.profile), c.Type})
	}
	return out
}

// checkRecords refuses loaded records with a user or a credential whose value
// its enum does not define: the server knows no rule for it, and the user would
// pass as an unrestricted, enabled one. The start is refused rather than the
// user left out, so that the next save does not delete what the host may want
// to repair. A defined value the features rule out is taken: its rule is known.
//
// Mirrors matter.js
// packages/node/src/behavior/internal/ServerBehaviorBacking.ts:50-68 at 2fc8945be
// (finalizeState: the state, the stored users and credentials included, is
// validated after initialization). The error ends the construction as a
// BehaviorInitializationError
// (packages/node/src/behavior/internal/BehaviorBacking.ts:101-121). matter.js also
// refuses a defined value the features rule out, and after a feature change drops
// the stored list instead (reconcileStoredValues,
// packages/node/src/behavior/state/managed/Datasource.ts:675-686); neither is done
// here.
func (s *DoorLockServer) checkRecords(d *store.DoorLockAuth) error {
	check := func(record string, index uint16, values ...recordEnum) error {
		for _, v := range values {
			if err := s.checkEnumValue(v.field, v.enum, v.value); errors.Is(err, specserver.ErrUnknownEnumValue) {
				return fmt.Errorf("%w: %s %d: %w", ErrConfig, record, index, err)
			}
		}
		return nil
	}
	for i := range d.Users {
		if err := check("user", d.Users[i].UserIndex, s.userEnums(&d.Users[i])...); err != nil {
			return err
		}
	}
	for _, c := range d.Credentials {
		if err := check("credential", c.Index, recordEnum{"CredentialType", lockdef.CredentialTypeEnumDef(s.profile), c.Type}); err != nil {
			return err
		}
	}
	return nil
}

// checkEnumValue refuses v when the enum e has members and none of them
// is v: no value's id and in no range member. An enum without members
// admits every value of its width. A member v is refused too when its
// own conformance the server's features do not meet (UserType
// RemoteOnlyUser without COTA, CredentialType Fingerprint without FGP),
// judged by [specserver.Elements.EnumSupported] as the request gate judges it.
//
// Mirrors matter.js
// packages/node/src/behavior/state/validation/ValueValidator.ts:162-185
// at 2fc8945be (createEnumValidator: definesValues, the valid ids and the
// range members; the message's stem). The member conformance follows
// packages/node/src/behavior/state/validation/ValueValidator.ts:137 at
// 2fc8945be (every validator wrapped by the conformance validator) and
// packages/node/src/behavior/state/validation/conformance-compiler.ts:215-217
// at 2fc8945be (an enum's members get member validation), and
// packages/node/src/behavior/state/validation/conformance-compiler.ts:762-862
// at 2fc8945be (addEnumMemberValidation: a Nonconformant or Disallowed
// member is refused), with the message of
// packages/node/src/behavior/state/validation/conformance-compiler.ts:734-746
// at 2fc8945be (disallowEnumValue) and the status of
// packages/protocol/src/action/errors.ts:108-123 at 2fc8945be
// (EnumValueConformanceError: CONSTRAINT_ERROR).
func (s *DoorLockServer) checkEnumValue(field string, e *spec.Enum, v uint8) error {
	if len(e.Values) == 0 && len(e.Ranges) == 0 {
		return nil
	}
	n := uint64(v)
	name, what, text, found := "", "", "", false
	for i := range e.Values {
		if m := &e.Values[i]; m.Value == n {
			name, what, text, found = m.Name, fmt.Sprintf("ID %d", n), m.Conformance.Text, true
			break
		}
	}
	for i := 0; !found && i < len(e.Ranges); i++ {
		if r := &e.Ranges[i]; r.Contains(n) {
			name, what, text, found = r.Name, fmt.Sprintf("range %d to %d", r.Min, r.Max), r.Conformance.Text, true
		}
	}
	if !found {
		return spec.Errorf(contract.StatusConstraintError, "lock: %s: %d is no value of %s: %w", field, v, e.Name, specserver.ErrUnknownEnumValue)
	}
	if !s.EnumSupported(e, n) {
		return spec.Errorf(contract.StatusConstraintError, "lock: %s: conformance %q rules out %s (%s): %w", field, text, name, what, specserver.ErrEnumValueConformance)
	}
	return nil
}

func (s *DoorLockServer) addUserLocked(u store.DoorLockUser) {
	s.data.Users = append(s.data.Users, u)
	s.dirty = true
}

func (s *DoorLockServer) removeUserLocked(userIndex uint16) {
	s.data.Users = slices.DeleteFunc(s.data.Users, func(u store.DoorLockUser) bool { return u.UserIndex == userIndex })
	s.dirty = true
}

// clearSchedulesForUserLocked mirrors matter.js DoorLockServer.ts:1485-1488.
func (s *DoorLockServer) clearSchedulesForUserLocked(userIndex uint16) {
	s.data.WeekDaySchedules = slices.DeleteFunc(s.data.WeekDaySchedules, func(w store.DoorLockWeekDaySchedule) bool { return w.UserIndex == userIndex })
	s.data.YearDaySchedules = slices.DeleteFunc(s.data.YearDaySchedules, func(y store.DoorLockYearDaySchedule) bool { return y.UserIndex == userIndex })
	s.dirty = true
}

// cloneUser deep-copies a user.
func cloneUser(u store.DoorLockUser) store.DoorLockUser {
	out := u
	out.Credentials = slices.Clone(u.Credentials)
	if u.UserUniqueID != nil {
		v := *u.UserUniqueID
		out.UserUniqueID = &v
	}
	if u.ExpiringUserExpiresAt != nil {
		v := *u.ExpiringUserExpiresAt
		out.ExpiringUserExpiresAt = &v
	}
	return out
}

// cloneAuth deep-copies the records.
func cloneAuth(a store.DoorLockAuth) store.DoorLockAuth {
	out := store.DoorLockAuth{
		WeekDaySchedules: slices.Clone(a.WeekDaySchedules),
		YearDaySchedules: slices.Clone(a.YearDaySchedules),
		HolidaySchedules: slices.Clone(a.HolidaySchedules),
	}
	if a.Users != nil {
		out.Users = make([]store.DoorLockUser, len(a.Users))
		for i, u := range a.Users {
			out.Users[i] = cloneUser(u)
		}
	}
	if a.Credentials != nil {
		out.Credentials = make([]store.DoorLockCredential, len(a.Credentials))
		for i, c := range a.Credentials {
			out.Credentials[i] = c
			out.Credentials[i].Data = slices.Clone(c.Data)
		}
	}
	return out
}
