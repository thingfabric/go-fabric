// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridge

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/cluster/onoff"
	"thingfabric.dev/go-fabric/cluster/spec"
	descdef "thingfabric.dev/go-fabric/cluster/spec/descriptor"
	doorlockdef "thingfabric.dev/go-fabric/cluster/spec/doorlock"
	gencommdef "thingfabric.dev/go-fabric/cluster/spec/generalcommissioning"
	levelcontroldef "thingfabric.dev/go-fabric/cluster/spec/levelcontrol"
	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	otaprov "thingfabric.dev/go-fabric/cluster/spec/otasoftwareupdateprovider"
	otareq "thingfabric.dev/go-fabric/cluster/spec/otasoftwareupdaterequestor"
	pushav "thingfabric.dev/go-fabric/cluster/spec/pushavstreamtransport"
	wpdef "thingfabric.dev/go-fabric/cluster/spec/webrtctransportprovider"
	wrdef "thingfabric.dev/go-fabric/cluster/spec/webrtctransportrequestor"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/internal/pairsignal"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/tlv"
	"thingfabric.dev/go-fabric/transport"
)

// hostStub is an OnOff server that holds no state of its own: every read
// asks the host, and counts.
type hostStub struct {
	reads atomic.Int32
}

func (h *hostStub) MatterDescribe() contract.ClusterDescription {
	return contract.ClusterDescription{ID: onoffdef.ClusterID}
}

func (h *hostStub) MatterRead(context.Context, datatype.AttributeID) (any, bool) {
	h.reads.Add(1)
	return false, true
}

func (h *hostStub) MatterWrite(context.Context, datatype.AttributeID, any) ([]datatype.AttributeID, error) {
	return nil, nil
}

func (h *hostStub) MatterInvoke(context.Context, datatype.CommandID, any) (any, error) {
	return nil, nil
}

func concrete(ep datatype.EndpointNumber, c datatype.ClusterID, a datatype.AttributeID) im.ConcreteAttributePath {
	return im.ConcreteAttributePath{Endpoint: ep, Cluster: c, Attribute: a, HasEndpoint: true, HasCluster: true, HasAttribute: true}
}

// serveBare installs a topology of bare endpoints with the given servers
// on b.
func serveBare(b *Bridge, servers map[datatype.EndpointNumber][]contract.ClusterServer) {
	topo := &endpoint.Topology{Version: versiontest.Profile()}
	for id, srvs := range servers {
		ep := &endpoint.Endpoint{Version: versiontest.Profile(), ID: id}
		ep.PublishClusterServers(srvs)
		topo.Endpoints = append(topo.Endpoints, ep)
	}
	b.mu.Lock()
	b.topology = topo
	b.mu.Unlock()
}

