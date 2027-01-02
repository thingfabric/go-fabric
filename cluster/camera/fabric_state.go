// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package camera

import (
	"context"
	"errors"
	"fmt"
	"slices"

	padef "thingfabric.dev/go-fabric/cluster/spec/pushavstreamtransport"

	wpdef "thingfabric.dev/go-fabric/cluster/spec/webrtctransportprovider"
	wrdef "thingfabric.dev/go-fabric/cluster/spec/webrtctransportrequestor"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/observe"
)

// Compile-time assertions: the three servers whose lists are
// fabric-sensitive ("S") implement the removal contract.
var (
	_ contract.FabricScopedState = (*Provider)(nil)
	_ contract.FabricScopedState = (*Requestor)(nil)
	_ contract.FabricScopedState = (*PushTransport)(nil)
)

// heldFabrics returns the distinct fabric indices of entries, ascending.
func heldFabrics[T any](entries []T, fabric func(T) datatype.FabricIndex) []datatype.FabricIndex {
	var out []datatype.FabricIndex
	for _, e := range entries {
		if f := fabric(e); !slices.Contains(out, f) {
			out = append(out, f)
		}
	}
	slices.Sort(out)
	return out
}

// MatterDropFabric implements [contract.FabricScopedState]: every session
// of the removed fabric ends — the port's EndSession with UnknownReason,
// as a requestor's EndSession command ends it — and leaves
// CurrentSessions whatever the port answers; the error is the port's.
// matter.js strips the fabric's CurrentSessions entries on its deletion
// (FabricScopedDataHandler.ts:41-73 at 2fc8945be); the camera's stack is
// told, so it stops streaming to the removed fabric's peer. The fabric's
// Ends still queued for its refused SolicitOffers and evicted sessions
// are dropped and their share of the End queue given back; an End in
// flight is not stopped.
func (p *Provider) MatterDropFabric(ctx context.Context, fabricIndex datatype.FabricIndex) error {
	ctx, tell := holdOp(ctx)
	defer tell() // after op's release: see holdOp
	p.op.Lock()
	defer p.op.Unlock()
	p.mu.Lock()
	delete(p.spent, fabricIndex) // a spent claim goes with its fabric
	var ids []uint16
	for _, s := range p.sessions {
		if s.FabricIndex == fabricIndex {
			ids = append(ids, s.Id)
		}
	}
	p.mu.Unlock()
	p.ends.dropFabric(fabricIndex) // the fabric's queued Ends go with it
	var errs []error
	for _, id := range ids {
		// UnknownReason: no other value of the enum names the fabric's
		// removal.
		if err := p.endAtPort(ctx, id, wpdef.WebRTCEndReasonUnknownReason); err != nil {
			errs = append(errs, fmt.Errorf("camera: EndSession %d of removed fabric %d: %w", id, fabricIndex, err))
		}
		if err := p.removeSession(ctx, contract.OriginUnknown, id); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// MatterHeldFabrics implements [contract.FabricScopedState]: the fabrics
// of CurrentSessions.
func (p *Provider) MatterHeldFabrics() []datatype.FabricIndex {
	p.mu.Lock()
	defer p.mu.Unlock()
	return heldFabrics(p.sessions, func(s wpdef.WebRTCSessionStruct) datatype.FabricIndex { return s.FabricIndex })
}

// MatterDropFabric implements [contract.FabricScopedState]: the removed
// fabric's sessions leave CurrentSessions, as matter.js strips them
// (FabricScopedDataHandler.ts:41-73, on fabrics.events.deleting at
// node/server/ServerEnvironment.ts:188-196, 2fc8945be), and the port's End
// is told of each with UnknownReason, after it left, as of a peer's End,
// so the host tears the stream down. A fabric that holds neither a
// session nor a [Requestor.HoldUnknownSignals] hold has nothing to strip
// and returns at once, without waiting for the signals at the port — the
// node calls it at every fabric's addition too.
func (r *Requestor) MatterDropFabric(ctx context.Context, fabricIndex datatype.FabricIndex) error {
	if !r.holdsFabric(fabricIndex) {
		return nil
	}
	var gone []wrdef.WebRTCSessionStruct
	ctx, tell := holdOp(ctx) // the removal is told after deliver's release
	r.deliver.Lock()         // after the fabric's signals at the port, as End
	err := r.change(ctx, contract.OriginUnknown, func(sessions []wrdef.WebRTCSessionStruct) ([]wrdef.WebRTCSessionStruct, bool) {
		kept := slices.DeleteFunc(slices.Clone(sessions), func(s wrdef.WebRTCSessionStruct) bool {
			if s.FabricIndex == fabricIndex {
				gone = append(gone, s)
				return true
			}
			return false
		})
		return kept, len(gone) > 0
	})
	r.deliver.Unlock()
	tell()
	if err != nil {
		return err
	}
	if r.port != nil {
		for _, s := range gone {
			observe.Contain(nil, "camera.requestor.panic", "end", func() { r.port.End(ctx, s, wrdef.WebRTCEndReasonUnknownReason) })
		}
	}
	return nil
}

// holdsFabric reports whether a session or a hold of fabricIndex exists:
// a signal of the fabric at the port has a tracked session, or one the
// host removed, which is owed no End; a held signal of the fabric may
// still find its session registered.
func (r *Requestor) holdsFabric(fabricIndex datatype.FabricIndex) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if slices.ContainsFunc(r.sessions, func(s wrdef.WebRTCSessionStruct) bool { return s.FabricIndex == fabricIndex }) {
		return true
	}
	for h := range r.holds {
		if h.fabricIndex == fabricIndex {
			return true
		}
	}
	return false
}

// MatterHeldFabrics implements [contract.FabricScopedState]: the fabrics
// of CurrentSessions.
func (r *Requestor) MatterHeldFabrics() []datatype.FabricIndex {
	return heldFabrics(r.Sessions(), func(s wrdef.WebRTCSessionStruct) datatype.FabricIndex { return s.FabricIndex })
}

// MatterDropFabric implements [contract.FabricScopedState]: every
// connection of the removed fabric is deallocated through the port and
// leaves CurrentConnections whatever the port answers, its expiry timer
// with it; the error is the port's. matter.js strips the fabric's
// CurrentConnections entries on its deletion
// (FabricScopedDataHandler.ts:41-73 at 2fc8945be); the port is told, so
// the camera stops uploading for the removed fabric.
func (p *PushTransport) MatterDropFabric(ctx context.Context, fabricIndex datatype.FabricIndex) error {
	ctx, tell := holdOp(ctx)
	defer tell() // after op's release: see holdOp
	p.op.Lock()
	defer p.op.Unlock()
	p.mu.Lock()
	var ids []uint16
	for _, c := range p.conns {
		if c.FabricIndex == fabricIndex {
			ids = append(ids, c.ConnectionId)
		}
	}
	p.mu.Unlock()
	var errs []error
	if len(ids) > 0 {
		// A camera refuses to deallocate a transport that uploads; an
		// inactive one ends its upload (OnFabricRemoved,
		// PushAVStreamTransportLogic.cpp:213-246 at 043d5633).
		if err := p.callPort("set_transport_status", func() error {
			return p.port.SetTransportStatus(ctx, slices.Clone(ids), padef.TransportStatusInactive)
		}); err != nil {
			errs = append(errs, fmt.Errorf("camera: SetTransportStatus of removed fabric %d: %w", fabricIndex, err))
		}
	}
	for _, id := range ids {
		if err := p.callPort("deallocate", func() error { return p.port.DeallocatePushTransport(ctx, id) }); err != nil {
			errs = append(errs, fmt.Errorf("camera: DeallocatePushTransport %d of removed fabric %d: %w", id, fabricIndex, err))
		}
		if err := p.remove(ctx, id, false); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// MatterHeldFabrics implements [contract.FabricScopedState]: the fabrics
// of CurrentConnections.
func (p *PushTransport) MatterHeldFabrics() []datatype.FabricIndex {
	p.mu.Lock()
	defer p.mu.Unlock()
	return heldFabrics(p.conns, func(c padef.TransportConfigurationStruct) datatype.FabricIndex { return c.FabricIndex })
}
