// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2021-2022 Project CHIP Authors, Apache-2.0.

// Package aclsubject is the match of one access-control subject against a
// requester: a node id, or a CASE Authenticated Tag (CAT) written as a
// subject id. The access-control rule (internal/aclrule) and the suppression
// of ICD Check-Ins (icd) decide with it, so the two cannot disagree on whom a
// subject names.
package aclsubject

import (
	"slices"

	"thingfabric.dev/go-fabric/datatype"
)

// The subject ids of CASE Authenticated Tags: 0xFFFF_FFFD in the upper half,
// the tag in the lower one, its identifier above its version.
const (
	catPrefix uint64 = 0xFFFF_FFFD_0000_0000
	catMask   uint64 = 0xFFFF_FFFF_0000_0000
)

// OfCAT is the subject id of the tag cat.
func OfCAT(cat uint32) uint64 { return catPrefix | uint64(cat) }

// Covers reports whether subject names the requester with the node id node and
// the tags cats: the node id itself, or a tag it covers ([CoversCAT]). A
// subject of another kind, a group id say, names no one.
func Covers(subject uint64, node datatype.NodeID, cats []uint32) bool {
	if subject&catMask == catPrefix {
		tag := uint32(subject & 0xFFFF_FFFF)
		return slices.ContainsFunc(cats, func(held uint32) bool { return CoversCAT(tag, held) })
	}
	return node != 0 && subject == uint64(node)
}

// SameCATs reports whether a and b hold the same tags, as sets: order and
// repetition say nothing. Mirrors matter.js
// packages/protocol/src/session/SessionManager.ts:1246-1250 at effbe2151
// (hasEqualCats).
func SameCATs(a, b []uint32) bool {
	in := func(tags []uint32) func(uint32) bool {
		return func(tag uint32) bool { return !slices.Contains(tags, tag) }
	}
	return !slices.ContainsFunc(a, in(b)) && !slices.ContainsFunc(b, in(a))
}

// CoversCAT reports whether the tag of a subject covers the tag held: the
// same identifier, held in at least the subject's version. A subject's tag of
// version 0 is invalid and covers none, as in connectedhomeip
// (src/lib/core/CASEAuthTag.h:184-200 at 043d5633,
// CheckSubjectAgainstCATs); matter.js's subject match has no rule for it,
// its server refuses the entry when it is written
// (AccessControlServer.ts:205-212 at effbe2151;
// BD-Matter-ACL-CATVersionZero).
func CoversCAT(tag, held uint32) bool {
	version := tag & 0xFFFF
	return version != 0 && tag>>16 == held>>16 && held&0xFFFF >= version
}
