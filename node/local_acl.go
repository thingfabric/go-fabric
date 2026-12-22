// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node

import (
	"context"
	"log/slog"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

// addLocalOperateEntry adds an Operate entry for CASE, no subject, one
// target (epID, cluster) to fabricIndex's ACL unless the ACL holds one —
// the entry the node writes for a served WebRtcTransportRequestor and OTA
// provider — through [core.AccessControl.EnsureEntry]: the read of the
// fabric and its list, the comparison and the store are one step under
// the server's write lock, nothing is stored for a fabric the store no
// longer lists or an AddNOC has not committed (the node's pass at the
// fabric's CommissioningComplete adds it then), the DataVersion moves and
// no AccessControlEntryChanged is emitted. Reports whether the entry was
// stored; event names the log line (<event>_add).
func (n *Node) addLocalOperateEntry(ctx context.Context, fabricIndex datatype.FabricIndex, epID datatype.EndpointNumber, cluster datatype.ClusterID, event string) bool {
	ep, cl := epID, cluster
	added, err := n.root.AccessControl.EnsureEntry(ctx, contract.ACLEntry{
		FabricIndex: fabricIndex, Privilege: datatype.PrivilegeOperate, AuthMode: datatype.AuthModeCASE,
		Targets: []contract.ACLTarget{{Endpoint: &ep, Cluster: &cl}},
	})
	if err != nil {
		n.logger.WarnContext(ctx, event+"_add", slog.Any("err", err))
		return false
	}
	return added
}
