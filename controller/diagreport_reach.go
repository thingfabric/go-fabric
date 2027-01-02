// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package controller

import (
	"log/slog"
	"net/netip"
	"strconv"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/client/peer"
	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/cluster/spec/basicinformation"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/diagreport"
	"thingfabric.dev/go-fabric/internal/diagrecord"
	"thingfabric.dev/go-fabric/internal/exchangeseam"
)

// The bounds of the controller's reachability recorder.
const (
	// reachNodeEvents is how many events the record of one node keeps,
	// reachNodeAddrs how many of its contacted addresses it remembers.
	reachNodeEvents = 200
	reachNodeAddrs  = 8
	// Secure Channel StatusReport protocol codes the recorder reads
	// (connectedhomeip src/protocols/secure_channel/Constants.h:80-83 at
	// 043d5633, as diagreport/classify.go reads them).
	scNoSharedRoot  = 0x0001
	scInvalidParam  = 0x0002
	scCloseSession  = 0x0003
	scBusy          = 0x0004
	scStatusReport  = 0x40
	scProtocolID    = 0x0000
	reachProbeLimit = 5 * time.Second
)

// reachRecorder is the controller's reachability recorder (controller
// side): a rolling record per commissioned node — its CASE sessions
// established, closed and lost, the StatusReports its handshakes were
// answered with, its CloseSession, the contact attempts and the address
// monitor's probes, its operational record appearing and leaving DNS-SD,
// its connection states, its StartUp, ShutDown and Leave events, its
// subscription's state and its ICD Check-Ins — cut into a
// [diagreport.KindReachability] report on demand
// ([Controller.DiagnoseReachability]) and on its own when the node goes
// offline (it waits for its operational record), leaves our fabric or no
// longer holds it. The producers are the trace's own observers
// (diagnostics.go).
type reachRecorder struct {
	c   *Controller
	clk Clock
	log *slog.Logger

	mu      sync.Mutex
	started time.Time
	nodes   map[string]*nodeReach
	// holds reports whether the registry holds the commissioned node with an
	// operational id.
	holds func(node string) bool
	// peers counts the peers the peer set holds per operational id. A record
	// starts for a node the registry holds or that has a peer, which a
	// commissioning has before the registry knows the node (knownLocked):
	// what still arrives of a removed node, such as its advertisement in
	// DNS-SD, starts none.
	peers map[string]int
	// gone are the nodes the registry decommissioned or deleted whose peer is
	// still in the set: its sessions' closes start no record. An entry goes
	// with the peer (peerRemoved) or with a commissioning of the same id
	// (revive).
	gone map[string]bool
	// local maps a node's local id to its operational id (addressOf).
	local   map[string]string
	stops   []func()
	stopped bool
	wg      sync.WaitGroup
}

// cutCause is why a report is cut without a caller. A stronger cause cuts one
// more report in the same offline episode, for it changes what is to be done.
type cutCause int

const (
	cutNone cutCause = iota
	// cutOffline: the node is not found, as one without power.
	cutOffline
	// cutLeft: the node itself said that it is not in the fabric, by a Leave
	// event or by refusing the handshake with NoSharedTrustRoots. It does not
	// come back without being commissioned.
	cutLeft
)

// nodeReach is one node's record.
type nodeReach struct {
	events diagrecord.Bounded[diagreport.ReachEvent]
	fabric uint8
	// active is the subscription's state; reported is the strongest cause a
	// report was cut for in this offline episode.
	active   bool
	reported cutCause
	// addrs are the addresses contact attempts tried for the node, with
	// the time of the last, at most reachNodeAddrs: an unsecured
	// StatusReport from one names the node that tried it last.
	addrs map[netip.Addr]time.Time
}

// newReachRecorder is the controller's recorder.
func newReachRecorder(c *Controller) *reachRecorder {
	return &reachRecorder{
		c: c, clk: c.clock, log: c.log, started: c.clock.Now(), holds: c.holdsOperational,
		nodes: map[string]*nodeReach{}, peers: map[string]int{}, gone: map[string]bool{}, local: map[string]string{},
	}
}

