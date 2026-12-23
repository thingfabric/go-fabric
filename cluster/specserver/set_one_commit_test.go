// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package specserver_test

import (
	"context"
	"slices"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	hepa "thingfabric.dev/go-fabric/cluster/spec/hepafiltermonitoring"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/changetx"
	"thingfabric.dev/go-fabric/internal/paritytest"
)

// TestSetAttributesIsOneCommit: the generic server stores a host set in
// one store and tells it once (F-db91886c-10).
func TestSetAttributesIsOneCommit(t *testing.T) {
	t.Parallel()
	srv := hepaServer(t, specserver.Config{})
	v0 := srv.MatterDataVersion()
	paritytest.SetIsOneCommit(t, "*specserver.Server", srv, map[datatype.AttributeID]any{
		hepa.AttrCondition:        uint8(10),
		hepa.AttrChangeIndication: hepa.ChangeIndicationOk,
	})
	if got := srv.MatterDataVersion() - v0; got != 1 {
		t.Errorf("the set advanced the data version %d times, want 1", got)
	}
}

// TestTxIsOneCommit: a host set's stores made through one Tx — two Sets
// and a MarkChanged — advance the server's own data version once, when the
// set commits and before any listener is told, and reach the change
// listeners as one change of every attribute, ascending. A Tx that
// changed nothing advances and tells nothing; a Set outside a Tx, or
// through a Tx of another server, is told at once.
func TestTxIsOneCommit(t *testing.T) {
	t.Parallel()
	srv := hepaServer(t, specserver.Config{})
	other := hepaServer(t, specserver.Config{})
	var (
		mu      sync.Mutex
		changes []contract.Change
		seen    []datatype.DataVersion // the data version each listener call saw
	)
	defer srv.OnAttributeChange(func(_ context.Context, c contract.Change) {
		mu.Lock()
		changes = append(changes, c)
		seen = append(seen, srv.MatterDataVersion())
		mu.Unlock()
	})()
	told := func() ([]contract.Change, []datatype.DataVersion) {
		mu.Lock()
		defer mu.Unlock()
		out, at := changes, seen
		changes, seen = nil, nil
		return out, at
	}
	v0 := srv.MatterDataVersion()
	tx := srv.Begin(context.Background())
	if err := tx.SetAttributes(contract.OriginHostSet, hepa.Patch{Condition: new(uint8(20))}); err != nil {
		t.Fatal(err)
	}
	if srv.MatterDataVersion() != v0 {
		t.Error("a Set collected in the host set advanced the version before the close")
	}
	if got, _ := told(); len(got) != 0 {
		t.Errorf("a Set collected in the host set was told before the close: %v", got)
	}
	if err := tx.SetAttributes(contract.OriginHostSet, hepa.Patch{LastChangedTime: new(spec.ValueOf(uint32(5)))}); err != nil {
		t.Fatal(err)
	}
	if err := tx.MarkChanged(hepa.AttrChangeIndication); err != nil {
		t.Fatal(err)
	}
	// A Tx of another server collects nothing here.
	otherTx := other.Begin(context.Background())
	if err := otherTx.SetAttributes(contract.OriginHostSet, hepa.Patch{Condition: new(uint8(21))}); err != nil {
		t.Fatal(err)
	}
	tx.Commit()
	if got := srv.MatterDataVersion() - v0; got != 1 {
		t.Errorf("the host set advanced the data version %d times, want 1", got)
	}
	got, at := told()
	want := slices.Sorted(slices.Values([]datatype.AttributeID{hepa.AttrChangeIndication, hepa.AttrCondition, hepa.AttrLastChangedTime}))
	if len(got) != 1 || !slices.Equal(got[0].Attributes, want) || got[0].Origin != contract.OriginHostSet {
		t.Errorf("the host set told %v, want one host change of %v", got, want)
	}
	if len(at) == 1 && at[0] != v0+1 {
		t.Errorf("the listener saw data version %d, want the advanced %d: the advance comes before the listeners", at[0], v0+1)
	}
	otherTx.Commit()
	if got, _ := told(); len(got) != 0 {
		t.Errorf("another server's Tx told this server's listeners %v", got)
	}
	tx = srv.Begin(context.Background())
	if err := tx.SetAttributes(contract.OriginHostSet, hepa.Patch{Condition: new(uint8(20))}); err != nil {
		t.Fatal(err)
	}
	tx.Commit()
	if got, _ := told(); srv.MatterDataVersion()-v0 != 1 || len(got) != 0 {
		t.Errorf("a host set that changed nothing advanced the version to +%d or was told %v", srv.MatterDataVersion()-v0, got)
	}
	if err := srv.Set(context.Background(), hepa.AttrCondition, uint8(30)); err != nil {
		t.Fatal(err)
	}
	if got, _ := told(); srv.MatterDataVersion()-v0 != 2 || len(got) != 1 {
		t.Errorf("a Set outside a Tx: version +%d, told %v; want +2 and told at once", srv.MatterDataVersion()-v0, got)
	}
	// After the commit a Tx tells at once; a second Commit does nothing.
	if err := tx.SetAttributes(contract.OriginHostSet, hepa.Patch{Condition: new(uint8(31))}); err != nil {
		t.Fatal(err)
	}
	tx.Commit()
	if got, _ := told(); srv.MatterDataVersion()-v0 != 3 || len(got) != 1 {
		t.Errorf("a Set through a committed Tx: version +%d, told %v; want +3 and told at once", srv.MatterDataVersion()-v0, got)
	}
}

