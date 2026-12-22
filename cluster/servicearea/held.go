// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package servicearea

import (
	"context"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/datatype"
)

// heldSource answers the reads of the specserver.Server a self-held server
// routes its commands through ([newHeld]) from the server's own state:
// the attributes a request's or a response's conformance names.
type heldSource func(ctx context.Context, attrID datatype.AttributeID) (any, bool)

// MatterAttribute implements [specserver.Source]: the read runs under the
// reading operation's ctx.
func (h heldSource) MatterAttribute(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	return h(ctx, attrID)
}

// newHeld builds the specserver.Server a self-held server that keeps its own
// state routes MatterInvoke through with [specserver.InvokeHeld] (review II,
// decision 154): its instance is the server's, its reads are read's, and
// every request command of the definition is handed to invoke — the
// server's own logic, which runs when the host registered no handler. The
// request is admitted, and the response checked, with the server's
// attributes resolving the names their conformance takes.
func newHeld(def *spec.Cluster, opts specserver.Selection, read func(context.Context, datatype.AttributeID) (any, bool), invoke func(ctx context.Context, cmdID datatype.CommandID, fields any) (any, error)) (*specserver.Server, error) {
	// Every command id of the definition: a response id is never
	// dispatched (the instance accepts requests only), and one that shares
	// a request's id maps to the same handler.
	handlers := map[datatype.CommandID]specserver.CommandHandler{}
	for i := range def.Commands {
		id := def.Commands[i].ID
		handlers[id] = func(ctx context.Context, fields any) (any, error) { return invoke(ctx, id, fields) }
	}
	return specserver.New(def, opts, specserver.Config{Source: heldSource(read), Handlers: handlers})
}
