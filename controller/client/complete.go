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
	AutoSubscribe       AutoSubscribe
	DefaultSubscription *SubscribeOptions
	NoInitialRead       bool
	// Progress, when set, hears the step commissioner.CompleteStep: started,
	// then commissioner.StepUncancelable, from which on ctx no longer ends
	// the completion, then succeeded or failed. It is called as
	// commissioner.Options.Progress is, which hears the steps before it on
	// the initiating commissioner; the node's start, which comes first here,
	// is not reported. A failure before the step reports nothing. Neither a
	// cancel of ctx nor the registry's end ends the call that reports
	// commissioner.StepUncancelable.
	Progress func(ctx context.Context, s commissioner.Step)
}

// CompleteCommissioning finishes, on this registry, a commissioning
// another commissioner ran up to its operational hand-off (PASE, the NOC,
// commissioner.Options.FinalizeCommissioning) — Peers.completeCommissioning
// (packages/node/src/node/client/Peers.ts:242-365 at 2fc8945be): the node
// of nodeID on the shared fabric, unless it is commissioned already
// ([ErrAlreadyCommissioned], :264-272), is created, its peer seeded with
// the discovery data and session parameters (:284-293), set up as a
// commission sets it up and started (:295-306); CommissioningComplete goes
// out with the extended fail-safe response timeout (:308-320), and a
// status or error code other than Ok is a commissioner.CommissioningError
// (:322-346). NoFailSafe is no failure here: a device that answers it over CASE
// was told before and holds the fabric. A failure before that command goes out,
// and a response with another error code, delete the node, so none is left
// behind (node.delete, :353-365). That goes for a command that could not go out
// as the session was lost at the last moment. Without a
// response, for a status too, the device may be on the fabric: the node is
// kept as [Node.CommissioningUnfinished], not started, and returned with a
// [*commissioner.UnconfirmedError]; [Registry.ResumeCommissioning] finishes
// it. On the address of a node that failed to load the
// fabric operation is refused with its load error and nothing is erased
// (Peers.ts:278, :282, :641 at 2fc8945be; [Registry.Forget] drops it). A
// save that fails after CommissioningComplete went out is no failure of the
// commissioning: the node is completed, kept and returned with
// [ErrNotPersisted]; beside a [*commissioner.UnconfirmedError] it is logged only.
// One before it is, as [ErrStoreRefused]: like a commission ([Registry.Commission])
// it does not begin unless the store took the note of it, and a host that stops
// under it has the node as [Node.CommissioningUnfinished].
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
	unsaved, err := r.completeOperation(ctx, n, addr, o)
	var open *commissioner.UnconfirmedError
	if errors.As(err, &open) {
		n.warnUnsaved(errors.Join(perr, unsaved))
		return n, err
	}
	if err != nil {
		return nil, err
	}
	return n, errors.Join(perr, unsaved)
}

// completeOperation is CompleteCommissioning's fabric operation on n; perr is
// what the store refused of a completed one.
func (r *Registry) completeOperation(ctx context.Context, n *Node, addr PeerAddress, o CompleteOptions) (perr, err error) {
	dropped := false
	err = r.runFabricOperation(ctx, n, opCommission, func(ctx context.Context, h *held) error {
		// A second call for the node that passed the check above before
		// the first's ForAddress runs here after the first succeeded: it is
		// refused, and the node the first commissioned stays. CommissionedAt,
		// not IsCommissioned: ForAddress gives the node its peer address,
		// which is what IsCommissioned tests, while CommissionedAt is set
		// only by a commissioning whose device-side flow succeeded. A module rule: matter.js
		// checks before its forAddress only (packages/node/src/node/client/Peers.ts:269-272
		// at 2fc8945be).
		if !n.Record().CommissionedAt.IsZero() {
			return fmt.Errorf("%w: %s", ErrAlreadyCommissioned, n.ID())
		}
		unsaved, err := r.complete(ctx, h, addr, o)
		var open *commissioner.UnconfirmedError
		if errors.As(err, &open) {
			// The device may be on the fabric: the node stays, with its note,
			// and like any unfinished one it is not started.
			r.log.WarnContext(ctx, "matter.controller.client.registry.commissioning_unfinished", slog.String("node", n.ID()), slog.String("peer", peerAddressString(addr)), slog.Any("err", err))
			perr = unsaved
			return errors.Join(err, n.Stop(context.WithoutCancel(ctx)))
		}
		if err != nil {
			var derr error
			if dropped, derr = r.deleteNode(context.WithoutCancel(ctx), n, nil); derr != nil {
				r.log.WarnContext(ctx, "matter.controller.client.registry.complete_cleanup_failed", slog.String("node", n.ID()), slog.Any("err", derr))
			}
			return err
		}
		perr = unsaved
		return nil
	})
	if dropped {
		tellDeleted(ctx, n)
	}
	tellUnfinished(ctx, n, err)
	return perr, err
}

