// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package specserver_test

import (
	"context"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/datatype"
)

// admit holds the request fields of cmd to srv's definition as a wire
// command is held before it reaches the server ([specserver.CheckRequest], run
// by endpoint.TopologyDispatcher with the server's FeatureMap and
// attributes).
func admit(ctx context.Context, srv *specserver.Server, cmd datatype.CommandID, fields any) error {
	return specserver.CheckRequest(ctx, srv.Definition(), srv.FeatureMap(), cmd, fields, specserver.LocalRead(srv))
}

// answered holds resp, the server's answer to cmd, to srv's definition as
// the dispatcher does after the server ran ([specserver.CheckResponse]).
func answered(ctx context.Context, srv *specserver.Server, cmd datatype.CommandID, fields, resp any, err error) (any, error) {
	if err != nil {
		return resp, err
	}
	if err := specserver.CheckResponse(ctx, srv.Definition(), srv.FeatureMap(), cmd, fields, resp, specserver.LocalRead(srv)); err != nil {
		return nil, err
	}
	return resp, nil
}

// wireInvoke invokes cmd on srv as a command over the wire reaches it: the
// request gate ([admit]), the server, the response check ([answered]). A
// direct MatterInvoke is a local call and is validated by neither.
func wireInvoke(ctx context.Context, srv *specserver.Server, cmd datatype.CommandID, fields any) (any, error) {
	if err := admit(ctx, srv, cmd, fields); err != nil {
		return nil, err
	}
	resp, err := srv.MatterInvoke(ctx, cmd, fields)
	return answered(ctx, srv, cmd, fields, resp, err)
}

// wireInvokeHeld is [wireInvoke] for a self-held server: the gate,
// [specserver.InvokeHeld], the response check.
func wireInvokeHeld(ctx context.Context, srv *specserver.Server, held *specserver.SelfHeld, cmd datatype.CommandID, fields any) (any, error) {
	if err := admit(ctx, srv, cmd, fields); err != nil {
		return nil, err
	}
	resp, err := specserver.InvokeHeld(ctx, held, cmd, fields)
	return answered(ctx, srv, cmd, fields, resp, err)
}

// decodesAs is a test definition's decoder whose generated form is T: the
// definition's checks judge a payload of type T (spec.payloadType), as
// they judge a generated definition's own request and response types.
func decodesAs[T any]() func(spec.Node) (any, error) {
	return func(spec.Node) (any, error) { var v T; return v, nil }
}
