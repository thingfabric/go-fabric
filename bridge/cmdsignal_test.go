// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package bridge

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	descdef "thingfabric.dev/go-fabric/cluster/spec/descriptor"
	doorlockdef "thingfabric.dev/go-fabric/cluster/spec/doorlock"
	levelcontroldef "thingfabric.dev/go-fabric/cluster/spec/levelcontrol"
	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/pairsignal"
)

// readStub is a dispatcher whose reads answer from values, the rest of
// its surface unused.
type readStub struct {
	im.Dispatcher
	values map[im.ConcreteAttributePath]im.ReadResult
}

func (d readStub) Read(_ context.Context, _ contract.Subject, p im.ConcreteAttributePath) []im.ReadResult {
	if r, ok := d.values[p]; ok {
		return []im.ReadResult{r}
	}
	return []im.ReadResult{{Path: p, Status: contract.StatusUnsupportedAttribute}}
}

func concrete(ep datatype.EndpointNumber, c datatype.ClusterID, a datatype.AttributeID) im.ConcreteAttributePath {
	return im.ConcreteAttributePath{Endpoint: ep, Cluster: c, Attribute: a, HasEndpoint: true, HasCluster: true, HasAttribute: true}
}

// TestCommandTargets: the attribute each named command implies, read
// before it runs — Toggle's opposite, MoveToLevel's level — and each
// concretely written scalar; none for an unknown command, an unreadable
// attribute, a wildcard write or a write of a struct.
func TestCommandTargets(t *testing.T) {
	t.Parallel()
	b := newStartedBridge(t)
	d := readStub{values: map[im.ConcreteAttributePath]im.ReadResult{
		concrete(1, onoffdef.ClusterID, onoffdef.AttrOnOff):                      {Value: im.AttributeValue{Value: false}},
		concrete(2, levelcontroldef.ClusterID, levelcontroldef.AttrCurrentLevel): {Value: im.AttributeValue{IsNull: true}},
		concrete(1, onoffdef.ClusterID, onoffdef.AttrOnTime):                     {Value: im.AttributeValue{Value: uint16(5)}},
	}}
	inv := func(ep datatype.EndpointNumber, c datatype.ClusterID, cmd datatype.CommandID, f any) im.CommandInvocation {
		return im.CommandInvocation{Path: im.ConcreteCommandPath{Endpoint: ep, Cluster: c, Command: cmd}, Fields: f}
	}
	req := im.InvokeRequest{Invokes: []im.CommandInvocation{
		inv(1, onoffdef.ClusterID, onoffdef.CmdToggle, nil),
		inv(2, levelcontroldef.ClusterID, levelcontroldef.CmdMoveToLevel, &levelcontroldef.MoveToLevelRequest{Level: 128}),
		inv(3, onoffdef.ClusterID, onoffdef.CmdOn, nil), // unreadable
		inv(1, doorlockdef.ClusterID, doorlockdef.CmdLockDoor, nil),
	}}
	if got := b.invokeTargets(context.Background(), d, req); got != nil {
		t.Fatalf("targets without a recorder: %v", got)
	}
	b.gate.setPairingSink(func(pairsignal.Event) {})
	got := b.invokeTargets(context.Background(), d, req)
	if tg := got[elementKey{1, onoffdef.ClusterID, uint32(onoffdef.CmdToggle)}]; tg == nil || tg.Before != "false" || tg.Expect != "true" {
		t.Errorf("Toggle: %+v", tg)
	}
	if tg := got[elementKey{2, levelcontroldef.ClusterID, uint32(levelcontroldef.CmdMoveToLevel)}]; tg == nil || tg.Before != "null" || tg.Expect != "128" {
		t.Errorf("MoveToLevel: %+v", tg)
	}
	if len(got) != 2 {
		t.Errorf("targets %v, want two", got)
	}
	for _, c := range []struct {
		cmd    datatype.CommandID
		fields any
		want   string
	}{
		{onoffdef.CmdOff, nil, "false"},
		{onoffdef.CmdOn, nil, "true"},
		{levelcontroldef.CmdMoveToLevel, levelcontroldef.MoveToLevelRequest{Level: 7}, "7"},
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
		{Path: concrete(1, onoffdef.ClusterID, onoffdef.AttrOffWaitTime), Value: im.AttributeValue{Value: uint16(2)}}, // unreadable
	}}
	wt := b.writeTargets(context.Background(), d, wreq)
	if tg := wt[elementKey{1, onoffdef.ClusterID, uint32(onoffdef.AttrOnTime)}]; tg == nil || tg.Before != "5" || tg.Expect != "9" {
		t.Errorf("OnTime: %+v", tg)
	}
	if tg := wt[elementKey{1, onoffdef.ClusterID, uint32(onoffdef.AttrOnOff)}]; tg == nil || tg.Expect != "null" {
		t.Errorf("OnOff null: %+v", tg)
	}
	if len(wt) != 2 {
		t.Errorf("write targets %v, want two", wt)
	}
	if b.writeTargets(context.Background(), nil, wreq) != nil || b.invokeTargets(context.Background(), nil, req) != nil {
		t.Error("targets without a dispatcher")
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
	pairsignal.MarkHandlerError(ctx, 1, uint32(doorlockdef.ClusterID), uint32(doorlockdef.CmdLockDoor), pairsignal.OriginHost, true, "motor jammed")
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
	wreq := im.WriteRequest{Writes: []im.AttributeWrite{{Path: concrete(1, onoffdef.ClusterID, onoffdef.AttrOnTime), Value: im.AttributeValue{Value: uint16(9)}}}}
	wresp := im.WriteResponse{Responses: []im.AttributeStatus{{Path: concrete(1, onoffdef.ClusterID, onoffdef.AttrOnTime), Status: im.StatusIB{Status: contract.StatusSuccess}}}}
	b.signalWrite(nil, subject, 7, wreq, wresp, nil)
	b.signalWrite(tr, subject, 7, wreq, wresp, map[elementKey]*pairsignal.Target{{1, onoffdef.ClusterID, uint32(onoffdef.AttrOnTime)}: {Before: "5", Expect: "9"}})
	mu.Lock()
	defer mu.Unlock()
	if len(got) != 3 {
		t.Fatalf("events %+v, want three", got)
	}
	lock := got[0]
	if lock.Kind != pairsignal.Interaction || lock.Origin != pairsignal.OriginHost || !lock.HostError || lock.DebugText != "motor jammed" ||
		lock.FabricIndex != 2 || lock.ClusterCode == nil || *lock.ClusterCode != 3 {
		t.Errorf("lock %+v", lock)
	}
	if p := lock.Payload; p == nil || len(p.Fields) != 1 || p.Fields[0] != "PinCode" || p.Size == 0 || len(p.Redacted) == 0 ||
		strings.Contains(p.Value, "135792") || strings.Contains(string(p.Redacted), "135792") {
		t.Errorf("lock payload %+v", lock.Payload)
	}
	if unknown := got[1]; unknown.Payload != nil || unknown.Origin != "" {
		t.Errorf("an unmodelled command %+v", unknown)
	}
	w := got[2]
	if w.Op != pairsignal.OpWrite || w.Target == nil || w.Payload == nil || w.Payload.Fields[0] != "OnTime" || w.Payload.Value != "9" {
		t.Errorf("write %+v payload %+v", w, w.Payload)
	}
}

