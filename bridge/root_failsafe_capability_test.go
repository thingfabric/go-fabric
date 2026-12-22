// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"
	"testing"

	acdef "thingfabric.dev/go-fabric/cluster/spec/accesscontrol"
	opcredsdef "thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/paritytest"
)

// bareGeneralCommissioning serves GeneralCommissioning without
// [contract.GeneralCommissioningServer].
type bareGeneralCommissioning struct{}

func (bareGeneralCommissioning) MatterRead(ctx context.Context, _ datatype.AttributeID) (any, bool) {
	return nil, false
}

func (bareGeneralCommissioning) MatterWrite(_ context.Context, attrID datatype.AttributeID, _ any) ([]datatype.AttributeID, error) {
	return []datatype.AttributeID{attrID}, nil
}

// MatterDescribe implements [contract.ClusterServer].
func (b bareGeneralCommissioning) MatterDescribe() contract.ClusterDescription {
	d := paritytest.Describe(generalCommissioningClusterID)
	return d
}

func (bareGeneralCommissioning) MatterInvoke(context.Context, datatype.CommandID, any) (any, error) {
	return nil, nil
}

// failSafeOnlyGeneralCommissioning has the fail-safe's two setters but not
// the window's or the completion's: the shape of the capability before the
// review of PR A (R2), which the bridge refuses now.
type failSafeOnlyGeneralCommissioning struct {
	bareGeneralCommissioning
	closer  func(ctx context.Context) []datatype.SessionID
	tracker func(ctx context.Context, started bool)
}

func (g *failSafeOnlyGeneralCommissioning) SetFailSafeSessionCloser(fn func(ctx context.Context) []datatype.SessionID) {
	g.closer = fn
}

func (g *failSafeOnlyGeneralCommissioning) SetFailSafeAttemptTracker(fn func(ctx context.Context, started bool)) {
	g.tracker = fn
}

// ownGeneralCommissioning is a host's own GeneralCommissioning server with
// the capability: it records the port the bridge attaches.
type ownGeneralCommissioning struct {
	bareGeneralCommissioning
	port contract.CommissioningSessions
}

func (g *ownGeneralCommissioning) AttachCommissioningSessions(s contract.CommissioningSessions) error {
	g.port = s
	return nil
}

// bareOperationalCredentials serves OperationalCredentials without
// [contract.AdminEntrySource].
type bareOperationalCredentials struct{ bareGeneralCommissioning }

// MatterDescribe implements [contract.ClusterServer].
func (b bareOperationalCredentials) MatterDescribe() contract.ClusterDescription {
	d := b.bareGeneralCommissioning.MatterDescribe()
	d.ID = opcredsdef.ClusterID
	return d
}

// bareAccessControl serves AccessControl with [contract.AdminEntryReporter].
type bareAccessControl struct{ bareGeneralCommissioning }

// MatterDescribe implements [contract.ClusterServer].
func (b bareAccessControl) MatterDescribe() contract.ClusterDescription {
	d := b.bareGeneralCommissioning.MatterDescribe()
	d.ID = acdef.ClusterID
	return d
}

func (bareAccessControl) NotifyAdminEntryInstalled(contract.ACLEntry) {}

// sourceOperationalCredentials serves OperationalCredentials with
// [contract.AdminEntrySource].
type sourceOperationalCredentials struct {
	bareOperationalCredentials
	hook func(contract.ACLEntry)
}

func (o *sourceOperationalCredentials) OnAdminEntryInstalled(fn func(contract.ACLEntry)) (stop func()) {
	o.hook = fn
	return func() { o.hook = nil }
}

// reporterlessAccessControl serves AccessControl without
// [contract.AdminEntryReporter].
type reporterlessAccessControl struct{ bareGeneralCommissioning }

// MatterDescribe implements [contract.ClusterServer].
func (r reporterlessAccessControl) MatterDescribe() contract.ClusterDescription {
	d := r.bareGeneralCommissioning.MatterDescribe()
	d.ID = acdef.ClusterID
	return d
}

