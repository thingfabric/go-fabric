// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package controller

import (
	"context"
	"encoding/hex"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"thingfabric.dev/go-fabric/client/discovery"
	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/client/peer"
	mattercore "thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/controller/softwareupdate"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/diag"
	"thingfabric.dev/go-fabric/diagevent"
	"thingfabric.dev/go-fabric/mdns"
	"thingfabric.dev/go-fabric/thread/brdiscovery"
)

// SessionDiagnostics returns the controller's sessions and peers: every
// session of every peer, flat in Sessions, and one [diag.PeerInfo] per
// peer — its client node's connection state, its connection process, its
// DNS-SD service, its ICD Check-Ins — referencing its sessions by id. It
// is the shape node.Node.SessionDiagnostics returns, so one page model
// serves both roles; Occupancy stays zero (Capacity 0: the controller's
// exchange manager keeps no id-occupancy figure) and each session's
// Subscriptions 0 (the controller's subscriptions are kept by peer).
//
// It reads the peer set's clone of its peers and each peer's clone of its
// sessions, so it holds no lock across the peers.
//
// matter.js exposes the same state as live sets — PeerSet.peers
// (packages/protocol/src/peer/PeerSet.ts:218 at 2fc8945be) and
// SessionManager.sessions (session/SessionManager.ts:391) — and serves a
// host no snapshot of it (BD-Matter-ControllerDiagnostics). Once Close has
// begun it is the zero value.
func (c *Controller) SessionDiagnostics() SessionDiagnostics {
	if _, ok := c.open(); !ok {
		return SessionDiagnostics{}
	}
	now := c.clock.Now()
	out := SessionDiagnostics{AsOf: now}
	set := c.peerSet.Load()
	if set == nil {
		return out
	}
	reg := c.registry.Load()
	for _, p := range set.Peers() {
		info := peerInfoOf(p, reg)
		for _, s := range p.Sessions() {
			out.Sessions = append(out.Sessions, sessionInfoOf(s, now))
			info.SessionIDs = append(info.SessionIDs, s.ID())
		}
		out.Peers = append(out.Peers, info)
	}
	return out
}

// peerInfoOf is p as the snapshot reports it, with the client node of
// reg at its address when there is one.
func peerInfoOf(p *peer.Peer, reg *client.Registry) diag.PeerInfo {
	addr := p.Address()
	d := p.Descriptor()
	info := diag.PeerInfo{
		FabricIndex: addr.FabricIndex, NodeID: addr.NodeID,
		TimeOffline: p.TimeOffline(), OperationalHost: d.OperationalHost, TCPUnsupported: d.TCPUnsupported,
	}
	if d.OperationalAddress != nil {
		info.OperationalAddress = d.OperationalAddress.String()
	}
	if svc := p.Service(); svc != nil {
		info.Reachable = svc.Reachable()
		if name := svc.Name(); name != nil && name.IsDiscovered() {
			info.DiscoveredNames = []string{name.QName()}
		}
	}
	var n *client.Node
	if reg != nil {
		n = reg.GetByAddress(addr)
	}
	if n == nil {
		return info
	}
	info.Registered = true
	info.State = n.ConnectionState().String()
	if err := n.LoadError(); err != nil {
		info.LoadError = err.Error()
	}
	info.SubscriptionActive = n.SubscriptionActive()
	if icd := n.ICD(); icd != nil {
		if at, ok := icd.LastCheckInAt(); ok {
			info.LastCheckInAt = at
		}
		if at, ok := icd.NextExpectedCheckIn(); ok {
			info.NextExpectedCheckIn = at
		}
	}
	return info
}