// TestSignalRefusedAndNamed: a whole-request refusal names its endpoints
// and lateness; a request of no fabric names none; the helpers collect
// concrete endpoints once and spot a PartsList and a wildcard path.
func TestSignalRefusedAndNamed(t *testing.T) {
	t.Parallel()
	b := newStartedBridge(t)
	var (
		mu  sync.Mutex
		got []pairsignal.Event
	)
	b.signalRefused(pairsignal.OpInvoke, 1, contract.StatusTimeout, pairsignal.OriginTimed, []uint16{1}, time.Second)
	b.signalEndpointsNamed(pairsignal.OpRead, 1, []uint16{1})
	b.gate.setPairingSink(func(e pairsignal.Event) { mu.Lock(); got = append(got, e); mu.Unlock() })
	b.signalRefused(pairsignal.OpInvoke, 1, contract.StatusTimeout, pairsignal.OriginTimed, []uint16{1}, time.Second)
	b.signalRefused(pairsignal.OpInvoke, 1, contract.StatusTimeout, pairsignal.OriginTimed, nil, 0)
	b.signalEndpointsNamed(pairsignal.OpRead, 1, []uint16{1}) // session 1 has no fabric
	mu.Lock()
	if len(got) != 1 || got[0].Kind != pairsignal.InteractionRefused || got[0].Duration != time.Second || got[0].Origin != pairsignal.OriginTimed {
		t.Errorf("events %+v", got)
	}
	mu.Unlock()
	paths := []im.ConcreteAttributePath{concrete(3, onoffdef.ClusterID, 0), concrete(3, onoffdef.ClusterID, 1), {Cluster: descdef.ClusterID, Attribute: descdef.AttrPartsList, HasCluster: true, HasAttribute: true}}
	if eps := attributeEndpoints(paths); len(eps) != 1 || eps[0] != 3 {
		t.Errorf("endpoints %v", eps)
	}
	if !carriesPartsList(paths) || carriesPartsList(paths[:2]) {
		t.Error("PartsList detection")
	}
	if !wildcardEndpointPath(paths) || wildcardEndpointPath(paths[:2]) {
		t.Error("wildcard detection")
	}
	if s := canonOr([]int{1}); s != "" {
		t.Errorf("canonOr of a list %q", s)
	}
	if _, ok := canonRead(nil); ok {
		t.Error("canonRead of nothing")
	}
	if _, err := encodeFields(nil); err == nil {
		t.Error("nil fields encoded")
	}
	if p := payloadSummary(nil, []byte{1, 2}, nil); p == nil || p.Size != 2 || p.Fields != nil {
		t.Errorf("modelless summary %+v", p)
	}
	if p := payloadSummary(nil, nil, errNotEncodable); p != nil {
		t.Errorf("summary of an unencodable payload %+v", p)
	}
}
