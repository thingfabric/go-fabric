// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package lock_test

import (
	"context"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// wireInvoke invokes cmd on srv as a command over the wire reaches it: the
// request held to the definition first, with the server's FeatureMap and
// attributes ([specserver.CheckRequest], as endpoint.TopologyDispatcher holds
// every wire command before MatterInvoke), then the server, then its
// response ([specserver.CheckResponse]). A direct MatterInvoke is a local call
// and is validated by neither.
func wireInvoke(ctx context.Context, srv contract.ClusterServer, cmd datatype.CommandID, fields any) (any, error) {
	var features uint32
	if v, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), spec.AttrFeatureMap); ok {
		features, _ = v.(uint32)
	}
	def := spec.DefinitionsOf(versiontest.Profile()).Cluster(srv.MatterDescribe().ID)
	if err := specserver.CheckRequest(ctx, def, features, cmd, fields, specserver.LocalRead(srv)); err != nil {
		return nil, err
	}
	resp, err := srv.MatterInvoke(ctx, cmd, fields)
	if err != nil {
		return resp, err
	}
	if err := specserver.CheckResponse(ctx, def, features, cmd, fields, resp, specserver.LocalRead(srv)); err != nil {
		return nil, err
	}
	return resp, nil
}