// TestCommandTargets: the attribute each named command implies, read
// before it runs from a server that holds its state — Toggle's opposite —
// and each concretely written scalar; none for an unknown command, an
// endpoint not served, a server that asks the host (which is not read at
// all), a wildcard write or a write of a struct.
func TestCommandTargets(t *testing.T) {
	t.Parallel()
	b := newStartedBridge(t)
	lamp, err := onoff.New(onoff.Config{Version: versiontest.Profile(), Features: onoffdef.FeatureLighting, Bridged: true})
	if err != nil {
		t.Fatal(err)
	}
	host := &hostStub{}
	serveBare(b, map[datatype.EndpointNumber][]contract.ClusterServer{1: {lamp}, 3: {host}})
	inv := func(ep datatype.EndpointNumber, c datatype.ClusterID, cmd datatype.CommandID, f any) im.CommandInvocation {
		return im.CommandInvocation{Path: im.ConcreteCommandPath{Endpoint: ep, Cluster: c, Command: cmd}, Fields: f}
	}
	req := im.InvokeRequest{Invokes: []im.CommandInvocation{
		inv(1, onoffdef.ClusterID, onoffdef.CmdToggle, nil),
		inv(3, onoffdef.ClusterID, onoffdef.CmdOn, nil), // the host's: not read
		inv(9, onoffdef.ClusterID, onoffdef.CmdOn, nil), // not served
		inv(1, doorlockdef.ClusterID, doorlockdef.CmdLockDoor, nil),
		inv(1, levelcontroldef.ClusterID, levelcontroldef.CmdMoveToLevel, &levelcontroldef.MoveToLevelRequest{Level: 128}), // no such server
	}}
	if got := b.invokeTargets(context.Background(), req); got != nil {
		t.Fatalf("targets without a recorder: %v", got)
	}
	b.gate.setPairingSink(func(pairsignal.Event) {})
	got := b.invokeTargets(context.Background(), req)
	if tg := got[0]; tg == nil || tg.Before != "false" || tg.Expect != "true" || tg.Cluster != uint32(onoffdef.ClusterID) {
		t.Errorf("Toggle: %+v", tg)
	}
	if len(got) != 1 {
		t.Errorf("targets %v, want one", got)
	}
	for _, c := range []struct {
		cmd    datatype.CommandID
		fields any
		want   string
	}{
		{onoffdef.CmdOff, nil, "false"},
		{onoffdef.CmdOn, nil, "true"},
		{levelcontroldef.CmdMoveToLevel, levelcontroldef.MoveToLevelRequest{Level: 7}, "7"},
		{levelcontroldef.CmdMoveToLevel, &levelcontroldef.MoveToLevelRequest{Level: 6}, "6"},
		{levelcontroldef.CmdMoveToLevelWithOnOff, levelcontroldef.MoveToLevelWithOnOffRequest{Level: 8}, "8"},
		{levelcontroldef.CmdMoveToLevelWithOnOff, &levelcontroldef.MoveToLevelWithOnOffRequest{Level: 9}, "9"},
	} {
		cluster := onoffdef.ClusterID
		if c.fields != nil {
			cluster = levelcontroldef.ClusterID
		}
		if _, want, ok := commandTarget(cluster, c.cmd, c.fields); !ok || want != c.want {
			t.Errorf("commandTarget(%v, %v) = %q %v, want %q", cluster, c.cmd, want, ok, c.want)
		}
	}
	if _, _, ok := commandTarget(levelcontroldef.ClusterID, levelcontroldef.CmdMoveToLevel, (*levelcontroldef.MoveToLevelRequest)(nil)); ok {
		t.Error("a nil MoveToLevel has a target")
	}
	if _, _, ok := commandTarget(levelcontroldef.ClusterID, levelcontroldef.CmdMoveToLevelWithOnOff, (*levelcontroldef.MoveToLevelWithOnOffRequest)(nil)); ok {
		t.Error("a nil MoveToLevelWithOnOff has a target")
	}

	wreq := im.WriteRequest{Writes: []im.AttributeWrite{
		{Path: concrete(1, onoffdef.ClusterID, onoffdef.AttrOnTime), Value: im.AttributeValue{Value: uint16(9)}},
		{Path: concrete(1, onoffdef.ClusterID, onoffdef.AttrOnOff), Value: im.AttributeValue{IsNull: true}},
		{Path: im.ConcreteAttributePath{Cluster: onoffdef.ClusterID, Attribute: onoffdef.AttrOnTime, HasCluster: true, HasAttribute: true}, Value: im.AttributeValue{Value: uint16(1)}},
		{Path: concrete(1, onoffdef.ClusterID, onoffdef.AttrOffWaitTime), Value: im.AttributeValue{Value: []int{1}}},
		{Path: concrete(3, onoffdef.ClusterID, onoffdef.AttrOnTime), Value: im.AttributeValue{Value: uint16(2)}}, // the host's
		{Path: concrete(1, onoffdef.ClusterID, 0x7777), Value: im.AttributeValue{Value: uint16(2)}},              // unreadable
	}}
	wt := b.writeTargets(context.Background(), wreq)
	if tg := wt[0]; tg == nil || tg.Before != "0" || tg.Expect != "9" {
		t.Errorf("OnTime: %+v", tg)
	}
	if tg := wt[1]; tg == nil || tg.Before != "false" || tg.Expect != "null" {
		t.Errorf("OnOff null: %+v", tg)
	}
	if len(wt) != 2 {
		t.Errorf("write targets %v, want two", wt)
	}
	if n := host.reads.Load(); n != 0 {
		t.Errorf("a server that asks the host was read %d times", n)
	}
	b.mu.Lock()
	b.topology = nil
	b.mu.Unlock()
	if _, ok := b.heldCanon(context.Background(), 1, onoffdef.ClusterID, onoffdef.AttrOnOff); ok {
		t.Error("a read without a topology")
	}
}

