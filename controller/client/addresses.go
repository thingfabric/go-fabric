// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package client

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"time"
)

// The address book's lifespans — node/client/Peers.ts:77-78 at effbe2151.
const (
	// DefaultTTL is the lifespan of a discovered address or node whose
	// TTL is unknown (DEFAULT_TTL, Peers.ts:73).
	DefaultTTL = 15 * time.Minute
	// ExpirationInterval is the period of the cull (EXPIRATION_INTERVAL,
	// Peers.ts:74).
	ExpirationInterval = time.Minute
)

// expirationOf is when a lifespan ends — Peers.ts:1014-1021: never without
// a discovery time (ok false), DefaultTTL after it when the TTL is
// unknown.
func expirationOf(discoveredAt time.Time, ttl time.Duration) (time.Time, bool) {
	if discoveredAt.IsZero() {
		return time.Time{}, false
	}
	if ttl <= 0 {
		ttl = DefaultTTL
	}
	return discoveredAt.Add(ttl), true
}

// manageExpiration arms the expiry timer while the registry has nodes and
// cancels it when it has none — Peers.#manageExpiration (Peers.ts:661-680).
func (r *Registry) manageExpiration() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return
	}
	if r.timer != nil {
		if len(r.nodes) == 0 {
			r.timer.Stop()
			r.timer = nil
		}
		return
	}
	if len(r.nodes) == 0 {
		return
	}
	r.timer = r.clock.AfterFunc(ExpirationInterval, r.onExpirationIntervalElapsed)
}

// cancelExpiration is Peers.#cancelExpiration (Peers.ts:547-552).
func (r *Registry) cancelExpiration() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.timer != nil {
		r.timer.Stop()
		r.timer = nil
	}
}

// onExpirationIntervalElapsed runs the cull under the mutex, logs its
// error and re-arms the timer — Peers.ts:682-695, :755-757.
func (r *Registry) onExpirationIntervalElapsed() {
	r.mu.Lock()
	closed := r.closed
	r.mu.Unlock()
	if closed {
		return
	}
	func() {
		r.op.Lock()
		defer r.op.Unlock()
		if err := r.cull(r.ctx); err != nil {
			r.log.Warn("matter.controller.client.registry.cull_failed", slog.Any("err", err))
		}
		r.mu.Lock()
		r.timer = nil
		r.mu.Unlock()
	}()
	r.manageExpiration()
}

// cull is Peers.#cullExpiredNodesAndAddresses (Peers.ts:697-758), per
// node: a closing node or one with a fabric operation is skipped
// (:702-707); nothing changes without addresses or for a commissioned
// node with exactly one (:715-718); expired addresses go, one without a
// discovery time stays (:720-728); an uncommissioned node with no address
// left, or past its own lifespan, is deleted (:730-736); a commissioned
// node whose every address expired keeps the freshest ones (:738-748);
// the list is written back when it shrank (:750-753).
func (r *Registry) cull(ctx context.Context) error {
	now := r.clock.Now()
	for _, n := range r.Nodes() {
		if n.isClosing() || r.operationOf(n) != nil {
			continue
		}
		rec := n.Record()
		addresses := rec.Addresses
		commissioned := rec.PeerAddress != nil
		if addresses == nil || (commissioned && len(addresses) == 1) {
			continue
		}
		kept := make([]NetworkAddress, 0, len(addresses))
		for _, a := range addresses {
			if exp, ok := expirationOf(a.DiscoveredAt, a.TTL); !ok || exp.After(now) {
				kept = append(kept, a)
			}
		}
		if !commissioned {
			exp, _ := expirationOf(rec.DiscoveredAt, rec.TTL) // zero without a discovery time: expired (`?? 0`, Peers.ts:732)
			if len(kept) == 0 || !exp.After(now) {
				if err := r.deleteNode(ctx, n, nil); err != nil {
					return err
				}
				continue
			}
		}
		if commissioned && len(addresses) > 0 && len(kept) == 0 {
			var freshest time.Time
			for _, a := range addresses {
				if exp, _ := expirationOf(a.DiscoveredAt, a.TTL); exp.After(freshest) {
					freshest = exp
				}
			}
			for _, a := range addresses {
				if exp, _ := expirationOf(a.DiscoveredAt, a.TTL); exp.Equal(freshest) {
					kept = append(kept, a)
				}
			}
		}
		if len(kept) != len(addresses) {
			n.warnUnsaved(n.updateRecord(func(rec *Record) { rec.Addresses = kept })) //nolint:contextcheck // the node's own store write runs under its storeIO: a cancelled caller must not cut it off
		}
	}
	return nil
}