// holdsOperational reports whether the registry holds a commissioned node
// with operational id node (16 hex digits) on the controller's fabric.
func (c *Controller) holdsOperational(node string) bool {
	r := c.registry.Load()
	id, err := strconv.ParseUint(node, 16, 64)
	if r == nil || c.fabric == nil || err != nil {
		return false
	}
	return r.GetByAddress(client.PeerAddress{FabricIndex: c.fabric.FabricIndex, NodeID: datatype.NodeID(id)}) != nil
}

// knownLocked reports whether a record of node may start: the registry holds
// it, or it has a peer and was not removed.
func (rec *reachRecorder) knownLocked(node string) bool {
	return rec.peers[node] > 0 && !rec.gone[node] || rec.holds(node)
}

// peerAdded counts a peer that joined the peer set.
func (rec *reachRecorder) peerAdded(addr client.PeerAddress) {
	if rec == nil {
		return
	}
	rec.mu.Lock()
	rec.peers[nodeHex(addr.NodeID)]++
	rec.mu.Unlock()
}

// peerRemoved counts a peer that left the peer set. With the last one of a
// node the registry does not hold, its record goes: a failed commissioning
// leaves none.
func (rec *reachRecorder) peerRemoved(addr client.PeerAddress) {
	if rec == nil {
		return
	}
	node := nodeHex(addr.NodeID)
	rec.mu.Lock()
	defer rec.mu.Unlock()
	rec.peers[node]--
	if rec.peers[node] > 0 {
		return
	}
	delete(rec.peers, node)
	delete(rec.gone, node)
	if !rec.stopped && !rec.holds(node) {
		delete(rec.nodes, node)
	}
}

// nodeLocked is the record of the node with operational id node (16 hex
// digits), made on first use; nil for a node that is not known
// (knownLocked).
func (rec *reachRecorder) nodeLocked(node string, fabric uint8) *nodeReach {
	nr := rec.nodes[node]
	if nr == nil {
		if !rec.knownLocked(node) {
			return nil
		}
		nr = &nodeReach{events: diagrecord.Ring[diagreport.ReachEvent](reachNodeEvents)}
		rec.nodes[node] = nr
	}
	if fabric != 0 {
		nr.fabric = fabric
	}
	return nr
}

