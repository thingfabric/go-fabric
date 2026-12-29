// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package endpoint

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	switchdef "thingfabric.dev/go-fabric/cluster/spec/switchcluster"
	switchserver "thingfabric.dev/go-fabric/cluster/switch"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// eventLog records the ids of the events a server emits.
type eventLog struct {
	mu  sync.Mutex
	ids []datatype.EventID
}

func (l *eventLog) MatterEmitEvent(_ context.Context, _ datatype.EndpointNumber, _ datatype.ClusterID, event datatype.EventID, _ any, _ contract.EventPriority) {
	l.mu.Lock()
	l.ids = append(l.ids, event)
	l.mu.Unlock()
}

// TestMaterialisedSwitchRunsOnTheAssemblersClock: the Switch server a
// momentary press source materialises takes its long-press timer from the
// assembler's clock, a kept server included, so a test's fake clock drives
// it.
func TestMaterialisedSwitchRunsOnTheAssemblersClock(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Unix(1_700_000_000, 0))
	a, err := New(newInternalFakeStore(), Config{Version: versiontest.Profile(), VendorID: 0xFFF1, ProductID: 0x8001, Clock: fake}, nil)
	if err != nil {
		t.Fatal(err)
	}
	topology, err := a.Assemble(t.Context(), []Snapshot{{Scope: "host", Endpoints: []Spec{{
		StableKey: StringKey("host:button"), DeviceType: contract.MeasurementClassDeviceType(contract.MeasurementMomentarySwitch),
		FriendlyName: "Button", Measurement: fakeMomentarySwitchSource{supportsLong: true},
	}}}})
	if err != nil {
		t.Fatal(err)
	}
	var srv *switchserver.Server
	for _, s := range ClusterServers(topology.Bridged()[0]) {
		if got, ok := s.(*switchserver.Server); ok {
			srv = got
		}
	}
	if srv == nil {
		t.Fatal("no Switch server on the endpoint")
	}
	log := &eventLog{}
	srv.SetMatterEventEmitter(log)
	if err := srv.SetCurrentPosition(t.Context(), 1); err != nil {
		t.Fatal(err)
	}
	fake.Advance(switchserver.DefaultLongPressDelay)
	log.mu.Lock()
	defer log.mu.Unlock()
	if !slices.Contains(log.ids, switchdef.EventLongPress) {
		t.Fatalf("no LongPress once the assembler's clock advanced by the delay: events %v", log.ids)
	}
}
