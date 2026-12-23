// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core

import (
	"context"
	"log/slog"
	"testing"

	acldef "thingfabric.dev/go-fabric/cluster/spec/accesscontrol"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/contract"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/store"
)

// TestAccessControlFilteredReadSettlesOnceW2B4 (#621, P8-PR1-opus-L2): a
// filtered read of a non-list attribute while a synchronisation is owed and
// the source keeps failing queries the source once, not once in
// MatterReadFiltered and again in MatterRead.
func TestAccessControlFilteredReadSettlesOnceW2B4(t *testing.T) {
	t.Parallel()
	a, src, _ := newAuxACLW2B4(t, &dropACLStore{acl: map[uint8][]store.ACLEntry{}})
	a.mu.Lock()
	a.auxOwed = auxOwesQuietly
	a.mu.Unlock()
	src.failing.Store(true)
	rctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, FabricFiltered: true})
	for _, attr := range []uint32{
		uint32(spec.AttrClusterRevision),
		uint32(spec.AttrFeatureMap),
		uint32(acldef.AttrSubjectsPerAccessControlEntry),
	} {
		src.reads.Store(0)
		if _, ok := a.MatterRead(rctx, datatype.AttributeID(attr)); !ok {
			t.Fatalf("attribute %#x: read failed", attr)
		}
		if n := src.reads.Load(); n != 1 {
			t.Errorf("attribute %#x: one filtered read queried the source %d times, want 1", attr, n)
		}
	}
}

// TestAccessControlFailingSourceWarnsOncePerDebtW2B4 (#621): while the
// source keeps failing, the read that finds the debt failing again logs at
// Debug; only a debt that starts failing logs a Warn. A source that
// recovers settles the debt, and the next failure is a new debt: one Warn
// again.
func TestAccessControlFailingSourceWarnsOncePerDebtW2B4(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	a, src, h := newAuxACLW2B4(t, &dropACLStore{acl: map[uint8][]store.ACLEntry{}})
	rctx := contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, FabricFiltered: true})

	src.failing.Store(true)
	a.syncAuxiliary(ctx, true, nil, nil) // a change whose synchronisation fails
	for range 5 {
		for _, attr := range []uint32{uint32(acldef.AttrAcl), uint32(spec.AttrClusterRevision), uint32(acldef.AttrAuxiliaryAcl)} {
			a.MatterRead(rctx, datatype.AttributeID(attr))
		}
	}
	if n := h.count(slog.LevelWarn); n != 1 {
		t.Errorf("one failing debt logged %d Warns, want 1", n)
	}
	if n := h.count(slog.LevelDebug); n == 0 {
		t.Error("the repeated failures of the owed debt logged nothing at Debug")
	}

	src.failing.Store(false)
	a.MatterRead(rctx, spec.AttrClusterRevision) // settles
	a.mu.RLock()
	owed := a.auxOwed != auxOwesNothing
	a.mu.RUnlock()
	if owed {
		t.Fatal("the recovered source left the debt owed")
	}
	src.failing.Store(true)
	a.syncAuxiliary(ctx, true, nil, nil)
	a.MatterRead(rctx, spec.AttrClusterRevision)
	if n := h.count(slog.LevelWarn); n != 2 {
		t.Errorf("a new debt after recovery: %d Warns in all, want 2", n)
	}
}
