// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package endpoint

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	mattercore "thingfabric.dev/go-fabric/cluster/core"
	onoffsrv "thingfabric.dev/go-fabric/cluster/onoff"
	groupsdef "thingfabric.dev/go-fabric/cluster/spec/groups"
	identifydef "thingfabric.dev/go-fabric/cluster/spec/identify"
	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	scenesdef "thingfabric.dev/go-fabric/cluster/spec/scenesmanagement"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/groups"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/specbase"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// gatedLamp is an on/off light whose device can go away.
type gatedLamp struct {
	*testing.T
	light *onoffsrv.Server
	gone  atomic.Bool
	spec  Spec
}

func newGatedLamp(t *testing.T, key string) *gatedLamp {
	t.Helper()
	light, err := onoffsrv.New(onoffsrv.Config{Version: versiontest.Profile(), Features: onoffdef.FeatureLighting})
	if err != nil {
		t.Fatal(err)
	}
	l := &gatedLamp{T: t, light: light}
	l.spec = Spec{
		StableKey: StringKey(key), DeviceType: 0x0100, FriendlyName: key,
		Source:       deviceTypeSource{dt: 0x0100, servers: []contract.ClusterServer{light}},
		Availability: func() bool { return !l.gone.Load() },
	}
	return l
}

// gateRig is an assembled bridge and its dispatcher.
type gateRig struct {
	*testing.T
	ctx  context.Context
	topo *Topology
	d    *TopologyDispatcher
}

