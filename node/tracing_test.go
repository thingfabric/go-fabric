// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/client/peer"
	"thingfabric.dev/go-fabric/cluster/spec"
	levelcontroldef "thingfabric.dev/go-fabric/cluster/spec/levelcontrol"
	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/internal/tracing/tracetest"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/node/tracing/logtrace"
	"thingfabric.dev/go-fabric/surface"
)

// tracedLight is a commissioned pair whose bridged dimmable light runs on
// a node with tracer as node.Config.Tracer. OnOff's observer reports, for
// a change a controller caused, the span its context carries to onControl
// and then makes a host Set of LevelControl under that context; the
// LevelControl observer reports the span of that Set's context to onSet.
func tracedLight(t *testing.T, tracer node.Tracer, onControl, onSet func(context.Context)) (*fabrictest.Pair, datatype.EndpointNumber) {
	t.Helper()
	light, err := device.NewDimmableLight(context.Background(),
		device.Options{Surface: surface.Policies{Version: surface.Matter16}, StableKey: endpoint.StringKey("light"), Name: "Lamp"},
		onoffdef.Declare{Initial: onoffdef.Patch{OnOff: new(false)}},
		levelcontroldef.Declare{Initial: levelcontroldef.Patch{CurrentLevel: new(spec.ValueOf(uint8(1)))}},
	)
	if err != nil {
		t.Fatal(err)
	}
	light.OnOff().OnChanged(func(ctx context.Context, _ onoffdef.State, c contract.Change) {
		if c.Origin == contract.OriginHostSet || !slices.Contains(c.Attributes, onoffdef.AttrOnOff) {
			return
		}
		onControl(ctx)
		if err := light.LevelControl().Set(ctx, levelcontroldef.Patch{CurrentLevel: new(spec.ValueOf(uint8(200)))}); err != nil {
			t.Errorf("Set from the observer: %v", err)
		}
	})
	light.LevelControl().OnChanged(func(ctx context.Context, _ levelcontroldef.State, c contract.Change) {
		if c.Origin == contract.OriginHostSet && slices.Contains(c.Attributes, levelcontroldef.AttrCurrentLevel) {
			onSet(ctx)
		}
	})
	site := fabrictest.NewSite(t, fabrictest.Options{})
	p := site.CommissionedPair(fabrictest.PairOptions{Device: fabrictest.Topology{
		Bridged:   []node.Endpoint{light},
		Configure: func(cfg *node.Config) { cfg.Tracer = tracer },
	}})
	ep, ok := light.EndpointNumber()
	if !ok {
		t.Fatal("the light has no endpoint")
	}
	return p, ep
}

