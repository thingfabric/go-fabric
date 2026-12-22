// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	mattercore "thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/tlv"
)

// encodeSceneInfoList writes the FabricSceneInfo attribute
// (scenes-management.element.ts SceneInfoStruct field order).
func encodeSceneInfoList(enc *tlv.Encoder, tag tlv.Tag, list []mattercore.SceneInfoStruct) {
	enc.StartArray(tag)
	for _, s := range list {
		enc.StartStruct(tlv.AnonymousTag())
		enc.PutUint(tlv.ContextTag(0), uint64(s.SceneCount))
		// The dispatcher scopes the fabric-sensitive fields
		// (im.MaskFabricScoped).
		enc.PutUint(tlv.ContextTag(1), uint64(s.CurrentScene))
		enc.PutUint(tlv.ContextTag(2), uint64(s.CurrentGroup))
		enc.PutBool(tlv.ContextTag(3), s.SceneValid)
		enc.PutUint(tlv.ContextTag(4), uint64(s.RemainingCapacity))
		enc.PutUint(tlv.ContextTag(0xFE), uint64(s.FabricIndex))
		_ = enc.EndContainer()
	}
	_ = enc.EndContainer()
}