// TestSignalInvokeAndWrite: each answered element is one Interaction
// with the origin, handler time and text the trace marked, the payload's
// field names and size with the DoorLock PinCode (isSecret) redacted,
// and the answer's summary.
func TestSignalInvokeAndWrite(t *testing.T) {
	t.Parallel()
	b := newStartedBridge(t)
	var (
		mu  sync.Mutex
		got []pairsignal.Event
	)
	sink := func(e pairsignal.Event) { mu.Lock(); got = append(got, e); mu.Unlock() }
	subject := contract.Subject{Fabric: 2, NodeID: 0xB001}
	if ctx, tr := b.commandTrace(context.Background()); tr != nil || ctx == nil {
		t.Fatal("a trace without a recorder")
	}
	b.gate.setPairingSink(sink)
	ctx, tr := b.commandTrace(context.Background())
	if tr == nil {
		t.Fatal("no trace with a recorder")
	}
	pairsignal.Enter(ctx, 0)
	pairsignal.MarkHandlerError(ctx, 1, uint32(doorlockdef.ClusterID), uint32(doorlockdef.CmdLockDoor), pairsignal.OriginHost, true, "motor jammed")
	pairsignal.Answered(ctx, 1)
	pairsignal.Enter(ctx, 1)
	pairsignal.Answered(ctx, 1)
	pin := []byte("135792")
	req := im.InvokeRequest{Invokes: []im.CommandInvocation{
		{Path: im.ConcreteCommandPath{Endpoint: 1, Cluster: doorlockdef.ClusterID, Command: doorlockdef.CmdLockDoor}, Fields: doorlockdef.LockDoorRequest{PinCode: &pin}},
		{Path: im.ConcreteCommandPath{Endpoint: 1, Cluster: 0xFFF1FC00, Command: 1}, Fields: nil},
	}}
	resp := im.InvokeResponse{Responses: []im.InvokeResponseEntry{
		{Path: im.ConcreteCommandPath{Endpoint: 1, Cluster: doorlockdef.ClusterID, Command: doorlockdef.CmdLockDoor}, IsStatus: true, Status: im.StatusIB{Status: contract.StatusFailure, HasClusterStatus: true, ClusterStatus: 3}},
		{Path: im.ConcreteCommandPath{Endpoint: 1, Cluster: 0xFFF1FC00, Command: 1}, HasResponse: true, Response: struct{}{}},
	}}
	b.signalInvoke(nil, subject, 7, req, resp, nil)
	b.signalInvoke(tr, subject, 7, req, resp, nil)
	// Two data elements on one attribute in one Write: each keeps its own
	// mark, its own payload and its own target.
	wctx, wtr := b.commandTrace(context.Background())
	pairsignal.Enter(wctx, 0)
	pairsignal.MarkHandlerError(wctx, 1, uint32(onoffdef.ClusterID), uint32(onoffdef.AttrOnTime), pairsignal.OriginHost, true, "first refused")
	pairsignal.Answered(wctx, 1)
	pairsignal.Enter(wctx, 1)
	pairsignal.Answered(wctx, 1)
	onTime := concrete(1, onoffdef.ClusterID, onoffdef.AttrOnTime)
	wreq := im.WriteRequest{Writes: []im.AttributeWrite{{Path: onTime, Value: im.AttributeValue{Value: uint16(8)}}, {Path: onTime, Value: im.AttributeValue{Value: uint16(9)}}}}
	wresp := im.WriteResponse{Responses: []im.AttributeStatus{{Path: onTime, Status: im.StatusIB{Status: contract.StatusFailure}}, {Path: onTime, Status: im.StatusIB{Status: contract.StatusSuccess}}}}
	b.signalWrite(nil, subject, 7, wreq, wresp, nil)
	b.signalWrite(wtr, subject, 7, wreq, wresp, map[int]*pairsignal.Target{1: {Before: "5", Expect: "9"}})
	mu.Lock()
	defer mu.Unlock()
	if len(got) != 4 {
		t.Fatalf("events %+v, want four", got)
	}
	lock := got[0]
	if lock.Kind != pairsignal.Interaction || lock.Origin != pairsignal.OriginHost || !lock.HostError || lock.DebugText != "motor jammed" ||
		lock.FabricIndex != 2 || lock.ClusterCode == nil || *lock.ClusterCode != 3 {
		t.Errorf("lock %+v", lock)
	}
	p, _ := lock.Payloads()
	if p == nil || len(p.Fields) != 1 || p.Fields[0] != "PinCode" || p.Size == 0 || len(p.Scrubbed) == 0 ||
		strings.Contains(p.Value, "135792") || strings.Contains(string(p.Scrubbed), "135792") {
		t.Errorf("lock payload %+v", p)
	}
	if unknown := got[1]; unknown.Origin != "" {
		t.Errorf("an unmodelled command %+v", unknown)
	} else if req, answer := unknown.Payloads(); req != nil || answer != nil {
		t.Errorf("an unmodelled command's payloads %+v %+v", req, answer)
	}
	first, second := got[2], got[3]
	if first.Origin != pairsignal.OriginHost || first.DebugText != "first refused" || first.Target != nil {
		t.Errorf("first element %+v", first)
	}
	if second.Origin != "" || second.HostError || second.DebugText != "" || second.Target == nil || second.Target.Expect != "9" {
		t.Errorf("second element %+v", second)
	}
	if fp, _ := first.Payloads(); fp == nil || fp.Value != "8" {
		t.Errorf("first payload %+v", fp)
	}
	if sp, _ := second.Payloads(); sp == nil || sp.Fields[0] != "OnTime" || sp.Value != "9" {
		t.Errorf("second payload %+v", sp)
	}
}

