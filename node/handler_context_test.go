// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node_test

import (
	"context"
	"errors"
	"net"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/bridge/bridgetest"
	"thingfabric.dev/go-fabric/cluster/onoff"
	"thingfabric.dev/go-fabric/cluster/spec"
	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	scenesdef "thingfabric.dev/go-fabric/cluster/spec/scenesmanagement"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/diagreport"
	"thingfabric.dev/go-fabric/endpoint"
	epmem "thingfabric.dev/go-fabric/endpoint/memstore"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/store/memstore"
)

// node.Config.HandlerContext (issue 810): the host's values on the context
// every handler runs under — an Invoke's, a Write's, and a sink call a
// cluster timer makes for a command — and the node's lifetime values on
// every report a host section source writes into.

// surfaceKey is the request-scoped value a host stamps in its hook.
type surfaceKey struct{}

// surfaceOf is the value ctx carries under surfaceKey, "" for none.
func surfaceOf(ctx context.Context) string {
	v, _ := ctx.Value(surfaceKey{}).(string)
	return v
}

// stamped is a HandlerContext hook that adds surfaceKey = "matter".
func stamped(ctx context.Context) context.Context {
	return context.WithValue(ctx, surfaceKey{}, "matter")
}

// seenCall is one call of the host's sink: the value it asked for and the
// surface its context carried.
type seenCall struct {
	on      bool
	surface string
}

// surfaceSink records each call's surface.
type surfaceSink struct {
	mu    sync.Mutex
	calls []seenCall
}

func (s *surfaceSink) SetOnOff(ctx context.Context, on bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, seenCall{on: on, surface: surfaceOf(ctx)})
	return nil
}

// take returns the calls recorded since the last take.
func (s *surfaceSink) take() []seenCall {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.calls
	s.calls = nil
	return c
}

// hookedLamp is a commissioned pair whose bridged "lamp" serves a Lighting
// OnOff server over sink, its node configured with hook.
func hookedLamp(t *testing.T, hook func(context.Context) context.Context) (*fabrictest.Site, *fabrictest.Pair, *onoff.Server, *surfaceSink, datatype.EndpointNumber) {
	t.Helper()
	sink := &surfaceSink{}
	site := quietSite(t)
	// The server's timers run on the site's clock, which the test steps.
	srv, err := onoff.New(onoff.Config{Version: versiontest.Profile(), Features: onoffdef.FeatureLighting, Sink: sink, TimeSource: site.Clock()})
	if err != nil {
		t.Fatal(err)
	}
	p := site.CommissionedPair(fabrictest.PairOptions{Device: fabrictest.Topology{
		Bridged:   []node.Endpoint{fabrictest.Endpoint("lamp", device.OnOffLightID, srv)},
		Configure: func(cfg *node.Config) { cfg.HandlerContext = hook },
	}})
	ep, ok := p.Device.EndpointOf("lamp")
	if !ok {
		t.Fatal("the lamp has no endpoint")
	}
	return site, p, srv, sink, ep
}

// wantSurfaces fails unless calls are want, each with surface "matter".
func wantSurfaces(t *testing.T, what string, calls []seenCall, want ...bool) {
	t.Helper()
	if len(calls) != len(want) {
		t.Fatalf("%s: sink calls %+v, want %v", what, calls, want)
	}
	for i, c := range calls {
		if c.on != want[i] || c.surface != "matter" {
			t.Fatalf("%s: call %d %+v, want on=%t under surface %q", what, i, c, want[i], "matter")
		}
	}
}

