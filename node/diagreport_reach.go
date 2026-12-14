// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package node

import (
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/clock"
	opcredsdef "thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/diagreport"
	"thingfabric.dev/go-fabric/internal/diagrecord"
	"thingfabric.dev/go-fabric/internal/pairsignal"
	"thingfabric.dev/go-fabric/mdns"
	"thingfabric.dev/go-fabric/secure/operational"
)

// The bounds of the device-side reachability recorder.
const (
	// reachFabricEvents is how many events the record of one fabric
	// keeps, reachNodeEvents how many the record of the events no fabric
	// can be named for (Sigma1s, our CASE rejections, DNS-SD sends).
	reachFabricEvents = 200
	reachNodeEvents   = 100
	// reachEndedSubs is how many ended subscriptions a fabric's record
	// keeps.
	reachEndedSubs = 10
	// reachOfflineFloor is the shortest wait for a Sigma1 after a
	// fabric's last subscription ended before its offline report is cut.
	reachOfflineFloor = time.Minute
	// reachClosingWindow is how long a fabric's announced teardown
	// (pairsignal.FabricClosing) names the reason of its closes.
	reachClosingWindow = 5 * time.Second
)

// reachRecorder is the node's reachability recorder (concept v14 §H row
// `reachability`, device side): a rolling record per fabric — its
// subscriptions with their end reasons, its CASE sessions with their
// close reasons, its lifecycle with the accessing fabric of each command,
// its operational record's announcements and the queries for it — and a
// record of what no fabric can be named for, cut into a
// [diagreport.KindReachability] report on demand
// ([Node.DiagnoseReachability]) and on its own when a fabric goes offline
// or is removed. Every signal only records under mu; cutting a report
// runs on the recorder's queue. notes/reads/2026-12-14-fact-reachability-report.md
// is the source of every signal it keeps.
type reachRecorder struct {
	n     *Node
	clk   Clock
	keep  *diagrecord.Keeper
	log   *slog.Logger
	queue *recorderQueue

	mu      sync.Mutex
	started time.Time
	node    eventRing
	fabrics map[uint8]*fabricReach
	subs    map[uint32]*subReach
	// closeReason is a session's close reason learned before its close:
	// the peer's CloseSession, an eviction.
	closeReason map[uint16]string
	// sessionFabric is each open CASE session's fabric.
	sessionFabric map[uint16]uint8
	// observable reports that the node's own responder reports queries.
	observable bool
	stopped    bool
}

// fabricReach is one fabric's record.
type fabricReach struct {
	events eventRing
	ended  []diagreport.ReachSubscription
	// vendor is the fabric's AdminVendorID, nodeID this node's id on it,
	// instance its operational record's name.
	vendor   uint16
	nodeID   uint64
	instance string
	// closing is the cause of a teardown the bridge announced, until
	// closingAt + reachClosingWindow.
	closing   string
	closingAt time.Time
	// offline is the pending offline check, offlineGen its generation;
	// reported marks an offline report cut in this episode.
	offline    clock.Timer
	offlineGen uint64
	reported   bool
}

// subReach is one live subscription.
type subReach struct {
	fabric  uint8
	s       diagreport.ReachSubscription
	pending string
	count   int
}

// eventRing keeps the last max events and counts those it dropped.
type eventRing struct {
	items   []diagreport.ReachEvent
	max     int
	dropped int
}

func (r *eventRing) add(e diagreport.ReachEvent) {
	if r.max <= 0 {
		r.max = reachFabricEvents
	}
	if len(r.items) >= r.max {
		copy(r.items, r.items[1:])
		r.items = r.items[:len(r.items)-1]
		r.dropped++
	}
	r.items = append(r.items, e)
}

// lastOf is the newest event of kind for subscription id, nil for none.
func (r *eventRing) lastOf(kind string, id uint32) *diagreport.ReachEvent {
	for i := len(r.items) - 1; i >= 0; i-- {
		if e := &r.items[i]; e.Kind == kind && e.Subscription == id {
			return e
		}
	}
	return nil
}

// newReachRecorder is the node's reachability recorder over its keeper.
func newReachRecorder(n *Node, keep *diagrecord.Keeper) *reachRecorder {
	return &reachRecorder{
		n: n, clk: n.Clock(), keep: keep, log: n.logger, queue: newRecorderQueue(),
		node: eventRing{max: reachNodeEvents}, fabrics: map[uint8]*fabricReach{}, subs: map[uint32]*subReach{},
		closeReason: map[uint16]string{}, sessionFabric: map[uint16]uint8{},
	}
}

