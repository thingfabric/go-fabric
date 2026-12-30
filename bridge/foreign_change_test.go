// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"
	"sync"
	"testing"
	"time"

	demdef "thingfabric.dev/go-fabric/cluster/spec/deviceenergymanagement"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/internal/subscriptionseam"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// newerAppliance is a host's DeviceEnergyManagement server that serves
// EsaState and the PowerRangeAdjustment only the next version has, and tells
// of a change of any attribute.
type newerAppliance struct {
	tell func(context.Context, contract.Change)
}

func (*newerAppliance) MatterDescribe() contract.ClusterDescription {
	ids := []datatype.AttributeID{demdef.AttrEsaState, demdef.AttrPowerRangeAdjustment}
	return contract.ClusterDescription{ID: demdef.ClusterID, Attributes: ids, Reportable: ids}
}

func (*newerAppliance) MatterRead(context.Context, datatype.AttributeID) (any, bool) {
	return uint8(1), true
}

func (*newerAppliance) MatterWrite(context.Context, datatype.AttributeID, any) ([]datatype.AttributeID, error) {
	return nil, nil
}

func (*newerAppliance) MatterInvoke(context.Context, datatype.CommandID, any) (any, error) {
	return nil, nil
}

func (s *newerAppliance) OnAttributeChange(fn func(context.Context, contract.Change)) func() {
	s.tell = fn
	return func() {}
}

// TestAChangeOfAForeignAttributeIsNotReported: a host that tells a live
// subscription of a change of an attribute the node's version does not have,
// alone or beside one it has, gets a report item for the latter only, whether
// the subscription names the cluster or the attribute.
func TestAChangeOfAForeignAttributeIsNotReported(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		srv := &newerAppliance{}
		h := newAppHarness(t, appDevice{deviceType: 0x050D, servers: []contract.ClusterServer{srv}})
		h.allowAll()
		ep := datatype.EndpointNumber(h.endpoints[0x050D])
		cluster := im.ConcreteAttributePath{HasEndpoint: true, HasCluster: true, Endpoint: ep, Cluster: demdef.ClusterID}
		foreign := attributeOf(ep, demdef.ClusterID, demdef.AttrPowerRangeAdjustment)
		var mu sync.Mutex // the engine reports each subscription on a goroutine of its own
		var reports []im.AttributeReport
		var foreignMarks int
		mgr := newSpiedManager(subscription.Config{Version: versiontest.Profile()}, func(ctx context.Context, sub *subscription.Subscription, paths []im.ConcreteAttributePath) {
			mu.Lock()
			defer mu.Unlock()
			for _, p := range paths {
				if p.Attribute == demdef.AttrPowerRangeAdjustment {
					foreignMarks++
				}
			}
			target := subTarget{subject: contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: h.fabric, NodeID: harnessControllerNodeID}}
			reports = append(reports, h.bridge.subscriptionAttributeReports(ctx, h.bridge.requestDispatcher(), target, sub, paths)...)
		}, nil)
		for i, path := range []im.ConcreteAttributePath{cluster, foreign} {
			if _, err := mgr.Subscribe(subscription.SubscribeArgs{
				FabricIndex: h.fabric, PeerNodeID: harnessControllerNodeID, SessionID: datatype.SessionID(i + 1), MaxIntervalCeiling: 60,
				AttributePaths: []im.ConcreteAttributePath{path},
			}); err != nil {
				t.Fatal(err)
			}
		}
		attachSpied(h.bridge, mgr)
		for i, change := range [][]datatype.AttributeID{{demdef.AttrPowerRangeAdjustment}, {demdef.AttrPowerRangeAdjustment, demdef.AttrEsaState}} {
			srv.tell(context.Background(), contract.Change{Attributes: change})
			subscriptionseam.Of(mgr).Tick(context.Background(), time.Now().Add(time.Duration(i+1)*10*time.Second))
			if len(reports) != i {
				t.Fatalf("after a change of %v: reports %+v, want %d", change, reports, i)
			}
		}
		if reports[0].Path.Attribute != demdef.AttrEsaState || reports[0].IsStatus {
			t.Errorf("reported %+v, want EsaState", reports[0])
		}
		if foreignMarks == 0 {
			t.Error("the change never reached a subscription: the test compares nothing")
		}
	})
}

// TestAForeignEventInTheLogIsNotServed: a record of an event the node's version
// does not have reaches no reader, even when a host put it into the log itself.
func TestAForeignEventInTheLogIsNotServed(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		h := newAppHarness(t, appDevice{deviceType: 0x050D, servers: []contract.ClusterServer{&newerAppliance{}}})
		h.allowAll()
		ep := datatype.EndpointNumber(h.endpoints[0x050D])
		const vendor = 0xFFF1_0001
		for _, id := range []datatype.EventID{demdef.EventPowerRangeAdjustStart, vendor} {
			if _, ok := h.bridge.EventLog().AppendRecord(im.EventRecord{Endpoint: ep, Cluster: demdef.ClusterID, EventID: id}); !ok {
				t.Fatalf("event 0x%X not logged", id)
			}
		}
		d := h.bridge.requestDispatcher()
		auth := h.bridge.eventReadAuthorizer(d, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: h.fabric, NodeID: harnessControllerNodeID})
		_, got := im.NewEventReports(t.Context(), auth, h.bridge.EventLog(), []im.ConcreteEventPath{{HasEndpoint: true, Endpoint: ep}}, nil)
		if len(got) != 1 || got[0].Path.Event != vendor {
			t.Errorf("a wildcard read serves %+v, want the vendor's event alone", got)
		}
	})
}