// TestNodeHandlerContextReachesHostOnEveryPath: the hook's value reaches
// the host on an Invoke, on a Write (the server's write veto), on the
// OnWithTimedOff expiry and on a scene's delayed apply, both of which a
// timer runs after the request returned.
func TestNodeHandlerContextReachesHostOnEveryPath(t *testing.T) {
	site, p, srv, sink, ep := hookedLamp(t, stamped)
	ctx := parityCtx(t)

	// Invoke.
	if _, err := fabrictest.Invoke(ctx, p, ep, onCmd()); err != nil {
		t.Fatal(err)
	}
	wantSurfaces(t, "On", sink.take(), true)

	// Write: the host's veto sees the write's context.
	var mu sync.Mutex
	var vetoSurfaces []string
	srv.SetBeforeWrite(func(ctx context.Context, _ datatype.AttributeID, _ any) error {
		mu.Lock()
		vetoSurfaces = append(vetoSurfaces, surfaceOf(ctx))
		mu.Unlock()
		return nil
	})
	if err := fabrictest.Write(ctx, p, attrPath(ep, onoffdef.ClusterID, onoffdef.AttrOnTime), spec.Uint16(5)); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	if len(vetoSurfaces) != 1 || vetoSurfaces[0] != "matter" {
		t.Fatalf("write veto surfaces %q, want [matter]", vetoSurfaces)
	}
	mu.Unlock()

	// OnWithTimedOff: On now, Off from the timer one second later.
	if _, err := fabrictest.Invoke(ctx, p, ep, onoffdef.OnWithTimedOffRequest{OnTime: 10}); err != nil {
		t.Fatal(err)
	}
	if err := site.Step(ctx, 2*time.Second); err != nil {
		t.Fatal(err)
	}
	// The lamp was on already: OnWithTimedOff's On asks the sink again.
	wantSurfaces(t, "OnWithTimedOff and its expiry", sink.take(), true, false)

	// A scene stored with a transition time applies its OnOff after it.
	add, err := fabrictest.Invoke(ctx, p, ep, scenesdef.AddSceneRequest{
		SceneId: 1, TransitionTime: 1000, SceneName: "evening",
		ExtensionFieldSetStructs: []scenesdef.ExtensionFieldSetStruct{{
			ClusterId:          onoffdef.ClusterID,
			AttributeValueList: []scenesdef.AttributeValuePairStruct{{AttributeId: onoffdef.AttrOnOff, ValueUnsigned8: new(uint8(1))}},
		}},
	})
	if err != nil || add.Status != contract.StatusSuccess {
		t.Fatalf("AddScene: %v, %v", add.Status, err)
	}
	if _, err := fabrictest.Invoke(ctx, p, ep, scenesdef.RecallSceneRequest{SceneId: 1}); err != nil {
		t.Fatal(err)
	}
	if calls := sink.take(); len(calls) != 0 {
		t.Fatalf("the scene applied before its transition: %+v", calls)
	}
	if err := site.Step(ctx, 2*time.Second); err != nil {
		t.Fatal(err)
	}
	wantSurfaces(t, "the delayed scene apply", sink.take(), true)
}

// TestNodeHandlerContextCannotCancel: a hook that returns a cancelled
// context hands its values on, and the node serves on.
func TestNodeHandlerContextCannotCancel(t *testing.T) {
	_, p, _, sink, ep := hookedLamp(t, func(ctx context.Context) context.Context {
		c, cancel := context.WithCancel(stamped(ctx))
		cancel()
		return c
	})
	ctx := parityCtx(t)
	for _, want := range []bool{true, false} {
		cmd := onCmd()
		if !want {
			cmd.Command = datatype.CommandID(uint32(onoffdef.CmdOff))
		}
		res, err := fabrictest.Invoke(ctx, p, ep, cmd)
		if err != nil {
			t.Fatal(err)
		}
		if res.Status != contract.StatusSuccess {
			t.Fatalf("command answered %v under a cancelled hook context", res.Status)
		}
	}
	wantSurfaces(t, "On, Off", sink.take(), true, false)
}

// TestNodeHandlerContextNilFailsNew: a hook that returns nil is a
// configuration error New reports before it opens anything (the hook is
// called once, by New, as the controller's).
func TestNodeHandlerContextNilFailsNew(t *testing.T) {
	cfg := minimalConfig(nil)
	cfg.Store = node.StorePorts{Credentials: memstore.New(), Endpoints: epmem.New()}
	cfg.HandlerContext = func(context.Context) context.Context { return nil }
	n, err := node.New(t.Context(), cfg)
	if err == nil {
		_ = n.Stop(t.Context())
		t.Fatal("New built a node under a nil handler context")
	}
	if !errors.Is(err, node.ErrInvalidConfig) {
		t.Fatalf("New: %v, want ErrInvalidConfig", err)
	}
}

// TestNodeHandlerContextCalledOnceByNew: the hook runs once per node — in
// New — however often the node starts: a Start that fails (its port held
// by another socket) and the Start that then succeeds call it no more, and
// the served handlers still carry its values.
func TestNodeHandlerContextCalledOnceByNew(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	var calls atomic.Int32
	held, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	cfg := minimalConfig(nil)
	cfg.Store = node.StorePorts{Credentials: memstore.New(), Endpoints: epmem.New()}
	cfg.Network.Listen = held.LocalAddr().String()
	cfg.HandlerContext = func(ctx context.Context) context.Context {
		calls.Add(1)
		return stamped(ctx)
	}
	n := newNode(t, cfg)
	if got := calls.Load(); got != 1 {
		t.Fatalf("New called the hook %d times, want 1", got)
	}
	sink := &surfaceSink{}
	lamp, err := onoff.New(onoff.Config{Version: versiontest.Profile(), Features: onoffdef.FeatureLighting, Sink: sink})
	if err != nil {
		t.Fatal(err)
	}
	if err := n.Aggregator().Add(ctx, &sinkPlug{key: "lamp", srv: lamp}); err != nil {
		t.Fatal(err)
	}
	if err := n.Start(ctx); err == nil {
		_ = held.Close()
		t.Fatal("Start on a held port succeeded")
	}
	if err := held.Close(); err != nil {
		t.Fatal(err)
	}
	if err := n.Start(ctx); err != nil {
		t.Fatalf("the second Start: %v", err)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("New, a failed Start and a Start called the hook %d times, want 1", got)
	}

	// The served handlers carry the hook's values: an Invoke on the
	// bridged lamp reaches its sink under them.
	var ep datatype.EndpointNumber
	for _, b := range n.Bridge().Topology().Bridged() {
		if b.SourceKey != nil && b.SourceKey.String() == "lamp" {
			ep = b.ID
		}
	}
	if ep == 0 {
		t.Fatal("the lamp has no endpoint")
	}
	c := bridgetest.Dial(t, n.Bridge().LocalAddr(), commissionerOptions())
	s, err := c.Commission(ctx)
	if err != nil {
		t.Fatalf("Commission: %v", err)
	}
	if _, err := s.Invoke(ctx, im.ConcreteCommandPath{Endpoint: ep, Cluster: onoffdef.ClusterID, Command: onoffdef.CmdOn}, nil); err != nil {
		t.Fatalf("On: %v", err)
	}
	wantSurfaces(t, "On after the retried Start", sink.take(), true)
	if got := calls.Load(); got != 1 {
		t.Fatalf("serving called the hook again: %d calls, want 1", got)
	}
}