// TestSignalRefusedAndNamed: a whole-request refusal names its endpoints
// and lateness; a request of no fabric names none; the helpers collect
// concrete endpoints once — built only with a recorder — and tell which
// PartsLists a report carries and a subscription covers.
func TestSignalRefusedAndNamed(t *testing.T) {
	t.Parallel()
	b := newStartedBridge(t)
	var (
		mu  sync.Mutex
		got []pairsignal.Event
	)
	one := func() []uint16 { return []uint16{1} }
	built := 0
	counted := func() []uint16 { built++; return []uint16{1} }
	b.signalRefused(pairsignal.OpInvoke, 1, contract.StatusTimeout, pairsignal.OriginTimed, counted, time.Second)
	b.signalEndpointsNamed(pairsignal.OpRead, 1, counted)
	if built != 0 {
		t.Errorf("endpoints built %d times without a recorder", built)
	}
	b.gate.setPairingSink(func(e pairsignal.Event) { mu.Lock(); got = append(got, e); mu.Unlock() })
	b.signalRefused(pairsignal.OpInvoke, 1, contract.StatusTimeout, pairsignal.OriginTimed, one, time.Second)
	b.signalRefused(pairsignal.OpInvoke, 1, contract.StatusTimeout, pairsignal.OriginTimed, func() []uint16 { return nil }, 0)
	b.signalEndpointsNamed(pairsignal.OpRead, 1, counted) // session 1 has no fabric
	mu.Lock()
	if len(got) != 1 || got[0].Kind != pairsignal.InteractionRefused || got[0].Duration != time.Second || got[0].Origin != pairsignal.OriginTimed {
		t.Errorf("events %+v", got)
	}
	mu.Unlock()
	if built != 0 {
		t.Errorf("endpoints built %d times for a session of no fabric", built)
	}
	parts := im.ConcreteAttributePath{Cluster: descdef.ClusterID, Attribute: descdef.AttrPartsList, HasCluster: true, HasAttribute: true}
	paths := []im.ConcreteAttributePath{concrete(3, onoffdef.ClusterID, 0), concrete(3, onoffdef.ClusterID, 1), parts}
	if eps := attributeEndpoints(paths); len(eps) != 1 || eps[0] != 3 {
		t.Errorf("endpoints %v", eps)
	}
	reported := []im.ConcreteAttributePath{concrete(0, descdef.ClusterID, descdef.AttrPartsList), concrete(1, descdef.ClusterID, descdef.AttrDeviceTypeList), concrete(0, onoffdef.ClusterID, 0)}
	if eps := partsListEndpoints(reported); len(eps) != 1 || eps[0] != 0 {
		t.Errorf("PartsList endpoints %v", eps)
	}
	for _, c := range []struct {
		name  string
		paths []im.ConcreteAttributePath
		all   bool
		eps   []uint16
	}{
		{"*/OnOff/* covers no PartsList", []im.ConcreteAttributePath{{Cluster: onoffdef.ClusterID, HasCluster: true}}, false, nil},
		{"*/*/* covers every PartsList", []im.ConcreteAttributePath{{}}, true, nil},
		{"*/Descriptor/PartsList", []im.ConcreteAttributePath{parts}, true, nil},
		{"0/Descriptor/PartsList", []im.ConcreteAttributePath{concrete(0, descdef.ClusterID, descdef.AttrPartsList)}, false, []uint16{0}},
		{"1/*/*", []im.ConcreteAttributePath{{Endpoint: 1, HasEndpoint: true}}, false, []uint16{1}},
		{"0/Descriptor/DeviceTypeList", []im.ConcreteAttributePath{concrete(0, descdef.ClusterID, descdef.AttrDeviceTypeList)}, false, nil},
	} {
		all, eps := partsListCoverage(c.paths)
		if all != c.all || !slices.Equal(eps, c.eps) {
			t.Errorf("%s: %v %v, want %v %v", c.name, all, eps, c.all, c.eps)
		}
	}
	if !wildcardEndpointPath(paths) || wildcardEndpointPath(paths[:2]) {
		t.Error("wildcard detection")
	}
	if s := canonOr([]int{1}); s != "" {
		t.Errorf("canonOr of a list %q", s)
	}
	if _, err := encodeFields(nil); err == nil {
		t.Error("nil fields encoded")
	}
	if p := payloadSummary(0, nil, []byte{1, 2}, nil); p == nil || p.Size != 2 || p.Fields != nil {
		t.Errorf("modelless summary %+v", p)
	}
	if p := payloadSummary(0, nil, nil, errNotEncodable); p != nil {
		t.Errorf("summary of an unencodable payload %+v", p)
	}
}

