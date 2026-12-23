// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node_test

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	userlabeldef "thingfabric.dev/go-fabric/cluster/spec/userlabel"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/endpoint"
	epmem "thingfabric.dev/go-fabric/endpoint/memstore"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/specbase"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/store/memstore"
)

// TestBridgedUserLabelHostChangeOwedUntilTheStop (review II,
// R2-P6-store-2416): a host's change of a bridged UserLabel list that the
// store refuses is owed — written again when the node stops — as every
// other nonvolatile change is, so the list served is the one a restart
// restores.
func TestBridgedUserLabelHostChangeOwedUntilTheStop(t *testing.T) {
	t.Parallel()
	st := &refusingKeys{Port: memstore.New(), keys: []string{"bridged_user_label."}}
	cfg := minimalConfig(nil)
	cfg.Store = node.StorePorts{Credentials: st, Endpoints: epmem.New()}
	tc := nvCase{key: "light", build: func(t *testing.T, key string) node.Endpoint {
		t.Helper()
		d, err := device.NewOnOffLight(context.Background(), device.Options{StableKey: endpoint.StringKey(key), Name: key}, userlabeldef.Declare{})
		if err != nil {
			t.Fatal(err)
		}
		return d
	}}
	n, ep := nvRun(t, cfg, tc)
	var setter specserver.AttributeSetter
	for _, srv := range endpoint.ClusterServers(n.Bridge().Topology().FindByID(ep)) {
		if srv.MatterDescribe().ID == userlabeldef.ClusterID {
			setter, _ = srv.(specserver.AttributeSetter)
		}
	}
	if setter == nil {
		t.Fatal("no UserLabel server")
	}
	st.refuse.Store(true)
	if err := setter.SetAttributes(context.Background(), specbase.Values{userlabeldef.AttrLabelList: spec.List[userlabeldef.LabelStruct]{{Label: "room", Value: "hall"}}}); err != nil {
		t.Fatal(err)
	}
	served := dispatchRead(t, n, attrPath(ep, userlabeldef.ClusterID, userlabeldef.AttrLabelList))
	st.refuse.Store(false)
	if err := n.Stop(t.Context()); err != nil {
		t.Fatal(err)
	}
	again, ep := nvRun(t, cfg, tc)
	if got := dispatchRead(t, again, attrPath(ep, userlabeldef.ClusterID, userlabeldef.AttrLabelList)); got != served {
		t.Errorf("LabelList after the restart %s, served %s before it", got, served)
	}
}

// TestHostChangeDuringARefusedWriteStays: a host's change that falls into a
// controller's write of the same value, which the server then refuses, is what
// the store holds — for an attribute and for a bridged UserLabel list alike.
func TestHostChangeDuringARefusedWriteStays(t *testing.T) {
	t.Parallel()
	st := memstore.New()
	cfg := minimalConfig(nil)
	cfg.Store = node.StorePorts{Credentials: st, Endpoints: epmem.New()}
	tc := nvCase{key: "light", build: func(t *testing.T, key string) node.Endpoint {
		t.Helper()
		d, err := device.NewOnOffLight(context.Background(), device.Options{StableKey: endpoint.StringKey(key), Name: key}, userlabeldef.Declare{})
		if err != nil {
			t.Fatal(err)
		}
		return d
	}}
	n, ep := nvRun(t, cfg, tc)
	top := n.Bridge().Topology()
	labels := func(value string) spec.List[userlabeldef.LabelStruct] {
		return spec.List[userlabeldef.LabelStruct]{{Label: "room", Value: value}}
	}
	for name, c := range map[string]struct {
		cluster          datatype.ClusterID
		attribute        datatype.AttributeID
		controller, host any
	}{
		"attribute":  {onoffdef.ClusterID, onoffdef.AttrStartUpOnOff, uint64(onoffdef.StartUpOnOffOn), onoffdef.StartUpOnOffToggle},
		"label list": {userlabeldef.ClusterID, userlabeldef.AttrLabelList, labels("controller"), labels("host")},
	} {
		var srv contract.ClusterServer
		for _, s := range endpoint.ClusterServers(top.FindByID(ep)) {
			if s.MatterDescribe().ID == c.cluster {
				srv = s
			}
		}
		done, err := top.Persister.PersistWrite(t.Context(), top.FindByID(ep), srv, c.attribute, im.AttributeValue{Value: c.controller})
		if err != nil || done == nil {
			t.Fatalf("%s: PersistWrite: %v, kept %v", name, err, done != nil)
		}
		if err := srv.(specserver.AttributeSetter).SetAttributes(context.Background(), specbase.Values{c.attribute: c.host}); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		done(false)
	}
	want := map[string]string{}
	paths := map[string]im.ConcreteAttributePath{
		"attribute":  attrPath(ep, onoffdef.ClusterID, onoffdef.AttrStartUpOnOff),
		"label list": attrPath(ep, userlabeldef.ClusterID, userlabeldef.AttrLabelList),
	}
	for name, path := range paths {
		want[name] = dispatchRead(t, n, path)
	}
	if err := n.Stop(t.Context()); err != nil {
		t.Fatal(err)
	}
	again, _ := nvRun(t, cfg, tc)
	for name, path := range paths {
		if got := dispatchRead(t, again, path); got != want[name] {
			t.Errorf("%s after the restart %s, served %s before it", name, got, want[name])
		}
	}
}
