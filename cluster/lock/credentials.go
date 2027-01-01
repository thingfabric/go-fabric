// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/node/src/behaviors/door-lock/DoorLockServer.ts (matter.js) — pin lifts are followed function by function.

// Structure: parallel to packages/node/src/behaviors/door-lock/LockAuth.ts (matter.js) — pin lifts are followed function by function.

package lock

import (
	"context"
	"crypto/subtle"
	"slices"

	"thingfabric.dev/go-fabric/cluster/spec"
	lockdef "thingfabric.dev/go-fabric/cluster/spec/doorlock"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/store"
)

func (s *DoorLockServer) handleSetCredential(ctx context.Context, fields any) (any, error) {
	req, err := requestAs[lockdef.SetCredentialRequest](fields)
	if err != nil {
		return nil, err
	}
	if err := s.enter(ctx); err != nil {
		return nil, err
	}
	defer s.op.Unlock()
	var resp lockdef.SetCredentialResponse
	err = s.commit(ctx, func() error {
		var err error
		resp, err = s.setCredentialLocked(ctx, req)
		return err
	})
	if err != nil {
		return nil, err
	}
	// UserIndex names the user the command created, and none otherwise.
	if !resp.UserIndex.Null {
		s.warnIfExpiryUnbounded(ctx, req.UserType)
	}
	return resp, nil
}

// setCredentialLocked mirrors matter.js DoorLockServer.ts:419-572
// (setCredential). Every response carries NextCredentialIndex, which
// § 5.2.10.21.3 states independently of the status (:425-430).
func (s *DoorLockServer) setCredentialLocked(ctx context.Context, req lockdef.SetCredentialRequest) (lockdef.SetCredentialResponse, error) {
	fabricIndex, err := requestFabric(ctx)
	if err != nil {
		return lockdef.SetCredentialResponse{}, err
	}
	credType := uint8(req.Credential.CredentialType)
	credIndex := req.Credential.CredentialIndex
	maxIndex := s.maxCredentialIndexForType(req.Credential.CredentialType)
	next := nullable(s.findNextAvailableCredentialIndex(credType, credIndex, maxIndex))
	respond := func(status contract.Status, userIndex *uint16) (lockdef.SetCredentialResponse, error) {
		return lockdef.SetCredentialResponse{Status: status, UserIndex: nullable(userIndex), NextCredentialIndex: &next}, nil
	}

	if !credentialIndexValid(req.Credential.CredentialType, credIndex, maxIndex) {
		return respond(invalidCommand, nil)
	}
	if !s.validateCredentialDataLength(req.Credential.CredentialType, req.CredentialData) {
		return respond(invalidCommand, nil)
	}
	// The answers from here on tell whether the lock holds the data.
	defer s.attempts.attempt()()
	guarded := s.holdsForeignCredential(credType, fabricIndex)
	if guarded && s.guessesSpentLocked(fabricIndex) {
		return respond(contract.StatusFailure, nil)
	}
	ref := store.DoorLockCredentialRef{Type: credType, Index: credIndex}
	if held := s.duplicateCredential(credType, req.CredentialData, credIndex); held != nil {
		if held.CreatorFabricIndex != fabricIndex {
			s.countGuessLocked(ctx, fabricIndex, ref, true)
		}
		return respond(duplicate, nil)
	}
	resp, err := s.storeCredentialLocked(ctx, req, fabricIndex, ref, respond)
	if guarded && (err != nil || resp.Status != success || s.setAgainLocked(fabricIndex, ref)) {
		s.countGuessLocked(ctx, fabricIndex, ref, false)
	}
	return resp, err
}

// storeCredentialLocked is what setCredential does behind the duplicate check
// (setCredential, DoorLockServer.ts:419-572, from :444).
func (s *DoorLockServer) storeCredentialLocked(ctx context.Context, req lockdef.SetCredentialRequest, fabricIndex datatype.FabricIndex,
	ref store.DoorLockCredentialRef, respond func(contract.Status, *uint16) (lockdef.SetCredentialResponse, error),
) (lockdef.SetCredentialResponse, error) {
	credType, credIndex := ref.Type, ref.Index
	if !requestMatchesUseCase(req) {
		return respond(invalidCommand, nil)
	}

	switch req.OperationType {
	case lockdef.DataOperationTypeAdd:
		return s.addCredentialCaseLocked(ctx, req, fabricIndex, ref, respond)
	case lockdef.DataOperationTypeModify:
		existing := s.findCredential(credType, credIndex)
		if existing == nil || fabricIndex != existing.CreatorFabricIndex {
			return respond(invalidCommand, nil)
		}
		if !req.UserIndex.Null {
			user := s.findUser(req.UserIndex.Value)
			if user == nil || fabricIndex != user.CreatorFabricIndex || !slices.Contains(user.Credentials, ref) {
				return respond(invalidCommand, nil)
			}
		}
		if err := s.updateCredentialDataLocked(credType, credIndex, req.CredentialData, fabricIndex); err != nil {
			return lockdef.SetCredentialResponse{}, err
		}
		owner := s.ownerOf(credType, credIndex)
		if !req.UserIndex.Null {
			owner = &req.UserIndex.Value
		}
		s.emitLockUserChangeLocked(ctx, credentialTypeToLockDataType(req.Credential.CredentialType), lockdef.DataOperationTypeModify, owner, &credIndex)
		return respond(success, nil)
	case lockdef.DataOperationTypeClear:
	}
	return respond(invalidCommand, nil)
}