// TestSignalWithoutAnIndex: a response entry the trace did not record
// is still signalled — no mark, no target, no payload — and a read of a
// cluster the endpoint does not serve finds nothing.
func TestSignalWithoutAnIndex(t *testing.T) {
	t.Parallel()
	b := newStartedBridge(t)
	var (
		mu  sync.Mutex
		got []pairsignal.Event
	)
	b.gate.setPairingSink(func(e pairsignal.Event) { mu.Lock(); got = append(got, e); mu.Unlock() })
	_, tr := b.commandTrace(context.Background())
	onTime := concrete(1, onoffdef.ClusterID, onoffdef.AttrOnTime)
	b.signalWrite(tr, contract.Subject{Fabric: 1}, 3, im.WriteRequest{}, im.WriteResponse{Responses: []im.AttributeStatus{{Path: onTime}}}, map[int]*pairsignal.Target{0: {}})
	cmd := im.ConcreteCommandPath{Endpoint: 1, Cluster: onoffdef.ClusterID, Command: onoffdef.CmdOn}
	b.signalInvoke(tr, contract.Subject{Fabric: 1}, 3, im.InvokeRequest{}, im.InvokeResponse{Responses: []im.InvokeResponseEntry{{Path: cmd, IsStatus: true}}}, map[int]*pairsignal.Target{0: {}})
	mu.Lock()
	defer mu.Unlock()
	if len(got) != 2 || got[0].Target != nil || got[0].Payloads != nil || got[1].Target != nil {
		t.Fatalf("events %+v", got)
	}
	if req, resp := got[1].Payloads(); req != nil || resp != nil {
		t.Errorf("payloads %+v %+v", req, resp)
	}
	host := &hostStub{}
	serveBare(b, map[datatype.EndpointNumber][]contract.ClusterServer{1: {host}})
	if _, ok := b.heldCanon(context.Background(), 1, levelcontroldef.ClusterID, 0); ok {
		t.Error("a cluster the endpoint does not serve was read")
	}
	if _, ok := b.heldCanon(context.Background(), 2, onoffdef.ClusterID, 0); ok {
		t.Error("an endpoint not served was read")
	}
}