// sessionInfoOf is s as the snapshot reports it, its ages at now. A peer's
// session is CASE (the set adopts no PASE session); the exchange session
// exports no any-direction timestamp, so LastActivity and Idle stay zero.
func sessionInfoOf(s *exchange.Session, now time.Time) diag.SessionInfo {
	info := diag.SessionInfo{
		ID: s.ID(), FabricIndex: s.FabricIndex(), PeerNodeID: s.PeerNodeID(), LocalNodeID: s.NodeID(),
		LastPeerActivity: s.ActiveTimestamp(),
		CreatedAt:        s.CreatedAt(), Resumed: s.Resumed(), Transport: s.Transport().String(), PeerLost: s.IsPeerLost(),
	}
	info.PeerIdle = ageAt(now, info.LastPeerActivity)
	if r := s.ReportedParameters(); r != nil {
		info.PeerIdleInterval = time.Duration(r.SessionIdleInterval) * time.Millisecond
		info.PeerActiveInterval = time.Duration(r.SessionActiveInterval) * time.Millisecond
		info.PeerActiveThreshold = time.Duration(r.SessionActiveThreshold) * time.Millisecond
	}
	return info
}

// ageAt is now minus t, 0 for a zero t or a t after now.
func ageAt(now, t time.Time) time.Duration {
	if t.IsZero() || t.After(now) {
		return 0
	}
	return now.Sub(t)
}

// DiagnosticEvents returns the controller's diagnostic trace, newest
// first: a copy the caller may keep. The trace holds what the controller
// observes — pairing steps that failed, sessions established, lost and
// closed, connection-state transitions, operational records and border
// routers appearing, reachability probes, ICD Check-Ins, software-update
// statuses and refused camera signals — each with an operator sentence
// (diagevent.Kind…). Its size is [Config].Diagnostics. None once Close has
// begun.
func (c *Controller) DiagnosticEvents() []DiagnosticEvent {
	if _, ok := c.open(); !ok {
		return nil
	}
	return c.diagRing.Snapshot()
}

// OnDiagnosticEvent registers fn for every event the controller records
// from now on. fn runs inline, on the goroutine that recorded the event —
// the receive path, a peer's worker, for a discovery event the one that
// delivers the DNS-SD cache's packets and callbacks — after the trace
// stored it and outside its lock: it must not block and may read
// [Controller.DiagnosticEvents]. There is no queued variant: the controller
// keeps no ordered callback queue (the node's OnDiagnosticEventAsync runs on
// one). It returns the unsubscribe function; once Close has begun it registers
// nothing.
//
// ctx is the context of the work that recorded the event, without its
// cancellation: a pairing's for its steps and its outcome, a node
// observer's for a node's connection state and ICD Check-Ins, the handler
// base ([Config].HandlerContext) for what the controller's own watches
// record (sessions, DNS-SD, border routers, update statuses).
func (c *Controller) OnDiagnosticEvent(fn func(ctx context.Context, e DiagnosticEvent)) (unsubscribe func()) {
	if _, ok := c.open(); !ok || fn == nil {
		return func() {}
	}
	return c.diagRing.Observe(fn)
}

// newTrace is the controller's diagnostic ring, sized by d, on clk.
func newTrace(d Diagnostics, clk Clock) *diagevent.Ring {
	r := diagevent.NewRing(d.Effective())
	r.SetClock(clk)
	return r
}

// startTrace begins what the trace observes beyond the hooks New wires:
// the peer set the session gauge counts over, the DNS-SD cache's
// operational records and border routers, and the ICD Check-Ins of the
// nodes the registry loaded. New calls it once the registry exists.
func (c *Controller) startTrace() {
	c.peerSet.Store(c.peers)
	c.stopDiscover = c.watchDiscovery()
	for _, n := range c.reg.Commissioned() {
		c.watchICD(n)
	}
}

// record adds one event to the trace. Its texts carry strings that LAN
// hosts and devices control (a _meshcop record's network and host name,
// an operational record's target, a device's DebugText in an error): a
// control character or an invalid byte in one is escaped here, the one
// boundary every event passes, so a host's view shows it rather than acts
// on it.
func (c *Controller) record(ctx context.Context, kind diagevent.Kind, severity diagevent.Severity, message string, detail map[string]string) {
	for k, v := range detail {
		detail[k] = printable(v)
	}
	c.diagRing.Record(ctx, DiagnosticEvent{Kind: kind, Severity: severity, Message: printable(message), Detail: detail})
}

// printable is s with each control character and invalid byte escaped
// as Go escapes it (strconv.QuoteToGraphic, without the quotes); s
// itself when it has none.
func printable(s string) string {
	if utf8.ValidString(s) && !strings.ContainsFunc(s, unicode.IsControl) {
		return s
	}
	q := strconv.QuoteToGraphic(s)
	return q[1 : len(q)-1]
}

