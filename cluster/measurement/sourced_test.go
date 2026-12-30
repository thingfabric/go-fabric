// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package measurement_test

import (
	"context"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/cluster/measurement"
	bsdef "thingfabric.dev/go-fabric/cluster/spec/booleanstate"
	occdef "thingfabric.dev/go-fabric/cluster/spec/occupancysensing"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// notifyingBool is a boolean reading that notifies its subscribers on
// every set, and counts the subscriptions that are live.
type notifyingBool struct {
	class contract.MeasurementClass

	mu        sync.Mutex
	value, ok bool
	cbs       map[int]func()
	next      int
	// sticky keeps a callback after its unsubscribe: a notification in
	// flight, or a host that unsubscribes asynchronously.
	sticky bool
}

func (s *notifyingBool) MatterMeasurementClass() contract.MeasurementClass { return s.class }

func (s *notifyingBool) MatterBoolValue(_ context.Context) (value, observed bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.value, s.ok
}

func (s *notifyingBool) OnMatterValueChanged(notify func(context.Context)) func() {
	cb := func() { notify(context.Background()) }
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cbs == nil {
		s.cbs = map[int]func(){}
	}
	id := s.next
	s.next++
	s.cbs[id] = cb
	return func() {
		s.mu.Lock()
		if !s.sticky {
			delete(s.cbs, id)
		}
		s.mu.Unlock()
	}
}

func (s *notifyingBool) live() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.cbs)
}

func (s *notifyingBool) set(value, observed bool) {
	s.mu.Lock()
	s.value, s.ok = value, observed
	cbs := make([]func(), 0, len(s.cbs))
	for _, cb := range s.cbs {
		cbs = append(cbs, cb)
	}
	s.mu.Unlock()
	for _, cb := range cbs {
		cb()
	}
}

// eventLog records the payloads of the events emitted.
type eventLog struct {
	mu     sync.Mutex
	events []any
}

func (l *eventLog) MatterEmitEvent(_ context.Context, _ datatype.EndpointNumber, _ datatype.ClusterID, _ datatype.EventID, data any, _ contract.EventPriority) {
	l.mu.Lock()
	l.events = append(l.events, data)
	l.mu.Unlock()
}

func (l *eventLog) count() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.events)
}

// sourcedServer is the part of a sourced server the test drives.
type sourcedServer interface {
	contract.ClusterServer
	contract.Lifecycle
	contract.EventReceiver
	SetEndpoint(datatype.EndpointNumber)
}

// TestSourcedServersEmitOncePerChange, on the servers the boolean measurement
// classes materialise: one server per cluster holds the attribute, the source's
// readings are stored into it while it is started, and its event follows the
// attribute — once per change, none for a reading equal to the attribute
// (matter.js emits StateChange and OccupancyChanged on the $Changed of the
// attribute,
// packages/node/src/behaviors/boolean-state/BooleanStateServer.ts:20-28,
// packages/node/src/behaviors/occupancy-sensing/OccupancySensingServer.ts:68-69
// and :88-90 at 2fc8945be). A reading the source does not observe is
// false (unoccupied). After MatterClose the server follows the source no
// longer, and a second MatterStart subscribes once.
func TestSourcedServersEmitOncePerChange(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		class contract.MeasurementClass
		build func(contract.BoolMeasurementSource) (sourcedServer, error)
		attr  datatype.AttributeID
		on    any
		off   any
	}{
		{"BooleanState", contract.MeasurementContact, func(b contract.BoolMeasurementSource) (sourcedServer, error) {
			return measurement.SourcedBooleanState(versiontest.Profile(), b)
		}, bsdef.AttrStateValue, true, false},
		{"OccupancySensing", contract.MeasurementOccupancy, func(b contract.BoolMeasurementSource) (sourcedServer, error) {
			return measurement.SourcedOccupancy(versiontest.Profile(), b)
		}, occdef.AttrOccupancy, uint8(occdef.OccupancyOccupied), uint8(0)},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
			src := &notifyingBool{class: c.class, value: true, ok: true}
			srv, err := c.build(src)
			if err != nil {
				t.Fatal(err)
			}
			if !srv.MatterDescribe().KeepInstance {
				t.Error("the description does not ask the endpoint to keep the instance")
			}
			if v, _ := srv.MatterRead(ctx, c.attr); v != c.on {
				t.Fatalf("before the start: %v, want the reading at construction, %v", v, c.on)
			}
			log := &eventLog{}
			srv.SetMatterEventEmitter(log)
			srv.SetEndpoint(3)
			if err := srv.MatterStart(ctx); err != nil {
				t.Fatal(err)
			}
			if err := srv.MatterStart(ctx); err != nil { // the bridge starts at every reassembly
				t.Fatal(err)
			}
			if n := src.live(); n != 1 {
				t.Fatalf("%d subscriptions after two starts, want 1", n)
			}
			for i, step := range []struct {
				what            string
				value, observed bool
				want            any
				events          int
			}{
				{"the same reading", true, true, c.on, 0},
				{"off", false, true, c.off, 1},
				{"on", true, true, c.on, 2},
				{"the reading lost", true, false, c.off, 3},
				{"off observed", false, true, c.off, 3},
			} {
				src.set(step.value, step.observed)
				if v, _ := srv.MatterRead(ctx, c.attr); v != step.want {
					t.Fatalf("step %d, %s: %v, want %v", i, step.what, v, step.want)
				}
				if n := log.count(); n != step.events {
					t.Fatalf("step %d, %s: %d events, want %d", i, step.what, n, step.events)
				}
			}
			if err := srv.MatterClose(ctx); err != nil {
				t.Fatal(err)
			}
			if n := src.live(); n != 0 {
				t.Fatalf("%d subscriptions after MatterClose, want 0", n)
			}
			src.set(true, true)
			if v, _ := srv.MatterRead(ctx, c.attr); v != c.off {
				t.Fatalf("after MatterClose: %v, want the attribute unchanged, %v", v, c.off)
			}
		})
	}
}

// TestSourcedBooleanStateStoresNothingAfterClose: a notification that
// arrives after MatterClose — the reading true, the attribute false —
// stores nothing and emits nothing.
func TestSourcedBooleanStateStoresNothingAfterClose(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	src := &notifyingBool{class: contract.MeasurementContact, ok: true, sticky: true}
	srv, err := measurement.SourcedBooleanState(versiontest.Profile(), src)
	if err != nil {
		t.Fatal(err)
	}
	log := &eventLog{}
	srv.SetMatterEventEmitter(log)
	srv.SetEndpoint(3)
	if err := srv.MatterStart(ctx); err != nil {
		t.Fatal(err)
	}
	if err := srv.MatterClose(ctx); err != nil {
		t.Fatal(err)
	}
	src.set(true, true)
	if v, _ := srv.MatterRead(ctx, bsdef.AttrStateValue); v != false || log.count() != 0 {
		t.Fatalf("after MatterClose: StateValue %v with %d events, want false with none", v, log.count())
	}
	// A new start follows again, through a subscription of its own.
	if err := srv.MatterStart(ctx); err != nil {
		t.Fatal(err)
	}
	if v, _ := srv.MatterRead(ctx, bsdef.AttrStateValue); v != true || log.count() != 1 {
		t.Fatalf("after the new start: StateValue %v with %d events, want true with 1", v, log.count())
	}
	src.set(false, true) // the old subscription and the new one both fire
	if v, _ := srv.MatterRead(ctx, bsdef.AttrStateValue); v != false || log.count() != 2 {
		t.Fatalf("after a change: StateValue %v with %d events, want false with 2", v, log.count())
	}
}
