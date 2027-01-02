// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package endpoint

import (
	"context"
	"log/slog"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/observe"
	"thingfabric.dev/go-fabric/internal/pairsignal"
)

// OnPanicRecovered installs fn, called for every panic of a cluster server, or of the
// host's code behind it, that the dispatcher recovered; nil removes it. The bridge
// counts there ([contract.MetricPanicsRecovered]). Safe while requests are being
// dispatched; a request view reads its dispatcher's.
//
// A panic ends the one command, write or read it was raised in, which answers FAILURE,
// and the others of the message are served: matter.js answers FAILURE for whatever a
// command throws (#invokeCommand, packages/protocol/src/action/server/CommandInvokeResponse.ts:480-558
// at 2fc8945be).
func (d *TopologyDispatcher) OnPanicRecovered(fn func()) {
	if d == nil {
		return
	}
	if d.base != nil {
		d = d.base
	}
	if fn == nil {
		d.panicked.Store(nil)
		return
	}
	d.panicked.Store(&fn)
}

// notePanic logs the panic p of the server at ep, in the element what names, and counts it.
func (d *TopologyDispatcher) notePanic(ep *Endpoint, event, what string, cluster, id uint32, p *observe.Panic) {
	p.Log(ep.logger().With(slog.Int("endpoint", int(ep.ID)), slog.Uint64("cluster", uint64(cluster)), slog.Uint64(what, uint64(id))),
		"matter.endpoint.panic", event)
	if d.base != nil {
		d = d.base
	}
	if fn := d.panicked.Load(); fn != nil {
		(*fn)()
	}
}

// panickedWrite is the answer of the write at path whose server panicked with p.
func (d *TopologyDispatcher) panickedWrite(ctx context.Context, ep *Endpoint, path im.ConcreteAttributePath, p *observe.Panic) im.WriteResult {
	d.notePanic(ep, "write", "attribute", uint32(path.Cluster), uint32(path.Attribute), p)
	pairsignal.MarkHandlerError(ctx, uint16(path.Endpoint), uint32(path.Cluster), uint32(path.Attribute), pairsignal.OriginHost, true, p.Err().Error())
	return im.WriteResult{Path: path, Status: contract.StatusFailure}
}