// nodeHex is a node id as the trace writes it: 16 upper-case hex digits,
// the operational instance name's form.
func nodeHex(id datatype.NodeID) string { return fmt.Sprintf("%016X", id) }

// sentence is prefix as one sentence, with err's text after a colon when
// there is one: "Pairing failed: no device." — a full stop of err's own is
// not doubled.
func sentence(prefix string, err error) string {
	if err == nil {
		return prefix + "."
	}
	text := strings.TrimRight(strings.TrimSpace(err.Error()), ".")
	if text == "" {
		return prefix + "."
	}
	return prefix + ": " + text + "."
}

// errText is err's text, "" for nil.
func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// tracePairing is [Controller.traceSteps] for a pairing by the code pc.
func (c *Controller) tracePairing(pc PairingCode, rec *pairRecorder, host func(context.Context, PairingStep)) func(context.Context, PairingStep) {
	return c.traceSteps(codeStart(pc), rec, host)
}

// codeStart is the detail of "Pairing started." for a pairing by the code
// pc: the code's kind and its discriminator.
func codeStart(pc PairingCode) map[string]string {
	kind := "qr"
	if pc.Manual {
		kind = "manual"
	}
	return map[string]string{"code_kind": kind, "discriminator": strconv.Itoa(int(pc.Discriminator))}
}

// deviceStart is the detail of "Pairing started." for a [Discovered]
// target: the device's long discriminator, and its
// instance id when it has one.
func deviceStart(d client.Device) map[string]string {
	detail := map[string]string{"discriminator": strconv.Itoa(int(d.D))}
	if d.InstanceID != "" {
		detail["instance"] = d.InstanceID
	}
	return detail
}

// traceSteps wraps a pairing's progress hook: the attempt's recorder
// takes the report first; then the first started step records "Pairing
// started." in the trace with start as its detail and the report's id, a
// failed step a warning — one discovery transport of a race may fail
// while another wins, so a failed step is not yet a failed pairing
// ([Controller.runPairing] records that) — and then host runs.
func (c *Controller) traceSteps(start map[string]string, rec *pairRecorder, host func(context.Context, PairingStep)) func(context.Context, PairingStep) {
	var started sync.Once
	return func(ctx context.Context, st PairingStep) {
		rec.progress(st)
		switch st.Phase {
		case PairingStarted:
			started.Do(func() {
				d := maps.Clone(start)
				d["report"] = rec.id
				c.record(ctx, diagevent.KindPairing, diagevent.SeverityInfo, "Pairing started.", d)
			})
		case PairingFailed:
			c.record(ctx, diagevent.KindPairing, diagevent.SeverityWarning, sentence("Pairing step "+st.Name+" failed", st.Err),
				map[string]string{"step": st.Name, "err": errText(st.Err)})
		case PairingSucceeded, PairingSkipped, PairingUncancelable:
		}
		if host != nil {
			host(ctx, st)
		}
	}
}

// recordPairFailed records a pairing that returned err: one pair.failures and
// an error naming the step that failed last, when one did, and the
// attempt's report when it has one.
func (c *Controller) recordPairFailed(ctx context.Context, rec *pairRecorder, err error, reportID string) {
	c.count(ctx, MetricPairFailures)
	detail := map[string]string{"err": errText(err)}
	if reportID != "" {
		detail["report"] = reportID
	}
	prefix := "Pairing failed"
	if step := rec.lastFailed(); step != "" {
		detail["step"] = step
		prefix += " at step " + step
	}
	c.record(ctx, diagevent.KindPairing, diagevent.SeverityError, sentence(prefix, err), detail)
}

// recordPaired records a node a pairing commissioned.
func (c *Controller) recordPaired(ctx context.Context, n *client.Node) {
	who, detail := nodeDetail(n, n.ID())
	c.record(ctx, diagevent.KindPairing, diagevent.SeverityInfo, who+" was paired.", detail)
}

