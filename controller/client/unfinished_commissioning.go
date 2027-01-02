// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package client

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync/atomic"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/client/peer"
	"thingfabric.dev/go-fabric/clock"
	gencomm "thingfabric.dev/go-fabric/cluster/spec/generalcommissioning"
	"thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	"thingfabric.dev/go-fabric/controller/ca"
	"thingfabric.dev/go-fabric/controller/commissioner"
	"thingfabric.dev/go-fabric/internal/commissionbound"
	"thingfabric.dev/go-fabric/internal/interactionseam"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// The end of a commissioning is the device's: from its answer to
// CommissioningComplete on it keeps our fabric, whatever becomes of this
// process. So the record says who the device will be before the command goes
// out (Record.commissioning), and a process that ends, or an answer that does
// not arrive, leaves a node the host can finish or drop, and no device on the
// fabric that nobody knows (by_design BD-Matter-CommissioningNote).

// commissionNote is the note of one commissioning of a node.
type commissionNote struct {
	r *Registry
	h *held
	o *CommissionOptions
	// before is the record as it was without the note, auto and narrowed the
	// default subscription's settings.
	before   Record
	auto     bool
	narrowed *SubscribeOptions
	stored   bool
}

// newCommissionNote is the note of h's commissioning with o.
func (r *Registry) newCommissionNote(h *held, o *CommissionOptions) *commissionNote {
	c := &commissionNote{r: r, h: h, o: o, before: h.node.Record()}
	h.node.mu.RLock()
	defer h.node.mu.RUnlock()
	c.auto, c.narrowed = h.node.settings.autoSubscribe, h.node.settings.defaultSubscription
	return c
}

// store notes in the node's record that its device is about to be told that
// its commissioning is complete, as res, and in its settings what the
// commission chose for it. An error ends the commissioning before the device
// is told. next is the host's own hook, run after it.
func (c *commissionNote) store(next func(context.Context, commissioner.Result) error) func(context.Context, commissioner.Result) error {
	return func(ctx context.Context, res commissioner.Result) error {
		n := c.h.node
		if c.r.leavingRegistry(c.h) {
			return fmt.Errorf("%w: node %s was deleted while its device was commissioned", ErrClosed, n.ID())
		}
		c.stored = true // also when it fails: the change is in memory
		err := n.refused(n.newlyCommission(c.o.AutoSubscribe, c.o.DefaultSubscription, c.o.NoInitialRead).wait(ctx))
		if err == nil {
			err = n.noted(ctx, func(rec *Record) {
				rec.commissionedAs(res)
				rec.commissioning = true
			})
		}
		if err != nil {
			// The commissioning ends here, and a later attempt would write the
			// note of it; failed saves what holds from then on.
			n.entries.drop(settingsEntry)
			n.entries.drop(recordEntry)
			return err
		}
		if next != nil {
			return next(ctx, res)
		}
		return nil
	}
}

// failed settles the node after a commissioning that ended with err, and
// returns the error of the whole. A device that did not answer with its
// response may be on the fabric: the note stays. Otherwise the node is as it was
// before, also where that cannot be saved at once: it is logged and saved later,
// and is no [ErrNotPersisted], which would say that the commissioning succeeded.
func (c *commissionNote) failed(ctx context.Context, err error) error {
	n := c.h.node
	var unconfirmed *commissioner.UnconfirmedError
	if open := errors.As(err, &unconfirmed); c.stored && !open {
		// Also when ctx is what ended the commissioning.
		bound, cancel := n.storeBound(ctx)
		defer cancel()
		perr := n.updateRecord(bound, func(rec *Record) {
			rec.PeerAddress, rec.CommissionedAt = clonePtr(c.before.PeerAddress), c.before.CommissionedAt
			rec.FabricIndexOnPeer = c.before.FabricIndexOnPeer
			rec.AttestedVendorID, rec.AttestedProductID = clonePtr(c.before.AttestedVendorID), clonePtr(c.before.AttestedProductID)
			rec.commissioning = c.before.commissioning
		})
		n.mu.Lock()
		n.settings.autoSubscribe, n.settings.defaultSubscription = c.auto, c.narrowed
		n.newlyCommissioned, n.noInitialRead = false, false
		w := n.saveSettingsLocked()
		n.mu.Unlock()
		n.warnUnsaved(errors.Join(perr, n.settingsSaved(bound, w)))
	} else if open {
		c.r.log.WarnContext(ctx, "matter.controller.client.registry.commissioning_unfinished", slog.String("node", n.ID()), slog.String("peer", peerAddressString(unconfirmed.Address)), slog.Any("err", err))
	}
	err = uncounted(n, err)
	// The commissioner deleted the protocol peer, commission the one of an
	// earlier unfinished commissioning.
	rec := n.Record()
	if rec.PeerAddress == nil || c.r.leavingRegistry(c.h) {
		return err
	}
	p, perr := c.r.cfg.Peers.AddKnownPeer(rec.knownDescriptor()) //nolint:contextcheck // the peer's service resolves under the DNS-SD cache's context
	if perr != nil {
		return errors.Join(err, perr)
	}
	c.r.bindPeer(c.h, p) //nolint:contextcheck // the node's own store write runs under its storeIO: a cancelled caller must not cut it off
	return err
}

