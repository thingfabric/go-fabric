// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package node_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/cluster/spec"
	bidef "thingfabric.dev/go-fabric/cluster/spec/basicinformation"
	opcreds "thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/diagreport"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/mdns"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/secure/operational"
)

// The device side's reachability report (concept v14 §H row
// `reachability`): a rolling record per fabric, cut on demand and on its
// own when a fabric goes offline or is removed.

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
		MinIntervalFloor: interaction.Interval(time.Second), MaxIntervalCeiling: interaction.Interval(60 * time.Second),
		Updated: func(*interaction.Report) error { return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(sub.Close)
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
// node-restarted.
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
