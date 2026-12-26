// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridge

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/store"
)

// TestReadExistenceAfterAccessParity: a requester the access control list
// refuses is answered UNSUPPORTED_ACCESS for a concrete path, on a Read as in a
// Subscribe's priming report, whether the path's endpoint, cluster or attribute
// exists or not; one with View is told what is missing. Mirrors matter.js
// packages/protocol/src/action/server/AttributeReadResponse.ts:250-267 at
// 2fc8945be (#addConcrete: View at the path's location, then the existence
// statuses).
func TestReadExistenceAfterAccessParity(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		view := []store.ACLEntry{{FabricIndex: 1, Privilege: datatype.PrivilegeView, AuthMode: datatype.AuthModeCASE}}
		at := func(ep datatype.EndpointNumber, cluster datatype.ClusterID, attr datatype.AttributeID) im.ConcreteAttributePath {
			return im.ConcreteAttributePath{Endpoint: ep, Cluster: cluster, Attribute: attr, HasEndpoint: true, HasCluster: true, HasAttribute: true}
		}
		ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, NodeID: 0x1111, FabricFiltered: true})
		for name, tc := range map[string]struct {
			path   im.ConcreteAttributePath
			exists contract.Status
		}{
			"a missing endpoint":  {at(77, 0x001F, 0), contract.StatusUnsupportedEndpoint},
			"a missing cluster":   {at(0, 0xFFF1FC77, 0), contract.StatusUnsupportedCluster},
			"a missing attribute": {at(0, 0x001F, 0x7F), contract.StatusUnsupportedAttribute},
		} {
			for who, r := range map[string]struct {
				acl  []store.ACLEntry
				want contract.Status
			}{
				"refused":   {nil, contract.StatusUnsupportedAccess},
				"with View": {view, tc.exists},
			} {
				b := newACLTestBridge(t, &aclStoreFake{entries: r.acl})
				paths := []im.ConcreteAttributePath{tc.path}
				read := im.HandleReadRequest(ctx, b.Dispatcher(), contract.SubjectOf(ctx), im.ReadRequest{AttributeRequests: paths, FabricFiltered: true}).Reports
				if len(read) != 1 || !read[0].IsStatus || read[0].Status.Status != r.want {
					t.Errorf("%s, %s: Read answers %+v, want %v", name, who, read, r.want)
				}
				primed, _ := b.primingReport(ctx, b.Dispatcher(), im.SubscribeRequest{AttributeRequests: paths, FabricFiltered: true})
				if len(primed.Reports) != 1 || !primed.Reports[0].IsStatus || primed.Reports[0].Status.Status != r.want {
					t.Errorf("%s, %s: the priming report answers %+v, want %v", name, who, primed.Reports, r.want)
				}
			}
		}
	})
}