// uncounted is err as [ErrStoreRefused] when it is of the certificate authority
// whose store did not take its counter: nothing was given to the device that it
// keeps.
func uncounted(n *Node, err error) error {
	if errors.Is(err, ca.ErrCounterNotSaved) {
		return n.refused(err)
	}
	return err
}

// tellUnfinished reports a commissioning of n that ended with err to the
// observers of [Node.OnCommissioningUnfinished], when the device did not say what
// became of it. Its operation has ended.
func tellUnfinished(ctx context.Context, n *Node, err error) {
	var open *commissioner.UnconfirmedError
	if errors.As(err, &open) && n.CommissioningUnfinished() {
		fire(ctx, n, "commissioning unfinished", &n.on.unfinished, &n.all.unfinished, struct{}{})
	}
}

// commissionedAs takes what a commissioning found of the device.
func (r *Record) commissionedAs(res commissioner.Result) {
	a := res.Address
	r.PeerAddress = &a
	r.FabricIndexOnPeer = res.FabricIndexOnPeer
	r.AttestedVendorID, r.AttestedProductID = res.AttestedVendorID, res.AttestedProductID
}

// CommissioningUnfinished reports a node whose device was about to be told
// that its commissioning is complete, or was told, and whose answer is not
// known: the host stopped there, or the answer did not arrive. The device is
// on our fabric at [Node.PeerAddress], or its fail-safe took the fabric back.
// The node counts as commissioned, and [Registry.Start] leaves it alone. The
// host decides: [Registry.ResumeCommissioning] finishes it with the device,
// [Registry.Decommission] takes our fabric off the device, [Registry.Forget]
// drops a node whose device is known to be off the fabric. A
// [Registry.Commission] of the node, possible while it is not started,
// replaces it, as the device takes our fabric only when it does not hold it.
// While a commissioning runs, its node reports true from the note on, as it
// counts as commissioned then and is not yet: [Registry.UnfinishedCommissionings]
// leaves it out, and [Node.OnCommissioningUnfinished] says that one ended so.
func (n *Node) CommissioningUnfinished() bool {
	n.mu.RLock()
	defer n.mu.RUnlock()
	return n.record.commissioning && !n.record.leaving && n.record.PeerAddress != nil && n.loadErr == nil
}

// UnfinishedCommissionings are the nodes with [Node.CommissioningUnfinished]
// that wait for the host. One whose commissioning, or its resume or decommission,
// runs at this moment is left out: that operation's end says what became of it.
// A host asks once after [NewRegistry], and hears of later ones by
// [Registry.OnNodeCommissioningUnfinished].
func (r *Registry) UnfinishedCommissionings() []*Node {
	return slices.DeleteFunc(r.Nodes(), func(n *Node) bool { return !n.CommissioningUnfinished() || r.settling(n) })
}

// settling reports whether a fabric operation runs that decides what becomes of
// n's commissioning.
func (r *Registry) settling(n *Node) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	h := r.heldLocked(n)
	if h == nil || h.op == nil {
		return false
	}
	switch h.op.kind {
	case opCommission, opResumeCommissioning, opDecommission:
		return true
	case opCertificateUpdate, opKeepCommissioned:
	}
	return false
}

// ResumeOptions configures [Registry.ResumeCommissioning].
type ResumeOptions struct {
	// Progress, when set, hears the two steps a resume has:
	// commissioner.CompleteStep, started, then
	// commissioner.StepUncancelable, then succeeded or failed, and
	// commissioner.SubscribeStep, the node's start. It is called as
	// commissioner.Options.Progress is: neither a cancel of ctx nor the
	// registry's end ends the call that reports
	// commissioner.StepUncancelable.
	Progress func(ctx context.Context, s commissioner.Step)
}

