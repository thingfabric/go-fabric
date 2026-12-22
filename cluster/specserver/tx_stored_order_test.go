// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package specserver_test

import (
	"context"
	"slices"
	"sync/atomic"
	"testing"

	hepa "thingfabric.dev/go-fabric/cluster/spec/hepafiltermonitoring"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

// TestTxKeepsTheCopyBeforeTheListeners: a server that keeps its own copy
// of a stored attribute (the camera's session tables, PR 1 review M1,
// decision 682) and stores through a Tx — store, keep the copy, commit —
// has the copy in place before a change listener is told, as long as no
// controller write's commit is open: the Tx tells nothing before Commit.
func TestTxKeepsTheCopyBeforeTheListeners(t *testing.T) {
	t.Parallel()
	srv := hepaServer(t, specserver.Config{})
	var kept atomic.Bool
	var order []string
	defer srv.OnAttributeChange(func(context.Context, contract.Change) {
		order = append(order, "told")
		if !kept.Load() {
			t.Error("the listener was told before the copy was kept")
		}
	})()
	tx := srv.Begin(context.Background())
	if err := tx.SetAttributes(contract.OriginHostSet, hepa.Patch{Condition: new(uint8(41))}); err != nil {
		t.Fatal(err)
	}
	if v, _ := srv.Value(hepa.AttrCondition); v != uint8(41) {
		t.Errorf("Condition after the Tx's Set = %v, want the stored 41", v)
	}
	kept.Store(true)
	order = append(order, "kept")
	tx.Commit()
	if !slices.Equal(order, []string{"kept", "told"}) {
		t.Fatalf("order %v, want [kept told]", order)
	}
}

// TestTxDoesNotHoldTheCopyOrderInsideAnOpenWindow pins the [U] of brief B4
// (notes/review/plan-pr-b.md), which made the keep step public (owner,
// 2026-12-07): the clause of SetAttributesKept — keep runs under the
// server's lock, so no listener is told of the change before it ran, not
// by an open controller write's commit either (N1, decision 689) — does
// not carry over to the form "store through a Tx, keep the copy, commit".
// A Set through a Tx while a write's window is open joins the write's
// commit, and the write tells it once it left its window, from its own
// goroutine: before the caller kept its copy. That form is the unfit one;
// Tx.SetAttributesKept holds the order (kept_window_test.go).
func TestTxDoesNotHoldTheCopyOrderInsideAnOpenWindow(t *testing.T) {
	t.Parallel()
	sink := &funcSink{}
	srv := hepaServer(t, specserver.Config{Sink: sink})
	windowOpen, release := make(chan struct{}), make(chan struct{})
	sink.fn = func(context.Context, datatype.AttributeID, any) error {
		close(windowOpen)
		<-release
		return nil
	}
	var kept atomic.Bool
	told := make(chan bool, 4) // kept, when the Set's change is told
	defer srv.OnAttributeChange(func(_ context.Context, c contract.Change) {
		if slices.Contains(c.Attributes, hepa.AttrCondition) {
			told <- kept.Load()
		}
	})()
	writeDone := make(chan error, 1)
	go func() {
		_, err := srv.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), hepa.AttrLastChangedTime, uint32(1000))
		writeDone <- err
	}()
	<-windowOpen
	tx := srv.Begin(context.Background())
	if err := tx.SetAttributes(contract.OriginHostSet, hepa.Patch{Condition: new(uint8(41))}); err != nil {
		t.Fatal(err)
	}
	// The write leaves its window now: nothing the Tx's caller does holds it.
	close(release)
	if err := <-writeDone; err != nil {
		t.Fatal(err)
	}
	kept.Store(true)
	tx.Commit()
	select {
	case wasKept := <-told:
		if wasKept {
			t.Error("the write's commit told the Set's change after the copy was kept; the order holds without keep — revisit SetAttributesKept's documentation")
		}
	default:
		t.Fatal("the write's commit never told the Set's change")
	}
	select {
	case <-told:
		t.Error("the Tx told the change the write's commit already told")
	default:
	}
}
