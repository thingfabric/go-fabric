// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package im

import (
	"testing"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestRequestFlagsForSendingParityMatterJS ports the
// "InteractionClientMessenger.requestFlagsForSending" group of matter.js
// packages/protocol/test/interaction/InteractionClientMessengerTest.ts:1010-1067
// at 2fc8945be (matter.js #5069): the sender's rule for a false SuppressResponse and
// TimedRequest. matter.js returns the request without the omitted flags; the
// Go rule returns the encoding the encoders apply (RequestEncoding), and a
// true flag stays on the wire whatever it says
// (TestRequestEncodingOmitFalseFlags), which is "keeps a flag that is true".
func TestRequestFlagsForSendingParityMatterJS(t *testing.T) {
	t.Parallel()
	const rev = FalseRequestFlagsOmittedFromRevision
	for _, tc := range []struct {
		name        string
		omit, group bool
		peer        uint16
		own         datatype.InteractionModelRevision
		wantOmitted bool
	}{
		{"sends both flags below the revision that leaves out false flags (group)", false, true, 12, rev - 1, false},
		{"sends both flags below the revision that leaves out false flags (unicast)", false, false, rev, rev - 1, false},
		{"sends both flags in a group request", false, true, rev, rev, false},
		{"leaves out false flags of a request to a peer at that revision", false, false, rev, rev, true},
		{"sends both flags to a peer below that revision", false, false, rev - 1, rev, false},
		{"leaves out false flags of a group request when forced", true, true, 12, rev, true},
		{"leaves out false flags when forced, whatever the revisions", true, false, rev - 1, rev - 1, true},
		{"keeps a flag that is true", false, false, rev, rev, true},
		{"sends both flags at the current revision of this node", false, false, rev, versiontest.IM(), false},
	} {
		if got := RequestFlagsForSending(tc.own, tc.omit, tc.group, tc.peer); got.OmitFalseFlags != tc.wantOmitted {
			t.Errorf("%s: OmitFalseFlags %v, want %v", tc.name, got.OmitFalseFlags, tc.wantOmitted)
		}
	}
	// The last row holds for Matter 1.6; matter.js keeps the same row so that
	// a raised revision is noticed (InteractionClientMessengerTest.ts:1063-1066).
	// Here a version of revision 14 or later leaves the flags out by the rule,
	// for every sender (ADR 0039).
}
