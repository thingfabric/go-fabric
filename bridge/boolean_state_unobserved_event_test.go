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

// observedContact is a contact reading whose source can lose its
// observation, as a host source does while its device is unreachable.
type observedContact struct {
	mu       sync.Mutex
	cbs      []func(context.Context)
	value    bool
	observed bool
	// reverse tells the subscribers in the reverse order of their
	// subscriptions: the server's own subscription before the bridge's.
	reverse bool
}

func (*observedContact) MatterMeasurementClass() contract.MeasurementClass {
	return contract.MeasurementContact
}

func (s *observedContact) MatterBoolValue(context.Context) (value, observed bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.value, s.observed
}

func (s *observedContact) OnMatterValueChanged(cb func(context.Context)) func() {
	s.mu.Lock()
	s.cbs = append(s.cbs, cb)
	s.mu.Unlock()
	return func() {}
}

func (s *observedContact) set(value, observed bool) {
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

// TestBooleanStateChangeEventFollowsTheAttribute: StateChange follows
// StateValue, the attribute the materialised server holds, and nothing
// else. A reading equal to StateValue — the first observed false included — emits nothing;
// a source that loses its observation reads false, which changes StateValue from true and
// emits StateChange like any other change. The source's reading is stored into the server,
// whose change emits the event (matter.js BooleanStateServer emits on
// stateValue$Changed, packages/node/src/behaviors/boolean-state/BooleanStateServer.ts:20-28
// at 2fc8945be). The same rule as OccupancyChanged's
// (TestOccupancyChangedEventFollowsTheAttribute).
func TestBooleanStateChangeEventFollowsTheAttribute(t *testing.T) {
	t.Parallel()
	for _, reverse := range []bool{false, true} {
		t.Run(fmt.Sprintf("reverse=%v", reverse), func(t *testing.T) {
			t.Parallel()
			followContactAttribute(t, reverse)
		})
	}
}

func followContactAttribute(t *testing.T, reverse bool) {
	t.Helper()
	inBubble(t, func(t *testing.T) {
		src := &observedContact{reverse: reverse}
		asm, err := endpoint.New(memstore.New(), endpointtest.AssemblerConfig(), nil)
		if err != nil {
			t.Fatal(err)
		}
		snap := func(ctx context.Context) (*endpoint.Topology, error) {
			return asm.Assemble(ctx, []endpoint.Snapshot{{Scope: "s", Endpoints: []endpoint.Spec{{
				StableKey: endpoint.StringKey("contact"), DeviceType: 0x0015,
				FriendlyName: "Contact", Measurement: src,
			}}}})
		}
		b := newStartedBridgeWithSnapshotter(t, snap)
		b.AttachSubscriptionManager(subscription.NewManager(subscription.Config{Version: versiontest.Profile()}, nil))
		var ep datatype.EndpointNumber
		for _, e := range b.Topology().Bridged() {
			ep = e.ID
		}
		count := func() int { return len(b.EventLog().Query(ep, 0x0045, 0x00, 0)) }
		version := func() datatype.DataVersion { return b.Topology().FindByID(ep).ClusterDataVersion(0x0045) }
		last := 0
		for i, step := range []struct {
			what            string
			value, observed bool
			want            int
		}{
			{"the first observed reading, false", false, true, 0},
			{"true", true, true, 1},
			{"the reading lost", false, false, 2},
			{"true observed again", true, true, 3},
			{"the reading lost again", false, false, 4},
			{"false observed", false, true, 4},
		} {
			before := version()
			src.set(step.value, step.observed)
			if n := count(); n != step.want {
				t.Fatalf("step %d, %s: %d StateChange events, want %d", i, step.what, n, step.want)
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