// TestSignalEndpointsNamedAndEstablished: a request of a fabric's session
// names its concrete endpoints once each (wildcards name none), nothing
// when it names none; a subscription established carries the PartsLists
// its paths cover, and nothing is signalled for one the manager does not
// hold or without a manager.
func TestSignalEndpointsNamedAndEstablished(t *testing.T) {
	t.Parallel()
	b := newStartedBridge(t)
	b.mu.Lock()
	b.sessions = sessionTable{7: {2, 0x1234}}
	b.mu.Unlock()
	var (
		mu  sync.Mutex
		got []pairsignal.Event
	)
	b.gate.setPairingSink(func(e pairsignal.Event) { mu.Lock(); got = append(got, e); mu.Unlock() })
	b.signalSubscriptionEstablished(1, 60, "") // no manager
	on := im.ConcreteCommandPath{Endpoint: 3, Cluster: onoffdef.ClusterID, Command: onoffdef.CmdOn}
	inv := im.InvokeRequest{Invokes: []im.CommandInvocation{
		{Path: on}, {Path: im.WildcardCommandPath{}}, {Path: on}, {Path: im.ConcreteCommandPath{Endpoint: 4, Cluster: onoffdef.ClusterID}},
	}}
	if eps := invokeEndpoints(inv); !slices.Equal(eps, []uint16{3, 4}) {
		t.Errorf("invoke endpoints %v", eps)
	}
	wr := im.WriteRequest{Writes: []im.AttributeWrite{
		{Path: im.ConcreteAttributePath{Endpoint: 5, HasEndpoint: true}}, {Path: im.ConcreteAttributePath{}}, {Path: im.ConcreteAttributePath{Endpoint: 5, HasEndpoint: true}},
	}}
	if eps := writeEndpoints(wr); !slices.Equal(eps, []uint16{5}) {
		t.Errorf("write endpoints %v", eps)
	}
	b.signalEndpointsNamed(pairsignal.OpInvoke, 7, func() []uint16 { return invokeEndpoints(inv) })
	b.signalEndpointsNamed(pairsignal.OpWrite, 7, func() []uint16 { return nil })
	m := subscription.NewManager(subscription.Config{Version: versiontest.Profile()}, nil)
	b.AttachSubscriptionManager(m)
	s, err := m.Subscribe(subscription.SubscribeArgs{
		FabricIndex: 2, PeerNodeID: 0x1234, SessionID: 7, MaxIntervalCeiling: 60,
		AttributePaths: []im.ConcreteAttributePath{concrete(0, descdef.ClusterID, descdef.AttrPartsList)},
	})
	if err != nil {
		t.Fatal(err)
	}
	b.signalSubscriptionEstablished(s.ID+1, 60, "") // not held
	b.signalSubscriptionEstablished(s.ID, 90, "reestablished")
	mu.Lock()
	defer mu.Unlock()
	if len(got) != 2 {
		t.Fatalf("events %+v", got)
	}
	if e := got[0]; e.Kind != pairsignal.EndpointsNamed || e.FabricIndex != 2 || e.PeerNodeID != 0x1234 || !slices.Equal(e.Endpoints, []uint16{3, 4}) {
		t.Errorf("named %+v", e)
	}
	if e := got[1]; e.Kind != pairsignal.SubscriptionEstablished || e.SubscriptionID != s.ID || e.FabricIndex != 2 || e.RequestedMax != 90 ||
		e.Cause != "reestablished" || e.AllParts || e.Wildcard || !slices.Equal(e.Parts, []uint16{0}) {
		t.Errorf("established %+v", e)
	}
}

// TestPayloadModels: a registered cluster's command and attribute have
// models; an unknown cluster, command or attribute has none, and a member
// the model does not define is named by its number.
func TestPayloadModels(t *testing.T) {
	t.Parallel()
	if req, _ := commandModels(spec.DefinitionsOf(versiontest.Profile()), onoffdef.ClusterID, onoffdef.CmdOn); req == nil {
		t.Error("OnOff.On has no request model")
	}
	if req, resp := commandModels(spec.DefinitionsOf(versiontest.Profile()), 0xFFF1_FC00, 0); req != nil || resp != nil {
		t.Error("an unknown cluster has command models")
	}
	if req, resp := commandModels(spec.DefinitionsOf(versiontest.Profile()), onoffdef.ClusterID, 0xFE); req != nil || resp != nil {
		t.Error("an unknown command has models")
	}
	if attributeModel(spec.DefinitionsOf(versiontest.Profile()), onoffdef.ClusterID, onoffdef.AttrOnTime) == nil {
		t.Error("OnOff.OnTime has no model")
	}
	if attributeModel(spec.DefinitionsOf(versiontest.Profile()), 0xFFF1_FC00, 0) != nil || attributeModel(spec.DefinitionsOf(versiontest.Profile()), onoffdef.ClusterID, 0xFFF0) != nil {
		t.Error("an unknown attribute has a model")
	}
	req, _ := commandModels(spec.DefinitionsOf(versiontest.Profile()), onoffdef.ClusterID, onoffdef.CmdOffWithEffect)
	if req == nil {
		t.Fatal("OffWithEffect has no request model")
	}
	if got := fieldName(req, tlv.ContextTag(0)); got == "#0" || got == "" {
		t.Errorf("member 0 named %q", got)
	}
	if got := fieldName(req, tlv.ContextTag(9)); got != "#9" {
		t.Errorf("undefined member named %q, want #9", got)
	}
	if got := fieldName(attributeModel(spec.DefinitionsOf(versiontest.Profile()), onoffdef.ClusterID, onoffdef.AttrOnTime), tlv.ContextTag(0)); got != "#0" {
		t.Errorf("a scalar's member named %q, want #0", got)
	}
}