// fabricLocked is fabric's record, made on first use.
func (rec *reachRecorder) fabricLocked(fabric uint8) *fabricReach {
	f := rec.fabrics[fabric]
	if f == nil {
		f = &fabricReach{events: eventRing{max: reachFabricEvents}}
		rec.fabrics[fabric] = f
	}
	return f
}

// nodeHex is a node id as a report names it.
func nodeHex(id uint64) string {
	if id == 0 {
		return ""
	}
	return fmt.Sprintf("%016X", id)
}

// start stamps the node's start into the record.
func (rec *reachRecorder) start() {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	rec.started = rec.clk.Now()
	rec.node.add(diagreport.ReachEvent{At: rec.started, Kind: diagreport.ReachStarted})
}

// signal records one pairsignal event the bridge, the fail-safe or the
// invoke path handed the node.
func (rec *reachRecorder) signal(e pairsignal.Event) {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if rec.stopped {
		return
	}
	if e.At.IsZero() {
		e.At = rec.clk.Now()
	}
	switch e.Kind {
	case pairsignal.Sigma1Received:
		rec.node.add(diagreport.ReachEvent{At: e.At, Kind: diagreport.ReachSigma1, Peer: e.Peer})
	case pairsignal.CASEFailed:
		rec.node.add(diagreport.ReachEvent{
			At: e.At, Kind: diagreport.ReachCASEFailed, Peer: e.Peer, Text: e.DebugText,
			Status: &diagreport.StatusReport{General: e.General, Code: e.Code},
		})
	case pairsignal.PeerClosedSession:
		if !e.PASE {
			rec.closeReason[e.SessionID] = diagreport.CloseByPeer
		}
	case pairsignal.Command:
		rec.commandLocked(e)
	case pairsignal.FailSafeEnded:
		if e.FabricAdded && e.FabricIndex != 0 && e.Cause != pairsignal.FailSafeCommissioned {
			rec.fabricLocked(e.FabricIndex).events.add(diagreport.ReachEvent{At: e.At, Kind: diagreport.ReachFabricRolledBack, FabricIndex: e.FabricIndex, Reason: e.Cause})
		}
	case pairsignal.SubscriptionEstablished, pairsignal.ReportDelivered, pairsignal.SubscriptionEnding, pairsignal.SubscriptionClosed:
		rec.subscriptionLocked(e)
	case pairsignal.FabricClosing:
		f := rec.fabricLocked(e.FabricIndex)
		f.closing, f.closingAt = e.Cause, e.At
	case pairsignal.DNSSD:
		rec.dnssdLocked(e)
	default:
		// The pairing recorder's signals (diagreport.go).
	}
}

// commandLocked records the fabric lifecycle's commands: AddNOC,
// UpdateNOC and RemoveFabric, each with its accessing fabric (fact note
// §2.1: the accessing fabric of a RemoveFabric is the remover).
func (rec *reachRecorder) commandLocked(e pairsignal.Event) {
	cmd, added, ok := commandOf(e, func(...string) {})
	if !ok || e.Status != 0 || (cmd.Code != nil && *cmd.Code != 0) {
		return
	}
	ev := diagreport.ReachEvent{At: e.At, AccessingFabric: e.FabricIndex, NodeID: nodeHex(e.PeerNodeID)}
	switch cmd.Name {
	case "AddNOC":
		if added == 0 {
			return
		}
		// A new fabric under an index a removed one held starts a new
		// record; a record without a removal holds this fabric's first
		// signals (its operational record may be published first).
		if old := rec.fabrics[added]; old != nil && old.events.lastOf(diagreport.ReachFabricRemoved, 0) != nil {
			rec.dropFabricLocked(added)
		}
		f := rec.fabricLocked(added)
		ev.Kind, ev.FabricIndex = diagreport.ReachFabricAdded, added
		if cmd.AdminVendorID != nil {
			f.vendor = *cmd.AdminVendorID
			v := *cmd.AdminVendorID
			ev.VendorID = &v
		}
		f.events.add(ev)
	case "UpdateNOC":
		ev.Kind, ev.FabricIndex = diagreport.ReachNOCUpdated, e.FabricIndex
		rec.fabricLocked(e.FabricIndex).events.add(ev)
	case "RemoveFabric":
		req, ok := specserver.RequestOf[opcredsdef.RemoveFabricRequest](e.Fields)
		if !ok {
			return
		}
		removed := uint8(req.FabricIndex)
		f := rec.fabricLocked(removed)
		if remover := rec.fabrics[e.FabricIndex]; remover != nil && remover.vendor != 0 {
			v := remover.vendor
			ev.VendorID = &v
		}
		ev.Kind, ev.FabricIndex, ev.Reason = diagreport.ReachFabricRemoved, removed, "command"
		// The removal itself was recorded as local when the fabric left
		// the table; the command that caused it names the remover.
		if last := f.events.lastOf(diagreport.ReachFabricRemoved, 0); last != nil && last.Reason == "local" {
			*last = ev
		} else {
			f.events.add(ev)
		}
		rec.cutLocked(removed, diagreport.TriggerFabricRemoved)
	}
}

