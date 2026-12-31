// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package controller

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/diagreport"
	"thingfabric.dev/go-fabric/internal/diagrecord"
)

// DiagnoseReachability cuts a [diagreport.KindReachability] report of n
// now and keeps it: the controller's record of the node — its CASE
// sessions established, closed and lost, the StatusReports its
// handshakes were answered with (NoSharedTrustRoots, InvalidParam, Busy),
// its CloseSession, the contact attempts and the address monitor's
// probes, its operational record appearing and leaving DNS-SD, its
// connection states, its StartUp, ShutDown and Leave events, its
// subscription's state and its ICD Check-Ins — with the probes run now:
// the operational resolve of its record, an empty read on each of its
// addresses over the session (matter.js's liveness probe, never on a
// Long Idle Time ICD, whose session a failed probe would close), a route
// to each address, the host's IPv6 and the clock; classified into why the
// node is unreachable or its reconnect hangs. The controller also cuts
// such a report on its own when a node goes offline (it waits for the
// node's operational record), leaves the fabric or no longer holds it. A
// node not commissioned is [client.ErrNotCommissioned]; after Close,
// [ErrClosed]. The report is the full variant;
// [diagreport.Report.Public] is the one fit for a public issue.
func (c *Controller) DiagnoseReachability(ctx context.Context, n *client.Node) (*DiagnosticReport, error) {
	if _, ok := c.open(); !ok {
		return nil, ErrClosed
	}
	if n == nil {
		return nil, fmt.Errorf("controller: diagnose reachability: %w", client.ErrNotCommissioned)
	}
	a, ok := n.PeerAddress()
	if !ok {
		return nil, fmt.Errorf("controller: node %s: %w", n.ID(), client.ErrNotCommissioned)
	}
	return c.reachabilityReport(ctx, n.ID(), nodeHex(a.NodeID), diagreport.TriggerOnDemand, true)
}

// reachabilityReport cuts the report of the node with operational id
// node (local its local id when known), with trigger; probe runs the
// probes that send (the resolve and the liveness reads).
func (c *Controller) reachabilityReport(ctx context.Context, local, node, trigger string, probe bool) (*diagreport.Report, error) {
	rec := c.reach
	st, open := c.open()
	if rec == nil || c.reports == nil || !open {
		return nil, ErrClosed
	}
	events, dropped, fabric, started := rec.snapshot(node)
	n := c.reachNode(local, node)
	b := &diagreport.Reachability{Trigger: trigger, FabricIndex: fabric, NodeID: node, Node: local, Started: started, Events: events}
	var addrs []netip.AddrPort
	lit := false
	if n != nil {
		b.Node = n.ID()
		if a, ok := n.PeerAddress(); ok {
			b.FabricIndex = uint8(a.FabricIndex)
		}
		s := n.ConnectionState()
		b.State, b.Reachable = stateName(s), s == client.Connected
		for _, na := range n.Record().Addresses {
			ap := netip.AddrPortFrom(na.IP.Unmap(), na.Port)
			addrs = append(addrs, ap)
			b.Addresses = append(b.Addresses, diagreport.Address{IP: ap.Addr().String(), Port: ap.Port(), Class: diagreport.ClassOf(ap.Addr())})
		}
		b.ICD, lit = reachICD(n, rec.clk.Now())
	}
	if f := c.fabric; f != nil {
		cfid := f.Identity.CompressedFabricID
		b.Instance = strings.ToUpper(hex.EncodeToString(cfid[:])) + "-" + node
	}
	now := rec.clk.Now()
	r := &diagreport.Report{
		Schema: diagreport.SchemaID, Kind: diagreport.KindReachability, Variant: diagreport.Full, ID: diagrecord.NewReportID(),
		Role: diagreport.RoleController, Start: started, End: now, Outcome: diagreport.OutcomeFailed,
		Module: diagrecord.ModuleInfo(), Salt: diagrecord.NewSalt(), Steps: []diagreport.Step{}, Reachability: b,
		Fabrics: []diagreport.Fabric{{Index: b.FabricIndex, Own: true}},
	}
	if len(events) > 0 && events[0].At.Before(r.Start) {
		r.Start = events[0].At
	}
	if b.Reachable {
		r.Outcome = diagreport.OutcomeSucceeded
	}
	r.NoteTruncated("reachability.events", dropped)
	mdnsName := ""
	if st.names != nil {
		mdnsName = "go-fabric client/discovery"
	}
	r.Environment = diagrecord.Environment(mdnsName, false, c.injectedClock)
	r.Findings = c.reachProbes(ctx, r, st.names, n, addrs, probe && !lit)
	r.Diagnosis = diagreport.Classify(r)
	if r.Outcome != diagreport.OutcomeSucceeded {
		r.Error = r.Diagnosis.Summary
	}
	r.Fit(diagreport.MaxBytes)
	r.Sections = c.reports.Sections(ctx, r)
	c.reports.Add(context.WithoutCancel(ctx), r)
	return r.Clone(), nil
}