// peerAdded observes a peer that joined the set (peer.Set.OnPeerAdded):
// its sessions, establishment and reachability verdicts enter the trace.
func (c *Controller) peerAdded(p *peer.Peer) {
	addr := p.Address()
	c.reach.peerAdded(addr)
	id := nodeHex(addr.NodeID)
	fabric := strconv.Itoa(int(addr.FabricIndex))
	sessionDetail := func(s *exchange.Session) map[string]string {
		return map[string]string{"node_id": id, "fabric_index": fabric, "session_id": strconv.Itoa(int(s.ID()))}
	}
	p.OnSessionAdded(func(s *exchange.Session) {
		d := sessionDetail(s)
		d["transport"], d["resumed"] = s.Transport().String(), strconv.FormatBool(s.Resumed())
		c.record(c.runValues(), diagevent.KindSession, diagevent.SeverityInfo, "A secure session with node "+id+" was established.", d)
		c.reach.sessionOpened(addr, s)
		c.gaugeSessions()
	})
	p.OnSessionDeleted(func(s *exchange.Session) {
		if s.IsPeerLost() {
			c.record(c.runValues(), diagevent.KindSession, diagevent.SeverityWarning, "The secure session with node "+id+" was lost; the controller reconnects.", sessionDetail(s))
		} else {
			c.record(c.runValues(), diagevent.KindSession, diagevent.SeverityInfo, "The secure session with node "+id+" was closed.", sessionDetail(s))
		}
		c.reach.sessionClosed(addr, s)
		c.gaugeSessions()
	})
	p.OnEstablishmentUnresponsive(func() {
		c.count(c.runValues(), MetricCASEUnresponsive)
		c.record(c.runValues(), diagevent.KindSession, diagevent.SeverityWarning, "CASE with node "+id+" got no answer within the MRP budget.",
			map[string]string{"node_id": id, "fabric_index": fabric})
		c.reach.caseUnresponsive(addr)
	})
	p.OnReachabilityVerified(func(r peer.Reachability) {
		c.count(c.runValues(), MetricReachabilityProbes)
		c.reach.probe(addr, r)
		d := map[string]string{"node_id": id, "fabric_index": fabric, "reason": r.Reason.String(), "address": r.Address}
		if r.OK {
			c.record(c.runValues(), diagevent.KindReachability, diagevent.SeverityInfo, fmt.Sprintf("Node %s answered a %s probe at %s.", id, r.Reason, r.Address), d)
			return
		}
		c.record(c.runValues(), diagevent.KindReachability, diagevent.SeverityWarning, fmt.Sprintf("Node %s answered no %s probe; the session is given up.", id, r.Reason), d)
	})
}

// peerRemoved observes a peer that left the set (peer.Set.OnPeerRemoved):
// a closed peer's sessions left without a session-deleted event, so the
// gauge is taken again.
func (c *Controller) peerRemoved(p *peer.Peer) {
	c.reach.peerRemoved(p.Address())
	c.gaugeSessions()
}

// observeTrace observes every node for the trace, before the update
// manager and the host (openRegistry): a connection-state transition is
// recorded, a commissioned node's ICD Check-Ins are watched and a
// decommissioned node's no longer.
func (c *Controller) observeTrace(r *client.Registry) {
	r.OnNodeConnectionStateChanged(func(ctx context.Context, n *client.Node, s client.ConnectionState) {
		c.connectionStateChanged(ctx, n.ID(), s)
		c.reach.state(n, s) //nolint:contextcheck // the reachability report runs under the controller's life, not an observer's ctx
	})
	r.OnNodeSubscriptionStatusChanged(func(_ context.Context, n *client.Node, active bool) { c.reach.subscription(n, active) })
	r.OnNodeEvent(func(_ context.Context, n *client.Node, e client.RecordedEvent) { c.reach.event(n, e) }) //nolint:contextcheck // the reachability report runs under the controller's life, not an observer's ctx
	r.OnNodeCommissioned(func(_ context.Context, n *client.Node) {
		c.reach.revive(n)
		if c.nodeByID(n.ID()) == n {
			c.watchICD(n)
		}
	})
	r.OnNodeDecommissioned(func(_ context.Context, n *client.Node) {
		if c.nodeByID(n.ID()) == n {
			c.unwatchICD(n)
		}
		c.reach.forget(n)
		c.otaRec.forget(n)
	})
	r.OnNodeDeleted(func(_ context.Context, n *client.Node) {
		c.unwatchDeletedICD(n.ID())
		c.reach.forget(n)
		c.otaRec.forget(n)
	})
}

