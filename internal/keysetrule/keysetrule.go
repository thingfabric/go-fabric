// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package keysetrule is the one rule of which epochs a group key set has: what
// a member takes of a KeySetWrite (cluster/core) is what a controller keeps to
// send with (controller.Groups).
package keysetrule

import (
	"errors"
	"fmt"

	"thingfabric.dev/go-fabric/store"
)

// KeySize is the length of an epoch key, connectedhomeip's kLengthBytes
// (src/app/clusters/group-key-mgmt-server/GroupKeyManagementCluster.cpp:297-305
// at 043d5633).
const KeySize = 16

// StartDisabled mirrors matter.js MAX_64BIT_TIME
// (packages/node/src/behaviors/group-key-management/GroupKeyManagementServer.ts:33
// at 2fc8945be). An EpochStartTime that carries it on the wire disables
// its slot before the checks: start time and key are null — the rule of
// matter.js's handler (:437-448), not its wire behaviour (see
// notes/parity/by_design.md BD-Matter-GKM-MaxEpochStartDisablesSlot). On
// EpochStartTime0 that leaves the key set without EpochKey0, which the
// checks refuse with INVALID_COMMAND (:461-463).
const StartDisabled uint64 = 0xFFFFFFFFFFFFFFFF

// startIPK mirrors matter.js
// `IPK_DEFAULT_EPOCH_START_TIME` (the sentinel reserved for the IPK).
// EpochStartTime0 must be strictly greater than this value
// (GroupKeyManagementServer.ts:464-467 at 2fc8945be).
const startIPK uint64 = 0

var (
	// ErrKeySize is wrapped by the refusal of an epoch key that is not
	// [KeySize] bytes.
	ErrKeySize = errors.New("epoch key of a wrong size")
	// ErrEpochs is wrapped by the refusal of a set whose epochs do not go
	// together.
	ErrEpochs = errors.New("invalid epochs")
)

type epoch struct {
	key   []byte
	start uint64
}

func epochsOf(ks *store.GroupKeySet) [3]epoch {
	return [3]epoch{{ks.EpochKey0, ks.EpochStart0}, {ks.EpochKey1, ks.EpochStart1}, {ks.EpochKey2, ks.EpochStart2}}
}

// CheckKeySizes refuses a key that is present and not [KeySize] bytes, with
// [ErrKeySize]. An empty key is an absent one.
func CheckKeySizes(ks store.GroupKeySet) error {
	for i, e := range epochsOf(&ks) {
		if len(e.key) != 0 && len(e.key) != KeySize {
			return fmt.Errorf("%w: EpochKey%d must be exactly %d bytes, got %d", ErrKeySize, i, KeySize, len(e.key))
		}
	}
	return nil
}

// Judge answers ks as it is stored. After [CheckKeySizes], an epoch that starts
// at [StartDisabled] is taken out, and the rest is judged without it, with
// [ErrEpochs]: the first epoch has a key and a start time above 0; a further one
// has both, with a start time after that of the epoch before it, which must be
// in use, or neither.
func Judge(ks store.GroupKeySet) (store.GroupKeySet, error) {
	if err := CheckKeySizes(ks); err != nil {
		return store.GroupKeySet{}, err
	}
	epochs := epochsOf(&ks)
	for i := range epochs {
		if epochs[i].start == StartDisabled {
			epochs[i] = epoch{}
		}
		if len(epochs[i].key) == 0 {
			epochs[i].key = nil
		}
	}
	refuse := func(format string, args ...any) (store.GroupKeySet, error) {
		return store.GroupKeySet{}, fmt.Errorf("%w: "+format, append([]any{ErrEpochs}, args...)...)
	}
	if epochs[0].key == nil || epochs[0].start <= startIPK {
		return refuse("EpochKey0 or EpochStartTime0 is missing")
	}
	for i := 1; i < len(epochs); i++ {
		switch e, before := epochs[i], epochs[i-1]; {
		case e.key == nil && e.start != 0:
			return refuse("EpochKey%d must be set if EpochStartTime%d is set", i, i)
		case e.key != nil && before.key == nil:
			return refuse("EpochKey%d must be set if EpochKey%d is set", i-1, i)
		case e.key != nil && e.start <= before.start:
			return refuse("EpochStartTime%d is missing or not after EpochStartTime%d", i, i-1)
		}
	}
	ks.EpochKey0, ks.EpochStart0 = epochs[0].key, epochs[0].start
	ks.EpochKey1, ks.EpochStart1 = epochs[1].key, epochs[1].start
	ks.EpochKey2, ks.EpochStart2 = epochs[2].key, epochs[2].start
	return ks, nil
}
