// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package client

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"

	"thingfabric.dev/go-fabric/client/discovery"
	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/client/peer"
	gencomm "thingfabric.dev/go-fabric/cluster/spec/generalcommissioning"
	"thingfabric.dev/go-fabric/controller/commissioner"
	"thingfabric.dev/go-fabric/datatype"
)

// CompleteOptions configures [Registry.CompleteCommissioning].
type CompleteOptions struct {
	// Fabric is the shared fabric the commissioning is finalized on — the
	// one the initiating commissioner installed the device's NOC for; nil
	// is the registry's first. A fabric the registry does not hold is
	// [ErrForeignFabric].
	Fabric *commissioner.Fabric
	// DiscoveryData and SessionParameters seed the peer: what the
	// initiating commissioner's FinalizeCommissioning was handed
	// (commissioner.Options.FinalizeCommissioning).
	DiscoveryData     *discovery.Device
	SessionParameters *SessionParameters
	// AutoSubscribe, DefaultSubscription and NoInitialRead are a
	// commission's ([CommissionOptions]).
	AutoSubscribe       *bool
	DefaultSubscription *SubscribeOptions
	NoInitialRead       bool
}

// CompleteCommissioning finishes, on this registry, a commissioning
// another commissioner ran up to its operational hand-off (PASE, the NOC,
// commissioner.Options.FinalizeCommissioning) — Peers.completeCommissioning
// (packages/node/src/node/client/Peers.ts:242-365 at effbe2151): the node
// of nodeID on the shared fabric, unless it is commissioned already
// ([ErrAlreadyCommissioned], :264-272), is created, its peer seeded with
// the discovery data and session parameters (:284-293), set up as a
// commission sets it up and started (:295-306); CommissioningComplete goes
// out with the extended fail-safe response timeout (:308-320), and a
// status or error code other than Ok is a commissioner.CommissioningError
// (:322-346). Any failure up to an Ok deletes the node, so none is left
// behind (:347-359). On the address of a node that failed to load the
// fabric operation is refused with its load error and nothing is erased
// (Peers.ts:278, :282, :641 at effbe2151; [Registry.Forget] drops it). A
// save that fails is no failure of the commissioning: the node is
// completed, kept and returned with [ErrNotPersisted].
func (r *Registry) CompleteCommissioning(ctx context.Context, nodeID datatype.NodeID, o CompleteOptions) (*Node, error) {
	fabric := o.Fabric
	if fabric == nil {
		fabric = r.cfg.Fabrics[0]
	} else if !slices.Contains(r.cfg.Fabrics, fabric) {
		return nil, fmt.Errorf("%w: cannot complete commissioning of node %d: the registry does not hold the fabric", ErrForeignFabric, nodeID)
	}
	addr := fabric.AddressOf(nodeID)
	if n := r.GetByAddress(addr); n != nil && n.IsCommissioned() {
		return nil, fmt.Errorf("%w: %s", ErrAlreadyCommissioned, n.ID())
	}
	n, err := r.ForAddress(ctx, addr, "")
	var perr error
	if n != nil && errors.Is(err, ErrNotPersisted) {
		perr, err = err, nil
	}
	if err != nil {
		return nil, err
	}
	if err := r.completeOperation(ctx, n, addr, o); err != nil {
		if !errors.Is(err, ErrNotPersisted) {
			return nil, err
		}
		perr = errors.Join(perr, err)
	}
	return n, perr
}

// completeOperation is CompleteCommissioning's fabric operation on n.
func (r *Registry) completeOperation(ctx context.Context, n *Node, addr PeerAddress, o CompleteOptions) error {
	dropped := false
	err := r.runFabricOperation(ctx, n, opCommission, func(*held) error {
		// A second call for the node that passed the check above before
		// the first's ForAddress runs here after the first succeeded: it is
		// refused, and the node the first commissioned stays. CommissionedAt,
		// not IsCommissioned: ForAddress gives the node its peer address,
		// which is what IsCommissioned tests, while CommissionedAt is set
		// only by a commissioning whose device-side flow succeeded. A module rule (review II,
		// R2-P6-fsm-2310; Fable fact note fable-6b-w2 G1): matter.js checks
		// before its forAddress only (packages/node/src/node/client/
		// Peers.ts:269-272 at effbe2151).
		if !n.Record().CommissionedAt.IsZero() {
			return fmt.Errorf("%w: %s", ErrAlreadyCommissioned, n.ID())
		}
		perr, err := r.complete(ctx, n, addr, o)
		if err != nil {
			var derr error
			if dropped, derr = r.deleteNode(context.WithoutCancel(ctx), n, nil); derr != nil {
				r.log.WarnContext(ctx, "matter.controller.client.registry.complete_cleanup_failed", slog.String("node", n.ID()), slog.Any("err", derr))
			}
			return err
		}
		return perr
	})
	if dropped {
		tellDeleted(ctx, n)
	}
	return err
}

