// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package client

import (
	"context"
	"errors"
	"log/slog"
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
		if len(r.held) == 0 {
			r.timer.Stop()
			r.timer = nil
		}
		return
	}
	if len(r.held) == 0 {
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

// onExpirationIntervalElapsed runs the cull, logs its errors and re-arms
// the timer — Peers.ts:682-695, :755-757.
func (r *Registry) onExpirationIntervalElapsed() {
	if err := r.cull(r.ctx); err != nil {
		r.log.Warn("matter.controller.client.registry.cull_failed", slog.Any("err", err))
	}
	r.mu.Lock()
	r.timer = nil
	r.mu.Unlock()
	r.manageExpiration()
}

// cull is Peers.#cullExpiredNodesAndAddresses (Peers.ts:697-758): each
// node in turn. A node whose delete fails does not keep the others from
// their turn; the errors come back joined.
func (r *Registry) cull(ctx context.Context) error {
	now := r.clock.Now()
	var errs []error
	for _, h := range r.entries() {
		errs = append(errs, r.cullNode(ctx, h, now))
	}
	return errors.Join(errs...)
}

// cullNode drops the expired addresses of h's node, or deletes the node: a
// closing node or one with a fabric operation is skipped (:702-707); an
// uncommissioned node with no address left, or past its own lifespan, is
// deleted (:730-736). It looks at the record inside its claim, so a device
// sighted before that ([Registry.ForDevice]) keeps its node, and one
// sighted after it waits for the answer.
func (r *Registry) cullNode(ctx context.Context, h *held, now time.Time) error {
	n := h.node
	if n.isClosing() {
		return nil
	}
	release := r.claimIdle(h)
	if release == nil {
		return nil
	}
	kept, expired := unexpired(n.Record(), now)
	if !expired {
		if kept != nil {
			n.warnUnsaved(n.updateRecord(func(rec *Record) { //nolint:contextcheck // the node's own store write runs under its storeIO: a cancelled caller must not cut it off
				if kept, _ := unexpired(*rec, now); kept != nil {
					rec.Addresses = kept
				}
			}))
		}
		release()
		return nil
	}
	r.decide(h)
	dropped, err := r.deleteNode(ctx, n, nil)
	release()
	if dropped {
		tellDeleted(ctx, n)
	}
	return err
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
		c := &creation{id: id, device: d.InstanceID}
		n, release, err := r.reserve(ctx, c, func() (*Node, <-chan struct{}) { return r.find(d.InstanceID) })
		if err != nil {
			return nil, err
		}
		if n == nil {
			defer release()
			return r.createFor(ctx, c.id, d)
		}
		now := r.clock.Now()
		perr := n.updateRecord(func(rec *Record) { rec.applyDevice(&d, now) }) //nolint:contextcheck // the node's own store write runs under its storeIO: a cancelled caller must not cut it off
		// The cull may have looked at the node before the sighting was in
		// its record: then the search is made again.
		gone, undecided := r.departing(n)
		switch {
		case gone:
		case undecided == nil:
			return n, perr // a node with ErrNotPersisted is returned too
		default:
			if err := until(ctx, undecided); err != nil {
				return nil, err
			}
		}
	}
}

// createFor builds the node of a device the registry has none for.
func (r *Registry) createFor(ctx context.Context, id string, d Device) (*Node, error) {
	h, err := r.build(ctx, id, nil)
	if err != nil {
		return nil, err
	}
	now := r.clock.Now()
	perr := h.node.updateRecord(func(rec *Record) { rec.applyDevice(&d, now) }) //nolint:contextcheck // the node's own store write runs under its storeIO: a cancelled caller must not cut it off
	r.add(h)
	return h.node, perr
}

// find is Factory.find with RemoteDescriptor.is: the first node (not
// closing, not on its way out) whose record has the non-empty device
// identifier. For a node under decommission, or one the cull looks at, it
// answers with the end of that instead. The peer-address branch of
// RemoteDescriptor.is (:38-40) needs both sides to have one, and a Device
// has none, so it never applies here.
func (r *Registry) find(deviceIdentifier string) (n *Node, undecided <-chan struct{}) {
	if deviceIdentifier == "" {
		return nil, nil
	}
	for _, n := range r.Nodes() {
		if n.isClosing() || n.Record().DeviceIdentifier != deviceIdentifier {
			continue
		}
		gone, undecided := r.departing(n)
		switch {
		case gone:
			continue
		case undecided != nil:
			return nil, undecided
		}
		return n, nil
	}
	return nil, nil
}

// unexpired are the addresses rec keeps at now, nil when it keeps them all;
// expired reports a node that goes. Mirrors the per-node part of
// Peers.#cullExpiredNodesAndAddresses: nothing changes without addresses or
// for a commissioned node with exactly one (Peers.ts:715-718); expired
// addresses go, one without a discovery time stays (:720-728); an
// uncommissioned node goes with its last address or at the end of its own
// lifespan (:730-736); a commissioned node whose every address expired
// keeps the freshest ones (:738-748).
func unexpired(rec Record, now time.Time) (kept []NetworkAddress, expired bool) {
	commissioned := rec.PeerAddress != nil
	if rec.Addresses == nil || (commissioned && len(rec.Addresses) == 1) {
		return nil, false
	}
	var freshest time.Time
	for _, a := range rec.Addresses {
		exp, ok := expirationOf(a.DiscoveredAt, a.TTL)
		if !ok || exp.After(now) {
			kept = append(kept, a)
		}
		if exp.After(freshest) {
			freshest = exp
		}
	}
	if !commissioned {
		exp, _ := expirationOf(rec.DiscoveredAt, rec.TTL) // zero without a discovery time: expired (`?? 0`, Peers.ts:732)
		if len(kept) == 0 || !exp.After(now) {
			return nil, true
		}
	}
	if len(kept) == 0 {
		for _, a := range rec.Addresses {
			if exp, _ := expirationOf(a.DiscoveredAt, a.TTL); exp.Equal(freshest) {
				kept = append(kept, a)
			}
		}
	}
	if len(kept) == len(rec.Addresses) {
		return nil, false
	}
	return kept, false
}