// complete runs the completion on n. A save that fails does not stop it:
// the failed saves come back as perr ([ErrNotPersisted]) beside err, the
// completion's own failure. That one deletes the node, unless it is a
// [*commissioner.UnconfirmedError].
func (r *Registry) complete(ctx context.Context, h *held, addr PeerAddress, o CompleteOptions) (perr, err error) {
	n := h.node
	// As in a commission: the store says first that the device's end of it is
	// open, and one that cannot ends the completion.
	if err := n.noted(ctx, func(rec *Record) { rec.commissioning = true }); err != nil {
		n.entries.drop(recordEntry) // not made again for a completion that ended
		return nil, err
	}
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
		perr = n.updateRecord(ctx, func(rec *Record) { rec.applyPeer(pd) })
	}
	perr = errors.Join(perr, n.settingsSaved(ctx, n.newlyCommission(o.AutoSubscribe, o.DefaultSubscription, o.NoInitialRead)))
	if err := n.Start(ctx); err != nil {
		return nil, err
	}
	if err := r.completeStep(ctx, n, o.Progress, func(code gencomm.CommissioningErrorEnum, text string, err error) error {
		return completionError(addr, code, text, err)
	}); err != nil {
		return perr, err
	}
	ctx, end := r.pastTheCutOff(ctx)
	defer end()
	if r.leavingRegistry(h) {
		return nil, &NodeGoneError{Node: n.ID(), Address: addr}
	}
	now := r.clock.Now()
	perr = errors.Join(perr, n.saved(ctx, func(ctx context.Context) error {
		return n.updateRecord(ctx, func(rec *Record) {
			rec.CommissionedAt = now
			rec.commissioning = false
		})
	}))
	r.log.InfoContext(ctx, "matter.controller.client.registry.commissioning_completed", slog.String("node", n.ID()), slog.String("peer", peerAddressString(addr)))
	fire(ctx, n, "commissioned", &n.on.commissioned, &n.all.commissioned, struct{}{})
	return perr, nil
}

// completionError is the error of a completion whose device, at addr, answered
// CommissioningComplete with code and text, or for which err came in place of
// a response. Only an error code says that the device did not keep the fabric,
// and not each of them ([keepsFabric]); a status may follow its commit, so err
// is a [*commissioner.UnconfirmedError].
func completionError(addr PeerAddress, code gencomm.CommissioningErrorEnum, text string, err error) error {
	if err != nil {
		if se, ok := asStatusError(err); ok {
			err = &commissioner.CommissioningError{Kind: commissioner.ErrCommissioning, Message: fmt.Sprintf("CommissioningComplete failed for %d: status %v", addr.NodeID, se.Status), Cause: err}
		}
		return &commissioner.UnconfirmedError{Address: addr, Cause: err}
	}
	if !keepsFabric(code) {
		return &commissioner.CommissioningError{Kind: commissioner.ErrCommissioning, Message: fmt.Sprintf("CommissioningComplete failed for %d: %d %q", addr.NodeID, code, text)}
	}
	return nil
}

// asStatusError is err's interaction status, when it carries one.
func asStatusError(err error) (*interaction.StatusError, bool) {
	var se *interaction.StatusError
	if ok := errors.As(err, &se); ok {
		return se, true
	}
	return nil, false
}
