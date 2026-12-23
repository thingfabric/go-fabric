// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package thobserve lets a certification test harness see the commands a node
// serves with their fields, as the Interaction Model decoded and answered
// them. A certification case with the controller as its device under test
// proves the controller by what the other side received — an attestation nonce,
// the fields of an AddNOC — and the reference daemon is that other side.
//
// A sink travels in the context the handlers of a node or a controller run
// under (node.Config.HandlerContext, controller.Config.HandlerContext).
// Without one the Interaction Model asks the context once per InvokeRequest
// and does nothing else. The key is this package's, so that no embedder of
// the module can install a sink.
//
// A sink sees what crossed the wire in an Invoke, and nothing else: no key, no
// passcode, no read, write or subscription. The fields of a command may be
// secret all the same (AddNOC carries the fabric's IPK); who installs a sink
// keeps them out of logs.
package thobserve

import (
	"context"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

// Invoke is one command and its answer.
type Invoke struct {
	// Subject is who sent the command.
	Subject  contract.Subject
	Endpoint datatype.EndpointNumber
	Cluster  datatype.ClusterID
	Command  datatype.CommandID
	// Request is the command's decoded fields, the cluster's request struct;
	// nil when they were refused.
	Request any
	// Response is the response struct, nil for an answer of a status alone.
	Response any
	// Status is the answer's status, SUCCESS beside a Response.
	Status contract.Status
}

type sinkKey struct{}

// ModuleRequestKey marks the key for hostcall.Enter: a call into the host does not
// carry the sink.
func (sinkKey) ModuleRequestKey() {}

// With returns ctx carrying sink, which is called on the goroutine that serves
// the request, after the commands of an InvokeRequest ran and before the
// response is sent, once per answer and in their order.
func With(ctx context.Context, sink func(Invoke)) context.Context {
	return context.WithValue(ctx, sinkKey{}, sink)
}

// From is ctx's sink, nil without one.
func From(ctx context.Context) func(Invoke) {
	sink, _ := ctx.Value(sinkKey{}).(func(Invoke))
	return sink
}
