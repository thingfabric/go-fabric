// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/cluster"
	ccdef "thingfabric.dev/go-fabric/cluster/spec/colorcontrol"
	lvldef "thingfabric.dev/go-fabric/cluster/spec/levelcontrol"
	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	tempdef "thingfabric.dev/go-fabric/cluster/spec/temperaturemeasurement"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	endpointpkg "thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/internal/subscriptionseam"
	"thingfabric.dev/go-fabric/internal/tracing/tracetest"
)

// valueServer serves one number at every attribute of its cluster.
type valueServer struct {
	cluster datatype.ClusterID
	attrs   []datatype.AttributeID
	value   atomic.Uint32
}

func (s *valueServer) MatterRead(context.Context, datatype.AttributeID) (any, bool) {
	return uint8(s.value.Load()), true
}

func (*valueServer) MatterWrite(_ context.Context, attrID datatype.AttributeID, _ any) ([]datatype.AttributeID, error) {
	return []datatype.AttributeID{attrID}, nil
}

func (*valueServer) MatterInvoke(context.Context, datatype.CommandID, any) (any, error) {
	return nil, nil
}

// MatterDescribe implements [contract.ClusterServer].
func (s *valueServer) MatterDescribe() contract.ClusterDescription {
	d := contract.ClusterDescription{}
	d.ID, d.Reportable = s.cluster, s.attrs
	return d
}

// versionedServer is a root server that keeps its DataVersion and tells that
// something of it changed.
type versionedServer struct {
	valueServer
	hostNotifier
	version atomic.Uint32
}

func (s *versionedServer) MatterDataVersion() datatype.DataVersion {
	return datatype.DataVersion(s.version.Load())
}

// namedServer names its changes and has no report view.
type namedServer struct {
	valueServer
	changes cluster.AttributeChanges
}

func (s *namedServer) OnAttributeChange(cb func(context.Context, contract.Change)) func() {
	return s.changes.OnAttributeChange(cb)
}

// pushingDevice is a bridged device whose source tells that a value moved.
type pushingDevice struct {
	appDevice
	*hostNotifier
}

// changeSeen is what one change did: how far the endpoint's version of the
// cluster advanced, how many marks reached the subscription, whether the host's
// hook heard it and whether the report links to it.
type changeSeen struct {
	advanced     uint32
	marks, hooks int
	linked       bool
}

// changePath is one way a change reaches the subscriptions.
type changePath struct {
	name     string
	endpoint datatype.EndpointNumber
	cluster  datatype.ClusterID
	// mount puts the server on the bridge's endpoints and returns the change.
	mount func(root, bridged *endpointpkg.Endpoint) (change func(ctx context.Context))
	// outside, invoke and write are what a change does on its own, while a
	// command runs against its cluster and while a controller's write to its
	// endpoint is applied.
	outside, invoke, write changeSeen
	// earlyInvoke is how many of invoke's marks reach the subscription before
	// the command ends, and with it the version before the change.
	earlyInvoke int
}

