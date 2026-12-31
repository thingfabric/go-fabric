// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package measurement_test

import (
	"context"
	"reflect"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/cluster/measurement"
	bsdef "thingfabric.dev/go-fabric/cluster/spec/booleanstate"
	"thingfabric.dev/go-fabric/cluster/spec/spectest"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/internal/wrapseam"
)

// stateEvents records the StateChange events emitted.
type stateEvents struct {
	endpoints []datatype.EndpointNumber
	values    []bool
}

func (e *stateEvents) MatterEmitEvent(_ context.Context, endpoint datatype.EndpointNumber, _ datatype.ClusterID, _ datatype.EventID, data any, _ contract.EventPriority) {
	ev, _ := data.(bsdef.StateChangeEvent)
	e.endpoints, e.values = append(e.endpoints, endpoint), append(e.values, ev.StateValue)
}

// TestHeldBooleanStateEmitsStateChange: with ChangeEvent every change of
// StateValue the host sets emits StateChange with the new value on the
// stamped endpoint, as matter.js's BooleanStateServer does; an unchanged
// value emits nothing, and without the feature nothing is emitted.
func TestHeldBooleanStateEmitsStateChange(t *testing.T) {
	t.Parallel()
	srv, err := measurement.NewHeldBooleanState(measurement.HeldBooleanStateConfig{Version: versiontest.Profile(), Features: bsdef.FeatureChangeEvent})
	if err != nil {
		t.Fatal(err)
	}
	spectest.CheckServer(t, srv, bsdef.Definition(versiontest.Profile()), uint32(bsdef.FeatureChangeEvent))
	ev := &stateEvents{}
	srv.SetMatterEventEmitter(ev)
	srv.SetEndpoint(7)
	typed := wrapseam.Wrap[bsdef.Server](srv)
	for _, v := range []bool{true, true, false} {
		if err := typed.Set(context.Background(), bsdef.Patch{StateValue: &v}); err != nil {
			t.Fatal(err)
		}
	}
	if len(ev.values) != 2 || !ev.values[0] || ev.values[1] || ev.endpoints[0] != 7 {
		t.Errorf("events %+v, want true then false on endpoint 7", ev)
	}

	plain, err := measurement.NewHeldBooleanState(measurement.HeldBooleanStateConfig{Version: versiontest.Profile()})
	if err != nil {
		t.Fatal(err)
	}
	quiet := &stateEvents{}
	plain.SetMatterEventEmitter(quiet)
	on := true
	if err := wrapseam.Wrap[bsdef.Server](plain).Set(context.Background(), bsdef.Patch{StateValue: &on}); err != nil {
		t.Fatal(err)
	}
	if len(quiet.values) != 0 {
		t.Errorf("events %+v without ChangeEvent, want none", quiet)
	}
}

// stateStorePaths is every way a host or a controller stores StateValue
// on a HeldBooleanState, keyed by the exported method it goes through:
// "HeldBooleanState.<name>" or "Tx.<name>" for a [specserver.Tx] the
// server's Begin opens; "Server.Set" reaches past the wrapper through its
// embedded field. refused marks the path that cannot store StateValue (a
// controller's write of the read-only attribute).
var stateStorePaths = map[string]struct {
	refused bool
	store   func(srv *measurement.HeldBooleanState, on bool) error
}{
	"HeldBooleanState.Set": {false, func(srv *measurement.HeldBooleanState, on bool) error {
		return srv.Set(context.Background(), bsdef.AttrStateValue, on)
	}},
	"HeldBooleanState.SetAttributes": {false, func(srv *measurement.HeldBooleanState, on bool) error {
		return srv.SetAttributes(context.Background(), bsdef.Patch{StateValue: &on})
	}},
	"HeldBooleanState.SetAttributesFrom": {false, func(srv *measurement.HeldBooleanState, on bool) error {
		return srv.SetAttributesFrom(context.Background(), contract.OriginCommand, bsdef.Patch{StateValue: &on})
	}},
	"HeldBooleanState.SetAttributesKept": {false, func(srv *measurement.HeldBooleanState, on bool) error {
		return srv.SetAttributesKept(context.Background(), contract.OriginHostSet, bsdef.Patch{StateValue: &on}, func() {})
	}},
	"HeldBooleanState.MatterWrite": {true, func(srv *measurement.HeldBooleanState, on bool) error {
		_, err := srv.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), bsdef.AttrStateValue, on)
		return err
	}},
	"Tx.SetAttributes": {false, func(srv *measurement.HeldBooleanState, on bool) error {
		tx := srv.Begin(context.Background())
		defer tx.Commit()
		return tx.SetAttributes(contract.OriginHostSet, bsdef.Patch{StateValue: &on})
	}},
	"Tx.SetAttributesKept": {false, func(srv *measurement.HeldBooleanState, on bool) error {
		tx := srv.Begin(context.Background())
		defer tx.Commit()
		return tx.SetAttributesKept(contract.OriginHostSet, bsdef.Patch{StateValue: &on}, func() {})
	}},
	"Server.Set": {false, func(srv *measurement.HeldBooleanState, on bool) error {
		return srv.Server.Set(context.Background(), bsdef.AttrStateValue, on) //nolint:staticcheck // QF1008: the embedded field is the path under test
	}},
}

