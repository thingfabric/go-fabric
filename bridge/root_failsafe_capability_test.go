// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package bridge

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

// bareGeneralCommissioning serves GeneralCommissioning without
// [contract.FailSafeServer].
type bareGeneralCommissioning struct{}

func (bareGeneralCommissioning) MatterClusterID() datatype.ClusterID {
	return generalCommissioningClusterID
}

func (bareGeneralCommissioning) MatterRead(datatype.AttributeID) (any, bool) { return nil, false }

func (bareGeneralCommissioning) MatterWrite(context.Context, datatype.AttributeID, any) error {
	return nil
}

func (bareGeneralCommissioning) MatterReportable() []datatype.AttributeID { return nil }

func (bareGeneralCommissioning) MatterInvoke(context.Context, datatype.CommandID, any) (any, error) {
	return nil, nil
}

// ownGeneralCommissioning is a host's own GeneralCommissioning server with
// the capability.
type ownGeneralCommissioning struct {
	bareGeneralCommissioning
	closer  func(ctx context.Context) []datatype.SessionID
	tracker func(ctx context.Context, started bool)
}

func (g *ownGeneralCommissioning) SetFailSafeSessionCloser(fn func(ctx context.Context) []datatype.SessionID) {
	g.closer = fn
}

func (g *ownGeneralCommissioning) SetFailSafeAttemptTracker(fn func(ctx context.Context, started bool)) {
	g.tracker = fn
}

// TestRootGeneralCommissioningNeedsTheFailSafeCapability (#131): the bridge
// wires the root's GeneralCommissioning through contract.FailSafeServer,
// a host's own server alike, and fails closed — a server of the cluster
// without the capability could not close the PASE sessions when its
// fail-safe ends, so AttachRootClusters refuses it and attaches nothing.
func TestRootGeneralCommissioningNeedsTheFailSafeCapability(t *testing.T) {
	t.Parallel()
	b := newUnstartedBridge(t)
	if err := b.AttachRootClusters([]contract.ClusterServer{bareGeneralCommissioning{}}); err == nil {
		t.Fatal("a GeneralCommissioning server without contract.FailSafeServer was attached")
	}
	if got := len(b.rootClusters); got != 0 {
		t.Fatalf("the refused attach left %d root server(s)", got)
	}
	own := &ownGeneralCommissioning{}
	if err := b.AttachRootClusters([]contract.ClusterServer{own}); err != nil {
		t.Fatalf("a host's own GeneralCommissioning with the capability: %v", err)
	}
	if own.closer == nil || own.tracker == nil {
		t.Fatal("the bridge did not wire the host's server's session closer and attempt tracker")
	}
}