// TestRootGeneralCommissioningNeedsTheCapability (#131, review of PR A R2):
// the bridge wires the root's GeneralCommissioning through
// contract.GeneralCommissioningServer, a host's own server alike, and fails
// closed — a server of the cluster without the whole capability could not
// close the PASE sessions when a commissioning ends, so AttachRootClusters
// refuses it and attaches nothing. One with it gets both closers and the
// attempt tracker at once, and the window's hooks with a window attached.
func TestRootGeneralCommissioningNeedsTheCapability(t *testing.T) {
	t.Parallel()
	b := newUnstartedBridge(t)
	if err := b.AttachRootClusters([]contract.ClusterServer{bareGeneralCommissioning{}}); err == nil {
		t.Fatal("a GeneralCommissioning server without contract.GeneralCommissioningServer was attached")
	}
	partial := &failSafeOnlyGeneralCommissioning{}
	if err := b.AttachRootClusters([]contract.ClusterServer{partial}); err == nil {
		t.Fatal("a GeneralCommissioning server with the fail-safe's setters alone was attached")
	}
	if partial.closer != nil || partial.tracker != nil {
		t.Fatal("the refused attach wired the server's fail-safe")
	}
	if got := len(b.rootClusters); got != 0 {
		t.Fatalf("the refused attach left %d root server(s)", got)
	}
	own := &ownGeneralCommissioning{}
	if err := b.AttachRootClusters([]contract.ClusterServer{own}); err != nil {
		t.Fatalf("a host's own GeneralCommissioning with the capability: %v", err)
	}
	if own.port == nil {
		t.Fatal("the bridge did not attach its CommissioningSessions port to the host's server")
	}
	// The port reads the window when asked: none attached is none open.
	if own.port.CommissioningWindowOpen() {
		t.Fatal("the port reports a window open without a window")
	}
	w := NewDisarmedWindowForTest()
	b.AttachCommissioningWindow(w)
	if b.gate.attemptWin() != w || own.port.CommissioningWindowOpen() != w.IsOpen(context.Background()) {
		t.Fatal("the port does not read the window attached after it")
	}
}

// TestRefusedRootAttachWiresNothing (review of PR A, L1): every check of
// AttachRootClusters runs before the first server is touched — a refused
// attach leaves a GeneralCommissioning server that passed its own check
// unwired, so the same server attached elsewhere is not bound to this
// bridge's sessions; with both OperationalCredentials and AccessControl
// served, either one lacking its capability refuses the attach, and with
// one of them absent there is nothing to connect.
func TestRefusedRootAttachWiresNothing(t *testing.T) {
	t.Parallel()
	b := newUnstartedBridge(t)
	own := &ownGeneralCommissioning{}
	if err := b.AttachRootClusters([]contract.ClusterServer{own, bareOperationalCredentials{}, bareAccessControl{}}); err == nil {
		t.Fatal("an OperationalCredentials server without AdminEntrySource was attached beside AccessControl")
	}
	if own.port != nil {
		t.Fatal("the refused attach wired the GeneralCommissioning server")
	}
	if got := len(b.rootClusters); got != 0 {
		t.Fatalf("the refused attach left %d root server(s)", got)
	}
	src := &sourceOperationalCredentials{}
	if err := b.AttachRootClusters([]contract.ClusterServer{own, src, reporterlessAccessControl{}}); err == nil {
		t.Fatal("an AccessControl server without AdminEntryReporter was attached beside OperationalCredentials")
	}
	if src.hook != nil || own.port != nil {
		t.Fatal("the refused attach wired a server")
	}
	if err := b.AttachRootClusters([]contract.ClusterServer{own, bareOperationalCredentials{}}); err != nil {
		t.Fatalf("OperationalCredentials without AccessControl: %v, want nothing to connect", err)
	}
	if err := b.AttachRootClusters([]contract.ClusterServer{own, src, bareAccessControl{}}); err != nil {
		t.Fatalf("both capabilities: %v", err)
	}
	if src.hook == nil {
		t.Fatal("the bridge did not connect OperationalCredentials to AccessControl")
	}
}
