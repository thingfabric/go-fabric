// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package im

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/schema"

	"thingfabric.dev/go-fabric/datatype"
)

// holdACLCluster and holdACLAttribute name AccessControl.ACL, an attribute
// whose write access is fabric-scoped (schema.VersionProfile.IsFabricScopedWrite).
const (
	holdACLCluster   datatype.ClusterID   = 0x001F
	holdACLAttribute datatype.AttributeID = 0
	holdRefused      datatype.NodeID      = 0xBAD
)

// aclLabelDispatcher is a labelDispatcher whose ACL refuses one subject
// every privilege and grants every other subject everything.
type aclLabelDispatcher struct {
	labelDispatcher
}

// Version implements [im.Dispatcher].
func (*aclLabelDispatcher) Version() *schema.VersionProfile { return versiontest.Profile() }

func (d *aclLabelDispatcher) CheckACL(_ context.Context, subject contract.Subject, _ datatype.EndpointNumber, _ datatype.ClusterID, _ datatype.Privilege) contract.Status {
	if subject.NodeID == holdRefused {
		return contract.StatusUnsupportedAccess
	}
	return contract.StatusSuccess
}

// fabricExchange is one exchange's write interaction on a session of a
// fabric with a subject.
type fabricExchange struct {
	d       *aclLabelDispatcher
	tx      *WriteTransaction
	fabric  datatype.FabricIndex
	subject uint64
}

func (x fabricExchange) write(more bool, writes ...holdWrite) []contract.Status {
	req := WriteRequest{MoreChunkedMessages: more}
	for _, w := range writes {
		req.Writes = append(req.Writes, AttributeWrite{Path: w.path, Value: AttributeValue{Value: w.value}})
	}
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: x.fabric, NodeID: datatype.NodeID(x.subject)})
	resp := HandleWrite(WithWriteTransaction(ctx, x.tx), x.d, contract.SubjectOf(WithWriteTransaction(ctx, x.tx)), req).Response
	out := make([]contract.Status, 0, len(resp.Responses))
	for _, r := range resp.Responses {
		out = append(out, r.Status.Status)
	}
	return out
}

func newFabricHoldNode() (d *aclLabelDispatcher, exchange func(fabric datatype.FabricIndex, subject uint64) fabricExchange) {
	d = &aclLabelDispatcher{labelDispatcher{values: map[uint32]string{}}}
	holds := &WriteHolds{}
	return d, func(fabric datatype.FabricIndex, subject uint64) fabricExchange {
		return fabricExchange{d: d, tx: NewWriteTransaction(holds), fabric: fabric, subject: subject}
	}
}

// TestChunkedWriteHoldsOnlyWhatTheSubjectMayWrite: a chunked write holds an
// attribute only once the subject's access to write it is granted, and an
// attribute whose write is fabric-scoped is held for the accessing fabric
// alone (notes/parity/by_design.md BD-chip-ChunkedWritesBounded). Any other
// attribute is held node-wide, as matter.js keys it
// (InteractionServer.ts:86-88 writePathKey at 2fc8945be).
func TestChunkedWriteHoldsOnlyWhatTheSubjectMayWrite(t *testing.T) {
	t.Parallel()
	nodeLabel := holdAttr(datatype.AttributeID(holdNodeLabel))
	aclAttr := ConcreteAttributePath{Endpoint: 0, Cluster: holdACLCluster, Attribute: holdACLAttribute, HasEndpoint: true, HasCluster: true, HasAttribute: true}

	t.Run("a write the subject is refused holds nothing", func(t *testing.T) {
		t.Parallel()
		_, exchange := newFabricHoldNode()
		refused := exchange(1, uint64(holdRefused))
		for _, p := range []ConcreteAttributePath{nodeLabel, aclAttr} {
			wantStatuses(t, "the refused subject's chunk", refused.write(true, holdWrite{p, "x"}), contract.StatusUnsupportedAccess)
			wantStatuses(t, "another fabric's write after it", exchange(2, 0xB001).write(false, holdWrite{p, "y"}), contract.StatusSuccess)
			wantStatuses(t, "the same fabric's write after it", exchange(1, 0xA0AD).write(false, holdWrite{p, "z"}), contract.StatusSuccess)
		}
	})

	t.Run("a fabric-scoped attribute is held for its fabric only", func(t *testing.T) {
		t.Parallel()
		d, exchange := newFabricHoldNode()
		holder := exchange(1, 0xA0AD)
		wantStatuses(t, "fabric 1's first chunk", holder.write(true, holdWrite{aclAttr, "a1"}), contract.StatusSuccess)
		wantStatuses(t, "fabric 2's write", exchange(2, 0xB001).write(false, holdWrite{aclAttr, "b"}), contract.StatusSuccess)
		wild := aclAttr
		wild.HasEndpoint = false
		wantStatuses(t, "fabric 2's wildcard write", exchange(2, 0xB001).write(false, holdWrite{wild, "bw"}), contract.StatusSuccess)
		if d.values[uint32(holdACLAttribute)] != "bw" {
			t.Fatalf("ACL after fabric 2's wildcard write %q, want bw", d.values[uint32(holdACLAttribute)])
		}
		wantStatuses(t, "another exchange of fabric 1", exchange(1, 0xA0AE).write(false, holdWrite{aclAttr, "a2"}), contract.StatusBusy)
		if got := exchange(1, 0xA0AE).write(false, holdWrite{wild, "aw"}); len(got) != 0 {
			t.Fatalf("fabric 1's wildcard write while its fabric holds the attribute answered %v, want no status", got)
		}
		wantStatuses(t, "fabric 1's last chunk", holder.write(false, holdWrite{aclAttr, "a3"}), contract.StatusSuccess)
		wantStatuses(t, "fabric 1 after the last chunk", exchange(1, 0xA0AE).write(false, holdWrite{aclAttr, "a4"}), contract.StatusSuccess)
	})

	t.Run("an attribute that is not fabric-scoped is held for every fabric", func(t *testing.T) {
		t.Parallel()
		_, exchange := newFabricHoldNode()
		holder := exchange(1, 0xA0AD)
		wantStatuses(t, "fabric 1's first chunk", holder.write(true, holdWrite{nodeLabel, "a1"}), contract.StatusSuccess)
		wantStatuses(t, "fabric 2's write", exchange(2, 0xB001).write(false, holdWrite{nodeLabel, "b"}), contract.StatusBusy)
		holder.write(false, holdWrite{nodeLabel, "a2"})
	})
}