// reachNode is the registry's node with local id, else the commissioned
// node with operational id node; nil for none.
func (c *Controller) reachNode(local, node string) *client.Node {
	if local != "" {
		return c.nodeByID(local)
	}
	r := c.registry.Load()
	if r == nil {
		return nil
	}
	for _, n := range r.Commissioned() {
		if a, ok := n.PeerAddress(); ok && nodeHex(a.NodeID) == node {
			return n
		}
	}
	return nil
}

// reachICD is the node's ICD state, nil for a node that is none; lit
// reports a Long Idle Time ICD, which is never probed (matter.js
// PeerAddressMonitor.ts:143-146 at 2fc8945be).
func reachICD(n *client.Node, now time.Time) (icd *diagreport.ReachICD, lit bool) {
	ic := n.ICD()
	if ic == nil || (!ic.PeerSupportsLIT() && !ic.Registered()) {
		return nil, false
	}
	out := &diagreport.ReachICD{LIT: ic.PeerSupportsLIT(), Registered: ic.Registered()}
	if t, ok := ic.LastCheckInAt(); ok {
		out.LastCheckIn = t
	}
	if next, ok := ic.NextExpectedCheckIn(); ok && out.Registered && next.Before(now) {
		out.CheckInMissed = true
	}
	return out, out.LIT
}

// reachProbes are the controller's probes: the host's IPv6 and clock, a
// route to each address of the node — asked of the kernel, so only where the
// controller's socket is the kernel's — and, when sending is allowed, the
// operational resolve of its record and an empty read on each address
// over the session (client.Node.PingAddress: matter.js
// ClientInteraction.probe with an address override, the alternate-address
// probe of PeerAddressMonitor.ts:183-217, :219-251 at 2fc8945be).
func (c *Controller) reachProbes(ctx context.Context, r *diagreport.Report, names *DiscoveryNames, n *client.Node, addrs []netip.AddrPort, send bool) []diagreport.Finding {
	out := []diagreport.Finding{
		diagrecord.IPv6Finding(r.Environment),
		diagrecord.ClockFinding(c.reach.clk.Now()),
	}
	if len(addrs) > 0 && c.udp.KernelSocket() {
		out = append(out, diagrecord.RouteFinding(ctx, addrs))
	}
	if !send || n == nil {
		return out
	}
	a, ok := n.PeerAddress()
	if ok && names != nil && c.fabric != nil {
		rctx, cancel := clock.WithTimeout(ctx, c.reach.clk, reachProbeLimit)
		_, err := names.ResolveOperational(rctx, c.fabric.Identity.CompressedFabricID, a.NodeID)
		cancel()
		f := diagreport.Finding{Probe: diagreport.ProbeResolve, OK: err == nil}
		if err != nil {
			f.Diagnosis = diagreport.Describe(diagreport.CodePeerNotAdvertising)
			f.Diagnosis.Evidence = []string{fmt.Sprintf("The operational record of node %s did not resolve: %v.", nodeHex(a.NodeID), err)}
			f.Identifiers = []diagreport.Identifier{{Kind: diagreport.IdentifierNode, Value: nodeHex(a.NodeID)}}
		}
		out = append(out, f)
	}
	if len(addrs) > 0 && n.ConnectionState() == client.Connected {
		out = append(out, c.livenessFinding(ctx, n, addrs))
	}
	return out
}

// livenessFinding pings each address of n over its session; one answer
// passes.
func (c *Controller) livenessFinding(ctx context.Context, n *client.Node, addrs []netip.AddrPort) diagreport.Finding {
	var (
		mu       sync.Mutex
		answered bool
		failures []string
		wg       sync.WaitGroup
	)
	for _, ap := range addrs {
		wg.Go(func() {
			pctx, cancel := clock.WithTimeout(ctx, c.reach.clk, reachProbeLimit)
			defer cancel()
			_, err := n.PingAddress(pctx, ap)
			mu.Lock()
			defer mu.Unlock()
			if err == nil {
				answered = true
				return
			}
			if !errors.Is(err, client.ErrNoSession) {
				failures = append(failures, fmt.Sprintf("%s: %v", ap, err))
			}
		})
	}
	wg.Wait()
	if answered || len(failures) == 0 {
		return diagreport.Finding{Probe: diagreport.ProbeLiveness, OK: true}
	}
	d := diagreport.Describe(diagreport.CodePeerNoResponse)
	d.Evidence = failures
	f := diagreport.Finding{Probe: diagreport.ProbeLiveness, Diagnosis: d}
	for _, ap := range addrs {
		f.Identifiers = append(f.Identifiers, diagreport.Identifier{Kind: diagreport.IdentifierAddress, Value: ap.String()})
	}
	return f
}

// nodeIDOf is a raw node id as the datatype.
func nodeIDOf(id uint64) datatype.NodeID { return datatype.NodeID(id) }