// TestEveryChangePathHoldsAdvancesAndMarks pins, for each way a change reaches
// the subscriptions, one advance and its marks, held while a command or a write
// runs, and where the ways differ: only a server that names its changes reaches
// the host's hook, only outside a command or write does its report link to the
// change, and a server with a version of its own advances none here. One mark is
// not held: that of a quieter attribute a source pushes while a command runs
// goes out by its throttle, ahead of the version the command's end advances.
func TestEveryChangePathHoldsAdvancesAndMarks(t *testing.T) {
	t.Parallel()
	const root, bridged = datatype.EndpointNumber(0), datatype.EndpointNumber(7)
	serve := func(ep *endpointpkg.Endpoint, srv contract.ClusterServer) (n *hostNotifier) {
		n = &hostNotifier{}
		ep.Source = pushingDevice{appDevice{deviceType: 0x010A, servers: []contract.ClusterServer{srv}}, n}
		return n
	}
	for _, p := range []changePath{
		{
			name: "a root server with a version of its own", endpoint: root, cluster: onoffdef.ClusterID,
			mount: func(rootEP, _ *endpointpkg.Endpoint) func(context.Context) {
				srv := &versionedServer{valueServer: valueServer{cluster: onoffdef.ClusterID, attrs: []datatype.AttributeID{0, 0x4001}}}
				rootEP.PublishClusterServers([]contract.ClusterServer{srv})
				return func(context.Context) { srv.value.Add(1); srv.version.Add(1); srv.fire() }
			},
			outside: changeSeen{0, 2, 0, false}, invoke: changeSeen{0, 2, 0, false}, write: changeSeen{0, 2, 0, false},
		},
		{
			name: "a server that names its changes", endpoint: bridged, cluster: onoffdef.ClusterID,
			mount: func(_, ep *endpointpkg.Endpoint) func(context.Context) {
				srv := &namedServer{valueServer: valueServer{cluster: onoffdef.ClusterID}}
				ep.Source = appDevice{deviceType: 0x010A, servers: []contract.ClusterServer{srv}}
				return func(ctx context.Context) { srv.changes.NotifyFrom(ctx, contract.OriginHostSet, 0, 0x4001) }
			},
			outside: changeSeen{1, 2, 1, true}, invoke: changeSeen{1, 2, 1, false}, write: changeSeen{1, 2, 1, false},
		},
		{
			name: "a source that pushes", endpoint: bridged, cluster: tempdef.ClusterID,
			mount: func(_, ep *endpointpkg.Endpoint) func(context.Context) {
				srv := &valueServer{cluster: tempdef.ClusterID, attrs: []datatype.AttributeID{tempdef.AttrMeasuredValue}}
				n := serve(ep, srv)
				return func(context.Context) { srv.value.Add(1); n.fire() }
			},
			outside: changeSeen{1, 1, 0, false}, invoke: changeSeen{1, 1, 0, false}, write: changeSeen{1, 1, 0, false},
		},
		{
			name: "a quieter attribute's change ahead of its report", endpoint: bridged, cluster: ccdef.ClusterID,
			mount: func(_, ep *endpointpkg.Endpoint) func(context.Context) {
				srv := &colourServer{}
				ep.Source = appDevice{deviceType: 0x010A, servers: []contract.ClusterServer{srv}}
				return func(ctx context.Context) { srv.ChangedFrom(ctx, contract.OriginHostSet, ccdef.AttrCurrentHue) }
			},
			outside: changeSeen{1, 0, 0, false}, invoke: changeSeen{1, 0, 0, false}, write: changeSeen{1, 0, 0, false},
		},
		{
			name: "a quieter attribute a source pushes", endpoint: bridged, cluster: lvldef.ClusterID,
			mount: func(_, ep *endpointpkg.Endpoint) func(context.Context) {
				srv := &valueServer{cluster: lvldef.ClusterID, attrs: []datatype.AttributeID{lvldef.AttrCurrentLevel}}
				n := serve(ep, srv)
				return func(context.Context) { srv.value.Add(1); n.fire() }
			},
			outside: changeSeen{1, 1, 0, false}, invoke: changeSeen{1, 1, 0, false}, write: changeSeen{1, 1, 0, false},
			earlyInvoke: 1,
		},
	} {
		for _, c := range []struct {
			when string
			want changeSeen
			// early is how many marks are seen before the command or the
			// write ends; run runs change as when says.
			early int
			run   func(b *Bridge, m *subscription.Manager, change func())
		}{
			{"on its own", p.outside, 0, func(_ *Bridge, _ *subscription.Manager, change func()) { change() }},
			{"while a command runs", p.invoke, p.earlyInvoke, func(b *Bridge, m *subscription.Manager, change func()) {
				key := invokedCluster{p.endpoint, p.cluster}
				b.wiring.beginInvoke(key)
				change()
				held, advance := b.wiring.endInvoke(key)
				reportCommandChange(b.Topology(), m, key, held, advance)
			}},
			{"while a write is applied", p.write, 0, func(b *Bridge, _ *subscription.Manager, change func()) {
				b.holdWrite(context.Background(), writeScope{endpoints: []datatype.EndpointNumber{p.endpoint}}, func() []im.WriteResult { change(); return nil })
			}},
		} {
			t.Run(p.name+" "+c.when, func(t *testing.T) {
				t.Parallel()
				inBubble(t, func(t *testing.T) {
					ep := &endpointpkg.Endpoint{ID: bridged, DeviceType: 0x010A, SourceKey: endpointpkg.StringKey("changed"), Scope: "s"}
					b := newReachabilityBridge(t, ep)
					change := p.mount(b.Topology().FindByID(root), ep)
					rec := tracetest.New(t)
					b.AttachTracer(rec)
					var got changeSeen
					b.SetOnAttributeChange(func(context.Context, datatype.EndpointNumber, datatype.ClusterID, contract.Change) { got.hooks++ })
					m := subscription.NewManager(subscription.Config{}, nil)
					if err := b.AttachSubscriptionManager(m); err != nil {
						t.Fatal(err)
					}
					m.SetReportSender(func(_ context.Context, _ *subscription.Subscription, r subscription.Report) subscription.ReportOutcome {
						got.marks += len(r.Paths)
						got.linked = got.linked || len(r.Links) > 0
						return subscription.Sent
					})
					sub, err := m.Subscribe(subscription.SubscribeArgs{PeerNodeID: 1, SessionID: 1, MaxIntervalCeiling: 600, AttributePaths: []im.ConcreteAttributePath{{Endpoint: p.endpoint, HasEndpoint: true, Cluster: p.cluster, HasCluster: true}}})
					if err != nil {
						t.Fatal(err)
					}
					sub.EndPriming(time.Now())
					served := b.Topology().FindByID(p.endpoint)
					before := served.ClusterDataVersion(p.cluster)
					tick := func() { subscriptionseam.Of(m).Tick(context.Background(), time.Now().Add(time.Second)) }

					ctx, span := rec.StartSpan(context.Background(), contract.SpanClusterWrite, contract.SpanStart{})
					span.End()
					c.run(b, m, func() {
						change(ctx)
						if c.when == "on its own" {
							return
						}
						tick()
						if v := served.ClusterDataVersion(p.cluster); v != before || got.marks != c.early {
							t.Errorf("before the end: advanced %d, %d marks; want 0 and %d", v-before, got.marks, c.early)
						}
					})
					tick()
					got.advanced = uint32(served.ClusterDataVersion(p.cluster) - before)
					if got != c.want {
						t.Errorf("%+v, want %+v", got, c.want)
					}
				})
			})
		}
	}
}