// dropFabricLocked forgets fabric's record and its timer.
func (rec *reachRecorder) dropFabricLocked(fabric uint8) {
	if f := rec.fabrics[fabric]; f != nil && f.offline != nil {
		f.offline.Stop()
	}
	delete(rec.fabrics, fabric)
}

// fabricGone records that fabric left the fabric table: by a
// RemoveFabric (the command's record follows and names the remover), the
// fail-safe's rollback, the host or a reset.
func (rec *reachRecorder) fabricGone(fabric datatype.FabricIndex) {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if rec.stopped {
		return
	}
	f := rec.fabricLocked(uint8(fabric))
	if f.offline != nil {
		f.offline.Stop()
		f.offlineGen++
	}
	f.events.add(diagreport.ReachEvent{At: rec.clk.Now(), Kind: diagreport.ReachFabricRemoved, FabricIndex: uint8(fabric), Reason: "local"})
}

// subscriptionLocked records a subscription's establishment, its
// acknowledged reports and its end with the reason.
func (rec *reachRecorder) subscriptionLocked(e pairsignal.Event) {
	switch e.Kind {
	case pairsignal.SubscriptionEstablished:
		s := &subReach{fabric: e.FabricIndex, s: diagreport.ReachSubscription{
			ID: e.SubscriptionID, Peer: nodeHex(e.PeerNodeID), Session: e.SessionID,
			MinIntervalS: e.MinInterval, MaxIntervalS: e.MaxInterval, RequestedMaxS: e.RequestedMax,
			SendIntervalMS: e.Duration.Milliseconds(), Established: e.At,
		}}
		rec.subs[e.SubscriptionID] = s
		f := rec.fabricLocked(e.FabricIndex)
		f.reported = false
		rec.cancelOfflineLocked(f)
		f.events.add(diagreport.ReachEvent{At: e.At, Kind: diagreport.ReachSubscriptionEstablished, FabricIndex: e.FabricIndex, Session: e.SessionID, Subscription: e.SubscriptionID, NodeID: nodeHex(e.PeerNodeID)})
	case pairsignal.ReportDelivered:
		if s := rec.subs[e.SubscriptionID]; s != nil {
			s.s.LastReport = e.At
		}
	case pairsignal.SubscriptionEnding:
		if s := rec.subs[e.SubscriptionID]; s != nil {
			s.pending, s.count = e.Cause, e.Count
		}
	case pairsignal.SubscriptionClosed:
		if e.Cause == "terminated" {
			rec.terminatedLocked(e.SubscriptionID)
			return
		}
		rec.subscriptionEndedLocked(e)
	default:
	}
}

// subscriptionEndedLocked ends a subscription: its reason the reporter's,
// else the fabric's teardown, else its session's close; then, when it
// was the fabric's last and the controller went quiet, the offline check
// is armed.
func (rec *reachRecorder) subscriptionEndedLocked(e pairsignal.Event) {
	s := rec.subs[e.SubscriptionID]
	if s == nil {
		return
	}
	delete(rec.subs, e.SubscriptionID)
	f := rec.fabricLocked(s.fabric)
	reason := s.pending
	if reason == "" {
		reason = diagreport.EndSessionClosed
		if f.closing != "" && e.At.Sub(f.closingAt) <= reachClosingWindow {
			reason = diagreport.EndFabricRemoved
		}
	}
	s.s.Ended, s.s.EndReason, s.s.Failures = e.At, reason, s.count
	f.ended = append(f.ended, s.s)
	if len(f.ended) > reachEndedSubs {
		f.ended = slices.Delete(f.ended, 0, len(f.ended)-reachEndedSubs)
	}
	f.events.add(diagreport.ReachEvent{At: e.At, Kind: diagreport.ReachSubscriptionEnded, FabricIndex: s.fabric, Session: s.s.Session, Subscription: s.s.ID, Reason: reason, Count: s.count})
	if reason == diagreport.EndReportUnacknowledged || reason == diagreport.EndSessionClosed {
		rec.armOfflineLocked(s.fabric, f, time.Duration(s.s.MaxIntervalS)*time.Second, e.At)
	}
}