// TestObserveCommissioningInvoke: only the root's commissioning clusters
// are signalled, each with the fields of the request its command
// reference names, its status with the cluster code or its response.
func TestObserveCommissioningInvoke(t *testing.T) {
	t.Parallel()
	b := newStartedBridge(t)
	subject := contract.Subject{AuthMode: datatype.AuthModePASE}
	arm := im.ConcreteCommandPath{Cluster: gencommdef.ClusterID, Command: gencommdef.CmdArmFailSafe}
	req := im.InvokeRequest{Invokes: []im.CommandInvocation{
		{Path: arm, Fields: "first", CommandRef: 1, HasCommandRef: true},
		{Path: arm, Fields: "second", CommandRef: 2, HasCommandRef: true},
	}}
	code := uint8(4)
	resp := im.InvokeResponse{Responses: []im.InvokeResponseEntry{
		{Path: arm, IsStatus: true, Status: im.StatusIB{Status: contract.StatusFailure, ClusterStatus: code, HasClusterStatus: true}, CommandRef: 2, HasCommandRef: true},
		{Path: arm, HasResponse: true, Response: "answer", CommandRef: 1, HasCommandRef: true},
		{Path: im.ConcreteCommandPath{Endpoint: 1, Cluster: gencommdef.ClusterID, Command: gencommdef.CmdArmFailSafe}, IsStatus: true},
		{Path: im.ConcreteCommandPath{Cluster: onoffdef.ClusterID, Command: onoffdef.CmdOn}, IsStatus: true},
	}}
	b.observeCommissioningInvoke(subject, req, resp) // no recorder
	var got []pairsignal.Event
	b.gate.setPairingSink(func(e pairsignal.Event) { got = append(got, e) })
	b.observeCommissioningInvoke(subject, req, resp)
	if len(got) != 2 {
		t.Fatalf("events %+v, want the two root GeneralCommissioning answers", got)
	}
	if e := got[0]; e.Kind != pairsignal.Command || !e.PASE || e.Fields != "second" || e.Status != uint8(contract.StatusFailure) || e.ClusterCode == nil || *e.ClusterCode != code {
		t.Errorf("status answer %+v", e)
	}
	if e := got[1]; e.Fields != "first" || e.Response != "answer" || e.ClusterCode != nil {
		t.Errorf("response answer %+v", e)
	}
	if transportOf(nil) != "ip" {
		t.Error("a nil route is not ip")
	}
}

// TestPairingReportNamesTheTransportOfTheRoute: a message that arrived on a
// BTP connection is reported as "ble", one over TCP or UDP as "ip".
func TestPairingReportNamesTheTransportOfTheRoute(t *testing.T) {
	t.Parallel()
	b := &Bridge{cfg: Config{Version: versiontest.Profile()}}
	for _, tc := range []struct {
		conn transport.Conn
		want string
	}{{&bleLikeConn{}, "ble"}, {&fakeConn{}, "ip"}, {b.udpConn(loopbackSrc().UDPAddr), "ip"}} {
		if got := transportOf(b.routeFor(tc.conn)); got != tc.want {
			t.Errorf("transportOf(%T) = %q, want %q", tc.conn, got, tc.want)
		}
	}
}

