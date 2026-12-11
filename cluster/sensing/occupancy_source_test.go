// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package sensing_test

import (
	"context"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/cluster/sensing"
	occdef "thingfabric.dev/go-fabric/cluster/spec/occupancysensing"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

// occupancyReading is a host's occupancy reading; with notify it is a
// [contract.ChangeNotifier] too.
type occupancyReading struct {
	mu        sync.Mutex
	value, ok bool
	cbs       map[int]func()
	next      int
	// onRegister runs inside OnMatterValueChanged, before it returns.
	onRegister func()
}

func (*occupancyReading) MatterMeasurementClass() contract.MeasurementClass {
	return contract.MeasurementOccupancy
}

func (r *occupancyReading) MatterBoolValue() (value, observed bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.value, r.ok
}

func (r *occupancyReading) set(value, observed bool) {
	r.mu.Lock()
	r.value, r.ok = value, observed
	cbs := make([]func(), 0, len(r.cbs))
	for _, cb := range r.cbs {
		cbs = append(cbs, cb)
	}
	r.mu.Unlock()
	for _, cb := range cbs {
		cb()
	}
}

func (r *occupancyReading) live() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.cbs)
}

// notifyingReading is an occupancyReading that notifies.
type notifyingReading struct{ *occupancyReading }

func (r notifyingReading) OnMatterValueChanged(cb func()) func() {
	r.mu.Lock()
	if r.cbs == nil {
		r.cbs = map[int]func(){}
	}
	id := r.next
	r.next++
	r.cbs[id] = cb
	hook := r.onRegister
	r.mu.Unlock()
	if hook != nil {
		hook()
	}
	return func() {
		r.mu.Lock()
		delete(r.cbs, id)
		r.mu.Unlock()
	}
}

// sourceEvents counts the OccupancyChanged events emitted.
type sourceEvents struct {
	mu sync.Mutex
	n  int
}

func (e *sourceEvents) MatterEmitEvent(datatype.EndpointNumber, datatype.ClusterID, datatype.EventID, any, contract.EventPriority) {
	e.mu.Lock()
	e.n++
	e.mu.Unlock()
}

func (e *sourceEvents) count() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.n
}

func sourcedOccupancy(t *testing.T, src contract.BoolMeasurementSource) (*sensing.Occupancy, *sourceEvents) {
	t.Helper()
	o, err := sensing.NewOccupancy(sensing.OccupancyConfig{Features: occdef.FeaturePassiveInfrared | occdef.FeatureOccupancyEvent, Source: src})
	if err != nil {
		t.Fatal(err)
	}
	ev := &sourceEvents{}
	o.SetMatterEventEmitter(ev)
	o.SetEndpoint(2)
	return o, ev
}

func occupancyOf(t *testing.T, o *sensing.Occupancy) any {
	t.Helper()
	v, _ := o.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), occdef.AttrOccupancy)
	return v
}