// terminatedLocked turns the end of a subscription its session's close
// was provisionally blamed for into the subscriber's cancel: the manager
// reports a subscription closed for good right after its close.
func (rec *reachRecorder) terminatedLocked(id uint32) {
	for idx, f := range rec.fabrics {
		ev := f.events.lastOf(diagreport.ReachSubscriptionEnded, id)
		if ev == nil || ev.Reason != diagreport.EndSessionClosed {
			continue
		}
		ev.Reason = diagreport.EndPeerCancel
		for i := range f.ended {
			if f.ended[i].ID == id {
				f.ended[i].EndReason = diagreport.EndPeerCancel
			}
		}
		rec.cancelOfflineLocked(rec.fabrics[idx])
		return
	}
}

// liveSubsLocked reports whether fabric has a live subscription.
func (rec *reachRecorder) liveSubsLocked(fabric uint8) bool {
	for _, s := range rec.subs {
		if s.fabric == fabric {
			return true
		}
	}
	return false
}

// armOfflineLocked arms fabric's offline check when its last
// subscription ended: a report is cut when no Sigma1 and no session of
// the fabric came within the subscription's maximum interval (at least
// reachOfflineFloor) — the publisher's view of "No response" (fact note
// §1.1, §3.1).
func (rec *reachRecorder) armOfflineLocked(fabric uint8, f *fabricReach, wait time.Duration, since time.Time) {
	if rec.liveSubsLocked(fabric) || f.reported {
		return
	}
	rec.cancelOfflineLocked(f)
	wait = max(wait, reachOfflineFloor)
	f.offlineGen++
	gen := f.offlineGen
	f.offline = rec.clk.AfterFunc(wait, func() { rec.offlineCheck(fabric, gen, since) })
}

func (rec *reachRecorder) cancelOfflineLocked(f *fabricReach) {
	if f.offline != nil {
		f.offline.Stop()
		f.offline = nil
	}
	f.offlineGen++
}

// offlineCheck cuts fabric's offline report unless the controller came
// back since.
func (rec *reachRecorder) offlineCheck(fabric uint8, gen uint64, since time.Time) {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	f := rec.fabrics[fabric]
	if rec.stopped || f == nil || f.offlineGen != gen || f.reported || rec.liveSubsLocked(fabric) {
		return
	}
	for i := range rec.node.items {
		if e := &rec.node.items[i]; e.Kind == diagreport.ReachSigma1 && !e.At.Before(since) {
			return
		}
	}
	for i := range f.events.items {
		if e := &f.events.items[i]; e.Kind == diagreport.ReachSessionOpened && !e.At.Before(since) {
			return
		}
	}
	f.reported = true
	rec.cutLocked(fabric, diagreport.TriggerOffline)
}

// dnssdLocked records the fabric's operational record's publication.
func (rec *reachRecorder) dnssdLocked(e pairsignal.Event) {
	f := rec.fabricLocked(e.FabricIndex)
	kind := diagreport.ReachDNSSDPublished
	if e.Cause == "withdrawn" {
		kind = diagreport.ReachDNSSDWithdrawn
	} else {
		f.instance = e.Instance
	}
	f.events.add(diagreport.ReachEvent{At: e.At, Kind: kind, FabricIndex: e.FabricIndex, Instance: e.Instance})
}

// sessionOpened records a CASE session the node's session events
// announced.
func (rec *reachRecorder) sessionOpened(info SessionInfo) {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if rec.stopped || info.PASE || info.FabricIndex == 0 {
		return
	}
	fab := uint8(info.FabricIndex)
	rec.sessionFabric[uint16(info.ID)] = fab
	f := rec.fabricLocked(fab)
	rec.cancelOfflineLocked(f)
	f.events.add(diagreport.ReachEvent{At: rec.clk.Now(), Kind: diagreport.ReachSessionOpened, FabricIndex: fab, Session: uint16(info.ID), NodeID: nodeHex(uint64(info.PeerNodeID))})
}