// ResumeCommissioning finishes an unfinished commissioning of n with its
// device, as the node's fabric operation: it sends CommissioningComplete at
// the noted address, on a new session. One from before would not tell a device that
// holds our fabric from one that is taking it back. A device that confirms it, or has no fail-safe armed any
// more, holds our fabric for good. The fabric's label is set again, and the node is an ordinary
// commissioned one, started as [Registry.Commission] starts it, with the
// subscription that commission chose. Its onboarding code was not stored before
// the device's answer: [Node.SetOnboardingCode] attaches one.
//
// ctx ends the call until CommissioningComplete goes out, which o.Progress
// hears as commissioner.StepUncancelable; from then on only the registry's end
// does, for the wait for the device's answer too, and the node's start has five
// minutes ([ErrStartOverdue]).
//
// An error before the device's answer leaves the commissioning unfinished: a
// device that is off comes back, one that lost the fabric with its fail-safe
// never does. One that answered that it knows no such fabric is told from one
// that is off by its answer, which errors.As finds as an
// [*exchange.StatusReportError] beside the [*peer.UnreachableError], or beside the
// error of a ctx that ended first. That answer
// is a hint and no proof: it is not authenticated, and comes as well from another
// device that has the address now. Confirm it, by the device being in its
// pairing mode for one, before a [Registry.Forget]. An [ErrNotPersisted] or the start's error comes with a
// finished one. Without an unfinished commissioning it does nothing.
func (r *Registry) ResumeCommissioning(ctx context.Context, n *Node, o ResumeOptions) error {
	return r.runFabricOperation(ctx, n, opResumeCommissioning, func(ctx context.Context, h *held) error {
		if !n.CommissioningUnfinished() {
			return nil
		}
		if p := n.peer(); p != nil {
			p.Disconnect(ctx, errAskedAnew)
		}
		if err := r.completeStep(ctx, n, o.Progress, func(code gencomm.CommissioningErrorEnum, text string, err error) error {
			if err == nil && !keepsFabric(code) {
				err = &commissioner.GeneralCommissioningError{Command: "commissioningComplete", Code: code, DebugText: text}
			}
			return err
		}); err != nil {
			return err
		}
		ctx, end := r.pastTheCutOff(ctx)
		defer end()
		now := r.clock.Now()
		perr := n.saved(ctx, func(ctx context.Context) error {
			return n.updateRecord(ctx, func(rec *Record) {
				rec.commissioning = false
				rec.CommissionedAt = now
			})
		})
		r.relabel(ctx, n)
		n.mu.Lock()
		n.newlyCommissioned = true
		n.mu.Unlock()
		r.log.InfoContext(ctx, "matter.controller.client.registry.commissioned", slog.String("node", n.ID()), slog.Bool("resumed", true))
		fire(ctx, n, "commissioned", &n.on.commissioned, &n.all.commissioned, struct{}{})
		if r.leavingRegistry(h) {
			return errors.Join(ErrClosed, perr)
		}
		return errors.Join(r.startCommissioned(ctx, h, o.Progress, nil), perr)
	})
}

// errAskedAnew ends the sessions a resumed commissioning does not ask on.
var errAskedAnew = errors.New("client: the end of the commissioning is asked for on a new session")

// completeStep is the step commissioner.CompleteStep on a node the
// commissioner's flow does not run for, reported through progress: judge makes
// the step's error of what the device answered CommissioningComplete with, or
// of what came in place of it. The error of a command that did not go out is
// returned as it is.
//
// It has the flow's cut-off (flow.completeCommissioning in
// controller/commissioner): ctx is looked at for the last time right before the
// report commissioner.StepUncancelable, and the command that follows hears it
// no more, only the registry's end. The command has the session from before the report or none: when that
// was lost in between, it fails and the device was not told.
func (r *Registry) completeStep(ctx context.Context, n *Node, progress func(context.Context, commissioner.Step), judge func(code gencomm.CommissioningErrorEnum, text string, err error) error) error {
	commissioner.CompleteStep.Report(ctx, progress, commissioner.StepStarted, nil)
	err := connectToComplete(ctx, n)
	if err == nil {
		commissioner.CompleteStep.Report(ctx, progress, commissioner.StepUncancelable, nil)
		var sent atomic.Bool
		var resp gencomm.CommissioningCompleteResponse
		resp, err = commissionbound.Uncancelable(commissionbound.WithLifetime(ctx, r.ctx), r.clock, func(ctx context.Context) (gencomm.CommissioningCompleteResponse, error) {
			return completeOn(interactionseam.WithInvokeSent(ctx, func() { sent.Store(true) }), n)
		})
		if err == nil || sent.Load() {
			err = judge(resp.ErrorCode, resp.DebugText, err)
		}
	}
	phase := commissioner.StepSucceeded
	if err != nil {
		phase = commissioner.StepFailed
	}
	commissioner.CompleteStep.Report(ctx, progress, phase, err)
	return err
}