// TestOccupancyFollowsItsSource: with a Source, Occupancy starts at the
// reading, follows a notifying source from MatterStart to MatterClose —
// one OccupancyChanged per change of the attribute, an unobserved reading
// unoccupied — and the description asks the endpoint to keep the instance
// (review #99).
func TestOccupancyFollowsItsSource(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := notifyingReading{&occupancyReading{value: true, ok: true}}
	o, ev := sourcedOccupancy(t, r)
	if !o.MatterDescribe().KeepInstance {
		t.Error("KeepInstance not set with a Source")
	}
	if v := occupancyOf(t, o); v != uint8(1) {
		t.Fatalf("Occupancy at construction %v, want occupied", v)
	}
	for range 2 { // the bridge starts at every reassembly
		if err := o.MatterStart(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if n := r.live(); n != 1 {
		t.Fatalf("%d subscriptions, want 1", n)
	}
	r.set(true, true)
	r.set(true, false) // lost: unoccupied
	r.set(false, true)
	r.set(true, true)
	if n := ev.count(); n != 2 {
		t.Fatalf("%d OccupancyChanged, want 2", n)
	}
	if err := o.MatterClose(ctx); err != nil {
		t.Fatal(err)
	}
	if n := r.live(); n != 0 {
		t.Fatalf("%d subscriptions after MatterClose, want 0", n)
	}
	r.set(false, true)
	if v := occupancyOf(t, o); v != uint8(1) {
		t.Fatalf("after MatterClose: %v, want occupied still", v)
	}

	plain, err := sensing.NewOccupancy(sensing.OccupancyConfig{Features: occdef.FeaturePassiveInfrared})
	if err != nil {
		t.Fatal(err)
	}
	if plain.MatterDescribe().KeepInstance {
		t.Error("KeepInstance set without a Source")
	}
	if err := plain.MatterStart(ctx); err != nil {
		t.Fatal(err)
	}
}

// TestOccupancySourceWithoutNotifier: a source that does not notify is
// read at construction and at every MatterStart.
func TestOccupancySourceWithoutNotifier(t *testing.T) {
	t.Parallel()
	r := &occupancyReading{}
	o, ev := sourcedOccupancy(t, r)
	r.set(true, true)
	if v := occupancyOf(t, o); v != uint8(0) {
		t.Fatalf("before the start: %v, want unoccupied", v)
	}
	if err := o.MatterStart(context.Background()); err != nil {
		t.Fatal(err)
	}
	if v, n := occupancyOf(t, o), ev.count(); v != uint8(1) || n != 1 {
		t.Fatalf("after the start: %v with %d events, want occupied with 1", v, n)
	}
}

// TestOccupancySourceNotifiesWhileStoring: a notification that arrives
// while the server stores — from its own change listener — is stored by
// the goroutine storing, after its store: the last reading wins.
func TestOccupancySourceNotifiesWhileStoring(t *testing.T) {
	t.Parallel()
	r := notifyingReading{&occupancyReading{ok: true}}
	o, _ := sourcedOccupancy(t, r)
	once := sync.Once{}
	o.OnAttributeChange(func(contract.Change) {
		once.Do(func() { r.set(false, true) }) // the reading moves back while the first store reports
	})
	if err := o.MatterStart(context.Background()); err != nil {
		t.Fatal(err)
	}
	r.set(true, true)
	if v := occupancyOf(t, o); v != uint8(0) {
		t.Fatalf("Occupancy %v, want the last reading, unoccupied", v)
	}
}

// TestOccupancySourceStoppedWhileRegistering: a MatterClose that runs
// while the source registers the server's callback leaves no
// subscription behind.
func TestOccupancySourceStoppedWhileRegistering(t *testing.T) {
	t.Parallel()
	r := notifyingReading{&occupancyReading{ok: true}}
	o, _ := sourcedOccupancy(t, r)
	r.onRegister = func() { _ = o.MatterClose(context.Background()) }
	if err := o.MatterStart(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n := r.live(); n != 0 {
		t.Fatalf("%d subscriptions after a close during the registration, want 0", n)
	}
}

// TestOccupancySourcePanickingStore: a change listener that panics while
// the server stores a reading leaves the next notification to store.
func TestOccupancySourcePanickingStore(t *testing.T) {
	t.Parallel()
	r := notifyingReading{&occupancyReading{ok: true}}
	o, _ := sourcedOccupancy(t, r)
	if err := o.MatterStart(context.Background()); err != nil {
		t.Fatal(err)
	}
	panics := true
	o.OnAttributeChange(func(contract.Change) {
		if panics {
			panics = false
			panic("listener")
		}
	})
	func() {
		defer func() { _ = recover() }()
		r.set(true, true)
	}()
	r.set(false, true)
	if v := occupancyOf(t, o); v != uint8(0) {
		t.Fatalf("Occupancy %v after the panic, want the next reading stored", v)
	}
}