// The statuses of a SetCredential response.
const (
	success           = contract.StatusSuccess
	invalidCommand    = contract.StatusInvalidCommand
	resourceExhausted = contract.StatusResourceExhausted
	duplicate         = contract.Status(lockdef.StatusCodeDuplicate)
	occupied          = contract.Status(lockdef.StatusCodeOccupied)
)

// addCredentialCaseLocked is the Add branch of the handler above: the
// credential is added, then its user created or extended
// (auth.addCredential and auth.addUser, DoorLockServer.ts:448-524).
func (s *DoorLockServer) addCredentialCaseLocked(ctx context.Context, req lockdef.SetCredentialRequest, fabricIndex datatype.FabricIndex,
	ref store.DoorLockCredentialRef, respond func(contract.Status, *uint16) (lockdef.SetCredentialResponse, error),
) (lockdef.SetCredentialResponse, error) {
	credType, credIndex := ref.Type, ref.Index
	if s.findCredential(credType, credIndex) != nil {
		return respond(occupied, nil)
	}
	// The credential's type is checked where it is stored, as matter.js
	// validates the credentials list it assigns (checkUserRecord).
	if err := s.checkEnumValue("CredentialType", lockdef.CredentialTypeEnumDef(s.profile), credType); err != nil {
		return lockdef.SetCredentialResponse{}, err
	}
	if err := s.addCredentialLocked(credType, credIndex, req.CredentialData, fabricIndex); err != nil {
		return lockdef.SetCredentialResponse{}, err
	}
	var created *uint16
	owner := req.UserIndex.Value
	if req.UserIndex.Null {
		maxUsers, _ := s.uint16Attr(lockdef.AttrNumberOfTotalUsersSupported)
		newIndex, ok := s.findAvailableUserIndex(maxUsers)
		if !ok {
			s.removeCredentialLocked(credType, credIndex)
			return respond(occupied, nil)
		}
		user := store.DoorLockUser{
			UserIndex:               newIndex,
			UserStatus:              uint8(lockdef.UserStatusOccupiedEnabled),
			UserType:                uint8(lockdef.UserTypeUnrestrictedUser),
			CredentialRule:          uint8(lockdef.CredentialRuleSingle),
			Credentials:             []store.DoorLockCredentialRef{ref},
			CreatorFabricIndex:      fabricIndex,
			LastModifiedFabricIndex: fabricIndex,
			CreatedThroughMatter:    true,
			ModifiedThroughMatter:   true,
		}
		if !req.UserStatus.Null {
			user.UserStatus = uint8(req.UserStatus.Value)
		}
		if !req.UserType.Null {
			user.UserType = uint8(req.UserType.Value)
		}
		// A refused user takes the credential added above with it: commit
		// rolls the invoke back (checkUserRecord says where that differs
		// from matter.js).
		if err := s.checkUserRecord(&user); err != nil {
			return lockdef.SetCredentialResponse{}, err
		}
		s.addUserLocked(user)
		created, owner = &newIndex, newIndex
		s.emitLockUserChangeLocked(ctx, lockdef.LockDataTypeUserIndex, lockdef.DataOperationTypeAdd, &newIndex, &newIndex)
	} else {
		user := s.findUser(req.UserIndex.Value)
		if user == nil || fabricIndex != user.CreatorFabricIndex {
			s.removeCredentialLocked(credType, credIndex)
			return respond(invalidCommand, nil)
		}
		if perUser, _ := s.uint8Attr(lockdef.AttrNumberOfCredentialsSupportedPerUser); len(user.Credentials) >= int(perUser) {
			s.removeCredentialLocked(credType, credIndex)
			return respond(resourceExhausted, nil)
		}
		user.Credentials = append(user.Credentials, ref)
		user.LastModifiedFabricIndex, user.ModifiedThroughMatter = fabricIndex, true
		s.dirty = true
	}
	s.emitLockUserChangeLocked(ctx, credentialTypeToLockDataType(req.Credential.CredentialType), lockdef.DataOperationTypeAdd, &owner, &credIndex)
	return respond(success, created)
}