// TestNodeTracerReachesObserver: a controller's On on a facade node with
// a tracer as node.Config.Tracer — the device's OnChanged observer runs
// under the recorder's matter.cluster.invoke span, which lies under the
// served matter.im.invoke, and a host Set the observer makes from there
// reaches its own observers under the same span. Every span the node
// began is ended once the node stopped.
func TestNodeTracerReachesObserver(t *testing.T) {
	t.Parallel()
	rec := tracetest.New(t)
	var mu sync.Mutex
	var controlSpans, setSpans []int
	spanOf := func(into *[]int) func(context.Context) {
		return func(ctx context.Context) {
			id, ok := tracetest.SpanFromContext(ctx)
			if !ok {
				id = 0
			}
			mu.Lock()
			*into = append(*into, id)
			mu.Unlock()
		}
	}
	p, ep := tracedLight(t, rec, spanOf(&controlSpans), spanOf(&setSpans))
	ctx := observeContext(t)

	if _, err := fabrictest.Invoke(ctx, p, ep, onCmd()); err != nil {
		t.Fatal(err)
	}
	if err := p.Device.Stop(ctx); err != nil {
		t.Fatal(err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(controlSpans) != 1 || len(setSpans) != 1 {
		t.Fatalf("observer spans %v, Set observer spans %v; want one each", controlSpans, setSpans)
	}
	got, ok := rec.Span(controlSpans[0])
	if !ok {
		t.Fatalf("the observer's context carries no recorder span (%d)", controlSpans[0])
	}
	if got.Name != contract.SpanClusterInvoke {
		t.Fatalf("the observer runs under %q, want %q", got.Name, contract.SpanClusterInvoke)
	}
	parent, ok := rec.Span(got.Parent)
	if !ok || parent.Name != contract.SpanIMInvoke || parent.Kind != contract.SpanServer {
		t.Fatalf("the cluster span's parent is %+v, want the served %q", parent, contract.SpanIMInvoke)
	}
	if setSpans[0] != controlSpans[0] {
		t.Errorf("the Set's observer runs under span %d, want the invoke's %d", setSpans[0], controlSpans[0])
	}
	rec.RequireEnded(t)
}

// TestNodeLogTraceWritesInvoke: a node with node/tracing/logtrace as its
// tracer writes a span record for the invoke it serves, and the record
// of the On's cluster call names a served invoke as its parent.
func TestNodeLogTraceWritesInvoke(t *testing.T) {
	t.Parallel()
	var out lockedBuffer
	tracer := logtrace.New(slog.New(slog.NewJSONHandler(&out, &slog.HandlerOptions{Level: slog.LevelDebug})), logtrace.Options{Level: slog.LevelDebug})
	p, ep := tracedLight(t, tracer, func(context.Context) {}, func(context.Context) {})
	ctx := observeContext(t)
	if _, err := fabrictest.Invoke(ctx, p, ep, onCmd()); err != nil {
		t.Fatal(err)
	}
	if err := p.Device.Stop(ctx); err != nil {
		t.Fatal(err)
	}

	invokes := map[float64]bool{}
	// Commissioning invokes too; every cluster call lies under a served
	// invoke, and the On is one of them.
	var allParents, onParents []float64
	for line := range strings.SplitSeq(strings.TrimSpace(out.String()), "\n") {
		var r map[string]any
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			t.Fatalf("record %q: %v", line, err)
		}
		if r["msg"] != "span" {
			continue
		}
		switch r["name"] {
		case contract.SpanIMInvoke:
			if r["kind"] == contract.SpanServer.String() {
				invokes[r["span_id"].(float64)] = true
			}
		case contract.SpanClusterInvoke:
			parent, _ := r["parent"].(float64)
			allParents = append(allParents, parent)
			if r[contract.TraceCluster] == float64(onoffdef.ClusterID) && r[contract.TraceEndpoint] == float64(ep) {
				onParents = append(onParents, parent)
			}
		}
	}
	if len(invokes) == 0 {
		t.Fatalf("no served %q span record in\n%s", contract.SpanIMInvoke, out.String())
	}
	for _, parent := range allParents {
		if !invokes[parent] {
			t.Errorf("a %q record with parent %v, want a served invoke %v", contract.SpanClusterInvoke, parent, invokes)
		}
	}
	if len(onParents) != 1 {
		t.Fatalf("%d %q records of OnOff on endpoint %d, want one", len(onParents), contract.SpanClusterInvoke, ep)
	}
}

// TestNodeTracerOnClientStack: the client stack the node builds carries
// node.Config.Tracer — a CASE it initiates to a peer is a client
// matter.case span, its reliable sends matter.mrp.send spans, all ended
// once the node stopped.
func TestNodeTracerOnClientStack(t *testing.T) {
	t.Parallel()
	rec := tracetest.New(t)
	cp := newClientPair(t, quietSite(t), func(cfg *node.Config) { cfg.Tracer = rec }, nil)
	if _, err := cp.connect(t, peer.ConnectOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := cp.a.Stop(observeContext(t)); err != nil {
		t.Fatal(err)
	}
	var initiated int
	for _, s := range rec.Named(contract.SpanCASE) {
		if s.Kind == contract.SpanClient {
			initiated++
			if s.Err != nil {
				t.Errorf("the initiated CASE failed: %v", s.Err)
			}
		}
	}
	if initiated != 1 {
		t.Errorf("%d client %q spans, want one", initiated, contract.SpanCASE)
	}
	if len(rec.Named(contract.SpanMRPSend)) == 0 {
		t.Errorf("no %q span of the client stack", contract.SpanMRPSend)
	}
	rec.RequireEnded(t)
}
