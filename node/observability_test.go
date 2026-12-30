// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node_test

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	basicinfo "thingfabric.dev/go-fabric/cluster/spec/basicinformation"
	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/controller/commissioner"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/surface"
)

// observedPair is a commissioned pair whose device reports to m and has
// one bridged light.
func observedPair(t *testing.T, site *fabrictest.Site, m *fabrictest.Metrics, extra func(*node.Config)) (*fabrictest.Pair, *device.OnOffLight) {
	t.Helper()
	light, err := device.NewOnOffLight(context.Background(), device.Options{Surface: surface.Policies{Version: surface.Matter16}, StableKey: device.StringKey("light"), Name: "Lamp"})
	if err != nil {
		t.Fatal(err)
	}
	pair := site.CommissionedPair(fabrictest.PairOptions{Device: fabrictest.Topology{
		Bridged: []node.Endpoint{light},
		Configure: func(cfg *node.Config) {
			cfg.Metrics = m
			if extra != nil {
				extra(cfg)
			}
		},
	}})
	checkMetricKeys(t, m)
	return pair, light
}

// checkMetricKeys fails the test, at its end, when a call m recorded
// carried other attribute keys than its name's
// (contract.MetricAttributeKeys): the guard of the key table over every
// test that observes a pair.
func checkMetricKeys(t *testing.T, m *fabrictest.Metrics) {
	t.Helper()
	t.Cleanup(func() {
		if err := m.CheckAttributeKeys(); err != nil {
			t.Errorf("metric attribute keys off the table: %v", err)
		}
	})
}

func observeContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	return ctx
}

// TestMetricsOfAPairing: commissioning establishes sessions (the gauge is
// set), every Interaction Model message counts both ways, and DeviceLoad
// keeps its own counters beside the port.
func TestMetricsOfAPairing(t *testing.T) {
	t.Parallel()
	site := fabrictest.NewSite(t, fabrictest.Options{})
	m := fabrictest.NewMetrics()
	pair, _ := observedPair(t, site, m, nil)
	ctx := observeContext(t)
	if _, err := fabrictest.Read(ctx, pair, client.AttributeAt(0, basicinfo.ClusterID, basicinfo.AttrNodeLabel)); err != nil {
		t.Fatal(err)
	}
	if v, ok := m.GaugeValue(node.MetricSessionsOpen); !ok || v < 1 {
		t.Errorf("sessions.open = %d (set %v), want at least the CASE session", v, ok)
	}
	if m.Count(node.MetricIMReceived) < 1 || m.Count(node.MetricIMSent) < 1 {
		t.Errorf("im.received %d, im.sent %d", m.Count(node.MetricIMReceived), m.Count(node.MetricIMSent))
	}
	load := pair.Device.Node().Bridge().DeviceLoad(0)
	if int64(load.TotalInteractionModelMessagesReceived) != m.Count(node.MetricIMReceived) {
		t.Errorf("DeviceLoad received %d, im.received %d: the two counters disagree",
			load.TotalInteractionModelMessagesReceived, m.Count(node.MetricIMReceived))
	}
	if m.Count(node.MetricPASEFailures) != 0 {
		t.Errorf("pase.failures = %d after a successful pairing", m.Count(node.MetricPASEFailures))
	}
}

