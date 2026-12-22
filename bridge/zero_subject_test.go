// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/store"
)

// TestZeroSubjectIsRefusedByTheBridgeGates: the zero contract.Subject is no
// one (B7, owner decision B-O4). The subscription and report gates of the
// bridge refuse it as im's gates do — even against an ACL entry that
// grants every CASE subject of the fabric Administer; the node itself
// (datatype.AuthModeInternal) is no peer and is refused the same — and a session the
// bridge cannot name gives no subject at all.
func TestZeroSubjectIsRefusedByTheBridgeGates(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b := newACLTestBridge(t, &aclStoreFake{entries: []store.ACLEntry{
			{FabricIndex: 1, Privilege: datatype.PrivilegeAdminister, AuthMode: datatype.AuthModeCASE},
		}})
		d := b.Dispatcher()
		path := accessControlACLPath()

		// The zero subject and the node itself: neither is a peer, and the
		// node itself stated beside a fabric the entry grants is no CASE
		// subject.
		for name, s := range map[string]contract.Subject{
			"zero":               {},
			"internal":           contract.InternalSubject(),
			"internal, fabric 1": {AuthMode: datatype.AuthModeInternal, Fabric: 1, NodeID: 0x1111, FabricFiltered: true},
		} {
			ctx := contract.WithSubject(context.Background(), s)
			if name == "zero" {
				ctx = context.Background()
			}
			if got := b.readAuthorizedResults(ctx, d, path); len(got) != 0 {
				t.Errorf("%s: readAuthorizedResults: %+v, want nothing", name, got)
			}
			if keep := readResultAuthorizer(ctx, d); keep == nil || keep(im.ReadResult{Path: path, Status: contract.StatusSuccess}) {
				t.Errorf("%s: readResultAuthorizer kept a result", name)
			}
			if fn, ok := im.LookupAuthority(withReadAuthority(ctx, d)); !ok || fn(path.Endpoint, path.Cluster, 1).IsSuccess() {
				t.Errorf("%s: withReadAuthority: stamped %v, want a check that refuses", name, ok)
			}
			if got := readDenialStatus(ctx, d, im.ReadResult{Path: path, Status: contract.StatusSuccess}); got != contract.StatusUnsupportedAccess {
				t.Errorf("%s: readDenialStatus = %v, want UnsupportedAccess", name, got)
			}
			if b.eventReadAuthorizer(d, s).Allows(ctx, path.Endpoint, path.Cluster) {
				t.Errorf("%s: eventReadAuthorizer allowed it", name)
			}
		}
		if got := b.sessionSubject(0, true); got.AuthMode != datatype.AuthModeNone {
			t.Errorf("sessionSubject(0) = %+v, want the zero subject", got)
		}

		// The control: the CASE subject the entry grants reads the path.
		peer := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, NodeID: 0x1111, FabricFiltered: true})
		if got := b.readAuthorizedResults(peer, d, path); len(got) != 1 {
			t.Errorf("control: readAuthorizedResults(CASE) = %+v, want the result", got)
		}
	})
}

// TestSessionSubjectNamesCASEOnlyWithAFabricAndANode: a session that is not
// PASE is CASE only when it names a fabric in 1..254 and a peer node;
// otherwise it has no subject (L2 of the W5 B7 fact note).
func TestSessionSubjectNamesCASEOnlyWithAFabricAndANode(t *testing.T) {
	t.Parallel()
	b := newACLTestBridge(t, &aclStoreFake{})
	b.mu.Lock()
	b.sessions = sessionTable{7: {1, 0x1111}, 8: {0, 0x2222}, 9: {255, 0x3333}, 10: {1, 0}}
	b.mu.Unlock()
	if got := b.sessionSubject(7, true); got.AuthMode != datatype.AuthModeCASE || got.Fabric != 1 || got.NodeID != 0x1111 || !got.FabricFiltered {
		t.Errorf("sessionSubject(7) = %+v, want CASE on fabric 1 for node 0x1111", got)
	}
	for _, sid := range []datatype.SessionID{8, 9, 10, 11} {
		if got := b.sessionSubject(sid, true); got.AuthMode != datatype.AuthModeNone || got.Fabric != 0 || got.NodeID != 0 {
			t.Errorf("sessionSubject(%d) = %+v, want the zero subject", sid, got)
		}
	}
}
