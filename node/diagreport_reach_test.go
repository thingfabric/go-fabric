// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node_test

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/cluster/spec"
	bidef "thingfabric.dev/go-fabric/cluster/spec/basicinformation"
	opcreds "thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/diagreport"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/fabrictestseam"
	"thingfabric.dev/go-fabric/mdns"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/secure/operational"
)

// The device side's reachability report: a rolling record per fabric,
// cut on demand and on its own when a fabric goes offline or is removed.

// awaitReachReport waits, moving the site's clock, for a reachability
// report of dev that want accepts.
func awaitReachReport(t *testing.T, site *fabrictest.Site, dev *fabrictest.Device, what string, want func(*diagreport.Report) bool) *diagreport.Report {
	t.Helper()
	var got *diagreport.Report
	err := site.Eventually(parityCtx(t), what, func() bool {
		kept := dev.Node().DiagnosticReports(diagreport.KindReachability)
		for i := range kept {
			if r, ok := dev.Node().DiagnosticReport(kept[i].ID); ok && r != nil && want(r) {
				got = r
				return true
			}
		}
		return false
	})
	if err != nil {
		kept := dev.Node().DiagnosticReports(diagreport.KindReachability)
		codes := make([]string, 0, len(kept))
		for i := range kept {
			codes = append(codes, string(kept[i].Outcome)+":"+string(kept[i].Code))
		}
		t.Fatalf("%v; kept %v", err, codes)
	}
	return got
}

// awaitRecorded waits until dev's recorders hold subscription id: the
// controller has the SubscribeResponse before the device records it.
func awaitRecorded(t *testing.T, site *fabrictest.Site, dev *fabrictest.Device, id uint32) {
	t.Helper()
	if err := site.Eventually(parityCtx(t), "the recorded subscription", func() bool {
		return node.SubscriptionRecorded(dev.Node(), id)
	}); err != nil {
		t.Fatal(err)
	}
}

// wantReachCode holds r's code to want — or to host-no-ipv6 on a host the
// report finds without IPv6, which outranks every network verdict.
func wantReachCode(t *testing.T, r *diagreport.Report, want diagreport.Code) {
	t.Helper()
	if r.Diagnosis.Code == want || (r.Diagnosis.Code == diagreport.CodeHostNoIPv6 && !r.Environment.IPv6) {
		return
	}
	raw, _ := json.MarshalIndent(r.Reachability, "", " ")
	t.Fatalf("code %q, want %q; evidence %q\n%s", r.Diagnosis.Code, want, r.Diagnosis.Evidence, raw)
}

func removeFabric(ctx context.Context, p *fabrictest.Pair, idx datatype.FabricIndex) error {
	_, err := fabrictest.Invoke(ctx, p, 0, spec.CustomRequest{Cluster: opcreds.ClusterID, Command: opcreds.CmdRemoveFabric, Fields: opcreds.RemoveFabricRequest{FabricIndex: idx}})
	return err
}

