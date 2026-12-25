// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/store"
)

// A write by the node itself ([contract.InternalSubject]) to a fabric-scoped
// list of a security-path server — Acl, Extension, GroupKeyMap — gives the
// list as the node reads it: the entries of every fabric, each under its own
// FabricIndex. It replaces every fabric's part, and a fabric the list does not
// name loses its entries. This file is what the three writes share.

// localPart is one fabric's part of a list the node writes.
type localPart[E any] struct {
	fabric datatype.FabricIndex
	// pending reports a fabric whose AddNOC is not committed
	// (store.FabricPendingAdd).
	pending bool
	entries []E
}

// localEntries sorts the entries of a list the node writes by their fabric,
// in the list's order. An entry without a valid fabric index is refused with
// ConstraintError: nothing tells whose it is.
func localEntries[E any](attr string, list []E, fabricOf func(E) datatype.FabricIndex) (map[datatype.FabricIndex][]E, error) {
	byFabric := make(map[datatype.FabricIndex][]E)
	for i, e := range list {
		f := fabricOf(e)
		if !f.IsValid() {
			return nil, spec.Errorf(contract.StatusConstraintError, "core: %s[%d] write by the node: fabric index %d is not valid", attr, i, f)
		}
		byFabric[f] = append(byFabric[f], e)
	}
	return byFabric, nil
}

// localParts is the part of each fabric src lists, in index order, empty for
// a fabric byFabric does not name. An entry of a fabric that does not exist is
// refused with UnsupportedAccess, and a listing that fails with FAILURE. The
// caller holds its writeMu.
func localParts[E any](ctx context.Context, src FabricSource, attr string, byFabric map[datatype.FabricIndex][]E) ([]localPart[E], error) {
	recs, err := src.ListFabrics(ctx)
	if err != nil {
		return nil, spec.Errorf(contract.StatusFailure, "core: %s write by the node: list fabrics: %w", attr, storeFailure(err))
	}
	parts := make([]localPart[E], 0, len(recs))
	for i := range recs {
		f := recs[i].FabricIndex
		parts = append(parts, localPart[E]{fabric: f, pending: recs[i].Pending == store.FabricPendingAdd, entries: byFabric[f]})
	}
	slices.SortFunc(parts, func(a, b localPart[E]) int { return int(a.fabric) - int(b.fabric) })
	for f := range byFabric {
		if !slices.ContainsFunc(parts, func(p localPart[E]) bool { return p.fabric == f }) {
			return nil, spec.Errorf(contract.StatusUnsupportedAccess, "core: %s write by the node: an entry of fabric %d, which does not exist", attr, f)
		}
	}
	return parts, nil
}

// localChange is a fabric's list a write by the node replaces.
type localChange[E any] struct {
	fabric     datatype.FabricIndex
	held, next []E
}

// localChanges are the parts that differ from what their fabric holds. The
// list of a fabric whose AddNOC is not committed is AddNOC's until the commit
// ([AccessControl.EnsureEntry] keeps out of it too): a write that leaves the
// fabric out keeps its entries, and one that names it with other entries than
// it holds is refused with UnsupportedAccess.
func localChanges[E any](attr string, parts []localPart[E], held func(datatype.FabricIndex) ([]E, error), equal func(a, b E) bool) ([]localChange[E], error) {
	var changes []localChange[E]
	for _, p := range parts {
		h, err := held(p.fabric)
		if err != nil {
			return nil, spec.Errorf(contract.StatusFailure, "core: %s write by the node: the entries of fabric %d could not be read: %w", attr, p.fabric, storeFailure(err))
		}
		switch {
		case slices.EqualFunc(h, p.entries, equal), p.pending && len(p.entries) == 0:
		case p.pending:
			return nil, spec.Errorf(contract.StatusUnsupportedAccess, "core: %s write by the node: fabric %d is not committed", attr, p.fabric)
		default:
			changes = append(changes, localChange[E]{fabric: p.fabric, held: h, next: p.entries})
		}
	}
	return changes, nil
}

// storeLocalChanges stores changes one fabric after the other, as the store
// takes one fabric's list at a time. When the store refuses one, the fabrics
// before it get back what they held, so that the write takes effect whole or
// not at all; the error is FAILURE. A fabric
// whose list could not be put back either keeps the new one: it is in standing
// and named by the error. Without an error every change stands.
//
// The three lists have one rule: when stored is true, the version moves and the
// attribute is reported. stored reports that a list was stored, be it put back
// since: a read of Acl or GroupKeyMap takes no lock of the server and may have
// met it. A peer that has it asks for changes by the version it read with it
// (DataVersionFilter), so that version must not be the one the former lists
// are served under, and a subscription primed with it needs a report of the
// former lists. Reads of Extension serve memory, which holds what is in
// standing and never a list that was put back.
//
// The lists are put back also when ctx has ended, which may be why the store
// refused.
func storeLocalChanges[E any](ctx context.Context, attr string, changes []localChange[E], put func(ctx context.Context, fabric datatype.FabricIndex, entries []E) error) (standing []localChange[E], stored bool, err error) {
	for i, c := range changes {
		err := put(ctx, c.fabric, c.next)
		if err == nil {
			continue
		}
		failure := fmt.Errorf("fabric %d: %w", c.fabric, err)
		for _, done := range slices.Backward(changes[:i]) {
			if err := put(context.WithoutCancel(ctx), done.fabric, done.held); err != nil {
				standing = append(standing, done)
				failure = errors.Join(failure, fmt.Errorf("fabric %d keeps the written list, its former one could not be put back: %w", done.fabric, err))
			}
		}
		return standing, i > 0, spec.Errorf(contract.StatusFailure, "core: %s write by the node: %w", attr, storeFailure(failure))
	}
	return changes, len(changes) > 0, nil
}
