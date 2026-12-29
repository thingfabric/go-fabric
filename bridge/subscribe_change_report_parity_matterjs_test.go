// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridge

import (
	"context"
	"reflect"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/internal/paritytest"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/schema"

	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"

	"thingfabric.dev/go-fabric/cluster/onoff"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	endpointpkg "thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/im/subscription"
)

// TestSubscriptionAttributeReportsCarryNoStatus: a change report carries the
// values of the changed paths and no status — a changed path whose read no
// longer succeeds (its endpoint removed) is left out. Mirrors matter.js
// packages/protocol/src/action/server/AttributeSubscriptionResponse.ts:91-93
// at 2fc8945be (addStatus suppressed "For Filtered responses"), which
// packages/node/src/node/server/ServerSubscription.ts:898-906 builds every
// update through.
func TestSubscriptionAttributeReportsCarryNoStatus(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b := newStartedBridge(t)
		served := im.ConcreteAttributePath{Endpoint: 2, Cluster: 0x0006, Attribute: 0x0000, HasEndpoint: true, HasCluster: true, HasAttribute: true}
		gone := im.ConcreteAttributePath{Endpoint: 9, Cluster: 0x0006, Attribute: 0x0000, HasEndpoint: true, HasCluster: true, HasAttribute: true}
		dispatcher := pathDispatcher{
			served: {{Path: served, Value: im.AttributeValue{Value: true}, Status: contract.StatusSuccess}},
			gone:   {{Path: gone, Status: contract.StatusUnsupportedEndpoint}},
		}
		sub := &subscription.Subscription{AttributePaths: []im.ConcreteAttributePath{{}}}
		reports := b.subscriptionAttributeReports(context.Background(), dispatcher, subTarget{subject: contract.Subject{AuthMode: datatype.AuthModePASE}}, sub, []im.ConcreteAttributePath{gone, served})
		if len(reports) != 1 || reports[0].IsStatus || reports[0].Path != served {
			t.Fatalf("reports %+v, want the value of %+v alone", reports, served)
		}
	})
}

// TestPrimingReportStatusesFirst: the statuses of a priming report's
// concrete paths precede its first value. Mirrors matter.js
// packages/node/src/node/server/ServerSubscription.ts:663-691 at
// 2fc8945be, which emits AttributeReadResponse's reports — every status of
// the request first (addConcrete, AttributeReadResponse.ts:88-100) — holding
// the statuses back until the first value (delayedStatusReports).
func TestPrimingReportStatusesFirst(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b := newStartedBridge(t)
		served := im.ConcreteAttributePath{Endpoint: 2, Cluster: 0x0006, Attribute: 0x0000, HasEndpoint: true, HasCluster: true, HasAttribute: true}
		gone := im.ConcreteAttributePath{Endpoint: 9, Cluster: 0x0006, Attribute: 0x0000, HasEndpoint: true, HasCluster: true, HasAttribute: true}
		dispatcher := pathDispatcher{
			served: {{Path: served, Value: im.AttributeValue{Value: true}, Status: contract.StatusSuccess}},
			gone:   {{Path: gone, Status: contract.StatusUnsupportedEndpoint}},
		}
		report, matched := b.primingReport(contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModePASE}), dispatcher, im.SubscribeRequest{
			AttributeRequests: []im.ConcreteAttributePath{served, gone},
		})
		if matched != 1 || len(report.Reports) != 2 {
			t.Fatalf("matched %d, reports %+v, want 1 and two reports", matched, report.Reports)
		}
		if first, second := report.Reports[0], report.Reports[1]; !first.IsStatus || first.Path != gone || second.IsStatus || second.Path != served {
			t.Fatalf("reports %+v, want the status of %+v before the value of %+v", report.Reports, gone, served)
		}
	})
}

// pathDispatcher answers each path it holds with the results it holds for
// it, any other path with nothing.
type pathDispatcher map[im.ConcreteAttributePath][]im.ReadResult

// Version implements [im.Dispatcher].
func (pathDispatcher) Version() *schema.VersionProfile { return versiontest.Profile() }

// caps is the part of an [im.Dispatcher] pathDispatcher does not model.
var caps paritytest.DispatcherCapabilities

func (pathDispatcher) DiagnosticsCluster(c datatype.ClusterID) bool {
	return caps.DiagnosticsCluster(c)
}

func (pathDispatcher) AttributeFixed(c datatype.ClusterID, a datatype.AttributeID) bool {
	return caps.AttributeFixed(c, a)
}

func (pathDispatcher) CheckACL(ctx context.Context, s contract.Subject, e datatype.EndpointNumber, c datatype.ClusterID, p datatype.Privilege) contract.Status {
	return caps.CheckACL(ctx, s, e, c, p)
}

func (pathDispatcher) MinReadPrivilege(e datatype.EndpointNumber, c datatype.ClusterID, a datatype.AttributeID) datatype.Privilege {
	return caps.MinReadPrivilege(e, c, a)
}