// TestNodeReachabilityFabricRemoved: a RemoveFabric cuts the removed
// fabric's report on its own, naming the remover — another fabric's
// administrator with its ecosystem, or the fabric itself.
func TestNodeReachabilityFabricRemoved(t *testing.T) {
	for _, self := range []bool{false, true} {
		name := map[bool]string{false: "by another admin", true: "by itself"}[self]
		t.Run(name, func(t *testing.T) {
			site := quietSite(t)
			ctx := parityCtx(t)
			dev := site.AddDevice(fabrictest.Topology{})
			a, err := site.AddController(fabrictest.ControllerOptions{FabricID: 0xA, NodeID: 0xA001}).Commission(ctx, dev, fabrictest.CommissionOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if err := dev.OpenWindow(ctx, 0); err != nil {
				t.Fatal(err)
			}
			b, err := site.AddController(fabrictest.ControllerOptions{FabricID: 0xB, NodeID: 0xB001}).Commission(ctx, dev, fabrictest.CommissionOptions{})
			if err != nil {
				t.Fatal(err)
			}
			ai, bi := fabricIndexOf(t, a), fabricIndexOf(t, b)
			remover := b
			if self {
				remover = a
			}
			if err := removeFabric(ctx, remover, ai); err != nil {
				t.Logf("RemoveFabric: %v", err) // a fabric removing itself may lose the answer with its session
			}
			r := awaitReachReport(t, site, dev, "the fabric-removed report", func(r *diagreport.Report) bool {
				return r.Reachability != nil && r.Reachability.Trigger == diagreport.TriggerFabricRemoved
			})
			if r.Diagnosis.Code != diagreport.CodeFabricRemoved || r.Reachability.FabricPresent || r.Reachability.FabricIndex != uint8(ai) {
				t.Fatalf("code %q present %v fabric %d", r.Diagnosis.Code, r.Reachability.FabricPresent, r.Reachability.FabricIndex)
			}
			var removed *diagreport.ReachEvent
			for i := range r.Reachability.Events {
				if e := &r.Reachability.Events[i]; e.Kind == diagreport.ReachFabricRemoved {
					removed = e
				}
			}
			wantAccessing := uint8(bi)
			if self {
				wantAccessing = uint8(ai)
			}
			if removed == nil || removed.Reason != "command" || removed.AccessingFabric != wantAccessing || removed.NodeID == "" {
				t.Fatalf("removal event %+v, want the command over fabric %d with the remover's node id", removed, wantAccessing)
			}
			evidence := strings.Join(r.Diagnosis.Evidence, " ")
			if self != strings.Contains(evidence, "removed itself") {
				t.Errorf("evidence %q", evidence)
			}
			if !self && len(r.Fabrics) != 2 {
				t.Errorf("fabrics %+v, want the removed fabric and the remover's", r.Fabrics)
			}
			if pub, _ := json.Marshal(r.Public()); strings.Contains(string(pub), removed.NodeID) {
				t.Error("the public report holds the remover's node id")
			}
		})
	}
}

// TestNodeReachabilitySubscriptionLost: a controller that stops
// acknowledging ends its subscription (report-unacknowledged), and the
// fabric's offline report follows once no Sigma1 came within the
// subscription's maximum interval: controller-silent. On demand before
// the loss, the fabric is reachable with its subscription recorded.
func TestNodeReachabilitySubscriptionLost(t *testing.T) {
	site := quietSite(t)
	ctx := parityCtx(t)
	dev := site.AddDevice(fabrictest.Topology{})
	c := site.AddController(fabrictest.ControllerOptions{})
	p, err := c.Commission(ctx, dev, fabrictest.CommissionOptions{})
	if err != nil {
		t.Fatal(err)
	}
	fi := fabricIndexOf(t, p)
	sub, err := fabrictest.Subscribe(ctx, p, interaction.SubscribeRequest{
		Attributes:       []im.ConcreteAttributePath{attrPath(0, bidef.ClusterID, bidef.AttrNodeLabel)},
		MinIntervalFloor: interaction.Interval(time.Second), MaxIntervalCeiling: interaction.Interval(10 * time.Second),
		Updated: func(context.Context, *interaction.Report) error { return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(sub.Close)
	awaitRecorded(t, site, dev, sub.ID())
	live, err := dev.Node().DiagnoseReachability(ctx, fi)
	if err != nil {
		t.Fatal(err)
	}
	if !live.Reachability.Reachable || live.Outcome != diagreport.OutcomeSucceeded || len(live.Reachability.Subscriptions) != 1 || live.Reachability.Subscriptions[0].MaxIntervalS == 0 {
		t.Fatalf("on demand: reachable %v outcome %s subscriptions %+v", live.Reachability.Reachable, live.Outcome, live.Reachability.Subscriptions)
	}
	ctl := c.Addr()
	site.Net().Filter(func(d fabrictest.Datagram) bool { return !d.From.IP.Equal(ctl.IP) || d.From.Port != ctl.Port })
	r := awaitReachReport(t, site, dev, "the offline report", func(r *diagreport.Report) bool {
		return r.Reachability != nil && r.Reachability.Trigger == diagreport.TriggerOffline
	})
	site.Net().Filter(nil)
	wantReachCode(t, r, diagreport.CodeControllerSilent)
	subs := r.Reachability.Subscriptions
	if len(subs) != 1 || subs[0].EndReason != diagreport.EndReportUnacknowledged || subs[0].Ended.IsZero() {
		t.Fatalf("subscriptions %+v, want one ended report-unacknowledged", subs)
	}
	if r.Diagnosis.Summary == "" || r.Error == "" {
		t.Errorf("summary %q error %q", r.Diagnosis.Summary, r.Error)
	}
}

// TestNodeReachabilityRestarted: a device restarted while its controller
// is away records its start, and no controller connected since:
// node-restarted. Before the restart the same silence is no restart: the
// fabric was added since the device started.
func TestNodeReachabilityRestarted(t *testing.T) {
	site := quietSite(t)
	ctx := parityCtx(t)
	dev := site.AddDevice(fabrictest.Topology{})
	c := site.AddController(fabrictest.ControllerOptions{})
	p, err := c.Commission(ctx, dev, fabrictest.CommissionOptions{})
	if err != nil {
		t.Fatal(err)
	}
	fi := fabricIndexOf(t, p)
	c.Close()
	before, err := dev.Node().DiagnoseReachability(ctx, fi)
	if err != nil {
		t.Fatal(err)
	}
	if before.Diagnosis.Code == diagreport.CodeNodeRestarted {
		t.Fatalf("before the restart: code %q; evidence %q", before.Diagnosis.Code, before.Diagnosis.Evidence)
	}
	if err := dev.Restart(ctx); err != nil {
		t.Fatal(err)
	}
	r, err := dev.Node().DiagnoseReachability(ctx, fi)
	if err != nil {
		t.Fatal(err)
	}
	if !r.Reachability.FabricPresent || r.Reachability.Started.IsZero() {
		t.Fatalf("present %v started %v", r.Reachability.FabricPresent, r.Reachability.Started)
	}
	wantReachCode(t, r, diagreport.CodeNodeRestarted)
	if _, err := dev.Node().DiagnoseReachability(ctx, 0x77); err == nil {
		t.Error("an unknown fabric was diagnosed")
	}
}

// TestNodeReachabilityInjected drives the signals a site cannot produce
// cheaply — session-table evictions and a failed announcement — through
// the recorder's own hooks: three per-peer evictions in a row are a
// controller's session churn; an announcement that reached no interface
// is mdns-send-failed.
func TestNodeReachabilityInjected(t *testing.T) {
	site := quietSite(t)
	ctx := parityCtx(t)
	dev := site.AddDevice(fabrictest.Topology{})
	c := site.AddController(fabrictest.ControllerOptions{})
	p, err := c.Commission(ctx, dev, fabrictest.CommissionOptions{})
	if err != nil {
		t.Fatal(err)
	}
	fi := fabricIndexOf(t, p)
	c.Close()
	first, err := dev.Node().DiagnoseReachability(ctx, fi)
	if err != nil {
		t.Fatal(err)
	}
	instance := first.Reachability.Instance
	if instance == "" {
		t.Fatal("no operational instance")
	}
	n := dev.Node()
	node.ReachMDNSEvent(n, mdns.ResponderEvent{At: site.Clock().Now(), Kind: mdns.ResponderAnnounced, Interface: "eth0", Reach: "failed", Instances: []string{instance}})
	r, err := n.DiagnoseReachability(ctx, fi)
	if err != nil {
		t.Fatal(err)
	}
	wantReachCode(t, r, diagreport.CodeMDNSSendFailed)

	for id := range datatype.SessionID(3) {
		node.ReachEvicted(n, 0x100+id, operational.EvictedPerPeer)
		node.ReachSessionClosed(n, node.SessionInfo{ID: 0x100 + id, FabricIndex: fi, PeerNodeID: 0x1})
	}
	r, err = n.DiagnoseReachability(ctx, fi)
	if err != nil {
		t.Fatal(err)
	}
	if r.Diagnosis.Code != diagreport.CodeControllerSessionChurn {
		t.Fatalf("code %q, want %q", r.Diagnosis.Code, diagreport.CodeControllerSessionChurn)
	}
	closes := 0
	for _, e := range r.Reachability.Events {
		if e.Kind == diagreport.ReachSessionClosed && e.Reason == diagreport.CloseEvictedPerPeer {
			closes++
		}
	}
	if closes != 3 {
		t.Errorf("%d evicted closes recorded, want 3", closes)
	}
}

// subscribeNodeLabel subscribes p's controller to the device's NodeLabel
// with a minute's maximum interval.
func subscribeNodeLabel(t *testing.T, p *fabrictest.Pair) {
	t.Helper()
	sub, err := fabrictest.Subscribe(parityCtx(t), p, interaction.SubscribeRequest{
		Attributes:       []im.ConcreteAttributePath{attrPath(0, bidef.ClusterID, bidef.AttrNodeLabel)},
		MinIntervalFloor: interaction.Interval(time.Second), MaxIntervalCeiling: interaction.Interval(10 * time.Second),
		Updated: func(context.Context, *interaction.Report) error { return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(sub.Close)
}

// dropFrom drops every datagram c sends.
func dropFrom(site *fabrictest.Site, c *fabrictest.Controller) {
	addr := c.Addr()
	site.Net().Filter(func(d fabrictest.Datagram) bool { return !d.From.IP.Equal(addr.IP) || d.From.Port != addr.Port })
}

// awaitReachable waits, moving the site's clock, until fabric fi's
// on-demand report says reachable is want.
func awaitReachable(t *testing.T, site *fabrictest.Site, dev *fabrictest.Device, fi datatype.FabricIndex, want bool) *diagreport.Report {
	t.Helper()
	var got *diagreport.Report
	if err := site.Eventually(parityCtx(t), "the fabric's reachability", func() bool {
		r, err := dev.Node().DiagnoseReachability(parityCtx(t), fi)
		got = r
		return err == nil && r.Reachability.Reachable == want
	}); err != nil {
		t.Fatal(err)
	}
	return got
}

// TestNodeReachabilityReestablished: a subscription the restarted device
// re-establishes is recorded as live (reason "reestablished"), so the
// fabric is reachable on demand, and losing its controller afterwards
// cuts the offline report with the subscription's end.
func TestNodeReachabilityReestablished(t *testing.T) {
	site := quietSite(t)
	ctx := parityCtx(t)
	dev := site.AddDevice(fabrictest.Topology{})
	c := site.AddController(fabrictest.ControllerOptions{})
	p, err := c.Commission(ctx, dev, fabrictest.CommissionOptions{})
	if err != nil {
		t.Fatal(err)
	}
	fi := fabricIndexOf(t, p)
	subscribeNodeLabel(t, p)
	if err := site.Eventually(ctx, "the device to persist the subscription", func() bool {
		rows, err := dev.Node().Store().LoadServerSubscriptions(ctx)
		return err == nil && len(rows) > 0
	}); err != nil {
		t.Fatal(err)
	}
	// Stopped without a word to the controller, so the subscription stays
	// persisted and the restarted device re-establishes it.
	dropFrom(site, c)
	devAddr := dev.Addr().String()
	site.Net().Filter(func(d fabrictest.Datagram) bool { return d.From.String() != devAddr })
	if err := dev.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	site.Net().Filter(nil)
	if err := dev.Start(ctx); err != nil {
		t.Fatal(err)
	}
	live := awaitReachable(t, site, dev, fi, true)
	reestablished := false
	for _, e := range live.Reachability.Events {
		reestablished = reestablished || (e.Kind == diagreport.ReachSubscriptionEstablished && e.Reason == "reestablished")
	}
	if !reestablished || len(live.Reachability.Subscriptions) != 1 {
		t.Fatalf("subscriptions %+v, events without a re-established subscription: %+v", live.Reachability.Subscriptions, live.Reachability.Events)
	}
	dropFrom(site, c)
	r := awaitReachReport(t, site, dev, "the offline report", func(r *diagreport.Report) bool {
		return r.Reachability != nil && r.Reachability.Trigger == diagreport.TriggerOffline
	})
	site.Net().Filter(nil)
	subs := r.Reachability.Subscriptions
	if len(subs) != 1 || subs[0].Ended.IsZero() {
		t.Fatalf("subscriptions %+v, want the re-established one ended", subs)
	}
}

// TestNodeReachabilityTwoFabrics: another fabric's controller connecting
// while this fabric's is gone neither holds back this fabric's offline
// report nor becomes its handshake verdict, and its Sigma1 is recorded
// for its own fabric with the address the route probe checks.
func TestNodeReachabilityTwoFabrics(t *testing.T) {
	site := quietSite(t)
	ctx := parityCtx(t)
	dev := site.AddDevice(fabrictest.Topology{})
	ca := site.AddController(fabrictest.ControllerOptions{FabricID: 0xA, NodeID: 0xA001})
	a, err := ca.Commission(ctx, dev, fabrictest.CommissionOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := dev.OpenWindow(ctx, 0); err != nil {
		t.Fatal(err)
	}
	cb := site.AddController(fabrictest.ControllerOptions{FabricID: 0xB, NodeID: 0xB001})
	b, err := cb.Commission(ctx, dev, fabrictest.CommissionOptions{})
	if err != nil {
		t.Fatal(err)
	}
	ai, bi := fabricIndexOf(t, a), fabricIndexOf(t, b)
	subscribeNodeLabel(t, a)
	dropFrom(site, ca)
	awaitReachable(t, site, dev, ai, false)
	// B's controller opens a new session: its Sigma1 arrives while A's
	// offline check waits.
	bn, err := b.Node()
	if err != nil {
		t.Fatal(err)
	}
	if err := cb.Restart(ctx); err != nil {
		t.Fatal(err)
	}
	restored := cb.Registry().Get(bn.ID())
	if restored == nil {
		t.Fatal("B's node not restored")
	}
	if err := site.Run(ctx, func(ctx context.Context) error {
		_, err := restored.Read(ctx, client.ReadRequest{Attributes: []im.ConcreteAttributePath{attrPath(0, bidef.ClusterID, bidef.AttrNodeLabel)}})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	r := awaitReachReport(t, site, dev, "fabric A's offline report", func(r *diagreport.Report) bool {
		return r.Reachability != nil && r.Reachability.Trigger == diagreport.TriggerOffline && r.Reachability.FabricIndex == uint8(ai)
	})
	site.Net().Filter(nil)
	wantReachCode(t, r, diagreport.CodeControllerSilent)
	for _, e := range r.Reachability.Events {
		if e.Kind == diagreport.ReachSigma1 && e.FabricIndex == uint8(bi) {
			t.Fatalf("fabric A's report holds fabric B's Sigma1 %+v", e)
		}
	}
	rb, err := dev.Node().DiagnoseReachability(ctx, bi)
	if err != nil {
		t.Fatal(err)
	}
	var sigma1, opened bool
	for _, e := range rb.Reachability.Events {
		sigma1 = sigma1 || (e.Kind == diagreport.ReachSigma1 && e.FabricIndex == uint8(bi) && e.Peer != "")
		opened = opened || (e.Kind == diagreport.ReachSessionOpened && e.FabricIndex == uint8(bi) && e.Peer != "")
	}
	if !sigma1 || !opened {
		t.Fatalf("fabric B's record: attributed Sigma1 %v, session with its address %v; events %+v", sigma1, opened, rb.Reachability.Events)
	}
	if hasRouteProbe(rb) {
		t.Fatalf("findings %+v: the kernel was asked for a route on an in-memory network", rb.Findings)
	}
}

func hasRouteProbe(r *diagreport.Report) bool {
	return slices.ContainsFunc(r.Findings, func(f diagreport.Finding) bool { return f.Probe == diagreport.ProbeRoute })
}

// TestNodeReachabilityRouteProbeOnKernelSocket: on a socket of the kernel's,
// one the host opened included, the report asks it for a route to the
// controller the record holds.
func TestNodeReachabilityRouteProbeOnKernelSocket(t *testing.T) {
	site := fabrictest.NewSite(t, fabrictest.Options{Loopback: true, Logger: slog.New(slog.DiscardHandler)})
	ctx := parityCtx(t)
	dev := site.AddDevice(fabrictest.Topology{})
	p, err := site.AddController(fabrictest.ControllerOptions{}).Commission(ctx, dev, fabrictest.CommissionOptions{})
	if err != nil {
		t.Fatal(err)
	}
	r, err := dev.Node().DiagnoseReachability(ctx, fabricIndexOf(t, p))
	if err != nil {
		t.Fatal(err)
	}
	if !hasRouteProbe(r) {
		t.Fatalf("findings %+v, want the route probe to the controller", r.Findings)
	}
}

// TestNodeReachabilityEvictionRecorded drives a real per-peer eviction —
// a controller that opens more sessions than the device keeps for one
// peer — and holds the record to the order the session table runs: the
// eviction's cause first, then the close, recorded with that cause.
func TestNodeReachabilityEvictionRecorded(t *testing.T) {
	site := quietSite(t)
	ctx := parityCtx(t)
	dev := site.AddDevice(fabrictest.Topology{})
	p, err := site.AddController(fabrictest.ControllerOptions{}).Commission(ctx, dev, fabrictest.CommissionOptions{})
	if err != nil {
		t.Fatal(err)
	}
	fi := fabricIndexOf(t, p)
	for i := range operational.MaxSessionsPerPeer + 1 {
		if err := site.Step(ctx, time.Second); err != nil {
			t.Fatal(err)
		}
		for _, s := range fabrictestseam.PairOf(p).Peer().Sessions() {
			s.HandlePeerLoss(errors.New("test: dropped on the controller"))
		}
		if _, err := fabrictest.Read(ctx, p, attrPath(0, bidef.ClusterID, bidef.AttrNodeLabel)); err != nil {
			t.Fatalf("read %d on a new session: %v", i, err)
		}
	}
	var evicted *diagreport.ReachEvent
	if err := site.Eventually(ctx, "the evicted session's close", func() bool {
		r, err := dev.Node().DiagnoseReachability(ctx, fi)
		if err != nil {
			return false
		}
		for i := range r.Reachability.Events {
			if e := r.Reachability.Events[i]; e.Kind == diagreport.ReachSessionClosed && e.Reason == diagreport.CloseEvictedPerPeer {
				evicted = &e
				return true
			}
		}
		return false
	}); err != nil {
		t.Fatal(err)
	}
	if evicted.Session == 0 || evicted.FabricIndex != uint8(fi) {
		t.Fatalf("evicted close %+v", evicted)
	}
}