// complete runs the completion on n. A save that fails does not stop it:
// the failed saves come back as perr ([ErrNotPersisted]) beside err, the
// completion's own failure, which alone deletes the node.
func (r *Registry) complete(ctx context.Context, n *Node, addr PeerAddress, o CompleteOptions) (perr, err error) {
	if o.DiscoveryData != nil || o.SessionParameters != nil {
		d := peer.Descriptor{Address: addr, ReportedSessionParameters: o.SessionParameters}
		if o.DiscoveryData != nil {
			txt := o.DiscoveryData.TXTData
			d.DiscoveryData = &txt
		}
		//nolint:contextcheck // the peer's service resolves under the DNS-SD cache's context
		p, err := r.cfg.Peers.AddKnownPeer(d)
		if err != nil {
			return nil, err
		}
		pd := p.Descriptor()
		perr = n.updateRecord(func(rec *Record) { rec.applyPeer(pd) }) //nolint:contextcheck // the node's own store write runs under its storeIO: a cancelled caller must not cut it off
	}
	n.mu.Lock()
	n.settings.defaultSubscription = o.DefaultSubscription.clone()
	n.settings.autoSubscribe = o.AutoSubscribe == nil || *o.AutoSubscribe
	n.cfg.NoInitialRead = o.NoInitialRead
	n.newlyCommissioned = true
	perr = errors.Join(perr, n.saveSettingsLocked()) //nolint:contextcheck // the node's own store write runs under its storeIO: a cancelled caller must not cut it off
	n.mu.Unlock()
	if err := n.Start(ctx); err != nil {
		return nil, err
	}
	res, err := n.Invoke(ctx, 0, gencomm.CommissioningCompleteRequest{},
		InvokeOptions{ExtendedFailSafeTimeout: true})
	if err != nil {
		if se, ok := asStatusError(err); ok {
			return nil, &commissioner.CommissioningError{Kind: commissioner.ErrCommissioning, Message: fmt.Sprintf("CommissioningComplete failed for %d: status %v", addr.NodeID, se.Status), Cause: err}
		}
		return nil, err
	}
	var resp gencomm.CommissioningCompleteResponse
	if !res.HasFields || resp.DecodeTLV(res.Fields) != nil {
		return nil, &commissioner.CommissioningError{Kind: commissioner.ErrCommissioning, Message: fmt.Sprintf("CommissioningComplete for %d returned no response", addr.NodeID)}
	}
	if resp.ErrorCode != gencomm.CommissioningErrorOk {
		return nil, &commissioner.CommissioningError{Kind: commissioner.ErrCommissioning, Message: fmt.Sprintf("CommissioningComplete failed for %d: %d %q", addr.NodeID, resp.ErrorCode, resp.DebugText)}
	}
	now := r.clock.Now()
	perr = errors.Join(perr, n.updateRecord(func(rec *Record) { rec.CommissionedAt = now })) //nolint:contextcheck // the node's own store write runs under its storeIO: a cancelled caller must not cut it off
	r.log.InfoContext(ctx, "matter.controller.client.registry.commissioning_completed", slog.String("node", n.ID()), slog.String("peer", peerAddressString(addr)))
	fire(ctx, n, "commissioned", &n.on.commissioned, &n.all.commissioned, struct{}{})
	return perr, nil
}

// asStatusError is err's interaction status, when it carries one.
func asStatusError(err error) (*interaction.StatusError, bool) {
	var se *interaction.StatusError
	if ok := errors.As(err, &se); ok {
		return se, true
	}
	return nil, false
}
