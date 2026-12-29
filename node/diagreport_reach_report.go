// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node

import (
	"context"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"time"

	"thingfabric.dev/go-fabric/client/discovery"
	"thingfabric.dev/go-fabric/clock"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/diagreport"
	"thingfabric.dev/go-fabric/internal/diagrecord"
	"thingfabric.dev/go-fabric/mdns"
)

// selfResolveTimeout bounds the self-resolve probe.
const selfResolveTimeout = 3 * time.Second

// reachSnapshot is a fabric's record as a report takes it, copied under
// the recorder's lock.
type reachSnapshot struct {
	body     diagreport.Reachability
	dropped  int
	vendor   uint16
	remover  uint8
	rVendor  uint16
	instance string
	peers    []netip.AddrPort
}

// cutLocked queues the report of fabric with trigger.
func (rec *reachRecorder) cutLocked(fabric uint8, trigger string) {
	rec.queue.run(func() {
		ctx := context.WithoutCancel(rec.n.life)
		if _, err := rec.report(ctx, fabric, trigger, false); err != nil {
			rec.log.DebugContext(ctx, nodeReportLogs+".reachability", "fabric_index", int(fabric), "err", err)
		}
	})
}

// snapshot copies fabric's record, the node-wide events merged in by
// time; ok is false for a fabric the recorder never saw.
func (rec *reachRecorder) snapshot(fabric uint8, trigger string) (reachSnapshot, bool) {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	f := rec.fabrics[fabric]
	if f == nil {
		return reachSnapshot{}, false
	}
	s := reachSnapshot{vendor: f.vendor, instance: f.instance, dropped: f.events.dropped + rec.node.dropped}
	b := &s.body
	b.Trigger, b.FabricIndex, b.Started, b.Instance, b.NodeID = trigger, fabric, rec.started, f.instance, nodeHex(f.nodeID)
	b.QueriesObservable = rec.observable
	b.Subscriptions = append(b.Subscriptions, f.ended...)
	for _, sub := range rec.subs {
		if sub.fabric == fabric {
			b.Subscriptions = append(b.Subscriptions, sub.s)
			b.Reachable = true
		}
	}
	slices.SortFunc(b.Subscriptions, func(a, c diagreport.ReachSubscription) int { return a.Established.Compare(c.Established) })
	b.Events = append(append(b.Events, f.events.items...), rec.node.items...)
	// Other fabrics' session opens, without their peers: a Sigma1 or a
	// rejection no fabric can be named for is not this fabric's verdict
	// while other controllers connected in the same time (the classifier
	// reads them, nothing else of another fabric enters the report).
	for idx, o := range rec.fabrics {
		if idx == fabric {
			continue
		}
		for i := range o.events.items {
			if e := o.events.items[i]; e.Kind == diagreport.ReachSessionOpened {
				b.Events = append(b.Events, diagreport.ReachEvent{At: e.At, Kind: e.Kind, FabricIndex: idx, Session: e.Session})
			}
		}
	}
	slices.SortStableFunc(b.Events, func(a, c diagreport.ReachEvent) int { return a.At.Compare(c.At) })
	for i := len(f.events.items) - 1; i >= 0; i-- {
		e := &f.events.items[i]
		if e.Kind == diagreport.ReachFabricRemoved && e.AccessingFabric != 0 {
			s.remover = e.AccessingFabric
			if r := rec.fabrics[e.AccessingFabric]; r != nil {
				s.rVendor = r.vendor
			}
			break
		}
	}
	seen := map[netip.AddrPort]bool{}
	for i := range f.events.items {
		if e := &f.events.items[i]; e.Kind != diagreport.ReachDNSSDQuery {
			if ap, err := netip.ParseAddrPort(e.Peer); err == nil && !seen[ap] {
				seen[ap] = true
				s.peers = append(s.peers, ap)
			}
		}
	}
	return s, true
}

