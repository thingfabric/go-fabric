// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package bridge

import (
	"context"
	"sync/atomic"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/store"
)

// counterServer is a root cluster server without a DataVersion tracker of
// its own whose command 0 moves attribute 0.
type counterServer struct{ n atomic.Uint32 }

func (*counterServer) MatterClusterID() datatype.ClusterID { return 0xFFF1_FC02 }

func (s *counterServer) MatterRead(attrID datatype.AttributeID) (any, bool) {
	if attrID != 0 {
		return nil, false
	}
	return s.n.Load(), true
}

func (*counterServer) MatterWrite(_ context.Context, attrID datatype.AttributeID, _ any) ([]datatype.AttributeID, error) {
	return []datatype.AttributeID{attrID}, nil
}

func (s *counterServer) MatterInvoke(context.Context, datatype.CommandID, any) (any, error) {
	s.n.Add(1)
	return nil, nil
}

func (*counterServer) MatterReportable() []datatype.AttributeID { return []datatype.AttributeID{0} }

func (*counterServer) MatterAcceptedCommands() []datatype.CommandID  { return []datatype.CommandID{0} }
func (*counterServer) MatterGeneratedCommands() []datatype.CommandID { return nil }

var _ contract.ClusterCommandLister = (*counterServer)(nil)

// TestRootInvokeChangeAdvancesTheEndpointHeldVersion (review II, decision
// 46, R2-P2-ctr-05): a command that moves an attribute of a root server
// without a tracker of its own — TimeSynchronization's SetUTCTime is one —
// advances the root's endpoint-held DataVersion, so the version moves with
// the data. Before, a root server's version came from its own tracker
// alone, and such a server reported the constant 1.
func TestRootInvokeChangeAdvancesTheEndpointHeldVersion(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		srv := &counterServer{}
		h := newSecureHarnessWith(t, func(*store.Store, datatype.FabricIndex) (Snapshotter, []contract.ClusterServer) {
			return nil, []contract.ClusterServer{srv}
		})
		h.allowAll()
		attachSpied(h.bridge, newSpiedManager(subscription.Config{}, (&reachAttrReporterSpy{}).report, nil))
		root := h.bridge.Topology().FindByID(0)
		before := root.ClusterDataVersion(srv.MatterClusterID())
		h.invoke(0, srv.MatterClusterID(), 0, nil)
		if srv.n.Load() != 1 {
			t.Fatalf("the command ran %d times, want 1", srv.n.Load())
		}
		if after := root.ClusterDataVersion(srv.MatterClusterID()); after == before {
			t.Fatalf("root DataVersion %d unchanged after a command moved its data", after)
		}
	})
}
