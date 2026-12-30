// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package energy

import (
	"context"
	"errors"
	"sync"
	"testing"
	"testing/synctest"

	egc "thingfabric.dev/go-fabric/cluster/spec/electricalgridconditions"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// sinkFunc is an [eventSink] of a function.
type sinkFunc func(ctx context.Context, eventID datatype.EventID, data any) error

func (f sinkFunc) EmitEvent(ctx context.Context, eventID datatype.EventID, data any) error {
	return f(ctx, eventID, data)
}

func gridServer(t *testing.T) *specserver.Server {
	t.Helper()
	s, err := NewElectricalGridConditions(GridConditionsConfig{Version: versiontest.Profile()})
	if err != nil {
		t.Fatal(err)
	}
	return s.srv
}

// TestEventQueueReturnsEmitErrors: an emitter's error other than
// ErrNotMounted is the emitting call's error again, as EmitEvent's was
// before the queue; ErrNotMounted drops the event.
func TestEventQueueReturnsEmitErrors(t *testing.T) {
	t.Parallel()
	srv := gridServer(t)
	boom := errors.New("boom")
	for name, tc := range map[string]struct {
		emitted error
		want    error
	}{
		"failed":      {boom, boom},
		"not mounted": {specserver.ErrNotMounted, nil},
		"emitted":     {nil, nil},
	} {
		var q eventQueue
		if err := q.raise(context.Background(), srv, egc.EventCurrentConditionsChanged, nil); err != nil {
			t.Fatal(err)
		}
		err := q.emit(context.Background(), sinkFunc(func(context.Context, datatype.EventID, any) error { return tc.emitted }))
		if (tc.want == nil) != (err == nil) || (tc.want != nil && !errors.Is(err, tc.want)) {
			t.Errorf("%s: emit returned %v, want %v", name, err, tc.want)
		}
	}
}

// TestEventQueueRequestWaitsForItsEvent: a controller's request that finds
// another goroutine emitting returns only once its own event is emitted,
// so its response cannot precede it; a host call returns at once, leaving
// its event to the emitting goroutine — it may be that emit's hook.
func TestEventQueueRequestWaitsForItsEvent(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		srv := gridServer(t)
		var q eventQueue
		release := make(chan struct{})
		var mu sync.Mutex
		var emitted []any
		sink := sinkFunc(func(_ context.Context, _ datatype.EventID, data any) error {
			if data == "first" {
				<-release
			}
			mu.Lock()
			emitted = append(emitted, data)
			mu.Unlock()
			return nil
		})
		raise := func(data string) {
			if err := q.raise(context.Background(), srv, egc.EventCurrentConditionsChanged, data); err != nil {
				t.Fatal(err)
			}
		}
		raise("first")
		go func() { _ = q.emit(context.Background(), sink) }()
		synctest.Wait() // the emitter holds "first"

		raise("host")
		if err := q.emit(context.Background(), sink); err != nil { // a host call: returns at once
			t.Fatal(err)
		}
		raise("request")
		request := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, NodeID: 2})
		returned := make(chan struct{})
		go func() { _ = q.emit(request, sink); close(returned) }()
		synctest.Wait()
		select {
		case <-returned:
			t.Fatal("the request returned before its event was emitted")
		default:
		}
		close(release)
		<-returned
		mu.Lock()
		defer mu.Unlock()
		if len(emitted) != 3 || emitted[0] != "first" || emitted[1] != "host" || emitted[2] != "request" {
			t.Fatalf("emitted %v, want first, host, request in the order raised", emitted)
		}
	})
}

// TestHostSetEmitsAfterItsCommit: a host set's event is emitted after the
// set's Tx committed — its change told first — also when the setter is a
// part of SetAttributes' set.
func TestHostSetEmitsAfterItsCommit(t *testing.T) {
	t.Parallel()
	s, err := NewElectricalGridConditions(GridConditionsConfig{Version: versiontest.Profile()})
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var order []string
	note := func(what string) { mu.Lock(); order = append(order, what); mu.Unlock() }
	s.OnAttributeChange(func(context.Context, contract.Change) { note("change") })
	s.SetMatterEventEmitter(eventNoter(note))
	s.SetEndpoint(2)
	cond := egc.ElectricalGridConditionsStruct{PeriodStart: 100, GridCarbonLevel: egc.ThreeLevelMedium, LocalCarbonLevel: egc.ThreeLevelLow}
	cond.PeriodEnd.Null = true
	for _, tc := range []struct { // in order: each changes the value
		name string
		set  func() error
	}{
		{"setter", func() error { return s.SetCurrentConditions(context.Background(), &cond) }},
		{"SetAttributes", func() error { return s.SetAttributes(context.Background(), attrs{egc.AttrCurrentConditions: nil}) }},
	} {
		name, set := tc.name, tc.set
		mu.Lock()
		order = nil
		mu.Unlock()
		if err := set(); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		mu.Lock()
		if len(order) != 2 || order[0] != "change" || order[1] != "event" {
			t.Errorf("%s: told %v, want the change, then the event", name, order)
		}
		mu.Unlock()
	}
}

// eventNoter is a [contract.EventEmitter] that notes every event.
type eventNoter func(string)

func (n eventNoter) MatterEmitEvent(context.Context, datatype.EndpointNumber, datatype.ClusterID, datatype.EventID, any, contract.EventPriority) {
	n("event")
}
