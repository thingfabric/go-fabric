// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package cluster

import (
	"context"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/schema"
)

// ScopedReadFailed reports whether a server's fabric-scoped read of
// attrID that could not answer ends the read of clusterID's attribute, in the
// Matter version the server is built at:
// on an Interaction Model request — any subject but the node itself
// ([contract.SubjectOf], [datatype.AuthModeInternal]) — for an attribute whose access is
// fabric-scoped ([schema.VersionProfile.IsFabricScopedRead]). There the server's read
// without the request, which sees every fabric's entries whole, must not
// stand in for it, and [contract.ClusterServer.MatterRead] answers
// (nil, false): the request answers FAILURE. Anywhere else the server's
// plain read answers.
func ScopedReadFailed(ctx context.Context, version *schema.VersionProfile, clusterID datatype.ClusterID, attrID datatype.AttributeID) bool {
	return !contract.SubjectOf(ctx).IsInternal() && version.IsFabricScopedRead(clusterID, attrID)
}