// sinkPlug is a bridged plug serving one OnOff server.
type sinkPlug struct {
	key string
	srv *onoff.Server
}

func (p *sinkPlug) Spec() endpoint.Spec {
	return endpoint.Spec{StableKey: endpoint.StringKey(p.key), DeviceType: device.OnOffPlugInUnitID, FriendlyName: p.key, Source: p}
}

func (*sinkPlug) MatterDeviceType() datatype.DeviceTypeID { return device.OnOffPlugInUnitID }

func (p *sinkPlug) MatterClusterServers() []contract.ClusterServer {
	return []contract.ClusterServer{p.srv}
}

// TestNodeHandlerContextReachesClientStackReports: a report a peer pushes
// on a subscription of the node's own client stack (a bound light's
// sustained subscription, opened through the binding's interaction)
// reaches the host's Updated under the hook's values — the stack's
// SubscriptionsConfig.BaseContext is the node's handler base — and the
// hook still ran once for the node.
func TestNodeHandlerContextReachesClientStackReports(t *testing.T) {
	holdSite(t)
	var calls atomic.Int32
	s := boundLightWith(t, bqOptions{client: true, configure: func(cfg *node.Config) {
		cfg.HandlerContext = func(ctx context.Context) context.Context {
			calls.Add(1)
			return stamped(ctx)
		}
	}})
	s.subscribeToOnOff(t)
	s.switchLight(t, true)
	s.mu.Lock()
	surfaces := slices.Clone(s.surfaces)
	s.mu.Unlock()
	if len(surfaces) < 2 {
		t.Fatalf("reports %q, want the priming report and the switch's", surfaces)
	}
	for i, got := range surfaces {
		if got != "matter" {
			t.Fatalf("report %d delivered under surface %q, want %q (all: %q)", i, got, "matter", surfaces)
		}
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("the switch's hook ran %d times, want 1 (New)", got)
	}
}

// TestNodeHandlerContextNilKeepsBackground: without a hook the sink sees
// no host value — today's behaviour.
func TestNodeHandlerContextNilKeepsBackground(t *testing.T) {
	_, p, _, sink, ep := hookedLamp(t, nil)
	if _, err := fabrictest.Invoke(parityCtx(t), p, ep, onCmd()); err != nil {
		t.Fatal(err)
	}
	if calls := sink.take(); len(calls) != 1 || calls[0].surface != "" {
		t.Fatalf("sink calls %+v, want one without a surface", calls)
	}
}

// TestNodeCommandAutoCutUnderNodeLifetime: the section source of a
// command report the node cuts on a host failure sees node.New's values,
// as the pair, reachability and startup reports' do.
func TestNodeCommandAutoCutUnderNodeLifetime(t *testing.T) {
	site, p, _, sink, ep := lampPair(t)
	ctx := parityCtx(t)
	// node.New runs again with the host's context.
	if err := p.Device.Restart(context.WithValue(ctx, surfaceKey{}, "daemon")); err != nil {
		t.Fatal(err)
	}
	n := p.Device.Node()
	var mu sync.Mutex
	var seen []string
	stop := n.AddDiagnosticSection(diagreport.KindCommand, func(ctx context.Context, _ *diagreport.Report) []diagreport.Section {
		mu.Lock()
		seen = append(seen, surfaceOf(ctx))
		mu.Unlock()
		return nil
	})
	defer stop()
	sink.set(func(context.Context, bool) error {
		return contract.StatusError{Status: contract.StatusFailure, Message: "bulb offline"}
	})
	_, _ = fabrictest.Invoke(ctx, p, ep, onCmd())
	if err := site.Eventually(ctx, "the host-failure report", func() bool {
		for _, s := range n.DiagnosticReports(diagreport.KindCommand) {
			if r, ok := n.DiagnosticReport(s.ID); ok && r.Command != nil && r.Command.Trigger == diagreport.TriggerHostFailure {
				return true
			}
		}
		return false
	}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seen) == 0 {
		t.Fatal("the section source did not run")
	}
	for _, s := range seen {
		if s != "daemon" {
			t.Fatalf("section source surfaces %q, want node.New's %q", seen, "daemon")
		}
	}
}