// connectToComplete gives n the session CommissioningComplete goes out on. It
// comes first: a device that is not reached was not told, and the wait for one
// that is off ends with ctx.
func connectToComplete(ctx context.Context, n *Node) error {
	p := n.peer()
	if p == nil {
		return ErrNotCommissioned
	}
	if _, err := p.Connect(ctx, peer.ConnectOptions{Network: peer.NetworkUnlimited}); err != nil {
		return notOnFabric(err)
	}
	return ctx.Err()
}

// pastTheCutOff is ctx for what a commissioning does once its device holds the
// fabric for good: the caller's cancel and deadline no longer reach it, the
// registry's end does.
func (r *Registry) pastTheCutOff(ctx context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	stop := context.AfterFunc(r.ctx, cancel) //nolint:contextcheck // the registry's end, in place of the caller's
	return ctx, func() {
		stop()
		cancel()
	}
}

// notOnFabric is err, of a connection that did not come up, with the device's
// answer that it knows no such fabric, when it gave one.
func notOnFabric(err error) error {
	var refusal *exchange.StatusReportError
	if ue, ok := errors.AsType[*peer.UnreachableError](err); ok {
		refusal = ue.Refusal
	} else if we, ok := errors.AsType[*peer.WaitEndedError](err); ok {
		refusal = we.Refusal
	}
	if refusal == nil || mrp.SecureChannelStatusCode(refusal.Report.Protocol) != mrp.SecureChannelStatusNoSharedTrustRoots {
		return err
	}
	return fmt.Errorf("%w: the device answered that it does not know the fabric: %w", err, refusal)
}

// completeOn sends CommissioningComplete to n and returns what it answers. As
// in the flow no exchange slot throttles it: no cancel ends the wait for one. It
// connects nothing, and goes out on its own, as a batch does not tell when it
// went out.
func completeOn(ctx context.Context, n *Node) (resp gencomm.CommissioningCompleteResponse, err error) {
	res, err := n.Invoke(ctx, 0, gencomm.CommissioningCompleteRequest{},
		InvokeOptions{
			ExtendedFailSafeTimeout: true, NoBatch: true,
			ClientRequest: interaction.ClientRequest{Network: peer.NetworkUnlimited, RequireExistingSession: true},
		})
	if err != nil {
		return resp, err
	}
	if !res.HasFields {
		return resp, &commissioner.CommissioningError{Kind: commissioner.ErrCommissioning, Message: fmt.Sprintf("CommissioningComplete for node %s returned no response", n.ID())}
	}
	if err := resp.DecodeTLV(res.Fields); err != nil {
		return gencomm.CommissioningCompleteResponse{}, &commissioner.CommissioningError{Kind: commissioner.ErrCommissioning, Message: fmt.Sprintf("CommissioningComplete for node %s returned no readable response", n.ID()), Cause: err}
	}
	return resp, nil
}

// keepsFabric reports whether the device that answers CommissioningComplete
// with code holds our fabric for good. It does without a fail-safe too, when it
// was told before and the answer was lost, or another commissioner told it: the
// command goes out over CASE, and a fail-safe that takes the fabric back ends
// the fabric's sessions, so nothing is left to confirm for a device that
// answers on one. One that is taking the fabric back at this moment may still
// answer so; its node is listed and cannot be reached until the host removes it.
// matter.js takes every code but Ok for a failure
// (response.errorCode, packages/node/src/node/client/Peers.ts:343-347 at 2fc8945be).
// BD-Matter-CommissioningNote.
func keepsFabric(code gencomm.CommissioningErrorEnum) bool {
	return code == gencomm.CommissioningErrorOk || code == gencomm.CommissioningErrorNoFailSafe
}

// relabel gives n's device the label of its fabric, the step a commissioning
// has behind its last one. A device that refuses it is commissioned all the
// same.
func (r *Registry) relabel(ctx context.Context, n *Node) {
	a, ok := n.commissionedAddress()
	f := r.fabricByIndex(a.FabricIndex)
	if !ok || f == nil {
		return
	}
	ctx, cancel := clock.WithTimeout(ctx, r.clock, commissionbound.UncancelableWait)
	defer cancel()
	res, err := n.Invoke(ctx, 0, operationalcredentials.UpdateFabricLabelRequest{Label: f.CurrentLabel()}, InvokeOptions{})
	if err == nil {
		var nr operationalcredentials.NocResponse
		if nr, err = nocResponseOf(res); err == nil && nr.StatusCode != operationalcredentials.NodeOperationalCertStatusOk {
			err = fmt.Errorf("client: status %d", nr.StatusCode)
		}
	}
	if err != nil {
		r.log.WarnContext(ctx, "matter.controller.client.registry.label_not_set", slog.String("node", n.ID()), slog.Any("err", err))
	}
}
