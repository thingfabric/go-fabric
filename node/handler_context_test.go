// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package node_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/cluster/onoff"
	"thingfabric.dev/go-fabric/cluster/spec"
	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	scenesdef "thingfabric.dev/go-fabric/cluster/spec/scenesmanagement"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/diagreport"
	epmem "thingfabric.dev/go-fabric/endpoint/memstore"
	"thingfabric.dev/go-fabric/fabrictest"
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
	srv, err := onoff.New(onoff.Config{Features: onoffdef.FeatureLighting, Sink: sink, TimeSource: site.Clock()})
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

// TestNodeHandlerContextNilFailsStart: a hook that returns nil is a
// programming error Start reports before it serves.
func TestNodeHandlerContextNilFailsStart(t *testing.T) {
	cfg := minimalConfig(nil)
	cfg.Store = node.StorePorts{Credentials: memstore.New(), Endpoints: epmem.New()}
	cfg.HandlerContext = func(context.Context) context.Context { return nil }
	n := newNode(t, cfg)
	if err := n.Start(t.Context()); err == nil {
		t.Fatal("Start served under a nil handler context")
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