// nodeByID is the registry's node with local id, nil before the registry
// exists or for an unknown id.
func (c *Controller) nodeByID(id string) *client.Node {
	if r := c.registry.Load(); r != nil {
		return r.Get(id)
	}
	return nil
}

// nodeDetail names the node with local id for an event: its operational
// node id when it has a peer address, its local id otherwise.
func nodeDetail(n *client.Node, id string) (who string, detail map[string]string) {
	detail = map[string]string{"node": id}
	who = fmt.Sprintf("Node %q", id)
	if n == nil {
		return who, detail
	}
	if a, ok := n.PeerAddress(); ok {
		detail["node_id"], detail["fabric_index"] = nodeHex(a.NodeID), strconv.Itoa(int(a.FabricIndex))
		who = "Node " + nodeHex(a.NodeID)
	}
	return who, detail
}

// connectionStateChanged records a client node's transition: a lost or
// waiting connection as a warning, connected and disconnected as info.
func (c *Controller) connectionStateChanged(ctx context.Context, id string, s client.ConnectionState) {
	who, detail := nodeDetail(c.nodeByID(id), id)
	detail["state"] = s.String()
	severity, message := diagevent.SeverityInfo, who+" is "+s.String()+"."
	switch s {
	case client.Connected:
		message = who + " is connected."
	case client.Disconnected:
		message = who + " is disconnected."
	case client.Reconnecting:
		severity, message = diagevent.SeverityWarning, who+" lost its connection; the controller reconnects."
	case client.WaitingForDeviceDiscovery:
		severity, message = diagevent.SeverityWarning, who+" looks offline; the controller waits for its operational record in DNS-SD."
	}
	c.record(ctx, diagevent.KindSession, severity, message, detail)
}

// watchICD records n's ICD Check-Ins and missed Check-Ins, once per node:
// for the nodes the registry loaded and for each node commissioned since.
// The observers are registered before the watch is published, so an
// unwatchICD that follows stops them.
func (c *Controller) watchICD(n *client.Node) {
	icd := n.ICD()
	if icd == nil {
		return
	}
	c.icdMu.Lock()
	defer c.icdMu.Unlock()
	if _, ok := c.icdWatched[n]; ok || c.icdClosed {
		return
	}
	id := n.ID()
	stops := []func(){
		icd.OnCheckIn(func(ctx context.Context, in client.ICDCheckIn) {
			who, detail := nodeDetail(n, id)
			detail["counter"] = strconv.FormatUint(uint64(in.Counter), 10)
			c.record(ctx, diagevent.KindICD, diagevent.SeverityInfo, fmt.Sprintf("%s checked in (counter %d).", who, in.Counter), detail)
			c.reach.checkIn(n, false) //nolint:contextcheck // the reachability report runs under the controller's life, not an observer's ctx
		}),
		icd.OnCheckInMissed(func(ctx context.Context) {
			c.count(ctx, MetricICDCheckInsMissed)
			who, detail := nodeDetail(n, id)
			c.record(ctx, diagevent.KindICD, diagevent.SeverityWarning, who+" missed its expected check-in.", detail)
			c.reach.checkIn(n, true) //nolint:contextcheck // the reachability report runs under the controller's life, not an observer's ctx
		}),
	}
	if c.icdWatched == nil {
		c.icdWatched = map[*client.Node][]func(){}
	}
	c.icdWatched[n] = stops
}

// unwatchICD stops watching n's Check-Ins (its node was decommissioned).
func (c *Controller) unwatchICD(n *client.Node) {
	c.icdMu.Lock()
	stops := c.icdWatched[n]
	delete(c.icdWatched, n)
	c.icdMu.Unlock()
	for _, stop := range stops {
		stop()
	}
}

