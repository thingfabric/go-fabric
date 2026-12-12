// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package node

import (
	"testing"

	"thingfabric.dev/go-fabric/secure/sessionparams"
	"thingfabric.dev/go-fabric/secure/sigma"
)

// TestInitiatorRecordKeepsTheMergedParameters (fable-c6-sec B1): the
// node's initiator saves the session's merged parameters in the new
// resumption record, as matter.js does (CaseClient.ts:218, :365 at
// db91886c): a resumption whose Sigma2Resume states none keeps the old
// record's, so a second such resumption still knows the peer's
// intervals; a field the peer states replaces the record's; a full CASE
// saves what the Sigma2 stated, the old record not read.
func TestInitiatorRecordKeepsTheMergedParameters(t *testing.T) {
	t.Parallel()
	record := &sessionparams.Parameters{SessionIdleInterval: 4321, SessionActiveInterval: 765, MaxPathsPerInvoke: 4}
	first := initiatorRecordParameters(sigma.InitiatorResult{Resumed: true}, record)
	if first != *record {
		t.Fatalf("resumption without parameters saved %+v, want the record's %+v", first, *record)
	}
	second := initiatorRecordParameters(sigma.InitiatorResult{Resumed: true}, &first)
	if second != *record {
		t.Fatalf("second resumption saved %+v, want the record's %+v", second, *record)
	}
	stated := initiatorRecordParameters(sigma.InitiatorResult{Resumed: true, PeerSessionParams: &sessionparams.Parameters{SessionIdleInterval: 1500}}, record)
	if want := (sessionparams.Parameters{SessionIdleInterval: 1500, SessionActiveInterval: 765, MaxPathsPerInvoke: 4}); stated != want {
		t.Fatalf("partly stated parameters saved %+v, want %+v", stated, want)
	}
	full := initiatorRecordParameters(sigma.InitiatorResult{PeerSessionParams: &sessionparams.Parameters{SessionActiveInterval: 300}}, record)
	if want := (sessionparams.Parameters{SessionActiveInterval: 300}); full != want {
		t.Fatalf("full CASE saved %+v, want only the Sigma2's %+v", full, want)
	}
}