// stateNotStoring are the exported methods of *HeldBooleanState and
// *specserver.Tx that store no attribute value themselves: reads, checks,
// registrations, the lifecycle, a change mark without a value, Begin (its
// Tx's methods are classified on their own) and MatterInvoke (a handler
// stores through a Set, which is classified).
var stateNotStoring = []string{
	"HeldBooleanState.Accepts", "HeldBooleanState.Begin", "HeldBooleanState.CheckConformance",
	"HeldBooleanState.CheckRequest", "HeldBooleanState.CheckSet", "HeldBooleanState.CheckValue",
	"HeldBooleanState.Context", "HeldBooleanState.Definition", "HeldBooleanState.EmitEvent",
	"HeldBooleanState.CheckEvent", "HeldBooleanState.Emits", "HeldBooleanState.EnumSupported", "HeldBooleanState.EventPriority",
	"HeldBooleanState.FeatureMap", "HeldBooleanState.Handle", "HeldBooleanState.Handles",
	"HeldBooleanState.HasFeature", "HeldBooleanState.IsTimed", "HeldBooleanState.MarkChanged",
	"HeldBooleanState.MarkQuietChanged", "HeldBooleanState.MatterClose", "HeldBooleanState.MatterDataVersion",
	"HeldBooleanState.MatterDescribe", "HeldBooleanState.MatterInvoke", "HeldBooleanState.MatterRead",
	"HeldBooleanState.MatterStart", "HeldBooleanState.OnAttributeChange", "HeldBooleanState.OnAttributeReport", "HeldBooleanState.SettleChanges",
	"HeldBooleanState.PatchDefaults", "HeldBooleanState.ReadGlobal", "HeldBooleanState.Revision",
	"HeldBooleanState.Serves", "HeldBooleanState.SetBeforeWrite", "HeldBooleanState.SetEndpoint",
	"HeldBooleanState.SetMatterEventEmitter", "HeldBooleanState.UnimplementedMandatoryCommands",
	"HeldBooleanState.ValidateWrite", "HeldBooleanState.Value",
	"Tx.Commit", "Tx.EmitEvent", "Tx.MarkChanged", "Tx.MarkQuietChanged",
}