func newGateRig(t *testing.T, specs ...Spec) *gateRig {
	t.Helper()
	mgr, err := groups.NewManager(oneFabricGroupStore{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	a, err := New(newInternalFakeStore(), Config{Version: versiontest.Profile(), VendorID: 1, ProductID: 1, Groups: mgr}, nil)
	if err != nil {
		t.Fatal(err)
	}
	topo, err := a.Assemble(t.Context(), []Snapshot{{Scope: "s", Endpoints: specs}})
	if err != nil {
		t.Fatal(err)
	}
	topo.Commit()
	t.Cleanup(func() {
		for _, ep := range topo.Endpoints[2:] {
			ep.identifyServer().Close()
		}
	})
	return &gateRig{
		T: t, topo: topo, d: NewTopologyDispatcher(topo),
		ctx: contract.WithSubject(t.Context(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, FabricFiltered: true}),
	}
}

func (r *gateRig) endpoint(key string) *Endpoint {
	r.Helper()
	for _, ep := range r.topo.Endpoints {
		if renderSourceKey(ep.SourceKey) == key {
			return ep
		}
	}
	r.Fatalf("no endpoint %s", key)
	return nil
}

func (r *gateRig) invoke(key string, cluster datatype.ClusterID, cmd datatype.CommandID, fields any) im.InvokeResult {
	r.Helper()
	return r.d.Invoke(r.ctx, contract.SubjectOf(r.ctx), im.ConcreteCommandPath{Endpoint: r.endpoint(key).ID, Cluster: cluster, Command: cmd}, fields)
}

func (r *gateRig) recall(key string, scene uint8) contract.Status {
	r.Helper()
	return r.invoke(key, scenesdef.ClusterID, scenesdef.CmdRecallScene, scenesdef.RecallSceneRequest{SceneId: scene}).Status
}

// store makes the lamp's state its scene, and the scene the current one.
func (r *gateRig) store(key string, scene uint8) {
	r.Helper()
	res := r.invoke(key, scenesdef.ClusterID, scenesdef.CmdStoreScene, scenesdef.StoreSceneRequest{SceneId: scene})
	if got, _ := res.Response.(scenesdef.StoreSceneResponse); res.Status != contract.StatusSuccess || got.Status != contract.StatusSuccess {
		r.Fatalf("StoreScene on %s: %v %+v", key, res.Status, res.Response)
	}
}

// current is the lamp's current scene and whether it is valid.
func (r *gateRig) current(key string) (scene uint8, valid bool) {
	r.Helper()
	for _, srv := range ClusterServers(r.endpoint(key)) {
		if s, ok := srv.(*mattercore.ScenesManagement); ok {
			v, _ := s.MatterRead(r.ctx, scenesdef.AttrFabricSceneInfo)
			if info, _ := v.([]scenesdef.SceneInfoStruct); len(info) == 1 {
				return info[0].CurrentScene, info[0].SceneValid
			}
		}
	}
	r.Fatalf("%s serves no FabricSceneInfo", key)
	return 0, false
}

func (l *gatedLamp) set(on bool) {
	l.Helper()
	if err := l.light.SetAttributes(l.Context(), specbase.Values{onoffdef.AttrOnOff: on}); err != nil {
		l.Fatal(err)
	}
}

// TestARecallOnAnUnreachableDeviceIsRefused: RecallScene on a bridged device that is
// not reachable answers FAILURE and moves neither the device nor its current scene; what
// the bridge holds itself is served on, and the recall works again once the device is
// back.
func TestARecallOnAnUnreachableDeviceIsRefused(t *testing.T) {
	t.Parallel()
	lamp := newGatedLamp(t, "lamp")
	r := newGateRig(t, lamp.spec)
	r.store("lamp", 1) // off
	lamp.set(true)
	r.store("lamp", 2) // on, the current one

	lamp.gone.Store(true)
	if got := r.recall("lamp", 1); got != contract.StatusFailure {
		t.Errorf("RecallScene: %v, want FAILURE", got)
	}
	if scene, valid := r.current("lamp"); scene != 2 || !valid {
		t.Errorf("the current scene is %d (valid %v), want 2, valid", scene, valid)
	}
	if !lamp.light.OnOff() {
		t.Error("the refused recall switched the lamp off")
	}
	// What the request itself has wrong is answered as for a device that is there.
	if got := r.recall("lamp", 9); got != contract.StatusNotFound {
		t.Errorf("RecallScene of no scene: %v, want NOT_FOUND", got)
	}
	if got := r.recall("lamp", 255); got != contract.StatusConstraintError {
		t.Errorf("RecallScene out of range: %v, want CONSTRAINT_ERROR", got)
	}
	// The tables are the bridge's.
	r.store("lamp", 3)
	if res := r.invoke("lamp", scenesdef.ClusterID, scenesdef.CmdViewScene, scenesdef.ViewSceneRequest{SceneId: 1}); res.Status != contract.StatusSuccess {
		t.Errorf("ViewScene: %v", res.Status)
	}
	if res := r.invoke("lamp", groupsdef.ClusterID, groupsdef.CmdGetGroupMembership, groupsdef.GetGroupMembershipRequest{}); res.Status != contract.StatusSuccess {
		t.Errorf("GetGroupMembership: %v", res.Status)
	}

	lamp.gone.Store(false)
	if got := r.recall("lamp", 1); got != contract.StatusSuccess {
		t.Errorf("RecallScene of the device that is back: %v", got)
	}
	if scene, valid := r.current("lamp"); scene != 1 || !valid || lamp.light.OnOff() {
		t.Errorf("after the recall: scene %d (valid %v), on %v", scene, valid, lamp.light.OnOff())
	}
}

// TestAGroupRecallRunsOnTheReachableDevices: a recall for many endpoints leaves the one
// out whose device is not reachable.
func TestAGroupRecallRunsOnTheReachableDevices(t *testing.T) {
	t.Parallel()
	lamps := map[string]*gatedLamp{"a": newGatedLamp(t, "a"), "b": newGatedLamp(t, "b"), "c": newGatedLamp(t, "c")}
	r := newGateRig(t, lamps["a"].spec, lamps["b"].spec, lamps["c"].spec)
	for key, lamp := range lamps {
		r.store(key, 1)
		lamp.set(true)
		r.store(key, 2)
	}
	lamps["b"].gone.Store(true)
	r.d.InvokeAuthorized(r.ctx, contract.SubjectOf(r.ctx), im.WildcardCommandPath{Cluster: scenesdef.ClusterID, Command: scenesdef.CmdRecallScene}, scenesdef.RecallSceneRequest{SceneId: 1}, nil)
	for key, lamp := range lamps {
		want := uint8(1)
		if key == "b" {
			want = 2
		}
		if scene, valid := r.current(key); scene != want || !valid || lamp.light.OnOff() != (key == "b") {
			t.Errorf("%s: scene %d (valid %v), on %v; want scene %d", key, scene, valid, lamp.light.OnOff(), want)
		}
	}
}

// TestIdentifyOfAnUnreachableDeviceIsRefused: no request starts, stops or changes an
// identification the device cannot hear of; the attribute is read on.
func TestIdentifyOfAnUnreachableDeviceIsRefused(t *testing.T) {
	t.Parallel()
	lamp := newGatedLamp(t, "lamp")
	r := newGateRig(t, lamp.spec)
	at := im.ConcreteAttributePath{
		Endpoint: r.endpoint("lamp").ID, Cluster: identifydef.ClusterID, Attribute: identifydef.AttrIdentifyTime,
		HasEndpoint: true, HasCluster: true, HasAttribute: true,
	}
	requests := map[string]func() contract.Status{
		"Identify": func() contract.Status {
			return r.invoke("lamp", identifydef.ClusterID, identifydef.CmdIdentify, identifydef.IdentifyRequest{IdentifyTime: 60}).Status
		},
		"TriggerEffect": func() contract.Status {
			return r.invoke("lamp", identifydef.ClusterID, identifydef.CmdTriggerEffect, identifydef.TriggerEffectRequest{}).Status
		},
		"a write of IdentifyTime": func() contract.Status {
			res := r.d.Write(r.ctx, contract.SubjectOf(r.ctx), at, im.AttributeValue{Value: uint64(60)})
			if len(res) != 1 {
				t.Fatalf("%d results of one write", len(res))
			}
			return res[0].Status
		},
	}
	lamp.gone.Store(true)
	for name, request := range requests {
		if got := request(); got != contract.StatusFailure {
			t.Errorf("%s: %v, want FAILURE", name, got)
		}
		res := r.d.Read(r.ctx, contract.SubjectOf(r.ctx), at)
		if len(res) != 1 || res[0].Status != contract.StatusSuccess || res[0].Value.Value != uint16(0) {
			t.Errorf("IdentifyTime after the refused %s: %+v, want 0", name, res)
		}
	}
	lamp.gone.Store(false)
	for name, request := range requests {
		if got := request(); got != contract.StatusSuccess {
			t.Errorf("%s of the device that is back: %v", name, got)
		}
	}
}

// TestTheDevicesOwnServersAreNotGated: the host answers for the servers of the device.
func TestTheDevicesOwnServersAreNotGated(t *testing.T) {
	t.Parallel()
	lamp := newGatedLamp(t, "lamp")
	r := newGateRig(t, lamp.spec)
	lamp.gone.Store(true)
	if res := r.invoke("lamp", onoffdef.ClusterID, onoffdef.CmdOn, nil); res.Status != contract.StatusSuccess || !lamp.light.OnOff() {
		t.Errorf("On: %v, on %v", res.Status, lamp.light.OnOff())
	}
}

// TestAPartFollowsItsBridgedDevice: a part, at any depth, is out of reach with the device
// it belongs to, which serves the Reachable of all of them.
func TestAPartFollowsItsBridgedDevice(t *testing.T) {
	t.Parallel()
	top, part, inner := newGatedLamp(t, "top"), newGatedLamp(t, "part"), newGatedLamp(t, "inner")
	// A part states no reachability of its own.
	part.spec.Availability, inner.spec.Availability = nil, nil
	part.spec.Parts = []Spec{inner.spec}
	top.spec.Parts = []Spec{part.spec}
	r := newGateRig(t, top.spec)
	for _, key := range []string{"top", "part", "inner"} {
		r.store(key, 1)
	}
	for _, step := range []struct {
		gone bool
		want contract.Status
	}{{true, contract.StatusFailure}, {false, contract.StatusSuccess}} {
		top.gone.Store(step.gone)
		for _, key := range []string{"top", "part", "inner"} {
			if got := r.recall(key, 1); got != step.want {
				t.Errorf("device gone %v: RecallScene on %s: %v, want %v", step.gone, key, got, step.want)
			}
		}
	}
}

// TestTheHostsGateStandsInForReachable: a host's own rule decides, with the status it
// names, whatever Reachable says; a part's own goes before the one of its device.
func TestTheHostsGateStandsInForReachable(t *testing.T) {
	t.Parallel()
	top, part, own := newGatedLamp(t, "top"), newGatedLamp(t, "part"), newGatedLamp(t, "own")
	var refuse atomic.Bool
	top.spec.DeviceGate = func(ctx context.Context) error {
		if contract.SubjectOf(ctx).Fabric != 1 {
			t.Error("the gate does not see who asks")
		}
		if refuse.Load() {
			return contract.StatusError{Status: contract.StatusBusy}
		}
		return nil
	}
	own.spec.DeviceGate = func(context.Context) error { return errors.New("never") }
	top.spec.Parts = []Spec{part.spec, own.spec}
	r := newGateRig(t, top.spec)
	for _, key := range []string{"top", "part", "own"} {
		r.store(key, 1)
	}
	top.gone.Store(true)
	for _, step := range []struct {
		refuse bool
		want   contract.Status
	}{{false, contract.StatusSuccess}, {true, contract.StatusBusy}} {
		refuse.Store(step.refuse)
		for _, key := range []string{"top", "part"} {
			if got := r.recall(key, 1); got != step.want {
				t.Errorf("the gate refuses %v: RecallScene on %s: %v, want %v", step.refuse, key, got, step.want)
			}
		}
		if got := r.recall("own", 1); got != contract.StatusFailure {
			t.Errorf("RecallScene on a part with a gate of its own: %v, want FAILURE", got)
		}
	}
}

// TestReachableSetOnTheEndpointGates: an endpoint without an availability probe follows
// what was set on it.
func TestReachableSetOnTheEndpointGates(t *testing.T) {
	t.Parallel()
	lamp := newGatedLamp(t, "lamp")
	lamp.spec.Availability = nil
	r := newGateRig(t, lamp.spec)
	r.store("lamp", 1)
	r.endpoint("lamp").SetReachable(t.Context(), false)
	if got := r.recall("lamp", 1); got != contract.StatusFailure {
		t.Errorf("RecallScene: %v, want FAILURE", got)
	}
	r.endpoint("lamp").SetReachable(t.Context(), true)
	if got := r.recall("lamp", 1); got != contract.StatusSuccess {
		t.Errorf("RecallScene of the device that is back: %v", got)
	}
}
