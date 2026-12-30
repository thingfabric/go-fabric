// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/endpoint/endpointtest"
	"thingfabric.dev/go-fabric/endpoint/memstore"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// liveContact is a contact reading that counts its live subscriptions.
type liveContact struct {
	mu    sync.Mutex
	value bool
	cbs   map[int]func(context.Context)
	next  int
}

func (*liveContact) MatterMeasurementClass() contract.MeasurementClass {
	return contract.MeasurementContact
}

func (s *liveContact) MatterBoolValue(context.Context) (value, observed bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.value, true
}

func (s *liveContact) OnMatterValueChanged(cb func(context.Context)) func() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cbs == nil {
		s.cbs = map[int]func(context.Context){}
	}
	id := s.next
	s.next++
	s.cbs[id] = cb
	return func() {
		s.mu.Lock()
		delete(s.cbs, id)
		s.mu.Unlock()
	}
}

func (s *liveContact) live() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.cbs)
}

func (s *liveContact) set(v bool) {
	s.mu.Lock()
	s.value = v
	cbs := make([]func(context.Context), 0, len(s.cbs))
	for _, cb := range s.cbs {
		cbs = append(cbs, cb)
	}
	s.mu.Unlock()
	for _, cb := range cbs {
		cb(context.Background())
	}
}

// TestKeptServerOfAReplacedSourceIsClosed: a host that puts a new source
// behind the same key gets a new kept BooleanState server
// (contract.ClusterDescription.KeepInstance: "a new source … gets a new
// instance"). The replaced one is closed — it follows its source no
// longer and emits nothing — and the new one is started: it follows the
// new source, and its change emits StateChange. The superseded topology,
// which the reassembly still reads, does not take the kept slot back.
func TestKeptServerOfAReplacedSourceIsClosed(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		a, b := &liveContact{}, &liveContact{}
		var current atomic.Pointer[liveContact]
		current.Store(a)
		asm, err := endpoint.New(memstore.New(), endpointtest.AssemblerConfig(), nil)
		if err != nil {
			t.Fatal(err)
		}
		snap := func(ctx context.Context) (*endpoint.Topology, error) {
			return asm.Assemble(ctx, []endpoint.Snapshot{{Scope: "s", Endpoints: []endpoint.Spec{{
				StableKey: endpoint.StringKey("contact"), DeviceType: 0x0015,
				FriendlyName: "Contact", Measurement: current.Load(),
			}}}})
		}
		br := newStartedBridgeWithSnapshotter(t, snap)
		br.AttachSubscriptionManager(subscription.NewManager(subscription.Config{Version: versiontest.Profile()}, nil))
		var ep datatype.EndpointNumber
		for _, e := range br.Topology().Bridged() {
			ep = e.ID
		}
		events := func() int { return len(br.EventLog().Query(ep, 0x0045, 0x00, 0)) }
		stateValue := func() any {
			for _, srv := range endpoint.ClusterServers(br.Topology().FindByID(ep)) {
				if srv.MatterDescribe().ID == 0x0045 {
					v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0)
					return v
				}
			}
			return nil
		}
		// The bridge's notifier and the server's own subscription.
		if n := a.live(); n != 2 {
			t.Fatalf("source A: %d subscriptions before the replacement, want 2", n)
		}

		current.Store(b)
		if err := br.Reassemble(context.Background()); err != nil {
			t.Fatal(err)
		}
		if n := a.live(); n != 0 {
			t.Fatalf("source A: %d subscriptions after the replacement, want 0 (the replaced server closed)", n)
		}
		if n := b.live(); n != 2 {
			t.Fatalf("source B: %d subscriptions after the replacement, want 2", n)
		}
		a.set(true)
		if n, v := events(), stateValue(); n != 0 || v != false {
			t.Fatalf("a reading of the replaced source: %d events, StateValue %v, want none and false", n, v)
		}
		b.set(true)
		if n, v := events(), stateValue(); n != 1 || v != true {
			t.Fatalf("a reading of the new source: %d events, StateValue %v, want 1 and true", n, v)
		}
		// Another reassembly with the same source keeps the instance.
		if err := br.Reassemble(context.Background()); err != nil {
			t.Fatal(err)
		}
		if n := b.live(); n != 2 {
			t.Fatalf("source B: %d subscriptions after a reassembly, want 2", n)
		}
		b.set(false)
		if n, v := events(), stateValue(); n != 2 || v != false {
			t.Fatalf("after a reassembly: %d events, StateValue %v, want 2 and false", n, v)
		}
	})
}

// TestSourcedServerSubscriptionUnderReassembleAndStop: the subscription a
// materialised BooleanState server holds on its source survives
// reassemblies that run while the source notifies — one server's, one
// bridge's — and Stop ends both. Run under -race.
func TestSourcedServerSubscriptionUnderReassembleAndStop(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		src := &liveContact{}
		asm, err := endpoint.New(memstore.New(), endpointtest.AssemblerConfig(), nil)
		if err != nil {
			t.Fatal(err)
		}
		br := newStartedBridgeWithSnapshotter(t, func(ctx context.Context) (*endpoint.Topology, error) {
			return asm.Assemble(ctx, []endpoint.Snapshot{{Scope: "s", Endpoints: []endpoint.Spec{{
				StableKey: endpoint.StringKey("contact"), DeviceType: 0x0015,
				FriendlyName: "Contact", Measurement: src,
			}}}})
		})
		br.AttachSubscriptionManager(subscription.NewManager(subscription.Config{Version: versiontest.Profile()}, nil))
		var wg sync.WaitGroup
		for i := range 4 {
			wg.Go(func() {
				for j := range 5 {
					if i%2 == 0 {
						if err := br.Reassemble(context.Background()); err != nil {
							t.Errorf("Reassemble: %v", err)
						}
						continue
					}
					src.set(j%2 == 0)
				}
			})
		}
		wg.Wait()
		if n := src.live(); n != 2 {
			t.Fatalf("%d subscriptions after the reassemblies, want 2 (the bridge's and the server's)", n)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := br.Stop(ctx); err != nil {
			t.Fatalf("Stop: %v", err)
		}
		if n := src.live(); n != 0 {
			t.Fatalf("%d subscriptions after Stop, want 0", n)
		}
	})
}
