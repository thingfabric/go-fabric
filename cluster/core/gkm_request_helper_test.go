// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core_test

import (
	"thingfabric.dev/go-fabric/cluster/spec"
	gkmdef "thingfabric.dev/go-fabric/cluster/spec/groupkeymanagement"
)

// keySetWrite is the KeySetWrite request carrying gks as a controller
// sends it: an absent key and a start time of 0 are null, so a test
// written against the module's key-set struct keeps its meaning (#136:
// the generated request is the server's one form).
// keySet is a key set as a test states it: a nil key and a start time of 0
// are null on the wire.
type keySet struct {
	GroupKeySetID          uint16
	GroupKeySecurityPolicy uint8
	EpochKey0              []byte
	EpochStartTime0        uint64
	EpochKey1              []byte
	EpochStartTime1        uint64
	EpochKey2              []byte
	EpochStartTime2        uint64

	GroupKeyMulticastPolicy uint8
}

func keySetWrite(gks keySet) gkmdef.KeySetWriteRequest {
	return gkmdef.KeySetWriteRequest{GroupKeySet: toGeneratedKeySet(gks)}
}

// toGeneratedKeySet is gks in the generated form; see [keySetWrite].
func toGeneratedKeySet(gks keySet) gkmdef.GroupKeySetStruct {
	key := func(b []byte) spec.Nullable[[]byte] {
		if b == nil {
			return spec.Nullable[[]byte]{Null: true}
		}
		return spec.Nullable[[]byte]{Value: b}
	}
	start := func(v uint64) spec.Nullable[uint64] {
		if v == 0 {
			return spec.Nullable[uint64]{Null: true}
		}
		return spec.Nullable[uint64]{Value: v}
	}
	policy := gkmdef.GroupKeyMulticastPolicyEnum(gks.GroupKeyMulticastPolicy)
	return gkmdef.GroupKeySetStruct{
		GroupKeySetId:           gks.GroupKeySetID,
		GroupKeySecurityPolicy:  gkmdef.GroupKeySecurityPolicyEnum(gks.GroupKeySecurityPolicy),
		EpochKey0:               key(gks.EpochKey0),
		EpochStartTime0:         start(gks.EpochStartTime0),
		EpochKey1:               key(gks.EpochKey1),
		EpochStartTime1:         start(gks.EpochStartTime1),
		EpochKey2:               key(gks.EpochKey2),
		EpochStartTime2:         start(gks.EpochStartTime2),
		GroupKeyMulticastPolicy: &policy,
	}
}
