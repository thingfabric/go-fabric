// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package bridge

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/store"
)

// TestZeroSubjectIsRefusedByTheBridgeGates: the zero contract.Subject is no
// one (B7, owner decision B-O4). The subscription and report gates of the
// bridge refuse it as im's gates do — even against an ACL entry that
// grants every CASE subject of the fabric Administer — and a session the
// bridge cannot name gives no subject at all.
func TestZeroSubjectIsRefusedByTheBridgeGates(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b := newACLTestBridge(t, &aclStoreFake{entries: []store.ACLEntry{
			{FabricIndex: 1, Privilege: store.PrivilegeAdminister, AuthMode: store.AuthModeCASE},
		}})
		d := b.Dispatcher()
		zero := context.Background()
		path := accessControlACLPath()

		if got := b.readAuthorizedResults(zero, d, path); len(got) != 0 {
			t.Errorf("readAuthorizedResults: %+v, want nothing", got)
		}
		if keep := readResultAuthorizer(zero, d); keep == nil || keep(im.ReadResult{Path: path, Status: im.StatusSuccess}) {
			t.Error("readResultAuthorizer kept a result of the zero subject")
		}
		if fn, ok := im.LookupAuthority(withReadAuthority(zero, d)); !ok || fn(path.Endpoint, path.Cluster, 1).IsSuccess() {
			t.Errorf("withReadAuthority: stamped %v, want a check that refuses", ok)
		}
		if got := readDenialStatus(zero, d, im.ReadResult{Path: path, Status: im.StatusSuccess}); got != im.StatusUnsupportedAccess {
			t.Errorf("readDenialStatus = %v, want UnsupportedAccess", got)
		}
		if b.eventReadAuthorizer(d, contract.Subject{}).Allows(zero, path.Endpoint, path.Cluster) {
			t.Error("eventReadAuthorizer allowed the zero subject")
		}
		if got := b.sessionSubject(0, true); got.AuthMode != contract.AuthModeNone {
			t.Errorf("sessionSubject(0) = %+v, want the zero subject", got)
		}

		// The control: the CASE subject the entry grants reads the path.
		peer := contract.WithSubject(context.Background(), contract.Subject{AuthMode: contract.AuthModeCASE, Fabric: 1, NodeID: 0x1111, FabricFiltered: true})
		if got := b.readAuthorizedResults(peer, d, path); len(got) != 1 {
			t.Errorf("control: readAuthorizedResults(CASE) = %+v, want the result", got)
		}
	})
}