// report cuts fabric's report: the record, the fabric's presence and
// ecosystem from the store, the probes, the diagnosis — and keeps it.
// probe runs the self-resolve, which takes up to selfResolveTimeout.
func (rec *reachRecorder) report(ctx context.Context, fabric uint8, trigger string, probe bool) (*diagreport.Report, error) {
	s, ok := rec.snapshot(fabric, trigger)
	info, present := rec.n.fabricInfo(ctx, datatype.FabricIndex(fabric))
	if !ok && !present {
		return nil, fmt.Errorf("node: fabric %d: %w", fabric, ErrFabricNotFound)
	}
	if !ok {
		s.body = diagreport.Reachability{Trigger: trigger, FabricIndex: fabric, Started: rec.startedAt(), QueriesObservable: rec.isObservable()}
	}
	b := &s.body
	b.FabricPresent = present
	vendor := s.vendor
	if present {
		vendor = uint16(info.VendorID)
		b.NodeID = nodeHex(uint64(info.NodeID))
		if b.Instance == "" {
			b.Instance, _, _ = strings.Cut(mdns.OperationalInstanceQName(info.CompressedFabricID, info.NodeID), ".")
		}
	}
	now := rec.clk.Now()
	r := &diagreport.Report{
		Schema: diagreport.SchemaID, Kind: diagreport.KindReachability, Variant: diagreport.Full, ID: diagrecord.NewReportID(),
		Role: diagreport.RoleDevice, Start: b.Started, End: now, Outcome: diagreport.OutcomeFailed,
		Module: diagrecord.ModuleInfo(), Salt: diagrecord.NewSalt(), Steps: []diagreport.Step{}, Reachability: b,
	}
	if len(b.Events) > 0 && (r.Start.IsZero() || b.Events[0].At.Before(r.Start)) {
		r.Start = b.Events[0].At
	}
	if b.Reachable {
		r.Outcome = diagreport.OutcomeSucceeded
	}
	r.Fabrics = append(r.Fabrics, reachFabric(fabric, vendor, present, info))
	if s.remover != 0 && s.remover != fabric {
		rinfo, rpresent := rec.n.fabricInfo(ctx, datatype.FabricIndex(s.remover))
		rv := s.rVendor
		if rpresent {
			rv = uint16(rinfo.VendorID)
		}
		r.Fabrics = append(r.Fabrics, reachFabric(s.remover, rv, rpresent, rinfo))
	}
	r.NoteTruncated("reachability.events", s.dropped)
	r.Environment = diagrecord.Environment(rec.mdnsName(), rec.n.cfg.Network.hasBLE(), rec.n.cfg.Clock != nil)
	r.Findings = rec.probes(ctx, r, b, present && probe, info, s.peers)
	r.Diagnosis = diagreport.Classify(r)
	if r.Outcome != diagreport.OutcomeSucceeded {
		r.Error = r.Diagnosis.Summary
	}
	r.Fit(diagreport.MaxBytes)
	r.Sections = rec.keep.Sections(ctx, r)
	// The report is kept whatever becomes of the caller's context, as the
	// controller keeps its own (controller/diagreport_reach_report.go).
	rec.keep.Add(context.WithoutCancel(ctx), r)
	return r.Clone(), nil
}

// observeListener is open, noting whose socket it opened; nil stays nil, the
// bridge's own socket being the kernel's.
func (n *Node) observeListener(open func() (*UDPListener, error)) func() (*UDPListener, error) {
	if open == nil {
		return nil
	}
	return func() (*UDPListener, error) {
		l, err := open()
		if err == nil && l != nil {
			n.foreignSocket.Store(!l.KernelSocket())
		}
		return l, err
	}
}

// reachFabric is a fabric of the report with its ecosystem.
func reachFabric(index uint8, vendor uint16, present bool, info FabricInfo) diagreport.Fabric {
	f := diagreport.Fabric{Index: index, AdminVendorID: vendor, Ecosystem: diagreport.EcosystemOf(vendor)}
	if present {
		f.FabricID = fmt.Sprintf("%016X", uint64(info.FabricID))
	}
	return f
}

