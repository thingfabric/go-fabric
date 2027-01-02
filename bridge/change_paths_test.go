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
	"thingfabric.dev/go-fabric/internal/versiontest"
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
// hook heard it and the span its report links to: "change", or the "commit" of
// the command or write around it.
type changeSeen struct {
	advanced     uint32
	marks, hooks int
	linked       string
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
}

// TestEveryChangePathHoldsAdvancesAndMarks pins, for each way a change reaches
// the subscriptions, one advance and its marks, held while a command or a write
// runs, and one link: to the change, or to the command or write that held it.
// The ways differ in two points: only a server that names its changes reaches
// the host's hook, and a server with a version of its own advances none here.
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
				return func(ctx context.Context) { srv.value.Add(1); srv.version.Add(1); srv.fireFrom(ctx) }
			},
			outside: changeSeen{0, 2, 0, "change"}, invoke: changeSeen{0, 2, 0, "commit"}, write: changeSeen{0, 2, 0, "commit"},
		},
		{
			name: "a server that names its changes", endpoint: bridged, cluster: onoffdef.ClusterID,
			mount: func(_, ep *endpointpkg.Endpoint) func(context.Context) {
				srv := &namedServer{valueServer: valueServer{cluster: onoffdef.ClusterID}}
				ep.Source = appDevice{deviceType: 0x010A, servers: []contract.ClusterServer{srv}}
				return func(ctx context.Context) { srv.changes.NotifyUnstated(ctx, contract.OriginHostSet, 0, 0x4001) }
			},
			outside: changeSeen{1, 2, 1, "change"}, invoke: changeSeen{1, 2, 1, "commit"}, write: changeSeen{1, 2, 1, "commit"},
		},
		{
			name: "a source that pushes", endpoint: bridged, cluster: tempdef.ClusterID,
			mount: func(_, ep *endpointpkg.Endpoint) func(context.Context) {
				srv := &valueServer{cluster: tempdef.ClusterID, attrs: []datatype.AttributeID{tempdef.AttrMeasuredValue}}
				n := serve(ep, srv)
				return func(ctx context.Context) { srv.value.Add(1); n.fireFrom(ctx) }
			},
			outside: changeSeen{1, 1, 0, "change"}, invoke: changeSeen{1, 1, 0, "commit"}, write: changeSeen{1, 1, 0, "commit"},
		},
		{
			name: "a quieter attribute's change ahead of its report", endpoint: bridged, cluster: ccdef.ClusterID,
			mount: func(_, ep *endpointpkg.Endpoint) func(context.Context) {
				srv := &colourServer{}
				ep.Source = appDevice{deviceType: 0x010A, servers: []contract.ClusterServer{srv}}
				return func(ctx context.Context) { srv.ChangedUnstated(ctx, contract.OriginHostSet, ccdef.AttrCurrentHue) }
			},
			outside: changeSeen{1, 0, 0, ""}, invoke: changeSeen{1, 0, 0, ""}, write: changeSeen{1, 0, 0, ""},
		},
		{
			name: "a quieter attribute a source pushes", endpoint: bridged, cluster: lvldef.ClusterID,
			mount: func(_, ep *endpointpkg.Endpoint) func(context.Context) {
				srv := &valueServer{cluster: lvldef.ClusterID, attrs: []datatype.AttributeID{lvldef.AttrCurrentLevel}}
				n := serve(ep, srv)
				return func(ctx context.Context) { srv.value.Add(1); n.fireFrom(ctx) }
			},
			outside: changeSeen{1, 1, 0, "change"}, invoke: changeSeen{1, 1, 0, "commit"}, write: changeSeen{1, 1, 0, "commit"},
		},
	} {
		for _, c := range []struct {
			when string
			want changeSeen
			// run runs change as when says; commit is the command's or the
			// write's context.
			run func(commit context.Context, b *Bridge, m *subscription.Manager, change func())
		}{
			{"on its own", p.outside, func(_ context.Context, _ *Bridge, _ *subscription.Manager, change func()) { change() }},
			{"while a command runs", p.invoke, func(commit context.Context, b *Bridge, m *subscription.Manager, change func()) {
				key := invokedCluster{p.endpoint, p.cluster}
				b.wiring.beginInvoke(key)
				change()
				b.reportCommandChange(commit, b.Topology(), m, key, b.wiring.endInvoke(key))
			}},
			{"while a write is applied", p.write, func(commit context.Context, b *Bridge, _ *subscription.Manager, change func()) {
				b.holdWrite(commit, writeScope{endpoints: []datatype.EndpointNumber{p.endpoint}}, func(context.Context) []im.WriteResult { change(); return nil })
			}},
		} {
			t.Run(p.name+" "+c.when, func(t *testing.T) {
				t.Parallel()
				inBubble(t, func(t *testing.T) {
					ep := &endpointpkg.Endpoint{Version: versiontest.Profile(), ID: bridged, DeviceType: 0x010A, SourceKey: endpointpkg.StringKey("changed"), Scope: "s"}
					b := newReachabilityBridge(t, ep)
					change := p.mount(b.Topology().FindByID(root), ep)
					rec := tracetest.New(t)
					b.AttachTracer(rec)
					var got changeSeen
					ctx, span := rec.StartSpan(context.Background(), contract.SpanClusterWrite, contract.SpanStart{})
					span.End()
					commit, span := rec.StartSpan(context.Background(), contract.SpanClusterWrite, contract.SpanStart{})
					span.End()
					changeID, _ := tracetest.SpanFromContext(ctx)
					commitID, _ := tracetest.SpanFromContext(commit)
					spans := map[int]string{changeID: "change", commitID: "commit"}
					b.SetOnAttributeChange(func(context.Context, datatype.EndpointNumber, datatype.ClusterID, contract.Change) { got.hooks++ })
					m := subscription.NewManager(subscription.Config{Version: versiontest.Profile()}, nil)
					if err := b.AttachSubscriptionManager(m); err != nil {
						t.Fatal(err)
					}
					m.SetReportSender(func(_ context.Context, _ *subscription.Subscription, r subscription.Report) {
						got.marks += len(r.Paths)
						for _, l := range r.Links {
							id, _ := tracetest.SpanFromContext(l)
							got.linked += spans[id]
						}
					})
					sub, err := m.Subscribe(subscription.SubscribeArgs{PeerNodeID: 1, SessionID: 1, MaxIntervalCeiling: 600, AttributePaths: []im.ConcreteAttributePath{{Endpoint: p.endpoint, HasEndpoint: true, Cluster: p.cluster, HasCluster: true}}})
					if err != nil {
						t.Fatal(err)
					}
					sub.EndPriming(time.Now())
					served := b.Topology().FindByID(p.endpoint)
					before := served.ClusterDataVersion(p.cluster)
					tick := func() { subscriptionseam.Of(m).Tick(context.Background(), time.Now().Add(time.Second)) }

					c.run(commit, b, m, func() {
						change(ctx)
						if c.when == "on its own" {
							return
						}
						tick()
						if v := served.ClusterDataVersion(p.cluster); v != before || got.marks != 0 {
							t.Errorf("before the end: advanced %d, %d marks; want none", v-before, got.marks)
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

// TestAChangeThatNamesNoAttributeAdvancesOnce: a root server without reportable
// attributes that tells something changed advances its version, inside a command
// at the command's end.
func TestAChangeThatNamesNoAttributeAdvancesOnce(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b := newReachabilityBridge(t, &endpointpkg.Endpoint{Version: versiontest.Profile(), ID: 7, DeviceType: 0x010A, SourceKey: endpointpkg.StringKey("beside"), Scope: "s"})
		root := b.Topology().FindByID(0)
		srv := &struct {
			valueServer
			hostNotifier
		}{valueServer: valueServer{cluster: onoffdef.ClusterID}}
		root.PublishClusterServers([]contract.ClusterServer{srv})
		m := subscription.NewManager(subscription.Config{Version: versiontest.Profile()}, nil)
		if err := b.AttachSubscriptionManager(m); err != nil {
			t.Fatal(err)
		}
		before := root.ClusterDataVersion(onoffdef.ClusterID)
		advanced := func(want datatype.DataVersion, when string) {
			t.Helper()
			if got := root.ClusterDataVersion(onoffdef.ClusterID) - before; got != want {
				t.Errorf("%s: advanced %d, want %d", when, got, want)
			}
		}
		srv.fire()
		advanced(1, "on its own")
		key := invokedCluster{0, onoffdef.ClusterID}
		b.wiring.beginInvoke(key)
		srv.fire()
		srv.fire()
		advanced(1, "inside the command")
		b.reportCommandChange(t.Context(), b.Topology(), m, key, b.wiring.endInvoke(key))
		advanced(2, "after the command")
	})
}