// sessionClosed records a CASE session's close with the reason the
// recorder learned before it.
func (rec *reachRecorder) sessionClosed(info SessionInfo) {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if info.PASE || info.FabricIndex == 0 {
		return
	}
	id := uint16(info.ID)
	reason := rec.closeReason[id]
	delete(rec.closeReason, id)
	delete(rec.sessionFabric, id)
	if rec.stopped {
		return
	}
	now := rec.clk.Now()
	fab := uint8(info.FabricIndex)
	f := rec.fabricLocked(fab)
	if reason == "" && f.closing != "" && now.Sub(f.closingAt) <= reachClosingWindow {
		reason = diagreport.CloseFabricRemoved
		if f.closing == "noc-updated" {
			reason = diagreport.CloseNOCUpdated
		}
	}
	f.events.add(diagreport.ReachEvent{At: now, Kind: diagreport.ReachSessionClosed, FabricIndex: fab, Session: id, Reason: reason, NodeID: nodeHex(uint64(info.PeerNodeID))})
}

// evicted is the session table's eviction hook: the reason of the close
// that follows.
func (rec *reachRecorder) evicted(id datatype.SessionID, cause operational.EvictionCause) {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	rec.closeReason[uint16(id)] = cause.String()
}

// peerGone records a peer the peer-loss sweep gave up: an exchange this
// node opened went unanswered (fact note §1.4).
func (rec *reachRecorder) peerGone(fabric datatype.FabricIndex, peer datatype.NodeID, cause operational.PeerGoneCause) {
	if cause != operational.PeerGoneLost {
		return
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if rec.stopped {
		return
	}
	rec.fabricLocked(uint8(fabric)).events.add(diagreport.ReachEvent{At: rec.clk.Now(), Kind: diagreport.ReachPeerLost, FabricIndex: uint8(fabric), NodeID: nodeHex(uint64(peer))})
}

// mdnsEvent is the node's own responder's observer: announcements and
// goodbyes with their reach per interface, the queries that name a
// fabric's instance, and the host's address changes. It runs under the
// responder's lock and only records.
func (rec *reachRecorder) mdnsEvent(e mdns.ResponderEvent) {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if rec.stopped {
		return
	}
	switch e.Kind {
	case mdns.ResponderInterfacesChanged:
		rec.node.add(diagreport.ReachEvent{At: e.At, Kind: diagreport.ReachAddressChange})
	case mdns.ResponderGoodbye:
		rec.node.add(diagreport.ReachEvent{At: e.At, Kind: diagreport.ReachDNSSDGoodbye, Interface: e.Interface, Reach: e.Reach})
	case mdns.ResponderAnnounced:
		for idx, f := range rec.fabrics {
			if f.instance != "" && slices.Contains(e.Instances, f.instance) {
				f.events.add(diagreport.ReachEvent{At: e.At, Kind: diagreport.ReachDNSSDAnnounce, FabricIndex: idx, Interface: e.Interface, Reach: e.Reach, Instance: f.instance})
			}
		}
	case mdns.ResponderQuery:
		rec.queryLocked(e)
	}
}

// queryLocked records a query that names a fabric's operational instance
// (a `_matter._tcp` or `_I<fabric>` browse does not show that a
// controller wants this node, fact note §7.6, and is not recorded).
func (rec *reachRecorder) queryLocked(e mdns.ResponderEvent) {
	for idx, f := range rec.fabrics {
		if f.instance == "" {
			continue
		}
		for _, name := range e.Names {
			if strings.HasPrefix(strings.ToLower(name), strings.ToLower(f.instance)+".") {
				ev := diagreport.ReachEvent{At: e.At, Kind: diagreport.ReachDNSSDQuery, FabricIndex: idx, Interface: e.Interface, Instance: name}
				if e.Source.IsValid() {
					ev.Peer = e.Source.String()
				}
				f.events.add(ev)
				break
			}
		}
	}
}

// stop ends the recording: the timers stop and the queue drains.
func (rec *reachRecorder) stop() {
	if rec == nil {
		return
	}
	rec.mu.Lock()
	if !rec.stopped {
		rec.stopped = true
		for _, f := range rec.fabrics {
			if f.offline != nil {
				f.offline.Stop()
			}
		}
	}
	rec.mu.Unlock()
	rec.queue.stop()
}
