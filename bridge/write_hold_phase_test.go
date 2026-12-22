// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/im/subscription"
)

// TestHeldChangeAdvancesOncePerAttributeData (review II, F-db021da0-56,
// owner decision 146): a host's change held while a write message is
// applied advances its cluster once for the attribute data it arrived
// in — not at all when that attribute data changed the cluster itself, as
// the dispatcher advanced it then, and once more when only another
// attribute data of the message did. matter.js commits each attribute
// data on its own (packages/protocol/src/action/server/AttributeWriteResponse.ts:433-445,
// :454-461 at effbe2151) and a commit advances the version once if it
// changed anything (packages/node/src/behavior/state/managed/Datasource.ts:1662-1673,
// :1692-1697).
func TestHeldChangeAdvancesOncePerAttributeData(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b := newStartedBridge(t)
		ep := b.Topology().FindByID(0)
		if ep == nil {
			t.Fatal("no root endpoint")
		}
		const cluster = uint32(0x0028) // BasicInformation, served on the root
		written := attributeOf(0, datatype.ClusterID(cluster), 0x0005)
		other := attributeOf(0, datatype.ClusterID(cluster), 0x0010)
		ok := []im.WriteResult{{Path: written, Status: contract.StatusSuccess, Commit: &im.WriteCommit{Changed: []datatype.AttributeID{written.Attribute}}}}
		mgr := subscription.NewManager(subscription.Config{}, nil)

		for _, tc := range []struct {
			name    string
			inWrite bool // the change arrives in the attribute data that wrote the cluster
			want    uint32
		}{
			{"in the attribute data that changed the cluster", true, 0},
			{"in another attribute data of the message", false, 1},
		} {
			scope := writeScope{endpoints: []datatype.EndpointNumber{0}}
			b.wiring.holdTable().begin(scope)
			first := b.wiring.holdTable().beginAttributeData(written)
			if tc.inWrite {
				b.wiring.holdTable().holdPaths(ep, mgr, []im.ConcreteAttributePath{other})
			}
			b.wiring.holdTable().noteAttributeData(first, ok)
			b.wiring.holdTable().beginAttributeData(written)
			if !tc.inWrite {
				b.wiring.holdTable().holdPaths(ep, mgr, []im.ConcreteAttributePath{other})
			}
			before := ep.ClusterDataVersion(datatype.ClusterID(cluster))
			b.settleWrite(context.Background(), scope, recordOf(ok))
			if got := ep.ClusterDataVersion(datatype.ClusterID(cluster)) - before; got != datatype.DataVersion(tc.want) {
				t.Errorf("%s: the held change advanced the cluster %d times, want %d", tc.name, got, tc.want)
			}
		}
	})
}

// TestHoldOutsideAnAttributeDataFollowsTheRecord (review II, Fable's read
// of sub round 2, F56-1): a change held while no attribute data is open —
// a group write, which numbers none — is settled against the write's whole
// record, also after an earlier write numbered its attribute data: the
// record changed the cluster, so the change advances nothing more.
func TestHoldOutsideAnAttributeDataFollowsTheRecord(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b := newStartedBridge(t)
		ep := b.Topology().FindByID(0)
		if ep == nil {
			t.Fatal("no root endpoint")
		}
		const cluster = uint32(0x0028)
		written := attributeOf(0, datatype.ClusterID(cluster), 0x0005)
		other := attributeOf(0, datatype.ClusterID(cluster), 0x0010)
		ok := []im.WriteResult{{Path: written, Status: contract.StatusSuccess, Commit: &im.WriteCommit{Changed: []datatype.AttributeID{written.Attribute}}}}
		mgr := subscription.NewManager(subscription.Config{}, nil)
		scope := writeScope{endpoints: []datatype.EndpointNumber{0}}

		// A unicast write numbers its attribute data.
		b.wiring.holdTable().begin(scope)
		n := b.wiring.holdTable().beginAttributeData(written)
		b.wiring.holdTable().noteAttributeData(n, ok)
		b.settleWrite(context.Background(), scope, recordOf(ok))

		// A group write numbers none.
		b.wiring.holdTable().begin(scope)
		b.wiring.holdTable().holdPaths(ep, mgr, []im.ConcreteAttributePath{other})
		before := ep.ClusterDataVersion(datatype.ClusterID(cluster))
		b.settleWrite(context.Background(), scope, recordOf(ok))
		if got := ep.ClusterDataVersion(datatype.ClusterID(cluster)) - before; got != 0 {
			t.Errorf("a change held outside any attribute data advanced the cluster %d times, want 0 (the record changed it)", got)
		}
	})
}

// TestPhasedClustersEndWithTheirEndpointsHold (review II, Fable's read of
// sub round 2, F56-2): the clusters an attribute data changed are dropped
// once no write holds their endpoint, not only when no write is applied at
// all — writes that overlap pairwise on two endpoints keep the table
// bounded.
func TestPhasedClustersEndWithTheirEndpointsHold(t *testing.T) {
	t.Parallel()
	var tbl writeHoldTable
	scopes := [2]writeScope{{endpoints: []datatype.EndpointNumber{0}}, {endpoints: []datatype.EndpointNumber{1}}}
	tbl.begin(scopes[0])
	for i := range 2000 {
		tbl.begin(scopes[(i+1)%2]) // the next write begins before this one ends
		ep := datatype.EndpointNumber(i % 2)
		path := attributeOf(ep, 0x0006, 0x0000)
		phase := tbl.beginAttributeData(path)
		tbl.noteAttributeData(phase, []im.WriteResult{{Path: path, Status: contract.StatusSuccess}})
		tbl.end(scopes[i%2], writeRecord{})
	}
	tbl.mu.Lock()
	n := len(tbl.changedIn)
	tbl.mu.Unlock()
	if n > 2 {
		t.Fatalf("%d attribute data's clusters kept, want at most those of the writes still applied", n)
	}
}