func (s *DoorLockServer) handleGetCredentialStatus(ctx context.Context, fields any) (any, error) {
	req, err := requestAs[lockdef.GetCredentialStatusRequest](fields)
	if err != nil {
		return nil, err
	}
	if err := s.enter(ctx); err != nil {
		return nil, err
	}
	defer s.op.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.getCredentialStatusLocked(req), nil
}

// getCredentialStatusLocked mirrors matter.js DoorLockServer.ts:574-602
// (getCredentialStatus).
func (s *DoorLockServer) getCredentialStatusLocked(req lockdef.GetCredentialStatusRequest) lockdef.GetCredentialStatusResponse {
	credType := uint8(req.Credential.CredentialType)
	index := req.Credential.CredentialIndex
	next := nullable(s.findNextOccupiedCredentialIndex(credType, index))
	resp := lockdef.GetCredentialStatusResponse{
		UserIndex:               spec.NullOf[uint16](),
		CreatorFabricIndex:      spec.NullOf[datatype.FabricIndex](),
		LastModifiedFabricIndex: spec.NullOf[datatype.FabricIndex](),
		NextCredentialIndex:     &next,
	}
	cred := s.findCredential(credType, index)
	if cred == nil {
		return resp
	}
	resp.CredentialExists = true
	resp.UserIndex = nullable(s.ownerOf(credType, index))
	resp.CreatorFabricIndex = fabricThroughMatter(cred.CreatedThroughMatter, cred.CreatorFabricIndex)
	resp.LastModifiedFabricIndex = fabricThroughMatter(cred.ModifiedThroughMatter, cred.LastModifiedFabricIndex)
	return resp
}

func (s *DoorLockServer) handleClearCredential(ctx context.Context, fields any) (any, error) {
	req, err := requestAs[lockdef.ClearCredentialRequest](fields)
	if err != nil {
		return nil, err
	}
	if err := s.enter(ctx); err != nil {
		return nil, err
	}
	defer s.op.Unlock()
	return nil, s.commit(ctx, func() error { return s.clearCredentialLocked(ctx, req) })
}

// clearCredentialLocked mirrors matter.js DoorLockServer.ts:604-649
// (clearCredential).
func (s *DoorLockServer) clearCredentialLocked(ctx context.Context, req lockdef.ClearCredentialRequest) error {
	if _, err := requestFabric(ctx); err != nil {
		return err
	}
	if req.Credential.Null {
		for _, t := range []lockdef.CredentialTypeEnum{
			lockdef.CredentialTypePin, lockdef.CredentialTypeRfid, lockdef.CredentialTypeFingerprint,
			lockdef.CredentialTypeFingerVein, lockdef.CredentialTypeFace,
		} {
			s.clearAllCredentialsOfTypeLocked(ctx, t)
		}
		return nil
	}
	c := req.Credential.Value
	if c.CredentialType == lockdef.CredentialTypeProgrammingPin {
		return spec.Errorf(contract.StatusInvalidCommand, "lock: cannot clear the programming PIN")
	}
	if c.CredentialIndex == clearAll {
		s.clearAllCredentialsOfTypeLocked(ctx, c.CredentialType)
		return nil
	}
	credType := uint8(c.CredentialType)
	if s.findCredential(credType, c.CredentialIndex) == nil {
		return spec.Errorf(contract.StatusInvalidCommand, "lock: credential not found")
	}
	owner := s.ownerOf(credType, c.CredentialIndex)
	s.removeCredentialFromUsersLocked(credType, c.CredentialIndex)
	s.removeCredentialLocked(credType, c.CredentialIndex)
	index := c.CredentialIndex
	s.emitLockUserChangeLocked(ctx, credentialTypeToLockDataType(c.CredentialType), lockdef.DataOperationTypeClear, owner, &index)
	return nil
}

// clearAllCredentialsOfTypeLocked mirrors matter.js DoorLockServer.ts:1456-1470.
func (s *DoorLockServer) clearAllCredentialsOfTypeLocked(ctx context.Context, credType lockdef.CredentialTypeEnum) {
	t := uint8(credType)
	for _, c := range s.data.Credentials {
		if c.Type == t {
			s.removeCredentialFromUsersLocked(t, c.Index)
		}
	}
	s.data.Credentials = slices.DeleteFunc(s.data.Credentials, func(c store.DoorLockCredential) bool { return c.Type == t })
	s.dirty = true
	idx := clearAll
	s.emitLockUserChangeLocked(ctx, credentialTypeToLockDataType(credType), lockdef.DataOperationTypeClear, &idx, &idx)
}

