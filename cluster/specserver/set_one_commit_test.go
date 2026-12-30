// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package specserver_test

import (
	"context"
	"errors"
	"reflect"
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
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestSetAttributesIsOneCommit: the generic server stores a host set in
// one store and tells it once.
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
// — is not held for the host set: it returns, is read and has advanced the
// version. It is a change of its own, told behind the one the host set stored
// before it, at the close.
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
	if got := told(); len(got) != 0 {
		t.Errorf("told %v while the host set was open, want nothing before its store", got)
	}
	if v, _ := srv.MatterRead(t.Context(), hepa.AttrLastChangedTime); v != uint32(7) {
		t.Errorf("LastChangedTime reads %v while the host set is open, want the concurrent Set's 7", v)
	}
	if d := srv.MatterDataVersion() - v0; d != 1 {
		t.Errorf("the concurrent Set advanced the version %d times while the host set was open, want 1", d)
	}
	tx.Commit()
	got := told()
	if len(got) != 2 || !slices.Equal(got[0].Attributes, []datatype.AttributeID{hepa.AttrCondition}) ||
		!slices.Equal(got[1].Attributes, []datatype.AttributeID{hepa.AttrLastChangedTime}) {
		t.Errorf("told %v at the close, want Condition, then LastChangedTime", got)
	}
	if d := srv.MatterDataVersion() - v0; d != 2 {
		t.Errorf("version +%d after both, want +2", d)
	}
}

// heldLock is a lock that knows whether it is held.
type heldLock struct {
	sync.Mutex
	held bool
}

func (l *heldLock) Lock()   { l.Mutex.Lock(); l.held = true }
func (l *heldLock) Unlock() { l.held = false; l.Mutex.Unlock() }

// TestStoresHandTheirTellingOver holds the module's seams [changetx.Set] and
// [changetx.Write]: the change is stored and versioned when its telling is
// handed over, in the hold of the caller's lock; nothing is told until the
// telling runs. A Set made while a write's veto runs is handed over with the
// write, before it, and alone when the veto refuses.
func TestStoresHandTheirTellingOver(t *testing.T) {
	t.Parallel()
	set := changetx.Set.(func(*specserver.Server, context.Context, contract.Origin, map[datatype.AttributeID]any, func(func())) error)               //nolint:forcetypeassert // its documented type
	write := changetx.Write.(func(*specserver.Server, context.Context, datatype.AttributeID, any, changetx.Telling) ([]datatype.AttributeID, error)) //nolint:forcetypeassert // its documented type
	srv, err := specserver.New(hepa.Definition(versiontest.Profile()), specserver.Selection{Features: uint32(hepa.FeatureCondition), Attributes: []datatype.AttributeID{hepa.AttrLastChangedTime}}, specserver.Config{})
	if err != nil {
		t.Fatal(err)
	}
	var told []contract.Change
	srv.OnAttributeChange(func(_ context.Context, c contract.Change) { told = append(told, c) })
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	lock, version := &heldLock{}, srv.MatterDataVersion()
	var later []func()
	add := func(tell func()) {
		if !lock.held || srv.MatterDataVersion() != version+1 {
			t.Errorf("handed over with the lock held %v, version +%d; want both done", lock.held, srv.MatterDataVersion()-version)
		}
		later = append(later, tell)
	}
	expect := func(what string, want ...contract.Change) {
		t.Helper()
		if len(told) != 0 {
			t.Errorf("%s: told %+v before the telling ran", what, told)
		}
		for _, tell := range later {
			tell()
		}
		if !reflect.DeepEqual(told, want) {
			t.Errorf("%s: told %+v, want %+v", what, told, want)
		}
		later, told, version = nil, nil, srv.MatterDataVersion()
	}
	condition := func(v uint8) {
		lock.Lock()
		defer lock.Unlock()
		if err := set(srv, ctx, contract.OriginHostSet, map[datatype.AttributeID]any{hepa.AttrCondition: v}, add); err != nil {
			t.Error(err)
		}
	}
	host := func(old any, now uint8) contract.Change {
		return contract.Change{Attributes: []datatype.AttributeID{hepa.AttrCondition}, Origin: contract.OriginHostSet, Values: []contract.AttributeValue{{ID: hepa.AttrCondition, New: now, Old: old, HasOld: old != nil}}}
	}
	controller := func(old any, now uint32) contract.Change {
		return contract.Change{Attributes: []datatype.AttributeID{hepa.AttrLastChangedTime}, Origin: contract.OriginControllerWrite, Values: []contract.AttributeValue{{ID: hepa.AttrLastChangedTime, New: now, Old: old, HasOld: true}}}
	}
	to := changetx.Telling{Lock: lock, Add: add}

	condition(20)
	expect("a Set", host(nil, 20))
	condition(20)
	expect("the same Set")
	if changed, err := write(srv, ctx, hepa.AttrLastChangedTime, uint32(9), to); err != nil || len(changed) != 1 {
		t.Errorf("a write: %v, %v", changed, err)
	}
	expect("a write", controller(nil, 9))

	srv.SetBeforeWrite(func(context.Context, datatype.AttributeID, any) error { condition(21); return nil })
	if changed, err := write(srv, ctx, hepa.AttrLastChangedTime, uint32(10), to); err != nil || len(changed) != 2 {
		t.Errorf("a write with a Set in its veto: %v, %v", changed, err)
	}
	expect("a write with a Set in its veto", host(uint8(20), 21), controller(uint32(9), 10))

	refused := errors.New("no")
	srv.SetBeforeWrite(func(context.Context, datatype.AttributeID, any) error { condition(22); return refused })
	if _, err := write(srv, ctx, hepa.AttrLastChangedTime, uint32(11), to); !errors.Is(err, refused) {
		t.Errorf("a refused write: %v", err)
	}
	expect("a refused write with a Set in its veto", host(uint8(21), 22))

	srv.SetBeforeWrite(func(context.Context, datatype.AttributeID, any) error { condition(23); panic("veto") })
	func() {
		defer func() { _ = recover() }()
		_, _ = write(srv, ctx, hepa.AttrLastChangedTime, uint32(12), to)
	}()
	expect("a panicking veto's Set", host(uint8(22), 23))
}
