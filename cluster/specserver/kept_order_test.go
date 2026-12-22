// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package specserver_test

import (
	"context"
	"slices"
	"testing"

	hepa "thingfabric.dev/go-fabric/cluster/spec/hepafiltermonitoring"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
)

// TestSetAttributesKeptRunsBetweenStoreAndNotification (PR 1 review M1,
// decision 682; public since the owner's decision of 2026-12-07): keep
// runs once the value is stored — a read inside it sees the new value —
// under the server's lock, and before the change listener is told; a Set
// the server refuses runs it not at all, and a nil keep is
// [specserver.Server.SetAttributesFrom].
func TestSetAttributesKeptRunsBetweenStoreAndNotification(t *testing.T) {
	t.Parallel()
	srv := hepaServer(t, specserver.Config{})
	var order []string
	srv.OnAttributeChange(func(context.Context, contract.Change) { order = append(order, "told") })
	keep := func() {
		if !specserver.ServerLockedForTests(srv) {
			t.Error("keep ran outside the server's lock")
		}
		// keep runs under the server's lock and must not call the server
		// (decision 689): the held value is read as the lock's holder.
		v, _ := specserver.ValueLockedForTests(srv, hepa.AttrCondition)
		if v != uint8(41) {
			t.Errorf("Condition inside keep = %v, want the stored 41", v)
		}
		order = append(order, "kept")
	}
	if err := srv.SetAttributesKept(context.Background(), contract.OriginHostSet, hepa.Patch{Condition: new(uint8(41))}, keep); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(order, []string{"kept", "told"}) {
		t.Fatalf("order %v, want [kept told]", order)
	}
	order = nil
	if err := srv.SetAttributesKept(context.Background(), contract.OriginHostSet, hepa.Patch{Condition: new(uint8(101))}, keep); err == nil {
		t.Fatal("Condition 101 accepted, want the bound's refusal")
	}
	if len(order) != 0 {
		t.Fatalf("a refused Set ran %v, want nothing", order)
	}
	if err := srv.SetAttributesKept(context.Background(), contract.OriginHostSet, hepa.Patch{Condition: new(uint8(42))}, nil); err != nil {
		t.Fatal(err)
	}
	if v, _ := srv.Value(hepa.AttrCondition); v != uint8(42) || !slices.Equal(order, []string{"told"}) {
		t.Fatalf("a nil keep: Condition %v, order %v, want 42 and [told]", v, order)
	}
}

// TestTxSetAttributesKeptRunsBeforeCommit: the Tx form runs keep under the
// server's lock when the Set stores, and the listener learns of the change
// at Commit, after it; a refused Set through the Tx runs nothing.
func TestTxSetAttributesKeptRunsBeforeCommit(t *testing.T) {
	t.Parallel()
	srv := hepaServer(t, specserver.Config{})
	var order []string
	srv.OnAttributeChange(func(context.Context, contract.Change) { order = append(order, "told") })
	keep := func() {
		if !specserver.ServerLockedForTests(srv) {
			t.Error("keep ran outside the server's lock")
		}
		order = append(order, "kept")
	}
	tx := srv.Begin(context.Background())
	if err := tx.SetAttributesKept(contract.OriginHostSet, hepa.Patch{Condition: new(uint8(101))}, keep); err == nil {
		t.Fatal("Condition 101 accepted, want the bound's refusal")
	}
	if err := tx.SetAttributesKept(contract.OriginHostSet, hepa.Patch{Condition: new(uint8(41))}, keep); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(order, []string{"kept"}) {
		t.Fatalf("order before Commit %v, want [kept]", order)
	}
	tx.Commit()
	if !slices.Equal(order, []string{"kept", "told"}) {
		t.Fatalf("order %v, want [kept told]", order)
	}
}

// TestSetAttributesKeptRunsOnceWhenJudgedAgain: a Set judged again because
// another change was stored between its judgement and its store (review
// II, R2-C2-conc-1302) runs keep once — for the store that happened —
// and not for the stale attempt.
func TestSetAttributesKeptRunsOnceWhenJudgedAgain(t *testing.T) {
	t.Parallel()
	srv := hepaServer(t, specserver.Config{})
	judged, interposed := 0, false
	specserver.SetJudgedHookForTests(srv, func() {
		judged++
		if interposed {
			return
		}
		interposed = true
		// A change stored after the judgement makes the Set's store stale.
		if err := srv.Set(context.Background(), hepa.AttrChangeIndication, hepa.ChangeIndicationOk); err != nil {
			t.Error(err)
		}
	})
	kept := 0
	if err := srv.SetAttributesKept(context.Background(), contract.OriginHostSet, hepa.Patch{Condition: new(uint8(41))}, func() { kept++ }); err != nil {
		t.Fatal(err)
	}
	// Three judgements: the Set's, the interposed Set's, the Set's again.
	if judged != 3 {
		t.Fatalf("judged %d times, want 3 (the Set judged again after the interposed change)", judged)
	}
	if kept != 1 {
		t.Fatalf("keep ran %d times, want once", kept)
	}
}