// TestHeldBooleanStateEveryStorePathEmits: every exported method of
// *HeldBooleanState and of the *specserver.Tx its Begin opens is
// classified — a new one fails here until it is — and every one that
// stores StateValue emits StateChange with the value it stored, once per
// change.
func TestHeldBooleanStateEveryStorePathEmits(t *testing.T) {
	t.Parallel()
	for _, typ := range []reflect.Type{reflect.TypeFor[*measurement.HeldBooleanState](), reflect.TypeFor[*specserver.Tx]()} {
		for i := range typ.NumMethod() {
			name := typ.Elem().Name() + "." + typ.Method(i).Name
			if _, ok := stateStorePaths[name]; !ok && !slices.Contains(stateNotStoring, name) {
				t.Errorf("%s is not classified: does it store StateValue, and with the event?", name)
			}
		}
	}
	for name, path := range stateStorePaths {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			srv, err := measurement.NewHeldBooleanState(measurement.HeldBooleanStateConfig{Version: versiontest.Profile(), Features: bsdef.FeatureChangeEvent})
			if err != nil {
				t.Fatal(err)
			}
			ev := &stateEvents{}
			srv.SetMatterEventEmitter(ev)
			srv.SetEndpoint(7)
			err = path.store(srv, true)
			if path.refused {
				if err == nil || len(ev.values) != 0 {
					t.Fatalf("err %v, events %+v; want a refusal and none", err, ev)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := path.store(srv, true); err != nil {
				t.Fatal(err)
			}
			if len(ev.values) != 1 || !ev.values[0] {
				t.Errorf("events %+v, want one StateChange true (the second, equal store emits none)", ev)
			}
		})
	}
}

// TestHeldBooleanStateOrigin is the origin audit: the host's Set is
// OriginHostSet; StateValue is read-only to a controller.
func TestHeldBooleanStateOrigin(t *testing.T) {
	t.Parallel()
	spectest.CheckOrigins(t, func(tb testing.TB) contract.ClusterServer {
		tb.Helper()

		srv, err := measurement.NewHeldBooleanState(measurement.HeldBooleanStateConfig{Version: versiontest.Profile(), Features: bsdef.FeatureChangeEvent})
		if err != nil {
			tb.Fatal(err)
		}
		return srv
	},
		spectest.OriginCase{Name: "host set", Want: contract.OriginHostSet, Act: func(tb testing.TB, srv contract.ClusterServer) {
			tb.Helper()
			on := true
			if err := wrapseam.Wrap[bsdef.Server](srv).Set(context.Background(), bsdef.Patch{StateValue: &on}); err != nil {
				tb.Fatal(err)
			}
		}},
		spectest.OriginCase{Name: "controller write", Act: func(tb testing.TB, srv contract.ClusterServer) {
			tb.Helper()
			if _, err := srv.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), bsdef.AttrStateValue, true); err == nil {
				tb.Fatal("a write of the read-only StateValue succeeded")
			}
		}},
	)
}

// lockedEvents records StateChange payloads from concurrent sets.
type lockedEvents struct {
	mu     sync.Mutex
	values []bool
}

func (e *lockedEvents) MatterEmitEvent(_ context.Context, _ datatype.EndpointNumber, _ datatype.ClusterID, _ datatype.EventID, data any, _ contract.EventPriority) {
	ev, _ := data.(bsdef.StateChangeEvent)
	e.mu.Lock()
	e.values = append(e.values, ev.StateValue)
	e.mu.Unlock()
}

// TestHeldBooleanStateEventCarriesItsChange: each StateChange carries the
// value of the change it reports, also when two host goroutines set
// StateValue at once — only a change emits, so the payloads alternate;
// two equal payloads in a row are one change reported twice with a value
// read after the next one.
func TestHeldBooleanStateEventCarriesItsChange(t *testing.T) {
	t.Parallel()
	srv, err := measurement.NewHeldBooleanState(measurement.HeldBooleanStateConfig{Version: versiontest.Profile(), Features: bsdef.FeatureChangeEvent})
	if err != nil {
		t.Fatal(err)
	}
	ev := &lockedEvents{}
	srv.SetMatterEventEmitter(ev)
	srv.SetEndpoint(1)
	typed := wrapseam.Wrap[bsdef.Server](srv)
	var wg sync.WaitGroup
	for _, v := range []bool{true, false} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 2000 {
				_ = typed.Set(context.Background(), bsdef.Patch{StateValue: &v})
			}
		}()
	}
	wg.Wait()
	ev.mu.Lock()
	defer ev.mu.Unlock()
	for i := 1; i < len(ev.values); i++ {
		if ev.values[i] == ev.values[i-1] {
			t.Fatalf("events %d and %d both carry %v: a change reported with another change's value", i-1, i, ev.values[i])
		}
	}
}