// probes are the device side's probes: the host's IPv6, the clock,
// whether queries are observable, a route to each controller address
// the record holds — asked of the kernel, so only where the node's socket
// is the kernel's —, and — on demand — the self-resolve of the fabric's
// own operational record over multicast.
func (rec *reachRecorder) probes(ctx context.Context, r *diagreport.Report, b *diagreport.Reachability, selfResolve bool, info FabricInfo, peers []netip.AddrPort) []diagreport.Finding {
	out := []diagreport.Finding{
		diagrecord.IPv6Finding(r.Environment),
		diagrecord.ClockFinding(rec.clk.Now()),
		diagrecord.QueriesFinding(b.QueriesObservable),
	}
	if len(peers) > 0 && !rec.n.foreignSocket.Load() {
		out = append(out, diagrecord.RouteFinding(ctx, peers))
	}
	if selfResolve {
		if names := rec.n.reachResolver(); names != nil {
			rctx, cancel := clock.WithTimeout(ctx, rec.clk, selfResolveTimeout)
			_, err := names.ResolveOperational(rctx, info.CompressedFabricID, info.NodeID)
			cancel()
			out = append(out, diagrecord.OwnRecordFinding(b.Instance, err))
		}
	}
	return out
}

// mdnsName is the environment's DNS-SD stack.
func (rec *reachRecorder) mdnsName() string {
	if rec.isObservable() {
		return "go-fabric mdns"
	}
	return "host advertiser"
}

func (rec *reachRecorder) startedAt() time.Time {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	return rec.started
}

func (rec *reachRecorder) isObservable() bool {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	return rec.observable
}

// wireReachRecorder installs the recorder's observers: the session
// table's evictions, the node's own responder; the pairing sink, the
// session events, the peer-loss hook and the fabric removal reach it
// through the node (wirePairRecorder, sessionEvents, bridgePeerGone,
// fabricRemoved).
func (n *Node) wireReachRecorder() {
	rec := n.reachRec
	if rec == nil {
		return
	}
	stops := []func(){n.sec.sessions.OnSessionEvicted(rec.evicted)}
	observable := false
	if r, ok := n.advertiser.(*mdns.Responder); ok {
		observable = true
		stops = append(stops, r.OnObserve(rec.mdnsEvent))
	}
	rec.mu.Lock()
	rec.observable = observable
	rec.unwire = append(rec.unwire, stops...)
	rec.mu.Unlock()
}

// startReachRecorder stamps the start and takes the vendors of the
// fabrics the node holds.
func (n *Node) startReachRecorder(ctx context.Context) {
	rec := n.reachRec
	if rec == nil {
		return
	}
	rec.start()
	infos, err := n.FabricInfos(ctx)
	if err != nil {
		return
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	for _, in := range infos {
		f := rec.fabricLocked(uint8(in.FabricIndex))
		f.vendor, f.nodeID = uint16(in.VendorID), uint64(in.NodeID)
	}
}

// reachResolver is the node's DNS-SD cache for the self-resolve, nil
// before Start opened one.
func (n *Node) reachResolver() *discovery.Names {
	n.peerClient.mu.Lock()
	defer n.peerClient.mu.Unlock()
	return n.resolverCacheLocked()
}

// DiagnoseReachability cuts a [diagreport.KindReachability] report of
// fabricIndex now and keeps it: this node's record of the fabric — its
// subscriptions with their negotiated intervals, last acknowledged
// report and end reason, its CASE sessions with their close reasons, the
// Sigma1s and the CASE rejections, its lifecycle (who added, updated or
// removed it: the accessing fabric of each command), its operational
// record's announcements and the queries for it — with the probes run
// now (the host's IPv6, the clock, a route to each controller address,
// the self-resolve of its own record over multicast; never a probe of a
// controller), classified into a diagnosis of why the fabric's ecosystem
// may show this node as "No response". The node also cuts such a report
// on its own when a fabric's subscriptions all ended and no Sigma1
// followed within their maximum interval, and when a fabric is removed.
// A fabric neither in the table nor in the record is [ErrFabricNotFound].
// The report is the full variant; [diagreport.Report.Public] is the one
// fit for a public issue.
func (n *Node) DiagnoseReachability(ctx context.Context, fabricIndex datatype.FabricIndex) (*DiagnosticReport, error) {
	if n.reachRec == nil {
		return nil, diagreport.ErrNoRecorder
	}
	return n.reachRec.report(ctx, uint8(fabricIndex), diagreport.TriggerOnDemand, true)
}