// unwatchDeletedICD stops watching the node with local id that left the
// registry: a node Forget or Erase deleted fires no Decommissioned. The
// registry no longer holds it when its Deleted hook runs, and a node
// created since may hold the id, so the watch is found by its id among the
// watched nodes the registry does not hold under it.
func (c *Controller) unwatchDeletedICD(id string) {
	current := c.nodeByID(id)
	c.icdMu.Lock()
	var gone []*client.Node
	for n := range c.icdWatched {
		if n.ID() == id && n != current {
			gone = append(gone, n)
		}
	}
	c.icdMu.Unlock()
	for _, n := range gone {
		c.unwatchICD(n)
	}
}

// unwatchAllICD stops every ICD watch and refuses new ones (Close).
func (c *Controller) unwatchAllICD() {
	c.icdMu.Lock()
	watched := c.icdWatched
	c.icdWatched, c.icdClosed = nil, true
	c.icdMu.Unlock()
	for _, stops := range watched {
		for _, stop := range stops {
			stop()
		}
	}
}

// watchingICD reports whether n's Check-Ins are watched (a test seam).
func (c *Controller) watchingICD(n *client.Node) bool {
	c.icdMu.Lock()
	defer c.icdMu.Unlock()
	_, ok := c.icdWatched[n]
	return ok
}

// operationalSuffix is the DNS-SD suffix of the operational instances the
// discovery trace watches, compared case-insensitively.
const operationalSuffix = "._matter._tcp.local"

// watchDiscovery records the operational records of our fabric's nodes
// appearing and disappearing in the DNS-SD cache, and the border routers
// the registry adds and removes. It returns the function that stops both.
// The watch's callback only records.
func (c *Controller) watchDiscovery() func() {
	cfid := c.fabric.Identity.CompressedFabricID
	prefix := strings.ToUpper(hex.EncodeToString(cfid[:])) + "-"
	seen := map[string]bool{} // the watch's callback alone uses it, one call at a time
	stopNames := c.names.Watch([]string{operationalSuffix}, func(st discovery.NameState) {
		instance, _, _ := strings.Cut(st.QName, ".")
		upper := strings.ToUpper(instance)
		if !strings.HasPrefix(upper, prefix) {
			return
		}
		node := strings.TrimPrefix(upper, prefix)
		key := strings.ToLower(st.QName)
		detail := map[string]string{"node_id": node, "qname": st.QName, "srv_target": st.SRVTarget()}
		switch {
		case st.Discovered && !seen[key]:
			seen[key] = true
			c.record(c.runValues(), diagevent.KindDiscovery, diagevent.SeverityInfo, "Node "+node+"'s operational record appeared.", detail)
			c.reach.record(node, st.QName, true)
		case !st.Discovered && seen[key]:
			delete(seen, key)
			c.record(c.runValues(), diagevent.KindDiscovery, diagevent.SeverityInfo, "Node "+node+"'s operational record disappeared.", detail)
			c.reach.record(node, st.QName, false)
		}
	})
	stopBRs := c.brs.OnChange(func(e brdiscovery.Event) {
		detail := map[string]string{"ext_address": e.Entry.ExtAddress, "network_name": e.Entry.NetworkName, "host_name": e.Entry.HostName}
		name := e.Entry.ExtAddress
		if e.Entry.NetworkName != "" {
			name += " (" + e.Entry.NetworkName + ")"
		}
		switch e.Kind {
		case brdiscovery.EventAdded:
			c.record(c.runValues(), diagevent.KindDiscovery, diagevent.SeverityInfo, "Thread border router "+name+" appeared.", detail)
		case brdiscovery.EventRemoved:
			c.record(c.runValues(), diagevent.KindDiscovery, diagevent.SeverityInfo, "Thread border router "+name+" disappeared.", detail)
		case brdiscovery.EventUpdated:
		}
	})
	return func() {
		stopBRs()
		stopNames()
	}
}