// TestMetricsAttributeSetsOfTwoFabrics: with two fabrics on the device,
// sessions.open is one level per (fabric index, session type) and
// subscriptions.active one per fabric; im.received and im.sent count per
// fabric and session type, and their sums over the sets are DeviceLoad's
// totals; the commissioning sessions read 0 once they closed; a fabric
// removed reads 0 for its sets; a stopped device reads 0 for every set.
func TestMetricsAttributeSetsOfTwoFabrics(t *testing.T) {
	t.Parallel()
	site := fabrictest.NewSite(t, fabrictest.Options{})
	m := fabrictest.NewMetrics()
	a, light := observedPair(t, site, m, nil)
	ctx := observeContext(t)
	if err := a.Device.OpenWindow(ctx, 0); err != nil {
		t.Fatal(err)
	}
	b, err := site.AddController(fabrictest.ControllerOptions{FabricID: 0xB, NodeID: 0xB001}).Commission(ctx, a.Device, fabrictest.CommissionOptions{})
	if err != nil {
		t.Fatal(err)
	}
	fa, fb := fabricIndexOf(t, a), fabricIndexOf(t, b)
	caseOf := func(f datatype.FabricIndex) []slog.Attr {
		return []slog.Attr{slog.Int(contract.TraceFabricIndex, int(f)), slog.String(contract.TraceSessionType, contract.MetricSessionCASE)}
	}
	fabricOf := func(f datatype.FabricIndex) []slog.Attr {
		return []slog.Attr{slog.Int(contract.TraceFabricIndex, int(f))}
	}
	ep, _ := light.EndpointNumber()
	for _, p := range []*fabrictest.Pair{a, b} {
		if _, err := fabrictest.Read(ctx, p, client.AttributeAt(0, basicinfo.ClusterID, basicinfo.AttrNodeLabel)); err != nil {
			t.Fatal(err)
		}
	}
	sub, err := fabrictest.Subscribe(ctx, b, client.SubscribeRequest{
		Attributes: []client.AttributePath{client.AttributeAt(ep, onoffdef.ClusterID, onoffdef.AttrOnOff)},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Close()
	if err := site.Eventually(ctx, "a CASE session per fabric, no commissioning session", func() bool {
		va, _ := m.GaugeOf(node.MetricSessionsOpen, caseOf(fa)...)
		vb, _ := m.GaugeOf(node.MetricSessionsOpen, caseOf(fb)...)
		if va < 1 || vb < 1 {
			return false
		}
		for set, v := range m.GaugeSets(node.MetricSessionsOpen) {
			if v != 0 && strings.HasSuffix(set, "="+contract.MetricSessionPASE) {
				return false
			}
		}
		return true
	}); err != nil {
		t.Fatalf("sessions.open %v: %v", m.GaugeSets(node.MetricSessionsOpen), err)
	}
	if v, _ := m.GaugeOf(node.MetricSubscriptionsActive, fabricOf(fb)...); v != 1 {
		t.Errorf("subscriptions.active of fabric %d = %d, want 1 (all %v)", fb, v, m.GaugeSets(node.MetricSubscriptionsActive))
	}
	if v, _ := m.GaugeOf(node.MetricSubscriptionsActive, fabricOf(fa)...); v != 0 {
		t.Errorf("subscriptions.active of fabric %d = %d, want 0", fa, v)
	}
	for _, f := range []datatype.FabricIndex{fa, fb} {
		if m.CountOf(node.MetricIMReceived, caseOf(f)...) < 1 || m.CountOf(node.MetricIMSent, caseOf(f)...) < 1 {
			t.Errorf("fabric %d: im.received %d, im.sent %d, want both counted", f,
				m.CountOf(node.MetricIMReceived, caseOf(f)...), m.CountOf(node.MetricIMSent, caseOf(f)...))
		}
	}
	// The sums over the sets are DeviceLoad's totals.
	if err := site.Eventually(ctx, "DeviceLoad and the metrics agree", func() bool {
		load := a.Device.Node().Bridge().DeviceLoad(0)
		return int64(load.TotalInteractionModelMessagesReceived) == m.Count(node.MetricIMReceived) &&
			int64(load.TotalInteractionModelMessagesSent) == m.Count(node.MetricIMSent)
	}); err != nil {
		load := a.Device.Node().Bridge().DeviceLoad(0)
		t.Errorf("DeviceLoad received %d sent %d, metrics %d %d: %v", load.TotalInteractionModelMessagesReceived,
			load.TotalInteractionModelMessagesSent, m.Count(node.MetricIMReceived), m.Count(node.MetricIMSent), err)
	}
	// Fabric B leaves: its sessions and its subscription read 0.
	nb, err := b.Node()
	if err != nil {
		t.Fatal(err)
	}
	if err := site.Run(ctx, func(ctx context.Context) error { return b.Controller.Registry().Decommission(ctx, nb) }); err != nil {
		t.Fatalf("Decommission: %v", err)
	}
	if err := site.Eventually(ctx, "fabric B's sets at 0", func() bool {
		vs, _ := m.GaugeOf(node.MetricSessionsOpen, caseOf(fb)...)
		vu, _ := m.GaugeOf(node.MetricSubscriptionsActive, fabricOf(fb)...)
		return vs == 0 && vu == 0
	}); err != nil {
		t.Errorf("after fabric B left: sessions %v, subscriptions %v: %v",
			m.GaugeSets(node.MetricSessionsOpen), m.GaugeSets(node.MetricSubscriptionsActive), err)
	}
	if v, _ := m.GaugeOf(node.MetricSessionsOpen, caseOf(fa)...); v < 1 {
		t.Errorf("fabric A's sessions read %d after fabric B left", v)
	}
	// The device stops with fabric A's subscription live: every set reads
	// 0, and none comes back from a late close hook — the subscription is
	// kept for re-establishment, not counted.
	subA, err := fabrictest.Subscribe(ctx, a, client.SubscribeRequest{
		Attributes: []client.AttributePath{client.AttributeAt(ep, onoffdef.ClusterID, onoffdef.AttrOnOff)},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer subA.Close()
	if v, _ := m.GaugeOf(node.MetricSubscriptionsActive, fabricOf(fa)...); v != 1 {
		t.Errorf("subscriptions.active of fabric %d = %d before Stop, want 1", fa, v)
	}
	subs := a.Device.Node().Subscriptions()
	if err := a.Device.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	if n := subs.Active(); n != 0 {
		t.Errorf("%d subscriptions counted after Stop", n)
	}
	if err := site.Settle(ctx); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{node.MetricSessionsOpen, node.MetricSubscriptionsActive} {
		for set, v := range m.GaugeSets(name) {
			if v != 0 {
				t.Errorf("%s{%s} = %d after Stop", name, set, v)
			}
		}
	}
}

// TestMetricsSubscriptionsActive: a subscription sets the gauge to one,
// its close on the device back to zero.
func TestMetricsSubscriptionsActive(t *testing.T) {
	t.Parallel()
	site := fabrictest.NewSite(t, fabrictest.Options{})
	m := fabrictest.NewMetrics()
	pair, light := observedPair(t, site, m, nil)
	ctx := observeContext(t)
	ep, _ := light.EndpointNumber()
	sub, err := fabrictest.Subscribe(ctx, pair, client.SubscribeRequest{
		Attributes: []client.AttributePath{client.AttributeAt(ep, onoffdef.ClusterID, onoffdef.AttrOnOff)},
	})
	if err != nil {
		t.Fatal(err)
	}
	if v, _ := m.GaugeValue(node.MetricSubscriptionsActive); v != 1 {
		t.Errorf("subscriptions.active = %d after a subscribe, want 1", v)
	}
	defer sub.Close()
	// The device ends it: the close hook sets the gauge back.
	subs := pair.Device.Node().Subscriptions()
	open := subs.Snapshot()
	if len(open) != 1 {
		t.Fatalf("%d subscriptions open, want 1", len(open))
	}
	if err := subs.Close(open[0].ID); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if v, _ := m.GaugeValue(node.MetricSubscriptionsActive); v != 0 {
		t.Errorf("subscriptions.active = %d after the close, want 0", v)
	}
}

// TestMetricsPASEFailure: a commissioning with the wrong passcode counts
// one PASE failure and no lockout.
func TestMetricsPASEFailure(t *testing.T) {
	t.Parallel()
	site := fabrictest.NewSite(t, fabrictest.Options{})
	m := fabrictest.NewMetrics()
	u := site.UncommissionedPair(fabrictest.PairOptions{Device: fabrictest.Topology{
		Configure: func(cfg *node.Config) { cfg.Metrics = m },
	}})
	checkMetricKeys(t, m)
	ctx := observeContext(t)
	_, err := u.Controller.Commission(ctx, u.Device, fabrictest.CommissionOptions{Edit: func(o *commissioner.Options) {
		o.Passcode = 11223344
	}})
	if err == nil {
		t.Fatal("a commissioning with the wrong passcode succeeded")
	}
	if err := site.Eventually(ctx, "the failure", func() bool { return m.Count(node.MetricPASEFailures) >= 1 }); err != nil {
		t.Fatalf("pase.failures = %d: %v", m.Count(node.MetricPASEFailures), err)
	}
	if m.Count(node.MetricPASELockouts) != 0 {
		t.Errorf("pase.lockouts = %d after one failure", m.Count(node.MetricPASELockouts))
	}
}

// TestMetricsReassemblyAndRetransmit: a device added to the running
// node counts one reassembly; a report the network drops once is
// retransmitted and counted.
func TestMetricsReassemblyAndRetransmit(t *testing.T) {
	t.Parallel()
	site := fabrictest.NewSite(t, fabrictest.Options{})
	m := fabrictest.NewMetrics()
	pair, _ := observedPair(t, site, m, nil)
	ctx := observeContext(t)
	before := m.Count(node.MetricAggregatorReassemblies)
	second, err := device.NewOnOffLight(context.Background(), device.Options{Surface: surface.Policies{Version: surface.Matter16}, StableKey: device.StringKey("light2"), Name: "Lamp 2"})
	if err != nil {
		t.Fatal(err)
	}
	if err := pair.Device.Act(func(n *node.Node) error { return n.Aggregator().Add(ctx, second) }); err != nil {
		t.Fatal(err)
	}
	if got := m.Count(node.MetricAggregatorReassemblies); got != before+1 {
		t.Errorf("aggregator.reassemblies %d, want %d", got, before+1)
	}

	var mu sync.Mutex
	dropped := 0
	site.Net().Filter(func(d fabrictest.Datagram) bool {
		mu.Lock()
		defer mu.Unlock()
		if dropped == 0 && d.From.String() == pair.Device.Addr().String() {
			dropped++
			return false
		}
		return true
	})
	if _, err := fabrictest.Read(ctx, pair, client.AttributeAt(0, basicinfo.ClusterID, basicinfo.AttrNodeLabel)); err != nil {
		t.Fatalf("read with the device's reply dropped once: %v", err)
	}
	site.Net().Filter(nil)
	// The device counts a retransmission after its MRP tick has sent it
	// (bridge/ackpump.go tickOutboundReliable), so the controller's read
	// can return on the re-sent reply before the count lands: wait on the
	// site rather than read the counter once.
	if err := site.Eventually(ctx, "the retransmission's count", func() bool {
		return m.Count(node.MetricMRPRetransmits) >= 1
	}); err != nil {
		t.Errorf("mrp.retransmits = %d after a dropped reply: %v", m.Count(node.MetricMRPRetransmits), err)
	}
}

// TestDiagnosticEventsOnTheFacade: the node's trace is read from the
// facade, an inline observer sees each event as it is recorded, an
// asynchronous one gets the same events by Stop, and the capacity bounds
// the trace.
func TestDiagnosticEventsOnTheFacade(t *testing.T) {
	t.Parallel()
	site := fabrictest.NewSite(t, fabrictest.Options{})
	var mu sync.Mutex
	var inline, async []node.DiagnosticEvent
	pair := site.CommissionedPair(fabrictest.PairOptions{Device: fabrictest.Topology{
		Configure: func(cfg *node.Config) { cfg.Diagnostics = node.Diagnostics{Capacity: 2} },
		Prepare: func(n *node.Node) {
			n.OnDiagnosticEvent(func(_ context.Context, e node.DiagnosticEvent) {
				mu.Lock()
				inline = append(inline, e)
				mu.Unlock()
			})
			n.OnDiagnosticEventAsync(func(_ context.Context, e node.DiagnosticEvent) {
				mu.Lock()
				async = append(async, e)
				mu.Unlock()
			})
			stopped := n.OnDiagnosticEvent(func(context.Context, node.DiagnosticEvent) { t.Error("an unsubscribed observer ran") })
			stopped()
		},
	}})
	ctx := observeContext(t)
	n := pair.Device.Node()
	if err := pair.Controller.Restart(ctx); err != nil {
		t.Fatal(err)
	}
	// The controller's stop closes its session on the wire, the bridge
	// re-announces itself: two more events than the trace keeps.
	if err := site.Eventually(ctx, "the close", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(inline) >= 3
	}); err != nil {
		t.Fatal(err)
	}
	// Read once the node stopped: until then an event may come between the
	// trace and what the observers have.
	if err := pair.Device.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	events := n.DiagnosticEvents()
	if len(events) != 2 {
		t.Fatalf("%d events in a trace of capacity 2", len(events))
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.EqualFunc(inline, async, func(a, b node.DiagnosticEvent) bool { return a.At.Equal(b.At) && a.Message == b.Message }) {
		t.Errorf("async %d events differ from inline %d", len(async), len(inline))
	}
	// Newest first, as the ring's Snapshot.
	if last := inline[len(inline)-1]; events[0].Message != last.Message || !events[0].At.Equal(last.At) {
		t.Errorf("DiagnosticEvents()[0] = %q, the newest inline %q", events[0].Message, last.Message)
	}
}