// TestQuieterHeldInTwoAttributeDataAdvancesOnce (review II, Fable's read
// of sub round 2, F56-3): a quieter path notified in two attribute data of
// a write, the first of which changed its cluster, is checked once, against
// the one that did not — its change advances the cluster once.
func TestQuieterHeldInTwoAttributeDataAdvancesOnce(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		r := newQuietMeterRig(t, epmActivePower)
		epID := r.ep().ID
		scope := writeScope{endpoints: []datatype.EndpointNumber{epID}}
		written := attributeOf(epID, r.path.Cluster, epmVoltage)
		ok := []im.WriteResult{{Path: written, Status: contract.StatusSuccess, Commit: &im.WriteCommit{Changed: []datatype.AttributeID{written.Attribute}}}}
		r.b.wiring.holdTable().begin(scope)
		first := r.b.wiring.holdTable().beginAttributeData(written)
		r.src.setPower(10) // held in the attribute data that changed the cluster
		r.b.wiring.holdTable().noteAttributeData(first, ok)
		second := r.b.wiring.holdTable().beginAttributeData(written)
		r.src.setPower(20) // held again in one that did not
		r.b.wiring.holdTable().noteAttributeData(second, nil)
		v0 := r.version()
		r.b.settleWrite(context.Background(), scope, recordOf(ok))
		if got := r.version() - v0; got != 1 {
			t.Fatalf("the quieter change advanced the cluster %d times, want 1", got)
		}
	})
}

// TestConcurrentWritesStampTheirOwnAttributeData (review II, R2-P7-req-02):
// the attribute data of two sessions' writes are open at once; a change
// held on an endpoint is stamped with the one that names it, a write that
// closes its attribute data leaves the other's open, and a change no open
// attribute data can be told apart for is unattributed.
func TestConcurrentWritesStampTheirOwnAttributeData(t *testing.T) {
	t.Parallel()
	var tbl writeHoldTable
	stamp := func(ep datatype.EndpointNumber) uint64 {
		tbl.mu.Lock()
		defer tbl.mu.Unlock()
		return tbl.stampFor(ep)
	}
	if got := stamp(0); got != 0 {
		t.Fatalf("no attribute data open: stamp %d, want 0", got)
	}
	a := tbl.beginAttributeData(attributeOf(0, 0x0006, 0x0000))
	if got := stamp(1); got != a {
		t.Fatalf("one attribute data open: stamp %d, want its phase %d", got, a)
	}
	b := tbl.beginAttributeData(attributeOf(1, 0x0006, 0x0000))
	if got := stamp(0); got != a {
		t.Fatalf("endpoint 0 with A and B open: stamp %d, want A's %d", got, a)
	}
	if got := stamp(1); got != b {
		t.Fatalf("endpoint 1 with A and B open: stamp %d, want B's %d", got, b)
	}
	if got := stamp(2); got != phaseUnattributed {
		t.Fatalf("endpoint 2 with A and B open: stamp %d, want unattributed", got)
	}
	tbl.noteAttributeData(b, nil)
	if got := stamp(0); got != a {
		t.Fatalf("B closed: stamp %d, want A's %d still open", got, a)
	}
	c := tbl.beginAttributeData(attributeOf(0, 0x0008, 0x0000))
	if got := stamp(0); got != phaseUnattributed {
		t.Fatalf("A and C open on endpoint 0: stamp %d, want unattributed", got)
	}
	tbl.noteAttributeData(a, nil)
	tbl.noteAttributeData(c, nil)
	if got := stamp(0); got != 0 {
		t.Fatalf("all closed: stamp %d, want 0", got)
	}
}

// TestUnattributedHeldChangeAdvancesOnce (review II, R2-P7-req-02): a
// change held while two writes' attribute data are open on its endpoint
// advances its cluster once though the record changed the cluster — the
// change may have followed the other write's advance, and a subscriber
// filtering on that version would miss it.
func TestUnattributedHeldChangeAdvancesOnce(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b := newStartedBridge(t)
		ep := b.Topology().FindByID(0)
		if ep == nil {
			t.Fatal("no root endpoint")
		}
		const cluster = uint32(0x0028)
		written := attributeOf(0, datatype.ClusterID(cluster), 0x0005)
		other := attributeOf(0, datatype.ClusterID(cluster), 0x0010)
		ok := []im.WriteResult{{Path: written, Status: contract.StatusSuccess, Commit: &im.WriteCommit{Changed: []datatype.AttributeID{written.Attribute}}}}
		mgr := subscription.NewManager(subscription.Config{}, nil)
		scopeA, scopeB := writeScope{endpoints: []datatype.EndpointNumber{0}}, writeScope{endpoints: []datatype.EndpointNumber{0}}
		b.wiring.holdTable().begin(scopeA)
		b.wiring.holdTable().begin(scopeB)
		pa := b.wiring.holdTable().beginAttributeData(written)
		pb := b.wiring.holdTable().beginAttributeData(written)
		b.wiring.holdTable().holdPaths(ep, mgr, []im.ConcreteAttributePath{other})
		b.wiring.holdTable().noteAttributeData(pb, ok)
		b.wiring.holdTable().noteAttributeData(pa, ok)
		b.settleWrite(context.Background(), scopeB, recordOf(ok))
		before := ep.ClusterDataVersion(datatype.ClusterID(cluster))
		b.settleWrite(context.Background(), scopeA, recordOf(ok))
		if got := ep.ClusterDataVersion(datatype.ClusterID(cluster)) - before; got != 1 {
			t.Fatalf("the unattributed held change advanced the cluster %d times, want 1", got)
		}
	})
}
