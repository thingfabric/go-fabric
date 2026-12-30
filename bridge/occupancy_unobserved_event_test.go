// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridge

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/endpoint/endpointtest"
	"thingfabric.dev/go-fabric/endpoint/memstore"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// observedOccupancy is a PIR occupancy reading whose source can lose its
// observation, as a host source does while its device is unreachable.
type observedOccupancy struct {
	mu       sync.Mutex
	cbs      []func(context.Context)
	value    bool
	observed bool
	// reverse tells the subscribers in the reverse order of their
	// subscriptions: the server's own subscription before the bridge's.
	reverse bool
}

func (*observedOccupancy) MatterMeasurementClass() contract.MeasurementClass {
	return contract.MeasurementOccupancy
}

func (s *observedOccupancy) MatterBoolValue(context.Context) (value, observed bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.value, s.observed
}

func (s *observedOccupancy) OnMatterValueChanged(cb func(context.Context)) func() {
	s.mu.Lock()
	s.cbs = append(s.cbs, cb)
	s.mu.Unlock()
	return func() {}
}

func (s *observedOccupancy) set(value, observed bool) {
	s.mu.Lock()
	s.value, s.observed = value, observed
	cbs := append([]func(context.Context){}, s.cbs...)
	if s.reverse {
		slices.Reverse(cbs)
	}
	s.mu.Unlock()
	for _, cb := range cbs {
		cb(context.Background())
	}
}

// TestOccupancyChangedEventFollowsTheAttribute: OccupancyChanged follows
// Occupancy, the attribute the materialised server holds, and nothing
// else. A reading equal to Occupancy — the first observed unoccupied included —
// emits nothing; a source that loses its observation reads unoccupied, which
// changes Occupancy from occupied and emits OccupancyChanged like any other
// change. matter.js emits on occupancy$Changed
// (packages/node/src/behaviors/occupancy-sensing/OccupancySensingServer.ts:67-69,
// :88-90 at 2fc8945be).
func TestOccupancyChangedEventFollowsTheAttribute(t *testing.T) {
	t.Parallel()
	for _, reverse := range []bool{false, true} {
		t.Run(fmt.Sprintf("reverse=%v", reverse), func(t *testing.T) {
			t.Parallel()
			followOccupancyAttribute(t, reverse)
		})
	}
}

func followOccupancyAttribute(t *testing.T, reverse bool) {
	t.Helper()
	inBubble(t, func(t *testing.T) {
		src := &observedOccupancy{reverse: reverse}
		asm, err := endpoint.New(memstore.New(), endpointtest.AssemblerConfig(), nil)
		if err != nil {
			t.Fatal(err)
		}
		snap := func(ctx context.Context) (*endpoint.Topology, error) {
			return asm.Assemble(ctx, []endpoint.Snapshot{{Scope: "s", Endpoints: []endpoint.Spec{{
				StableKey: endpoint.StringKey("occ"), DeviceType: 0x0107,
				FriendlyName: "Occupancy", Measurement: src,
			}}}})
		}
		b := newStartedBridgeWithSnapshotter(t, snap)
		b.AttachSubscriptionManager(subscription.NewManager(subscription.Config{Version: versiontest.Profile()}, nil))
		var ep datatype.EndpointNumber
		for _, e := range b.Topology().Bridged() {
			ep = e.ID
		}
		count := func() int { return len(b.EventLog().Query(ep, 0x0406, 0x00, 0)) }
		version := func() datatype.DataVersion { return b.Topology().FindByID(ep).ClusterDataVersion(0x0406) }
		last := 0
		for i, step := range []struct {
			what            string
			value, observed bool
			want            int
		}{
			{"the first observed reading, unoccupied", false, true, 0},
			{"occupied", true, true, 1},
			{"the reading lost", false, false, 2},
			{"unoccupied observed again", false, true, 2},
			{"the reading lost again", true, false, 2},
			{"occupied observed", true, true, 3},
		} {
			before := version()
			src.set(step.value, step.observed)
			if n := count(); n != step.want {
				t.Fatalf("step %d, %s: %d OccupancyChanged events, want %d", i, step.what, n, step.want)
			}
			// One change of the attribute, one DataVersion advance: the
			// source's notification and the server's own change report
			// are settled against each other.
			want := datatype.DataVersion(0)
			if step.want != last {
				want = 1
			}
			if advanced := version() - before; advanced != want {
				t.Fatalf("step %d, %s: DataVersion advanced by %d, want %d", i, step.what, advanced, want)
			}
			last = step.want
		}
	})
}
