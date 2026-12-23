// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package aclrule_test

import (
	"reflect"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/aclrule"
)

// TestSubjectOfSession: which sessions have a subject and what it says; any other has
// the zero one.
func TestSubjectOfSession(t *testing.T) {
	t.Parallel()
	const pase, casep, group = datatype.AuthModePASE, datatype.AuthModeCASE, datatype.AuthModeGroup
	session := func(mode datatype.AuthMode, fabric datatype.FabricIndex, peer datatype.NodeID) aclrule.Session {
		return aclrule.Session{AuthMode: mode, Fabric: fabric, Peer: peer, CATs: []uint32{7}, Local: 9, LargeMessage: true, MaxPayload: 100}
	}
	for name, tc := range map[string]struct {
		s     aclrule.Session
		some  bool
		local datatype.NodeID
	}{
		"CASE":                          {session(casep, 1, 5), true, 9},
		"CASE on the last fabric":       {session(casep, 254, 5), true, 9},
		"CASE without a fabric":         {session(casep, 0, 5), false, 0},
		"CASE without a peer":           {session(casep, 1, 0), false, 0},
		"CASE on an index that is none": {session(casep, 255, 5), false, 0},
		"PASE":                          {session(pase, 0, 0), true, 0},
		"PASE a fabric adopted":         {session(pase, 1, 0), true, 9},
		"PASE on an index that is none": {session(pase, 255, 0), false, 0},
		"a group's":                     {session(group, 1, 5), false, 0},
		"of a mode it does not say":     {session(datatype.AuthModeNone, 1, 5), false, 0},
		"the node's own":                {session(datatype.AuthModeInternal, 1, 5), false, 0},
	} {
		want := contract.Subject{}
		if tc.some {
			want = contract.Subject{
				AuthMode: tc.s.AuthMode, Fabric: tc.s.Fabric, NodeID: tc.s.Peer, CATs: tc.s.CATs,
				LocalNodeID: tc.local, LargeMessage: true, MaxPayload: 100,
			}
		}
		if got := aclrule.SubjectOfSession(tc.s); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %+v, want %+v", name, got, want)
		}
	}
}
