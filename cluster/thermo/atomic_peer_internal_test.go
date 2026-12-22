// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package thermo

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

// TestAtomicPeerOfNeedsAPeer holds the Atomic Writer to a peer's subject,
// its fabric read through contract.Subject.FabricView (A60): a subject
// built by hand with a fabric but no peer's auth mode is no writer, as the
// node itself, a group and a PASE session (node id 0) are none.
func TestAtomicPeerOfNeedsAPeer(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		subject contract.Subject
		want    atomicPeer
		ok      bool
	}{
		{"CASE peer", contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 2, NodeID: 7}, atomicPeer{fabricIndex: 2, nodeID: 7}, true},
		{"hand-built, no auth mode", contract.Subject{Fabric: 2, NodeID: 7}, atomicPeer{}, false},
		{"internal", contract.Subject{AuthMode: datatype.AuthModeInternal, Fabric: 2, NodeID: 7}, atomicPeer{}, false},
		{"group", contract.Subject{AuthMode: datatype.AuthModeGroup, Fabric: 2, NodeID: 7}, atomicPeer{}, false},
		{"PASE", contract.Subject{AuthMode: datatype.AuthModePASE, Fabric: 2}, atomicPeer{}, false},
	} {
		got, ok := atomicPeerOf(contract.WithSubject(context.Background(), tc.subject))
		if ok != tc.ok || got != tc.want {
			t.Errorf("%s: (%+v, %v), want (%+v, %v)", tc.name, got, ok, tc.want, tc.ok)
		}
	}
}
