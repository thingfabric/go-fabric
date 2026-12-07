// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package cluster

import (
	"context"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/schema"
)

// ScopedReadFailed reports whether a server's fabric-scoped read of
// attrID that could not answer ends the read of clusterID's attribute:
// on an Interaction Model request — ctx carries an accessing fabric
// ([contract.AccessingFabric]) — for an attribute whose access is
// fabric-scoped ([schema.IsFabricScopedRead]). There the server's read
// without the request, which sees every fabric's entries whole, must not
// stand in for it, and [contract.ClusterServer.MatterRead] answers
// (nil, false): the request answers FAILURE. Anywhere else the server's
// plain read answers.
func ScopedReadFailed(ctx context.Context, clusterID datatype.ClusterID, attrID datatype.AttributeID) bool {
	_, _, request := contract.AccessingFabric(ctx)
	return request && schema.IsFabricScopedRead(clusterID, attrID)
}