// traceOTAStatus is the trace's observer of the update manager: a status
// the provider reports enters the trace — Cancelled, an interrupted
// transfer, as a warning. The controller registers it before any host
// observes the manager (openOTA).
func (c *Controller) traceOTAStatus(ctx context.Context, ev OTAUpdateEvent) {
	if ev.Kind != softwareupdate.UpdateStatus {
		return
	}
	p, status, version := ev.Peer, ev.Status, ev.Version
	severity := diagevent.SeverityInfo
	if status == mattercore.OTAUpdateCancelled {
		severity = diagevent.SeverityWarning
	}
	id := nodeHex(p.NodeID)
	c.record(ctx, diagevent.KindOTA, severity, fmt.Sprintf("Node %s's software update is %s (version %d).", id, status, version),
		map[string]string{"node_id": id, "fabric_index": strconv.Itoa(int(p.FabricIndex)), "status": status.String(), "version": strconv.FormatUint(uint64(version), 10)})
}

// DiagnoseMDNS reports what keeps the controller's DNS-SD from working:
// mdns.Diagnose of the records it advertises (the commissioner record of
// [Config].Advertise, the operational record), one the advertiser refused
// ([mdns.CodeNotPublished]) — without
// its no_commissionable_service finding, since a controller is not
// commissioned through its advertisement — and the browse-side
// [mdns.CodeNoOperationalNames] when a commissioned node waits for device
// discovery and the DNS-SD cache holds none of the commissioned nodes'
// operational records. The names of [Config].Interfaces need no finding: New
// refuses one the host does not have.
// Errors come first, the order otherwise stable — the order of
// node.Node.DiagnoseMDNS.
func (c *Controller) DiagnoseMDNS() []MDNSFinding {
	out, names, ok := c.diagnoseAdvertised()
	if !ok {
		return nil
	}
	// The gate is not held across the reads of the DNS-SD cache and the
	// nodes: a Close waiting for its write lock would keep every other
	// reader behind this call. A cache that Close closed meanwhile answers
	// with no names.
	if reg := c.registry.Load(); reg != nil && names != nil {
		out = append(out, c.diagnoseBrowse(names, reg.Commissioned())...)
	}
	slices.SortStableFunc(out, func(a, b MDNSFinding) int {
		switch {
		case a.Severity == b.Severity:
			return 0
		case a.Severity == mdns.SeverityError:
			return -1
		case b.Severity == mdns.SeverityError:
			return 1
		}
		return 0
	})
	return out
}

// diagnoseAdvertised is DiagnoseMDNS's part under the closed gate: the
// findings of the advertised records and the DNS-SD cache, read while the
// controller was open; false once Close has begun.
func (c *Controller) diagnoseAdvertised() (out []MDNSFinding, names *DiscoveryNames, ok bool) {
	c.closeMu.RLock()
	defer c.closeMu.RUnlock()
	if c.closed {
		return nil, nil, false
	}
	// An advertiser that publishes nothing (mdns.NewNoop) has no records to
	// judge, as on a node.
	if a := c.announced; a != nil && a.adv.Enabled() {
		out = mdns.DiagnoseFailure(a.adv.Err())
		refused := a.refused()
		for i := range refused {
			r := &refused[i]
			out = append(out, mdns.DiagnoseNotPublished(r.svc.InstanceName, r.err)...)
		}
		for _, f := range mdns.Diagnose(a.adv.Active()) {
			if f.Code == "no_commissionable_service" { // the node's: a controller advertises no _matterc record
				continue
			}
			if f.Code == "no_services" && len(refused) > 0 { // said, with the reason
				continue
			}
			out = append(out, f)
		}
	}
	return out, c.names, true
}

// diagnoseBrowse counts the waiting nodes and those whose operational
// record is in names, for mdns.DiagnoseOperationalBrowse.
func (c *Controller) diagnoseBrowse(names *DiscoveryNames, nodes []*client.Node) []MDNSFinding {
	cached := map[string]bool{}
	for _, name := range names.DiscoveredNames() {
		cached[strings.ToLower(name.QName())] = true
	}
	cfid := c.fabric.Identity.CompressedFabricID
	var waiting, discovered int
	for _, n := range nodes {
		if n.ConnectionState() == client.WaitingForDeviceDiscovery {
			waiting++
		}
		if a, ok := n.PeerAddress(); ok && cached[strings.ToLower(discovery.OperationalQName(cfid, a.NodeID))] {
			discovered++
		}
	}
	return mdns.DiagnoseOperationalBrowse(len(nodes), waiting, discovered)
}