// add records e for node; nil-safe, a no-op once stopped and for a node that
// is not known.
func (rec *reachRecorder) add(node string, fabric uint8, e diagreport.ReachEvent) {
	if rec == nil || node == "" {
		return
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if rec.stopped {
		return
	}
	nr := rec.nodeLocked(node, fabric)
	if nr == nil {
		return
	}
	if e.At.IsZero() {
		e.At = rec.clk.Now()
	}
	e.FabricIndex = fabric
	nr.events.Add(e)
}

// observe starts what the recorder observes beyond the trace's hooks: the
// exchange manager's Secure Channel StatusReports and the peer set's
// contact attempts.
func (rec *reachRecorder) observe(mgr *exchange.Manager, set *peer.Set) {
	if rec == nil {
		return
	}
	var stops []func()
	if mgr != nil {
		stops = append(stops, observeMessages(mgr, rec.message))
	}
	if set != nil {
		if observe, ok := exchangeseam.ObserveContactAttempts.(func(*peer.Set, func(exchangeseam.ContactAttempt)) func()); ok {
			stops = append(stops, observe(set, rec.contact))
		}
	}
	rec.mu.Lock()
	rec.stops = append(rec.stops, stops...)
	rec.mu.Unlock()
}

// contact records an operational contact attempt and remembers its
// address for the node.
func (rec *reachRecorder) contact(a exchangeseam.ContactAttempt) {
	node := nodeHex(nodeIDOf(a.NodeID))
	rec.mu.Lock()
	if a.Addr.IsValid() && node != "" && !rec.stopped {
		if nr := rec.nodeLocked(node, a.FabricIndex); nr != nil {
			nr.rememberAddr(a.Addr.Addr().Unmap(), rec.clk.Now())
		}
	}
	rec.mu.Unlock()
	e := diagreport.ReachEvent{Kind: diagreport.ReachContact}
	if a.Addr.IsValid() {
		e.Peer = a.Addr.String()
	}
	rec.add(node, a.FabricIndex, e)
}

// rememberAddr notes that a contact attempt tried addr at now, dropping
// the longest unused address beyond reachNodeAddrs.
func (nr *nodeReach) rememberAddr(addr netip.Addr, now time.Time) {
	if nr.addrs == nil {
		nr.addrs = map[netip.Addr]time.Time{}
	}
	nr.addrs[addr] = now
	for len(nr.addrs) > reachNodeAddrs {
		var oldest netip.Addr
		var at time.Time
		for a, t := range nr.addrs {
			if !oldest.IsValid() || t.Before(at) {
				oldest, at = a, t
			}
		}
		delete(nr.addrs, oldest)
	}
}

// nodeOfAddrLocked is the node a contact attempt tried addr for last, ""
// for none: an address a node gave up and another took names the one
// that tried it most recently.
func (rec *reachRecorder) nodeOfAddrLocked(addr netip.Addr) string {
	var (
		node string
		last time.Time
	)
	for id, nr := range rec.nodes {
		if t, ok := nr.addrs[addr]; ok && (node == "" || t.After(last)) {
			node, last = id, t
		}
	}
	return node
}

// addressOf is n's peer address, and remembers n's operational id under
// its local id while the node is known: a decommission clears the address
// before it is announced (forget).
func (rec *reachRecorder) addressOf(n *client.Node) (client.PeerAddress, bool) {
	a, ok := n.PeerAddress()
	if ok {
		rec.mu.Lock()
		if node := nodeHex(a.NodeID); rec.knownLocked(node) {
			rec.local[n.ID()] = node
		}
		rec.mu.Unlock()
	}
	return a, ok
}

// forget is the registry's removal hook. The peer address may be cleared by
// then, so the operational id last seen for the local id finds the record too.
func (rec *reachRecorder) forget(n *client.Node) {
	if rec == nil || n == nil {
		return
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	node := rec.local[n.ID()]
	if a, ok := n.PeerAddress(); ok {
		node = nodeHex(a.NodeID)
	}
	delete(rec.local, n.ID())
	rec.dropLocked(node)
}

// dropLocked drops the record of a removed node; while it still has a peer,
// nothing starts another.
func (rec *reachRecorder) dropLocked(node string) {
	delete(rec.nodes, node)
	if rec.peers[node] > 0 {
		rec.gone[node] = true
	}
}

// revive records again a node commissioned under an id forget dropped.
func (rec *reachRecorder) revive(n *client.Node) {
	if rec == nil || n == nil {
		return
	}
	if a, ok := n.PeerAddress(); ok {
		rec.mu.Lock()
		delete(rec.gone, nodeHex(a.NodeID))
		rec.mu.Unlock()
		rec.addressOf(n)
	}
}

// message records the inbound Secure Channel StatusReports a reachability
// verdict reads: NoSharedTrustRoots, InvalidParam and Busy on a handshake
// (unsecured, named by the address a contact attempt tried) and
// CloseSession on a session.
func (rec *reachRecorder) message(m exchangeseam.MessageEvent) {
	if m.Outbound || !m.HasStatus || m.ProtocolID != scProtocolID || m.Opcode != scStatusReport || m.StatusProtocol != scProtocolID {
		return
	}
	status := &diagreport.StatusReport{General: m.General, ProtocolID: m.StatusProtocol, Code: m.StatusCode}
	switch {
	case m.Secure && m.StatusCode == scCloseSession:
		rec.add(nodeHex(nodeIDOf(m.PeerNodeID)), m.FabricIndex, diagreport.ReachEvent{At: m.At, Kind: diagreport.ReachPeerClosedSession, Session: m.SessionID})
	case !m.Secure && (m.StatusCode == scNoSharedRoot || m.StatusCode == scInvalidParam || m.StatusCode == scBusy):
		rec.mu.Lock()
		node := rec.nodeOfAddrLocked(m.PeerAddr.Addr().Unmap())
		rec.mu.Unlock()
		rec.add(node, 0, diagreport.ReachEvent{At: m.At, Kind: diagreport.ReachCASEFailed, Status: status, Peer: m.Peer})
		if m.StatusCode == scNoSharedRoot {
			rec.cutOnce(node, cutLeft)
		}
	}
}

// sessionOpened, sessionClosed, caseUnresponsive and probe are the peer's
// observers (Controller.peerAdded).
func (rec *reachRecorder) sessionOpened(addr client.PeerAddress, s *exchange.Session) {
	e := diagreport.ReachEvent{Kind: diagreport.ReachSessionOpened, Session: uint16(s.ID())}
	if s.Resumed() {
		e.Reason = "resumed"
	}
	rec.add(nodeHex(addr.NodeID), uint8(addr.FabricIndex), e)
}

func (rec *reachRecorder) sessionClosed(addr client.PeerAddress, s *exchange.Session) {
	node, fabric := nodeHex(addr.NodeID), uint8(addr.FabricIndex)
	if s.IsPeerLost() {
		rec.add(node, fabric, diagreport.ReachEvent{Kind: diagreport.ReachSessionClosed, Session: uint16(s.ID()), Reason: "lost"})
		rec.add(node, fabric, diagreport.ReachEvent{Kind: diagreport.ReachPeerLost, Session: uint16(s.ID())})
		return
	}
	rec.add(node, fabric, diagreport.ReachEvent{Kind: diagreport.ReachSessionClosed, Session: uint16(s.ID())})
}

func (rec *reachRecorder) caseUnresponsive(addr client.PeerAddress) {
	rec.add(nodeHex(addr.NodeID), uint8(addr.FabricIndex), diagreport.ReachEvent{Kind: diagreport.ReachCASEUnresponsive})
}

func (rec *reachRecorder) probe(addr client.PeerAddress, r peer.Reachability) {
	rec.add(nodeHex(addr.NodeID), uint8(addr.FabricIndex), diagreport.ReachEvent{Kind: diagreport.ReachProbe, Reason: r.Reason.String(), Peer: r.Address, OK: r.OK})
}

// state records a connection-state transition: waiting for the node's
// operational record is the offline verdict that cuts a report, once per
// episode; connected ends the episode.
func (rec *reachRecorder) state(n *client.Node, s client.ConnectionState) {
	if rec == nil || n == nil {
		return
	}
	a, ok := rec.addressOf(n)
	if !ok {
		return
	}
	node := nodeHex(a.NodeID)
	rec.add(node, uint8(a.FabricIndex), diagreport.ReachEvent{Kind: diagreport.ReachState, Reason: stateName(s)})
	switch s {
	case client.Connected:
		rec.mu.Lock()
		if nr := rec.nodeLocked(node, 0); nr != nil {
			nr.reported = cutNone
		}
		rec.mu.Unlock()
	case client.WaitingForDeviceDiscovery:
		// A Long Idle Time ICD asleep until its next expected Check-In
		// waits for its record as a matter of course: no report is cut
		// before the Check-In is missed (checkIn).
		if !litAsleep(n, rec.clk.Now()) {
			rec.cutOnce(node, cutOffline)
		}
	case client.Disconnected, client.Reconnecting:
	}
}

// stateName is a connection state as a report names it.
func stateName(s client.ConnectionState) string {
	switch s {
	case client.Connected:
		return "connected"
	case client.Reconnecting:
		return "reconnecting"
	case client.WaitingForDeviceDiscovery:
		return "waiting-for-discovery"
	case client.Disconnected:
		return "disconnected"
	}
	return s.String()
}

// record records the node's operational record appearing in or leaving
// the DNS-SD cache (Controller.watchDiscovery), node its 16 hex digits.
func (rec *reachRecorder) record(node, qname string, appeared bool) {
	kind := diagreport.ReachRecordDisappeared
	if appeared {
		kind = diagreport.ReachRecordAppeared
	}
	rec.add(node, 0, diagreport.ReachEvent{Kind: kind, Instance: qname})
}

// checkIn records an ICD Check-In, or one that did not come.
func (rec *reachRecorder) checkIn(n *client.Node, missed bool) {
	a, ok := rec.addressOf(n)
	if !ok {
		return
	}
	kind := diagreport.ReachCheckIn
	if missed {
		kind = diagreport.ReachCheckInMissed
	}
	node := nodeHex(a.NodeID)
	rec.add(node, uint8(a.FabricIndex), diagreport.ReachEvent{Kind: kind})
	if missed && n.ConnectionState() != client.Connected {
		rec.cutOnce(node, cutOffline)
	}
}

// litAsleep reports a Long Idle Time ICD registered for Check-Ins whose
// next expected Check-In is still ahead at now.
func litAsleep(n *client.Node, now time.Time) bool {
	ic := n.ICD()
	if ic == nil || !ic.PeerSupportsLIT() || !ic.Registered() {
		return false
	}
	next, ok := ic.NextExpectedCheckIn()
	return ok && !next.Before(now)
}

// subscription records the node's subscription becoming active or not.
func (rec *reachRecorder) subscription(n *client.Node, active bool) {
	if rec == nil {
		return
	}
	a, ok := rec.addressOf(n)
	if !ok {
		return
	}
	node := nodeHex(a.NodeID)
	rec.mu.Lock()
	if nr := rec.nodeLocked(node, 0); nr != nil {
		nr.active = active
	}
	rec.mu.Unlock()
	rec.add(node, uint8(a.FabricIndex), diagreport.ReachEvent{Kind: diagreport.ReachSubscriptionState, OK: active})
}

// event records a root BasicInformation StartUp, ShutDown or Leave; OK
// marks one that arrived while the subscription was active, not in
// priming data (matter.js #onShutdown Peers.ts:894-908 and #onStartUp
// Peers.ts:921-938 at 2fc8945be ignore an event without an active subscription;
// a report still reads it as evidence). A Leave cuts a report.
func (rec *reachRecorder) event(n *client.Node, e client.RecordedEvent) {
	if rec == nil || e.Path.Endpoint != 0 || e.Path.Cluster != basicinformation.ClusterID {
		return
	}
	var reason string
	switch e.Path.Event {
	case basicinformation.EventStartUp:
		reason = "startup"
	case basicinformation.EventShutDown:
		reason = "shutdown"
	case basicinformation.EventLeave:
		reason = "leave"
	default:
		return
	}
	a, ok := rec.addressOf(n)
	if !ok {
		return
	}
	node := nodeHex(a.NodeID)
	rec.mu.Lock()
	nr := rec.nodeLocked(node, 0)
	live := nr != nil && nr.active
	rec.mu.Unlock()
	rec.add(node, uint8(a.FabricIndex), diagreport.ReachEvent{Kind: diagreport.ReachPeerEvent, Reason: reason, OK: live})
	if reason == "leave" {
		rec.cutOnce(node, cutLeft)
	}
}

// cutOnce cuts node's report with trigger offline unless one was cut in
// this offline episode for the same cause or a stronger one.
func (rec *reachRecorder) cutOnce(node string, cause cutCause) {
	if rec == nil || node == "" {
		return
	}
	rec.mu.Lock()
	nr := rec.nodeLocked(node, 0)
	if rec.stopped || nr == nil || nr.reported >= cause {
		rec.mu.Unlock()
		return
	}
	nr.reported = cause
	rec.wg.Add(1)
	rec.mu.Unlock()
	go func() {
		defer rec.wg.Done()
		ctx, cancel := clock.WithTimeout(rec.c.lifeValues(), rec.clk, 4*reachProbeLimit)
		defer cancel()
		if _, err := rec.c.reachabilityReport(ctx, "", node, diagreport.TriggerOffline, false); err != nil {
			rec.log.DebugContext(ctx, diagReportLogs+".reachability", slog.String("node_id", node), slog.Any("err", err))
		}
	}()
}

// snapshot is node's record: its events, fabric, and whether the
// subscription is active.
func (rec *reachRecorder) snapshot(node string) (events []diagreport.ReachEvent, dropped int, fabric uint8, started time.Time) {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	nr := rec.nodes[node]
	if nr == nil {
		return nil, 0, 0, rec.started
	}
	return nr.events.Items(), nr.events.Dropped, nr.fabric, rec.started
}

// stop ends the recording and waits for the reports being cut.
func (rec *reachRecorder) stop() {
	if rec == nil {
		return
	}
	rec.mu.Lock()
	rec.stopped = true
	stops := rec.stops
	rec.stops = nil
	rec.mu.Unlock()
	for _, stop := range stops {
		stop()
	}
	rec.wg.Wait()
}
