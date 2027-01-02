// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package client

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	"thingfabric.dev/go-fabric/controller/commissioner"
	"thingfabric.dev/go-fabric/datatype"
)

// latchLabel takes the node's one try to bring our fabric's label of now to
// the peer at a SubscriptionAlive; false when it was taken since the start. The
// latch is matter.js's fabricLabelReconciled (NetworkClient.ts:429-433 at
// 2fc8945be) with the label it was set for: a label changed since opens it
// again, for a node that was not there to be told, and no order of the change
// and the node's reconnect loses it.
func (r *Registry) latchLabel(n *Node) bool {
	label := r.labelFor(n)
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.labelTried != nil && *n.labelTried == label {
		return false
	}
	n.labelTried = &label
	return true
}

// labelFor is the label of our fabric the node is on, "" for a node without
// one.
func (r *Registry) labelFor(n *Node) string {
	addr, ok := n.commissionedAddress()
	if !ok {
		return ""
	}
	f := r.fabricByIndex(addr.FabricIndex)
	if f == nil {
		return ""
	}
	return f.CurrentLabel()
}

// reconcileLabel sets our fabric's label on the peer when the peer has
// another one. It runs with the first SubscriptionAlive after a start, and
// with the first after a change of the label that did not reach the node
// ([Registry.latchLabel]), and is not tried again before the next. Our entry
// on the peer is the one its CurrentFabricIndex names; the index in our
// peerAddress counts the fabrics on our side. What cannot be compared — no
// address, no OperationalCredentials in the image, no label of ours, no such
// entry — is left alone, and a refusal is logged. Mirrors matter.js
// NetworkClient.#reconcileFabricLabel (NetworkClient.ts:428-467 at
// 2fc8945be).
func (r *Registry) reconcileLabel(n *Node) {
	if err := r.pushLabel(r.ctx, n); err != nil {
		var se *nocStatusError
		if errors.As(err, &se) {
			r.log.Info("matter.controller.client.registry.label_not_reconciled", slog.String("node", n.ID()), slog.Int("status", int(se.status)))
			return
		}
		r.log.Info("matter.controller.client.registry.label_reconcile_failed", slog.String("node", n.ID()), slog.Any("err", err))
	}
}

// labelUpdate is an UpdateFabricLabel: its label, the version the peer's
// OperationalCredentials had in the image when it was sent, and whether the
// peer answered Ok.
type labelUpdate struct {
	label   string
	version datatype.DataVersion
	done    bool
}

// shownAt reports whether the peer carries label, which is ours now, when
// its image of version v shows shown. After an update the image tells the
// truth only once it shows the label sent: before that the peer carries the
// label it answered Ok to, as long as no report came.
func (u *labelUpdate) shownAt(v datatype.DataVersion, shown, label string) bool {
	if u == nil {
		return shown == label
	}
	return u.label == label && (shown == label || u.done && u.version == v)
}

// nocStatusError is an UpdateFabricLabel answered with a NOCResponse
// status other than Ok.
type nocStatusError struct {
	status operationalcredentials.NodeOperationalCertStatusEnum
}

func (e *nocStatusError) Error() string {
	if e.status == operationalcredentials.NodeOperationalCertStatusLabelConflict {
		return "client: the fabric label is taken by another fabric of the device"
	}
	return fmt.Sprintf("client: UpdateFabricLabel answered NOCResponse status %d", e.status)
}

// Unwrap is commissioner.ErrFabricLabelConflict for LabelConflict.
func (e *nocStatusError) Unwrap() error {
	if e.status == operationalcredentials.NodeOperationalCertStatusLabelConflict {
		return commissioner.ErrFabricLabelConflict
	}
	return nil
}

// pushLabel is the reconciliation's work for n: nothing to do is nil; an
// UpdateFabricLabel that fails is the error — a LabelConflict status
// commissioner.ErrFabricLabelConflict (CommissioningController.ts:984-988
// at 2fc8945be, FabricLabelConflictError), another one a *nocStatusError.
//
// One runs at a time for a node, and it reads our label when its turn
// comes: a change of the label beside a reconnect, or beside another change,
// ends with the last label on the peer, whichever of them asks first.
func (r *Registry) pushLabel(ctx context.Context, n *Node) error {
	select {
	case n.labelTurn <- struct{}{}:
		defer func() { <-n.labelTurn }()
	case <-ctx.Done():
		return ctx.Err()
	}
	label, oc := r.labelFor(n), n.opCreds()
	if label == "" || oc == nil {
		return nil
	}
	version, _ := oc.Version()
	current := currentFabricIndex(oc)
	var own *fabricDescriptor
	for _, e := range peerFabrics(oc) {
		if e.FabricIndex == current {
			own = &e
			break
		}
	}
	if own == nil {
		return nil
	}
	n.mu.Lock()
	holds := n.labelSent.shownAt(version, own.Label, label)
	if holds {
		n.labelTried = &label
	} else {
		n.labelSent = &labelUpdate{label: label, version: version}
	}
	n.mu.Unlock()
	if holds {
		return nil
	}
	res, err := n.Invoke(ctx, 0, operationalcredentials.UpdateFabricLabelRequest{Label: label}, InvokeOptions{})
	if err != nil {
		return err
	}
	nr, err := nocResponseOf(res)
	if err != nil {
		return err
	}
	if nr.StatusCode == operationalcredentials.NodeOperationalCertStatusOk {
		n.mu.Lock()
		n.labelTried, n.labelSent.done = &label, true
		n.mu.Unlock()
		return nil
	}
	return &nocStatusError{status: nr.StatusCode}
}

// SetFabricLabel sets the label of our fabrics, persists it with each
// fabric's record (commissioner.Fabric.SetLabel), and reconciles it to
// every commissioned node that is connected. A node that is not, and one
// whose update failed, gets it with the next SubscriptionAlive of its
// subscription, so an offline one when it is back. Mirrors matter.js
// CommissioningController.updateFabricLabel
// (packages/matter.js/src/CommissioningController.ts:998-1045 at
// 2fc8945be): the fabric's setLabel (MatterController.ts:798-800), then
// validateAndUpdateFabricLabel for a connected node
// (CommissioningController.ts:953-992), and once at Connected for an
// initialised one that reconnects (updateOnReconnect, :1024-1043). matter.js
// returns after the first connected node it updated (:1008-1010) and after the
// first whose initialisation is not done (remoteInitializationDone, :1015-1022); every node gets the label here. A label longer than 32 bytes
// (UTF-8) is commissioner.ErrLabel; the error of each node it could not
// update is joined into the returned error, a refusal of the name
// commissioner.ErrFabricLabelConflict.
func (r *Registry) SetFabricLabel(ctx context.Context, label string) error {
	for _, f := range r.cfg.Fabrics {
		if err := f.SetLabel(ctx, label); err != nil {
			return err
		}
	}
	var errs []error
	for _, n := range r.Commissioned() {
		if n.ConnectionState() == Connected {
			err := r.pushLabel(ctx, n)
			if err == nil {
				continue
			}
			errs = append(errs, fmt.Errorf("node %s: %w", n.ID(), err))
		}
		// Also when its try was for this label.
		n.mu.Lock()
		n.labelTried = nil
		n.mu.Unlock()
	}
	return errors.Join(errs...)
}
