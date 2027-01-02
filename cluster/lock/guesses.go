// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package lock

import (
	"context"
	"log/slog"
	"slices"
	"time"

	lockdef "thingfabric.dev/go-fabric/cluster/spec/doorlock"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/store"
)

// credentialGuesses are what one fabric learnt from SetCredential about the
// credentials of the others. Duplicate says that the lock holds the data, any
// later answer that it does not, so each answer is an attempt at somebody
// else's code. The attempts are limited as wrong codes are, by
// WrongCodeEntryLimit within UserCodeTemporaryDisableTime, but counted on
// their own: an administrator who uses them up may set no credential for that
// time, while the door and the other fabrics' administrators go on as before.
//
// The first time a fabric sets an index within that time is no attempt, so a
// lock's codes can be entered one after the other. Nothing is counted while
// the lock holds no credential of the type from another fabric.
type credentialGuesses struct {
	// since is the clock.MonotonicOf reading of the first entry; all of it is
	// void once the disable time passed.
	since time.Duration
	count int
	set   []store.DoorLockCredentialRef
	// spent says the limit was reached; the disable time then runs from
	// since anew.
	spent bool
}

// guessGuard is the lockout the host configured. The attributes are an
// administrator's to write; for the guesses they can tighten it only.
type guessGuard struct{ limit, disable uint8 }

func (s *DoorLockServer) guessLimits() (limit int, disable time.Duration) {
	limit, disable = int(s.guard.limit), time.Duration(s.guard.disable)*time.Second
	if v, ok := s.uint8Attr(lockdef.AttrWrongCodeEntryLimit); ok {
		limit = min(limit, int(v))
	}
	if v, ok := s.uint8Attr(lockdef.AttrUserCodeTemporaryDisableTime); ok {
		disable = max(disable, time.Duration(v)*time.Second)
	}
	return limit, disable
}

// guessesSpentLocked reports a fabric that may set no credential now.
func (s *DoorLockServer) guessesSpentLocked(fabric datatype.FabricIndex) bool {
	_, disable := s.guessLimits()
	return s.guard.limit > 0 && s.attempts.guessesSpent(fabric, disable)
}

// setAgainLocked records that the fabric set the index and reports whether it
// had done so before.
func (s *DoorLockServer) setAgainLocked(fabric datatype.FabricIndex, ref store.DoorLockCredentialRef) bool {
	_, disable := s.guessLimits()
	return s.attempts.setAgain(fabric, ref, disable)
}

// countGuessLocked counts an attempt and logs one that hit, and the end of
// them, with the fabric and node that made it and never the data.
func (s *DoorLockServer) countGuessLocked(ctx context.Context, fabric datatype.FabricIndex, ref store.DoorLockCredentialRef, hit bool) {
	log := s.logger().With(
		slog.Int("fabric_index", int(fabric)), slog.Uint64("node_id", uint64(contract.SubjectOf(ctx).NodeID)),
		slog.Uint64("type", uint64(ref.Type)),
	)
	if hit {
		log.WarnContext(ctx, "matter.doorlock.credential_of_another_fabric_repeated")
	}
	limit, disable := s.guessLimits()
	if limit == 0 || !s.attempts.guess(fabric, limit, disable) {
		return
	}
	log.WarnContext(ctx, "matter.doorlock.set_credential_disabled", slog.Duration("lockout", disable))
}

// holdsForeignCredential reports a credential of the type that another fabric
// than fabric created, or the lock itself.
func (s *DoorLockServer) holdsForeignCredential(credType uint8, fabric datatype.FabricIndex) bool {
	return slices.ContainsFunc(s.data.Credentials, func(c store.DoorLockCredential) bool {
		return c.Type == credType && c.CreatorFabricIndex != fabric
	})
}