// removeCredentialFromUsersLocked mirrors matter.js DoorLockServer.ts:1472-1483.
func (s *DoorLockServer) removeCredentialFromUsersLocked(credType uint8, index uint16) {
	owner, ok := s.findUserIndexForCredential(credType, index)
	if !ok {
		return
	}
	if user := s.findUser(owner); user != nil {
		user.Credentials = slices.DeleteFunc(user.Credentials, func(c store.DoorLockCredentialRef) bool {
			return c.Type == credType && c.Index == index
		})
		s.dirty = true
	}
}

// clearCredentialsForUserLocked mirrors matter.js DoorLockServer.ts:1447-1454.
func (s *DoorLockServer) clearCredentialsForUserLocked(userIndex uint16) {
	user := s.findUser(userIndex)
	if user == nil {
		return
	}
	for _, c := range user.Credentials {
		s.removeCredentialLocked(c.Type, c.Index)
	}
}

// ownerOf is the user a credential belongs to, nil for none.
func (s *DoorLockServer) ownerOf(credType uint8, index uint16) *uint16 {
	if owner, ok := s.findUserIndexForCredential(credType, index); ok {
		return &owner
	}
	return nil
}

// requestMatchesUseCase is matter.js's #requestMatchesUseCase
// (DoorLockServer.ts:1375-1401): whether UserStatus and UserType fit
// OperationType and UserIndex as § 5.2.10.20 has them.
func requestMatchesUseCase(req lockdef.SetCredentialRequest) bool {
	switch {
	case req.OperationType == lockdef.DataOperationTypeAdd && req.UserIndex.Null:
		return req.UserType.Null || req.UserType.Value != lockdef.UserTypeProgrammingUser
	case req.OperationType == lockdef.DataOperationTypeModify && req.UserIndex.Null:
		return req.UserStatus.Null && !req.UserType.Null && req.UserType.Value == lockdef.UserTypeProgrammingUser &&
			req.Credential.CredentialType == lockdef.CredentialTypeProgrammingPin
	}
	return req.UserStatus.Null && req.UserType.Null
}

// credentialIndexValid mirrors matter.js DoorLockServer.ts:1403-1413:
// § 5.2.6.24.2 states index 0 for the programming PIN, the one type that
// indexes into nothing; every other type indexes from 1.
func credentialIndexValid(t lockdef.CredentialTypeEnum, index, maxIndex uint16) bool {
	if t == lockdef.CredentialTypeProgrammingPin {
		return index == 0
	}
	return index >= 1 && index <= maxIndex
}

// maxCredentialIndexForType mirrors matter.js DoorLockServer.ts:1415-1427.
func (s *DoorLockServer) maxCredentialIndexForType(t lockdef.CredentialTypeEnum) uint16 {
	var v uint16
	switch t {
	case lockdef.CredentialTypeProgrammingPin:
		// One credential, at index 0.
		return 0
	case lockdef.CredentialTypePin:
		v, _ = s.uint16Attr(lockdef.AttrNumberOfPinUsersSupported)
	case lockdef.CredentialTypeRfid:
		v, _ = s.uint16Attr(lockdef.AttrNumberOfRfidUsersSupported)
	default:
		v, _ = s.uint16Attr(lockdef.AttrNumberOfTotalUsersSupported)
	}
	return v
}

// validateCredentialDataLength mirrors matter.js DoorLockServer.ts:1429-1445;
// a length attribute the selection does not serve admits no data.
func (s *DoorLockServer) validateCredentialDataLength(t lockdef.CredentialTypeEnum, data []byte) bool {
	var minAttr, maxAttr datatype.AttributeID
	switch t {
	case lockdef.CredentialTypePin, lockdef.CredentialTypeProgrammingPin:
		minAttr, maxAttr = lockdef.AttrMinPinCodeLength, lockdef.AttrMaxPinCodeLength
	case lockdef.CredentialTypeRfid:
		minAttr, maxAttr = lockdef.AttrMinRfidCodeLength, lockdef.AttrMaxRfidCodeLength
	default:
		return true
	}
	lo, okMin := s.uint8Attr(minAttr)
	hi, okMax := s.uint8Attr(maxAttr)
	return okMin && okMax && len(data) >= int(lo) && len(data) <= int(hi)
}