// TestPayloadSummaryKeepsNoDiagnosticSecret: the values on the module's
// own list — an OTA update token, an SDP, an ICE server's username —
// are redacted from a payload summary like matter.js's isSecret ones,
// for the commands that carry them in either direction; a field off the
// list stays.
func TestPayloadSummaryKeepsNoDiagnosticSecret(t *testing.T) {
	t.Parallel()
	token := bytes.Repeat([]byte{0xA7, 0x3C}, 16)
	const sdp, user = "v=0\r\na=ice-pwd:s3cr3tpwd\r\n", "turn-user-42"
	for _, c := range []struct {
		name    string
		cluster datatype.ClusterID
		command datatype.CommandID
		answer  bool
		fields  any
		keep    string
	}{
		{"QueryImageResponse", otaprov.ClusterID, otaprov.CmdQueryImage, true, otaprov.QueryImageResponse{Status: otaprov.StatusUpdateAvailable, UpdateToken: &token, MetadataForRequestor: &token}, "Status"},
		{"ApplyUpdateRequest", otaprov.ClusterID, otaprov.CmdApplyUpdateRequest, false, otaprov.ApplyUpdateRequestRequest{UpdateToken: token, NewVersion: 7}, "NewVersion"},
		{"NotifyUpdateApplied", otaprov.ClusterID, otaprov.CmdNotifyUpdateApplied, false, otaprov.NotifyUpdateAppliedRequest{UpdateToken: token, SoftwareVersion: 7}, "SoftwareVersion"},
		{"QueryImage", otaprov.ClusterID, otaprov.CmdQueryImage, false, otaprov.QueryImageRequest{SoftwareVersion: 7, MetadataForProvider: &token}, "SoftwareVersion"},
		{"AnnounceOTAProvider", otareq.ClusterID, otareq.CmdAnnounceOtaProvider, false, otareq.AnnounceOtaProviderRequest{ProviderNodeId: 7, MetadataForNode: &token}, "ProviderNodeId"},
		{"Offer", wrdef.ClusterID, wrdef.CmdOffer, false, wrdef.OfferRequest{Sdp: sdp, IceServers: &[]wrdef.ICEServerStruct{{Urls: []string{"turn:turn.example.org"}, Username: ptr(user)}}}, "turn.example.org"},
		{"ManuallyTriggerTransport", pushav.ClusterID, pushav.CmdManuallyTriggerTransport, false, pushav.ManuallyTriggerTransportRequest{ConnectionId: 7, UserDefined: &token}, "ConnectionId"},
		{"ProvideOffer", wpdef.ClusterID, wpdef.CmdProvideOffer, false, wpdef.ProvideOfferRequest{WebRtcSessionId: spec.ValueOf(uint16(1)), Sdp: sdp, IceServers: &[]wpdef.ICEServerStruct{{Urls: []string{"turn:turn.example.org"}, Username: ptr(user)}}}, "turn.example.org"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			raw, err := encodeFields(c.fields)
			if err != nil {
				t.Fatal(err)
			}
			req, resp := commandModels(spec.DefinitionsOf(versiontest.Profile()), c.cluster, c.command)
			model := req
			if c.answer {
				model = resp
			}
			p := payloadSummary(c.cluster, model, raw, nil)
			if p == nil || !strings.Contains(p.Value, "(redacted)") || (!strings.Contains(p.Value, c.keep) && !slices.Contains(p.Fields, c.keep)) {
				t.Fatalf("summary %+v: want the secret redacted and %q kept", p, c.keep)
			}
			for _, leak := range []string{hex.EncodeToString(token), strings.ToUpper(hex.EncodeToString(token)), base64.StdEncoding.EncodeToString(token), "s3cr3tpwd", user} {
				if strings.Contains(p.Value, leak) || bytes.Contains(p.Scrubbed, []byte(leak)) || bytes.Contains(p.Scrubbed, token) {
					t.Errorf("summary holds %q: %s", leak, p.Value)
				}
			}
		})
	}
}

// TestDiagSecretsNameFields: every name on the diagnostic list is a field
// of a command, an event or an attribute of its cluster, at any depth. The
// list is matched by name, so a field the model renames would otherwise be
// kept in the public report without a word.
func TestDiagSecretsNameFields(t *testing.T) {
	t.Parallel()
	for cluster, names := range diagSecrets {
		def := spec.DefinitionsOf(versiontest.Profile()).Cluster(cluster)
		if def == nil {
			t.Errorf("cluster 0x%04X has no definition", cluster)
			continue
		}
		found := map[string]bool{}
		var walk func(f *spec.Field, within []*spec.Struct)
		walk = func(f *spec.Field, within []*spec.Struct) {
			found[f.Name] = true
			if f.Type.Entry != nil {
				walk(f.Type.Entry, within)
			}
			if st := f.Type.Struct; st != nil && !slices.Contains(within, st) {
				for i := range st.Fields {
					walk(&st.Fields[i], append(slices.Clip(within), st))
				}
			}
		}
		for i := range def.Commands {
			walk(spec.CommandField(&def.Commands[i]), nil)
		}
		for i := range def.Events {
			walk(spec.EventField(&def.Events[i]), nil)
		}
		for i := range def.Attributes {
			walk(attributeModel(spec.DefinitionsOf(versiontest.Profile()), cluster, def.Attributes[i].ID), nil)
		}
		for name := range names {
			if !found[name] {
				t.Errorf("%s has no field %q", def.Name, name)
			}
		}
	}
}
