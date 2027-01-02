// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package controller_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/client/peer"
	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/diagreport"
	"thingfabric.dev/go-fabric/fabrictest"
)

// The controller side's reachability report: a rolling record per node,
// cut on demand and on its own when the node goes offline.

// diagnoseReach cuts n's report under the site's clock.
func diagnoseReach(t *testing.T, site *fabrictest.Site, c *controller.Controller, n *client.Node) *diagreport.Report {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	var r *diagreport.Report
	if err := site.Run(ctx, func(ctx context.Context) (err error) {
		r, err = c.DiagnoseReachability(ctx, n)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return r
}

func hasReach(r *diagreport.Report, kind, reason string) bool {
	for i := range r.Reachability.Events {
		if e := &r.Reachability.Events[i]; e.Kind == kind && (reason == "" || e.Reason == reason) {
			return true
		}
	}
	return false
}

func dumpReach(r *diagreport.Report) string {
	raw, _ := json.MarshalIndent(struct {
		D diagreport.Diagnosis
		B *diagreport.Reachability
		F []diagreport.Finding
	}{r.Diagnosis, r.Reachability, r.Findings}, "", " ")
	return string(raw)
}

// TestControllerReachabilityOffline: a connected node is reachable on
// demand, its liveness probe answered; a node that stops leaves an
// offline report on its own — its session lost, its record gone — and,
// started again, is reachable with the incident explained.
func TestControllerReachabilityOffline(t *testing.T) {
	t.Parallel()
	site, dev, c, n := sitePair(t, fabrictest.Topology{}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	if err := site.Eventually(ctx, "the node is connected", func() bool { return n.ConnectionState() == client.Connected }); err != nil {
		t.Fatal(err)
	}
	live := diagnoseReach(t, site, c, n)
	if !live.Reachability.Reachable || live.Outcome != diagreport.OutcomeSucceeded || live.Role != diagreport.RoleController ||
		live.Reachability.Node != n.ID() || len(live.Reachability.Addresses) == 0 || !hasReach(live, diagreport.ReachSessionOpened, "") {
		t.Fatalf("connected node:\n%s", dumpReach(live))
	}
	for _, f := range live.Findings {
		if f.Probe == diagreport.ProbeLiveness && !f.OK {
			t.Fatalf("liveness probe failed on a connected node: %+v", f)
		}
		// The site's network is in memory: the kernel's routing table knows
		// nothing of it, and macOS names no route to its addresses.
		if f.Probe == diagreport.ProbeRoute {
			t.Fatalf("the kernel was asked for a route on a socket that is not its own: %+v", f)
		}
	}

	if err := dev.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	var off *diagreport.Report
	if err := site.Eventually(ctx, "the offline report", func() bool {
		for _, s := range c.DiagnosticReports(diagreport.KindReachability) {
			if r, ok := c.DiagnosticReport(s.ID); ok && r.Reachability != nil && r.Reachability.Trigger == diagreport.TriggerOffline {
				off = r
				return true
			}
		}
		return false
	}); err != nil {
		t.Fatalf("%v: %+v", err, c.DiagnosticReports(diagreport.KindReachability))
	}
	if off.Reachability.Reachable || off.Outcome != diagreport.OutcomeFailed || !hasReach(off, diagreport.ReachPeerLost, "") {
		t.Fatalf("offline report:\n%s", dumpReach(off))
	}
	switch off.Diagnosis.Code {
	case diagreport.CodePeerNotAdvertising, diagreport.CodePeerNoResponse, diagreport.CodeRetryPending:
	case diagreport.CodeHostNoIPv6:
		if off.Environment.IPv6 {
			t.Fatalf("host-no-ipv6 on a host with IPv6:\n%s", dumpReach(off))
		}
	default:
		t.Fatalf("offline code %q:\n%s", off.Diagnosis.Code, dumpReach(off))
	}

	if err := dev.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := site.Eventually(ctx, "the node is connected again", func() bool { return n.ConnectionState() == client.Connected }); err != nil {
		t.Fatal(err)
	}
	back := diagnoseReach(t, site, c, n)
	if !back.Reachability.Reachable {
		t.Fatalf("reconnected node:\n%s", dumpReach(back))
	}
	if back.Diagnosis.Code != diagreport.CodePeerRestarted && back.Diagnosis.Code != diagreport.CodeSessionLost {
		t.Fatalf("reconnected code %q, want peer-restarted or session-lost:\n%s", back.Diagnosis.Code, dumpReach(back))
	}
}

// TestControllerReachabilityAlternateAddress: an address monitor run
// whose alternate address answered explains a recovered node as an
// address change.
func TestControllerReachabilityAlternateAddress(t *testing.T) {
	t.Parallel()
	site, _, c, n := sitePair(t, fabrictest.Topology{}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if err := site.Eventually(ctx, "the node is connected", func() bool { return n.ConnectionState() == client.Connected }); err != nil {
		t.Fatal(err)
	}
	controller.ReachProbe(c, n, peer.Reachability{Reason: peer.ReasonAddressChange, OK: true, Address: "[fd00::2]:5540"})
	r := diagnoseReach(t, site, c, n)
	if r.Diagnosis.Code != diagreport.CodePeerAddressChanged || !r.Reachability.Reachable {
		t.Fatalf("code %q:\n%s", r.Diagnosis.Code, dumpReach(r))
	}
}

// TestControllerReachabilityArguments: no node and a closed controller
// are refused.
func TestControllerReachabilityArguments(t *testing.T) {
	t.Parallel()
	site, c := siteControllerClosable(t)
	if _, err := c.DiagnoseReachability(context.Background(), nil); !errors.Is(err, client.ErrNotCommissioned) {
		t.Fatalf("nil node: %v", err)
	}
	// A controller without an OTA provider has no update recorder, the
	// answer a node gives too.
	if _, err := c.DiagnoseUpdate(context.Background(), nil); !errors.Is(err, diagreport.ErrNoRecorder) {
		t.Fatalf("update without OTA: %v, want diagreport.ErrNoRecorder", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if err := site.Run(ctx, c.Close); err != nil {
		t.Fatal(err)
	}
	if _, err := c.DiagnoseReachability(context.Background(), nil); !errors.Is(err, controller.ErrClosed) {
		t.Fatalf("closed: %v", err)
	}
}

// siteControllerClosable is a controller on a site without a pairing.
func siteControllerClosable(t *testing.T) (*fabrictest.Site, *controller.Controller) {
	t.Helper()
	site, _, c := siteController(t, fabrictest.Topology{}, nil)
	return site, c
}

// TestControllerReachabilityForgetsDecommissioned: a decommissioned
// node's record goes with it, and nothing of the node stays in the recorder.
func TestControllerReachabilityForgetsDecommissioned(t *testing.T) {
	t.Parallel()
	site, _, c, n := sitePair(t, fabrictest.Topology{}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	if err := site.Eventually(ctx, "the node is connected", func() bool { return n.ConnectionState() == client.Connected }); err != nil {
		t.Fatal(err)
	}
	a, ok := n.PeerAddress()
	if !ok || !controller.ReachRecorded(c, uint64(a.NodeID)) {
		t.Fatal("no record of the connected node")
	}
	if err := site.Run(ctx, func(ctx context.Context) error { return c.Registry().Decommission(ctx, n) }); err != nil {
		t.Fatal(err)
	}
	if err := site.Eventually(ctx, "the record to go", func() bool { return !controller.ReachRecorded(c, uint64(a.NodeID)) }); err != nil {
		t.Fatal(err)
	}
	if n := controller.ReachRemembered(c); n != 0 {
		t.Errorf("the recorder holds %d entries after its only node was removed", n)
	}
}
