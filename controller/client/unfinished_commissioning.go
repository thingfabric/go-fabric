// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package client

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"

	gencomm "thingfabric.dev/go-fabric/cluster/spec/generalcommissioning"
	"thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	"thingfabric.dev/go-fabric/controller/commissioner"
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
		err := n.newlyCommission(ctx, c.o.AutoSubscribe, c.o.DefaultSubscription, c.o.NoInitialRead)
		if err == nil {
			err = n.updateRecord(ctx, func(rec *Record) {
				rec.commissionedAs(res)
				rec.commissioning = true
			})
		}
		if err != nil {
			// The commissioning ends here, and a later attempt would write the
			// note of it; failed saves what holds from then on.
			n.entries.drop(settingsEntry)
			n.entries.drop(recordEntry)
			return fmt.Errorf("client: node %s is not commissioned, the store did not take the note of it: %w", n.ID(), err)
		}
		if next != nil {
			return next(ctx, res)
		}
		return nil
	}
}

// failed settles the node after a commissioning that ended with err, and
// returns the error of the whole. A device that did not answer with its
// response may be on the fabric: the note stays. Otherwise the node is as it was before.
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
		perr = errors.Join(perr, n.settingsSaved(bound, w))
		if errors.Is(err, ErrNotPersisted) {
			n.warnUnsaved(perr) // the store that refused the note
		} else if perr != nil {
			err = errors.Join(err, perr)
		}
	} else if open {
		c.r.log.WarnContext(ctx, "matter.controller.client.registry.commissioning_unfinished", slog.String("node", n.ID()), slog.String("peer", peerAddressString(unconfirmed.Address)), slog.Any("err", err))
	}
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
// While a commissioning runs, its node reports true from the note on.
func (n *Node) CommissioningUnfinished() bool {
	n.mu.RLock()
	defer n.mu.RUnlock()
	return n.record.commissioning && !n.record.leaving && n.record.PeerAddress != nil && n.loadErr == nil
}

// UnfinishedCommissionings are the nodes with [Node.CommissioningUnfinished].
// A host asks once after [NewRegistry], and after a commissioning that ended
// with a [*commissioner.UnconfirmedError].
func (r *Registry) UnfinishedCommissionings() []*Node {
	return slices.DeleteFunc(r.Nodes(), func(n *Node) bool { return !n.CommissioningUnfinished() })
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
// An error before the device's answer leaves the commissioning unfinished: a
// device that is off comes back, one that lost the fabric with its fail-safe
// never answers there. An [ErrNotPersisted] or the start's error comes with a
// finished one. Without an unfinished commissioning it does nothing.
func (r *Registry) ResumeCommissioning(ctx context.Context, n *Node) error {
	return r.runFabricOperation(ctx, n, opResumeCommissioning, func(ctx context.Context, h *held) error {
		if !n.CommissioningUnfinished() {
			return nil
		}
		if p := n.peer(); p != nil {
			p.Disconnect(ctx, errAskedAnew)
		}
		code, text, err := completeOn(ctx, n)
		if err != nil {
			return err
		}
		if !keepsFabric(code) {
			return &commissioner.GeneralCommissioningError{Command: "commissioningComplete", Code: code, DebugText: text}
		}
		now := r.clock.Now()
		perr := n.updateRecord(ctx, func(rec *Record) {
			rec.commissioning = false
			rec.CommissionedAt = now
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
		return errors.Join(n.Start(ctx), perr)
	})
}

// errAskedAnew ends the sessions a resumed commissioning does not ask on.
var errAskedAnew = errors.New("client: the end of the commissioning is asked for on a new session")

// completeOn sends CommissioningComplete to n and returns what it answers.
func completeOn(ctx context.Context, n *Node) (code gencomm.CommissioningErrorEnum, text string, err error) {
	res, err := n.Invoke(ctx, 0, gencomm.CommissioningCompleteRequest{}, InvokeOptions{ExtendedFailSafeTimeout: true})
	if err != nil {
		return 0, "", err
	}
	var resp gencomm.CommissioningCompleteResponse
	if !res.HasFields {
		return 0, "", &commissioner.CommissioningError{Kind: commissioner.ErrCommissioning, Message: fmt.Sprintf("CommissioningComplete for node %s returned no response", n.ID())}
	}
	if err := resp.DecodeTLV(res.Fields); err != nil {
		return 0, "", &commissioner.CommissioningError{Kind: commissioner.ErrCommissioning, Message: fmt.Sprintf("CommissioningComplete for node %s returned no readable response", n.ID()), Cause: err}
	}
	return resp.ErrorCode, resp.DebugText, nil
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