// TestConcurrentSetIsNotHeld: a Set another goroutine makes while a host
// set's Tx is open — a device-side change, a command's, a timer's
// — is not held for the host set: it advances the version and is told at
// once, and the host set's own change is told on its own at the close.
// The interleaving is fixed by the test (no clock, no sleep): the other
// Set runs, and returns, between the host set's store and its close.
func TestConcurrentSetIsNotHeld(t *testing.T) {
	t.Parallel()
	srv := hepaServer(t, specserver.Config{})
	var (
		mu      sync.Mutex
		changes []contract.Change
	)
	defer srv.OnAttributeChange(func(_ context.Context, c contract.Change) {
		mu.Lock()
		changes = append(changes, c)
		mu.Unlock()
	})()
	told := func() []contract.Change {
		mu.Lock()
		defer mu.Unlock()
		out := changes
		changes = nil
		return out
	}
	v0 := srv.MatterDataVersion()
	tx := srv.Begin(context.Background())
	if err := tx.SetAttributes(contract.OriginHostSet, hepa.Patch{Condition: new(uint8(20))}); err != nil {
		t.Fatal(err)
	}
	done := make(chan error)
	go func() { done <- srv.Set(context.Background(), hepa.AttrLastChangedTime, uint32(7)) }()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	got := told()
	if len(got) != 1 || !slices.Equal(got[0].Attributes, []datatype.AttributeID{hepa.AttrLastChangedTime}) {
		t.Errorf("the concurrent Set told %v while the host set was open, want LastChangedTime at once", got)
	}
	if d := srv.MatterDataVersion() - v0; d != 1 {
		t.Errorf("the concurrent Set advanced the version %d times while the host set was open, want 1", d)
	}
	tx.Commit()
	got = told()
	if len(got) != 1 || !slices.Equal(got[0].Attributes, []datatype.AttributeID{hepa.AttrCondition}) {
		t.Errorf("the host set told %v at its close, want Condition alone", got)
	}
	if d := srv.MatterDataVersion() - v0; d != 2 {
		t.Errorf("version +%d after both, want +2", d)
	}
}

// writeIn is the module's seam for a write as a part of a Tx.
func writeIn(tx *specserver.Tx, ctx context.Context, id datatype.AttributeID, v any) ([]datatype.AttributeID, error) { //nolint:revive // the seam's signature
	return changetx.Write.(func(*specserver.Tx, context.Context, datatype.AttributeID, any) ([]datatype.AttributeID, error))(tx, ctx, id, v) //nolint:forcetypeassert // its documented type
}

// TestTxWriteIsToldAtTheCommit: a controller's write through a Tx is
// stored, answered and versioned at once, and told when the Tx commits, from
// the controller; a refused one is told never.
func TestTxWriteIsToldAtTheCommit(t *testing.T) {
	t.Parallel()
	srv, err := specserver.New(hepa.Definition, specserver.Selection{Attributes: []datatype.AttributeID{hepa.AttrLastChangedTime}}, specserver.Config{})
	if err != nil {
		t.Fatal(err)
	}
	var told []contract.Change
	srv.OnAttributeChange(func(_ context.Context, c contract.Change) { told = append(told, c) })
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	v0 := srv.MatterDataVersion()
	tx := srv.Begin(ctx)
	if _, err := writeIn(tx, ctx, hepa.AttrCondition, uint8(20)); err == nil {
		t.Error("a write of a read-only attribute was taken")
	}
	changed, err := writeIn(tx, ctx, hepa.AttrLastChangedTime, uint32(9))
	if err != nil || !slices.Equal(changed, []datatype.AttributeID{hepa.AttrLastChangedTime}) {
		t.Fatalf("Write = %v, %v", changed, err)
	}
	if v, _ := srv.Value(hepa.AttrLastChangedTime); v != uint32(9) || srv.MatterDataVersion() == v0 || len(told) != 0 {
		t.Errorf("before the commit: value %v, version moved %v, told %v", v, srv.MatterDataVersion() != v0, told)
	}
	tx.Commit()
	if len(told) != 1 || told[0].Origin != contract.OriginControllerWrite || !slices.Equal(told[0].Attributes, changed) {
		t.Errorf("the commit told %v, want the one write", told)
	}
}