// ForDevice is the node of a device the scanner found, created when the
// registry has none — Peers.forDescriptor (Peers.ts:377-396 at effbe2151). A node
// matches by the device's instance id (Factory.find, Peers.ts:997-1007,
// RemoteDescriptor.is, RemoteDescriptor.ts:37-50); a match under
// decommission is waited for and the search repeated (Peers.ts:380-387); a
// match is refreshed from the device (:388-394, the record's applyDevice);
// otherwise a new node is created with id, or an allocated one when id is ""
// (:395; the id is the local id a newly discovered node takes, matter.js
// Discovery.InstanceOptions.id,
// packages/node/src/behavior/system/controller/discovery/Discovery.ts:272,
// :358-360, :508-516 — a found node keeps its own; an id another node holds is
// [ErrConfig]; a given id is reserved, so no allocation hands it out again).
// The host runs discovery.Scanner and hands the device over; Commission
// commissions the node. A device known by its address alone — no DNS-SD answer,
// no instance id, its Addresses only (controller.DeviceAt) — is a supported
// input: it matches no node and a new one is created, as matter.js's
// MatterController.commission hands Peers.forDescriptor a descriptor of the
// known address only (packages/matter.js/src/MatterController.ts:545-549 at
// effbe2151) and RemoteDescriptor.is matches nothing on an absent identifier
// (RemoteDescriptor.ts:37-50). A record that could not be saved returns
// the node with [ErrNotPersisted]; it is in the registry all the same.
func (r *Registry) ForDevice(ctx context.Context, d Device, id string) (*Node, error) {
	for {
		n, op, err := r.findOrCreate(ctx, d, id)
		if op == nil {
			return n, err // a node with ErrNotPersisted is returned too
		}
		select {
		case <-op.done:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// findOrCreate is one search of ForDevice under the registry's operation
// mutex, so two sightings of one device find or create one node: matter.js
// runs factory.find and factory.create in one turn of its event loop
// (Peers.ts:377-395 at effbe2151), a second forDescriptor finding the node
// the first created. A match under decommission is returned as the
// operation to wait for.
func (r *Registry) findOrCreate(ctx context.Context, d Device, id string) (*Node, *fabricOp, error) {
	r.op.Lock()
	defer r.op.Unlock()
	if n := r.find(d.InstanceID); n != nil {
		if op := r.operationOf(n); op != nil && op.kind == opDecommission {
			return nil, op, nil
		}
		now := r.clock.Now()
		perr := n.updateRecord(func(rec *Record) { rec.applyDevice(&d, now) }) //nolint:contextcheck // the node's own store write runs under its storeIO: a cancelled caller must not cut it off
		return n, nil, perr
	}
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return nil, nil, ErrClosed
	}
	if id == "" {
		id = r.allocateIDLocked()
	} else if slices.ContainsFunc(r.nodes, func(n *Node) bool { return n.ID() == id }) {
		r.mu.Unlock()
		return nil, nil, fmt.Errorf("%w: id %q is taken", ErrConfig, id)
	} else {
		// A caller-chosen id is reserved as a stored one is, so the
		// counter never hands it to a second node (review II,
		// R2-P1-ctl-01; ahead of matter.js, whose Peers.ts:976 takes
		// options.id and whose ClientNodeStores.ts:77-81 allocateId
		// reserves no preassigned id, at effbe2151; by_design
		// BD-Matter-ReservedLocalIDs).
		r.reserveID(id)
	}
	r.mu.Unlock()
	n, err := r.build(ctx, id, nil)
	if err != nil {
		return nil, nil, err
	}
	now := r.clock.Now()
	perr := n.updateRecord(func(rec *Record) { rec.applyDevice(&d, now) }) //nolint:contextcheck // the node's own store write runs under its storeIO: a cancelled caller must not cut it off
	r.add(n)
	return n, nil, perr
}

// find is Factory.find with RemoteDescriptor.is: the first node (not
// closing) whose record has the non-empty device identifier. The
// peer-address branch of RemoteDescriptor.is (:38-40) needs both sides to
// have one, and a Device has none, so it never applies here.
func (r *Registry) find(deviceIdentifier string) *Node {
	if deviceIdentifier == "" {
		return nil
	}
	for _, n := range r.Nodes() {
		if !n.isClosing() && n.Record().DeviceIdentifier == deviceIdentifier {
			return n
		}
	}
	return nil
}