func (pathDispatcher) MinWritePrivilege(e datatype.EndpointNumber, c datatype.ClusterID, a datatype.AttributeID) datatype.Privilege {
	return caps.MinWritePrivilege(e, c, a)
}

func (pathDispatcher) MinInvokePrivilege(e datatype.EndpointNumber, c datatype.ClusterID, cmd datatype.CommandID) datatype.Privilege {
	return caps.MinInvokePrivilege(e, c, cmd)
}

func (pathDispatcher) IsTimedCommand(e datatype.EndpointNumber, c datatype.ClusterID, cmd datatype.CommandID) bool {
	return caps.IsTimedCommand(e, c, cmd)
}

// AttributePathStatus answers a path with the status its held results
// carry, so a status goes first as the read decides it.
func (d pathDispatcher) AttributePathStatus(_ context.Context, _ contract.Subject, p im.ConcreteAttributePath) contract.Status {
	for _, r := range d[p] {
		if r.Status != contract.StatusSuccess {
			return r.Status
		}
	}
	return contract.StatusSuccess
}

func (pathDispatcher) CommandPathStatus(p im.ConcreteCommandPath) contract.Status {
	return caps.CommandPathStatus(p)
}

func (pathDispatcher) CurrentDataVersion(ctx context.Context, e datatype.EndpointNumber, c datatype.ClusterID) (datatype.DataVersion, bool) {
	return caps.CurrentDataVersion(ctx, e, c)
}

func (d pathDispatcher) Read(_ context.Context, subject contract.Subject, p im.ConcreteAttributePath) []im.ReadResult {
	return d[p]
}

func (pathDispatcher) Write(context.Context, contract.Subject, im.ConcreteAttributePath, im.AttributeValue) []im.WriteResult {
	return nil
}

func (pathDispatcher) Invoke(context.Context, contract.Subject, im.ConcreteCommandPath, any) im.InvokeResult {
	return im.InvokeResult{}
}

// countingTopology is a TopologyDispatcher that counts the Read of each
// path.
type countingTopology struct {
	*endpointpkg.TopologyDispatcher
	mu    sync.Mutex
	reads map[im.ConcreteAttributePath]int
}

func (d *countingTopology) Read(ctx context.Context, subject contract.Subject, p im.ConcreteAttributePath) []im.ReadResult {
	d.mu.Lock()
	d.reads[p]++
	d.mu.Unlock()
	return d.TopologyDispatcher.Read(ctx, subject, p)
}

// TestPrimingReportReadsEachPathOnce: a priming report over the endpoint
// dispatcher decides its concrete paths' statuses without reading them
// (im.AttributePathChecker) — an absent endpoint or cluster is not read —
// and reads every other concrete path once, the statuses still first.
// matter.js decides a concrete path's status from the model
// (AttributeReadResponse.ts:255-270 at 2fc8945be) and reads its value
// once, in the producer (:283-309).
func TestPrimingReportReadsEachPathOnce(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		srv, err := onoff.New(onoff.Config{Version: versiontest.Profile(), Features: onoffdef.FeatureLighting, Bridged: true})
		if err != nil {
			t.Fatal(err)
		}
		h := newAppHarness(t, appDevice{deviceType: 0x0100, servers: []contract.ClusterServer{srv}})
		epID := h.endpoints[0x0100]
		at := func(ep datatype.EndpointNumber, cluster datatype.ClusterID, attr datatype.AttributeID) im.ConcreteAttributePath {
			return im.ConcreteAttributePath{Endpoint: ep, Cluster: cluster, Attribute: attr, HasEndpoint: true, HasCluster: true, HasAttribute: true}
		}
		onOff, onTime := at(datatype.EndpointNumber(epID), onoffdef.ClusterID, onoffdef.AttrOnOff), at(datatype.EndpointNumber(epID), onoffdef.ClusterID, onoffdef.AttrOnTime)
		noCluster, noEndpoint := at(datatype.EndpointNumber(epID), 0x0999, 0), at(99, onoffdef.ClusterID, onoffdef.AttrOnOff)
		d := &countingTopology{TopologyDispatcher: endpointpkg.NewTopologyDispatcher(h.bridge.Topology()), reads: map[im.ConcreteAttributePath]int{}}
		report, matched := h.bridge.primingReport(contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModePASE}), d, im.SubscribeRequest{
			AttributeRequests: []im.ConcreteAttributePath{onOff, noCluster, onTime, noEndpoint},
		})
		if matched != 2 || len(report.Reports) != 4 {
			t.Fatalf("matched %d, reports %+v; want 2 and four reports", matched, report.Reports)
		}
		for i, want := range []im.ConcreteAttributePath{noCluster, noEndpoint, onOff, onTime} {
			if r := report.Reports[i]; r.Path != want || r.IsStatus != (i < 2) {
				t.Errorf("report %d: %+v, want %+v (status %v)", i, r, want, i < 2)
			}
		}
		if want := map[im.ConcreteAttributePath]int{onOff: 1, onTime: 1}; !reflect.DeepEqual(d.reads, want) {
			t.Errorf("reads %v, want %v", d.reads, want)
		}
	})
}