// credentialTypeToLockDataType mirrors matter.js LockAuth.ts:104-121.
func credentialTypeToLockDataType(t lockdef.CredentialTypeEnum) lockdef.LockDataTypeEnum {
	switch t {
	case lockdef.CredentialTypeProgrammingPin:
		return lockdef.LockDataTypeProgrammingCode
	case lockdef.CredentialTypePin:
		return lockdef.LockDataTypePin
	case lockdef.CredentialTypeRfid:
		return lockdef.LockDataTypeRfid
	case lockdef.CredentialTypeFingerprint:
		return lockdef.LockDataTypeFingerprint
	case lockdef.CredentialTypeFingerVein:
		return lockdef.LockDataTypeFingerVein
	case lockdef.CredentialTypeFace:
		return lockdef.LockDataTypeFace
	default:
		return lockdef.LockDataTypeUnspecified
	}
}

// findCredential is LockAuth.Store.findCredential (LockAuth.ts:191-193).
func (s *DoorLockServer) findCredential(credType uint8, index uint16) *store.DoorLockCredential {
	for i := range s.data.Credentials {
		if c := &s.data.Credentials[i]; c.Type == credType && c.Index == index {
			return c
		}
	}
	return nil
}

// findNextAvailableCredentialIndex is LockAuth.Store's (LockAuth.ts:195-203).
func (s *DoorLockServer) findNextAvailableCredentialIndex(credType uint8, after, maxIndex uint16) *uint16 {
	for i := uint32(after) + 1; i <= uint32(maxIndex); i++ {
		if s.findCredential(credType, uint16(i)) == nil { //nolint:gosec // i <= maxIndex, a uint16
			idx := uint16(i) //nolint:gosec // as above
			return &idx
		}
	}
	return nil
}

// findNextOccupiedCredentialIndex is LockAuth.Store's (LockAuth.ts:205-215).
func (s *DoorLockServer) findNextOccupiedCredentialIndex(credType uint8, after uint16) *uint16 {
	var next *uint16
	for _, c := range s.data.Credentials {
		if c.Type == credType && c.Index > after && (next == nil || c.Index < *next) {
			idx := c.Index
			next = &idx
		}
	}
	return next
}

// duplicateCredential is LockAuth.Store's isDuplicateCredential
// (LockAuth.ts:217-225): another credential of the type that carries the same
// data, nil for none.
func (s *DoorLockServer) duplicateCredential(credType uint8, data []byte, exclude uint16) *store.DoorLockCredential {
	for i := range s.data.Credentials {
		if c := &s.data.Credentials[i]; c.Type == credType && c.Index != exclude && s.matches(*c, data) {
			return c
		}
	}
	return nil
}

// matches reports whether a stored credential decrypts to data.
func (s *DoorLockServer) matches(c store.DoorLockCredential, data []byte) bool {
	plain, err := s.cipher.Decrypt(c.Data)
	return err == nil && subtle.ConstantTimeCompare(plain, data) == 1
}

// addCredentialLocked is LockAuth.Store.addCredential (LockAuth.ts:229-238).
func (s *DoorLockServer) addCredentialLocked(credType uint8, index uint16, data []byte, fabricIndex datatype.FabricIndex) error {
	enc, err := s.cipher.Encrypt(data)
	if err != nil {
		return spec.Errorf(contract.StatusFailure, "lock: encrypt the credential: %w", err)
	}
	s.data.Credentials = append(s.data.Credentials, store.DoorLockCredential{
		Type: credType, Index: index, Data: enc, CreatorFabricIndex: fabricIndex, LastModifiedFabricIndex: fabricIndex,
		CreatedThroughMatter: true, ModifiedThroughMatter: true,
	})
	s.dirty = true
	return nil
}

// updateCredentialDataLocked is LockAuth.Store.updateCredentialData
// (LockAuth.ts:240-247).
func (s *DoorLockServer) updateCredentialDataLocked(credType uint8, index uint16, data []byte, fabricIndex datatype.FabricIndex) error {
	enc, err := s.cipher.Encrypt(data)
	if err != nil {
		return spec.Errorf(contract.StatusFailure, "lock: encrypt the credential: %w", err)
	}
	if c := s.findCredential(credType, index); c != nil {
		c.Data, c.LastModifiedFabricIndex, c.ModifiedThroughMatter = enc, fabricIndex, true
		s.dirty = true
	}
	return nil
}

// removeCredentialLocked is LockAuth.Store.removeCredential
// (LockAuth.ts:249-253).
func (s *DoorLockServer) removeCredentialLocked(credType uint8, index uint16) {
	s.data.Credentials = slices.DeleteFunc(s.data.Credentials, func(c store.DoorLockCredential) bool {
		return c.Type == credType && c.Index == index
	})
	s.dirty = true
}
