// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/schema"

	"thingfabric.dev/go-fabric/datatype"
	endpointpkg "thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/internal/subscriptionseam"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// wildcardInvoker is invokeChangeDispatcher on endpoint 7 that also runs
// a wildcard-endpoint command there and names its targets, as
// endpoint.TopologyDispatcher does.
type wildcardInvoker struct {
	invokeChangeDispatcher
	targets []datatype.EndpointNumber
}

// Version implements [im.Dispatcher].
func (*wildcardInvoker) Version() *schema.VersionProfile { return versiontest.Profile() }

func (d *wildcardInvoker) InvokeAuthorized(ctx context.Context, subject contract.Subject, p im.WildcardCommandPath, fields any, authorize im.CommandAuthorizer) []im.InvokeResult {
	var out []im.InvokeResult
	for _, e := range d.targets {
		if authorize != nil && !authorize(e, p.Cluster, p.Command).IsSuccess() {
			continue
		}
		q := p.At(e)
		out = append(out, d.Invoke(ctx, subject, q, fields))
	}
	return out
}

// CheckACL grants every group access: the access check is not this
// test's subject.
func (d *wildcardInvoker) CheckACL(context.Context, contract.Subject, datatype.EndpointNumber, datatype.ClusterID, datatype.Privilege) contract.Status {
	return contract.StatusSuccess
}

func (d *wildcardInvoker) CommandTargets(im.WildcardCommandPath, im.CommandAuthorizer) []datatype.EndpointNumber {
	return d.targets
}

// The fake is a CommandTargeter: an optional interface, held here so a
// signature change cannot drop it silently.
var _ im.CommandTargeter = (*wildcardInvoker)(nil)

// TestWildcardAndGroupInvokeChangesReachASubscriber: a command whose
// path names no endpoint — a unicast wildcard-endpoint invoke, and a
// group invoke — is one commit like a concrete one: the attribute its
// server changed without a notification of its own is reported to the
// subscriber and the cluster's DataVersion advances.
func TestWildcardAndGroupInvokeChangesReachASubscriber(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"concrete", "wildcard", "group"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				ep := &endpointpkg.Endpoint{Version: versiontest.Profile(), ID: 7, DeviceType: 0x010A, SourceKey: endpointpkg.StringKey("i"), Scope: "s"}
				b := newReachabilityBridge(t, ep)
				spy := &reachAttrReporterSpy{}
				mgr := newSpiedManager(subscription.Config{Version: versiontest.Profile()}, spy.report, nil)
				breadcrumb := im.ConcreteAttributePath{Endpoint: 7, Cluster: 0x0030, Attribute: 0x0000, HasEndpoint: true, HasCluster: true, HasAttribute: true}
				if _, err := mgr.Subscribe(subscription.SubscribeArgs{
					PeerNodeID: 1, SessionID: 1, MaxIntervalCeiling: 60,
					AttributePaths: []im.ConcreteAttributePath{breadcrumb},
				}); err != nil {
					t.Fatal(err)
				}
				attachSpied(b, mgr)
				topoEP := b.Topology().FindByID(7)
				if topoEP == nil {
					t.Fatal("endpoint 7 not in the topology")
				}
				v0 := topoEP.ClusterDataVersion(0x0030)
				d := &wildcardInvoker{targets: []datatype.EndpointNumber{7}}
				var path im.CommandPath = im.WildcardCommandPath{Cluster: 0x0030, Command: 0x00}
				if mode == "concrete" {
					path = im.ConcreteCommandPath{Endpoint: 7, Cluster: 0x0030, Command: 0x00}
				}
				req := im.InvokeRequest{Invokes: []im.CommandInvocation{{Path: path}}}
				ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModePASE, Fabric: 1, NodeID: 1})
				switch mode {
				case "group":
					gctx := contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModeGroup, Fabric: 1, Group: contract.GroupSubject{GroupID: 1, HasValidMapping: true, Endpoints: []datatype.EndpointNumber{7}}})
					_ = b.handleGroupInvoke(gctx, d, contract.SubjectOf(gctx), req)
				default:
					before := b.snapshotInvokedClusters(ctx, d, req)
					_ = im.HandleInvokeRequest(ctx, d, contract.SubjectOf(ctx), req)
					b.reportInvokeChanges(ctx, d, before)
				}
				if d.breadcrumb != 1 {
					t.Fatalf("the command ran %d times", d.breadcrumb)
				}
				subscriptionseam.Of(mgr).Tick(ctx, time.Now().Add(2*time.Second))
				spy.mu.Lock()
				calls := len(spy.calls)
				spy.mu.Unlock()
				if calls != 1 {
					t.Errorf("reports to the subscriber: %d, want 1", calls)
				}
				if v := topoEP.ClusterDataVersion(0x0030); v == v0 {
					t.Errorf("DataVersion stayed %d", v)
				}
			})
		})
	}
}

// TestInvokeCommitAdvancesWithoutAManager: a subscription manager
// detached while the command runs still lets the commit advance the
// cluster's DataVersion; only the marks need a manager.
func TestInvokeCommitAdvancesWithoutAManager(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		ep := &endpointpkg.Endpoint{Version: versiontest.Profile(), ID: 7, DeviceType: 0x010A, SourceKey: endpointpkg.StringKey("i"), Scope: "s"}
		b := newReachabilityBridge(t, ep)
		attachSpied(b, newSpiedManager(subscription.Config{Version: versiontest.Profile()}, (&reachAttrReporterSpy{}).report, nil))
		topoEP := b.Topology().FindByID(7)
		v0 := topoEP.ClusterDataVersion(0x0030)
		d := &invokeChangeDispatcher{}
		req := im.InvokeRequest{Invokes: []im.CommandInvocation{{Path: im.ConcreteCommandPath{Endpoint: 7, Cluster: 0x0030}}}}
		before := b.snapshotInvokedClusters(contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModePASE}), d, req)
		_ = im.HandleInvokeRequest(context.Background(), d, contract.Subject{AuthMode: datatype.AuthModePASE}, req)
		attachSpied(b, nil)
		b.reportInvokeChanges(context.Background(), d, before)
		if v := topoEP.ClusterDataVersion(0x0030); v == v0 {
			t.Errorf("DataVersion stayed %d with the manager detached", v)
		}
	})
}

// WriteAuthorized writes nothing: the cases send commands only, but a
// group message needs a dispatcher that can run a group write too
// ([im.GroupDispatcher]).
func (*wildcardInvoker) WriteAuthorized(context.Context, contract.Subject, im.ConcreteAttributePath, im.AttributeValue, im.WriteAuthorizer) []im.WriteResult {
	return nil
}
