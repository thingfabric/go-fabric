// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package node

import (
	"testing"

	"thingfabric.dev/go-fabric/secure/sessionparams"
	"thingfabric.dev/go-fabric/secure/sigma"
)

// TestInitiatorRecordKeepsTheMergedParameters: the node's initiator
// saves the session's merged parameters in the new resumption record,
// as matter.js does (CaseClient.ts:218, :365 at 2fc8945be): a
// resumption whose Sigma2Resume states none keeps the old record's, so
// a second such resumption still knows the peer's intervals; a field
// the peer states replaces the record's; a full CASE whose Sigma2 states
// parameters lays them over the record's, the three intervals reset to
// the Sigma2's or the default first.
func TestInitiatorRecordKeepsTheMergedParameters(t *testing.T) {
	t.Parallel()
	record := &sessionparams.Parameters{SessionIdleInterval: 4321, SessionActiveInterval: 765, MaxPathsPerInvoke: 4}
	first := initiatorRecordParameters(sigma.InitiatorResult{Resumed: true}, record, nil)
	if first != *record {
		t.Fatalf("resumption without parameters saved %+v, want the record's %+v", first, *record)
	}
	second := initiatorRecordParameters(sigma.InitiatorResult{Resumed: true}, &first, nil)
	if second != *record {
		t.Fatalf("second resumption saved %+v, want the record's %+v", second, *record)
	}
	stated := initiatorRecordParameters(sigma.InitiatorResult{Resumed: true, PeerSessionParams: &sessionparams.Parameters{SessionIdleInterval: 1500}}, record, nil)
	if want := (sessionparams.Parameters{SessionIdleInterval: 1500, SessionActiveInterval: 765, MaxPathsPerInvoke: 4}); stated != want {
		t.Fatalf("partly stated parameters saved %+v, want %+v", stated, want)
	}
	// A full CASE whose Sigma2 states a struct keeps the record's other
	// fields under the Sigma2's, the three intervals reset to the Sigma2's
	// or the default (matter.js CaseClient.ts:246-248, :252-255, :365 at
	// 2fc8945be).
	full := initiatorRecordParameters(sigma.InitiatorResult{PeerSessionParams: &sessionparams.Parameters{SessionActiveInterval: 300}}, record, nil)
	if want := (sessionparams.Parameters{SessionActiveInterval: 300, MaxPathsPerInvoke: 4}); full != want {
		t.Fatalf("full CASE saved %+v, want the record's MaxPathsPerInvoke under the Sigma2's intervals %+v", full, want)
	}
	over := initiatorRecordParameters(sigma.InitiatorResult{PeerSessionParams: &sessionparams.Parameters{SessionIdleInterval: 1200, MaxPathsPerInvoke: 8, DataModelRevision: 19}},
		&sessionparams.Parameters{SessionIdleInterval: 4321, SessionActiveThreshold: 3000, MaxPathsPerInvoke: 4, SpecificationVersion: 0x01040200}, nil)
	if want := (sessionparams.Parameters{SessionIdleInterval: 1200, MaxPathsPerInvoke: 8, DataModelRevision: 19, SpecificationVersion: 0x01040200}); over != want {
		t.Fatalf("full CASE with a struct saved %+v, want %+v", over, want)
	}
	// A full CASE whose Sigma2 states no SessionParameters keeps the old
	// record's parameters, with the intervals the session ran on (the
	// bridge's composed known) laid over them — matter.js keeps the last
	// report when a session reported nothing (PeerDescriptor.ts:147-149 at
	// 2fc8945be) and saves the session's parameters (CaseClient.ts:365).
	known := &sessionparams.Parameters{SessionIdleInterval: 4321, SessionActiveInterval: 765, SessionActiveThreshold: 2000}
	silent := initiatorRecordParameters(sigma.InitiatorResult{}, record, known)
	if want := (sessionparams.Parameters{SessionIdleInterval: 4321, SessionActiveInterval: 765, SessionActiveThreshold: 2000, MaxPathsPerInvoke: 4}); silent != want {
		t.Fatalf("full CASE without Sigma2 parameters saved %+v, want %+v", silent, want)
	}
	if none := initiatorRecordParameters(sigma.InitiatorResult{}, nil, nil); none != (sessionparams.Parameters{}) {
		t.Fatalf("full CASE with nothing known saved %+v, want nothing", none)
	}
}

// TestInitiatorRecordKeepsTheRevisionOfASilentPeer: a peer whose full CASE
// states no SessionParameters has an unknown Interaction Model revision for
// that session (bridge, TestInitiatedSessionPeerRevision), and the record
// keeps the one it stated last, which a resumption it answers without
// parameters goes by; one it does state replaces the record's.
func TestInitiatorRecordKeepsTheRevisionOfASilentPeer(t *testing.T) {
	t.Parallel()
	composed := &sessionparams.Parameters{SessionIdleInterval: 4321} // what the bridge knows: the timing alone
	record := initiatorRecordParameters(sigma.InitiatorResult{}, &sessionparams.Parameters{InteractionModelRevision: 14}, composed)
	if record.InteractionModelRevision != 14 || record.SessionIdleInterval != 4321 {
		t.Fatalf("a full CASE without parameters saved %+v, want revision 14 with the composed timing", record)
	}
	resumed := initiatorRecordParameters(sigma.InitiatorResult{Resumed: true}, &record, &record)
	if resumed.InteractionModelRevision != 14 {
		t.Errorf("a resumption without parameters saved revision %d, want 14", resumed.InteractionModelRevision)
	}
	for _, r := range []bool{false, true} {
		stated := initiatorRecordParameters(sigma.InitiatorResult{Resumed: r, PeerSessionParams: &sessionparams.Parameters{InteractionModelRevision: 13}}, &record, nil)
		if stated.InteractionModelRevision != 13 {
			t.Errorf("resumed %t: a stated revision 13 saved %d", r, stated.InteractionModelRevision)
		}
	}
}