// TestHeldBooleanStateListenerSetsAgain: a change listener that sets
// StateValue back from inside the store does not deadlock — no lock is
// held across the store — and the events keep the order of the stores:
// the outer change first, then the listener's.
func TestHeldBooleanStateListenerSetsAgain(t *testing.T) {
	t.Parallel()
	srv, err := measurement.NewHeldBooleanState(measurement.HeldBooleanStateConfig{Version: versiontest.Profile(), Features: bsdef.FeatureChangeEvent})
	if err != nil {
		t.Fatal(err)
	}
	ev := &lockedEvents{}
	srv.SetMatterEventEmitter(ev)
	srv.SetEndpoint(1)
	typed := wrapseam.Wrap[bsdef.Server](srv)
	srv.OnAttributeChange(func(_ context.Context, c contract.Change) {
		if v, _ := srv.Value(bsdef.AttrStateValue); v == true {
			off := false
			if err := typed.Set(context.Background(), bsdef.Patch{StateValue: &off}); err != nil {
				t.Error(err)
			}
		}
	})
	// A lock held across the store hangs here until the test binary's
	// timeout, whose goroutine dump shows the listener's Set waiting.
	on := true
	if err := typed.Set(context.Background(), bsdef.Patch{StateValue: &on}); err != nil {
		t.Fatal(err)
	}
	ev.mu.Lock()
	defer ev.mu.Unlock()
	if !slices.Equal(ev.values, []bool{true, false}) {
		t.Fatalf("events %v, want [true false]: the outer change, then the listener's", ev.values)
	}
	if v, _ := srv.Value(bsdef.AttrStateValue); v != false {
		t.Fatalf("StateValue %v, want false", v)
	}
}

// TestHeldBooleanStateSettlesItsEvent: StateChange is told in the place of its
// change — behind it, for a host set of several stores too —, and the wait for the
// server's changes ([contract.ChangeSettler]) covers it: behind a hook of the host
// that blocks on another goroutine it lasts until its ctx ends.
func TestHeldBooleanStateSettlesItsEvent(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		srv, err := measurement.NewHeldBooleanState(measurement.HeldBooleanStateConfig{Version: versiontest.Profile(), Features: bsdef.FeatureChangeEvent})
		if err != nil {
			t.Fatal(err)
		}
		var mu sync.Mutex
		var told []string
		var block chan struct{}
		note := func(what string) {
			mu.Lock()
			defer mu.Unlock()
			told = append(told, what)
		}
		srv.OnAttributeChange(func(context.Context, contract.Change) { note("change") })
		srv.SetMatterEventEmitter(eventFunc(func() {
			if block != nil {
				<-block
			}
			note("event")
		}))
		srv.SetEndpoint(1)
		ctx := context.Background()
		set := srv.Begin(ctx)
		if err := set.SetAttributes(contract.OriginHostSet, bsdef.Patch{StateValue: new(true)}); err != nil {
			t.Fatal(err)
		}
		if len(told) != 0 {
			t.Errorf("told %v before the commit", told)
		}
		set.Commit()
		if want := []string{"change", "event"}; !slices.Equal(told, want) {
			t.Errorf("told %v, want %v", told, want)
		}

		block = make(chan struct{})
		go func() { _ = srv.Set(ctx, bsdef.AttrStateValue, false) }()
		synctest.Wait()
		settle, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		began := time.Now()
		srv.SettleChanges(settle)
		if waited := time.Since(began); waited != 2*time.Second {
			t.Errorf("SettleChanges waited %v with the event untold, want its ctx's 2s", waited)
		}
		close(block)
		srv.SettleChanges(ctx)
		mu.Lock()
		defer mu.Unlock()
		if want := []string{"change", "event", "change", "event"}; !slices.Equal(told, want) {
			t.Errorf("told %v, want %v", told, want)
		}
	})
}

// eventFunc is an event emitter that hears that there is an event.
type eventFunc func()

func (f eventFunc) MatterEmitEvent(context.Context, datatype.EndpointNumber, datatype.ClusterID, datatype.EventID, any, contract.EventPriority) {
	f()
}
