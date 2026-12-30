// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package endpoint

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// keptStub is a server that asks to be kept, as the materialised
// SoilMeasurement and the sourced BooleanState and OccupancySensing do.
type keptStub struct {
	contract.ServerBase
	id datatype.ClusterID
}

func (*keptStub) MatterRead(context.Context, datatype.AttributeID) (any, bool) { return nil, false }

func (s *keptStub) MatterDescribe() contract.ClusterDescription {
	return contract.ClusterDescription{ID: s.id, KeepInstance: true}
}

// TestKeepStatefulTheNewestAssemblyDecides: two endpoints of one key share
// their state during a reassembly — the superseded one still serves reads.
// The newer one's source decides the kept instance; the older one is
// handed the instance it built, unkept, and never takes the slot back, so
// no materialisation alternates the kept server. The replaced instance is
// retired once and taken by the bridge to be closed (SoilMeasurement's
// last reading is kept the same way).
func TestKeepStatefulTheNewestAssemblyDecides(t *testing.T) {
	t.Parallel()
	state := newEndpointState(nil)
	old := &Endpoint{Version: versiontest.Profile(), ID: 2, gen: 1, state: state}
	srcA, srcB := &struct{ n int }{1}, &struct{ n int }{2}
	build := func() []contract.ClusterServer { return []contract.ClusterServer{&keptStub{id: 0x0430}} }

	keptA := old.keepStateful(keptMeasurement, srcA, build())[0]
	if again := old.keepStateful(keptMeasurement, srcA, build())[0]; again != keptA {
		t.Fatal("the same source got a new instance")
	}
	if r := old.TakeRetiredServers(); len(r) != 0 {
		t.Fatalf("retired %v before any replacement", r)
	}

	newer := &Endpoint{Version: versiontest.Profile(), ID: 2, gen: 2, state: state}
	keptB := newer.keepStateful(keptMeasurement, srcB, build())[0]
	if keptB == keptA {
		t.Fatal("a new source kept the old instance")
	}
	for range 3 { // the superseded topology reads on, interleaved
		if got := old.keepStateful(keptMeasurement, srcA, build())[0]; got == keptA || got == keptB {
			t.Fatalf("the superseded endpoint got a kept instance (%p)", got)
		}
		if got := newer.keepStateful(keptMeasurement, srcB, build())[0]; got != keptB {
			t.Fatal("the newer endpoint lost its kept instance to the superseded one")
		}
	}
	if r := newer.TakeRetiredServers(); len(r) != 1 || r[0] != keptA {
		t.Fatalf("retired %v, want the replaced instance once", r)
	}
	if r := old.TakeRetiredServers(); len(r) != 0 {
		t.Fatalf("retired %v twice", r)
	}

	// A materialiser that no longer builds the cluster retires it.
	newer.keepStateful(keptMeasurement, srcB, nil)
	if r := newer.TakeRetiredServers(); len(r) != 1 || r[0] != keptB {
		t.Fatalf("retired %v, want the dropped instance", r)
	}
	var none *Endpoint
	if r := none.TakeRetiredServers(); r != nil {
		t.Fatalf("a nil endpoint retired %v", r)
	}
}
