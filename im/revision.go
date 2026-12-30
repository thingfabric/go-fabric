// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package im

import (
	"errors"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/tlv"
)

// ErrNoRevision is what the encoder of a message handed the revision 0
// returns from its Bytes: every message states the Interaction Model
// revision of the node or controller that sends it, and the package has
// none of its own to put in its place (ADR 0039).
var ErrNoRevision = errors.New("im: the message has no InteractionModelRevision")

// putRevision writes the message's InteractionModelRevision, its last
// field.
func putRevision(enc *tlv.Encoder, rev datatype.InteractionModelRevision) {
	if rev == 0 {
		enc.Fail(ErrNoRevision)
		return
	}
	enc.PutUint(tlv.ContextTag(tagInteractionModelRevision), uint64(rev))
}
