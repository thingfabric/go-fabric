// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	bdbidef "thingfabric.dev/go-fabric/cluster/spec/bridgeddevicebasicinformation"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/diagreport"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/internal/diagrecord"
	"thingfabric.dev/go-fabric/internal/pairsignal"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// The bounds of the device-side command recorder.
const (
	// cmdEntries is how many requests the ring of one endpoint keeps,
	// cmdEndpoints how many endpoints have a ring (the least recently
	// used goes first).
	cmdEntries   = 32
	cmdEndpoints = 256
	// cmdWatches is how many target attributes are watched at once; a
	// command beyond it gets no verdict on its target.
	cmdWatches = 32
	// cmdPending is how many signals wait for the recorder's queue; a
	// signal beyond it is dropped and counted ([diagreport.Report]
	// Truncated "command.signals").
	cmdPending = 256
	// cmdProcessing is the references' allowance for processing a
	// request: chip kExpectedIMProcessingTime (InteractionModelTimeout.h:27
	// at 043d5633), matter.js DEFAULT_EXPECTED_PROCESSING_TIME (MRP.ts:55
	// at effbe2151) — fact note §E.4.
	cmdProcessing = 2 * time.Second
	// cmdAutoCutEvery is how often one endpoint's host failures cut a
	// report on their own.
	cmdAutoCutEvery = time.Minute
	// cmdTextMax and cmdValueMax cap a handler's text and a payload's
	// value as the record keeps them.
	cmdTextMax  = 256
	cmdValueMax = 512
)

// cmdRecorder is the node's command recorder (concept v14 §H row
// `command`, device side): per endpoint a ring of the Invokes and Writes
// it received — each with its status and the layer that created it
// (recorded where the status is created, pairsignal.Trace), the
// handler's run, the payloads' summaries with their secrets redacted,
// and for a command that implies an attribute's value whether the
// attribute took it within the window W of fact note §E.4. A report is
// cut on demand ([Node.DiagnoseCommand]) and on its own when the host
// refused or failed a request or answered it late.
//
// The request path only hands the signal over: the payloads' summaries,
// the Reachable read and the session lookup run on the recorder's queue,
// which holds at most cmdPending signals. A target attribute is read and
// watched only on a server that holds its state itself
// (contract.AttributeChangeNotifier): recording never asks the host.
type cmdRecorder struct {
	n     *Node
	clk   Clock
	keep  *diagrecord.Keeper
	log   *slog.Logger
	queue *recorderQueue
	// salt keys the payload hashes: the same payload hashes alike within
	// the node's run, and a hash cannot be tried against a guessed value
	// without it.
	salt []byte
	// pending is how many signals wait on the queue.
	pending atomic.Int32

	mu      sync.Mutex
	stopped bool
	rings   map[uint16]*cmdRing
	watches map[*cmdWatch]bool
	subs    map[uint32]cmdSub
	cutAt   map[uint16]time.Time
	seq     uint64
	// signalsDropped are the signals the queue's bound left out,
	// untraced the elements whose origin a request trace's bound left out.
	signalsDropped int
	untraced       int
}

// cmdRing is one endpoint's ring.
type cmdRing struct {
	entries []cmdEntry
	dropped int
	touched time.Time
}

// cmdEntry is a ring entry with its sequence number, which a watch finds
// it by.
type cmdEntry struct {
	seq    uint64
	e      diagreport.CommandEntry
	budget time.Duration
}

// cmdSub is one live subscription: its fabric and MinIntervalFloor.
type cmdSub struct {
	fabric uint8
	floor  time.Duration
}

// cmdWatch is one watched target attribute: its server, which reports
// every change of it (contract.AttributeChangeNotifier), and the
// subscription to those reports.
type cmdWatch struct {
	endpoint uint16
	seq      uint64
	fabric   uint8
	srv      contract.ClusterServer
	attr     datatype.AttributeID
	cluster  uint32
	before   string
	expect   string
	window   time.Duration
	deadline time.Time
	changed  bool
	last     string
	unsub    func()
}

// newCmdRecorder is the node's command recorder over its keeper.
func newCmdRecorder(n *Node, keep *diagrecord.Keeper) *cmdRecorder {
	salt := make([]byte, 16)
	_, _ = rand.Read(salt)
	return &cmdRecorder{
		n: n, clk: n.Clock(), keep: keep, log: n.logger, queue: newRecorderQueue(), salt: salt,
		rings: map[uint16]*cmdRing{}, watches: map[*cmdWatch]bool{}, subs: map[uint32]cmdSub{}, cutAt: map[uint16]time.Time{},
	}
}

// mrpRound is one MRP exchange's worst wait at base: every transmission
// at its largest backoff, as chip sums it (GetRetransmissionTimeout,
// src/messaging/ReliableMessageProtocolConfig.cpp:134-156 at 043d5633,
// computeMaxPossible). chip takes the ack leg from the peer's advertised
// intervals and the receipt leg from its own active interval
// (src/transport/SecureSession.h:165-173, :185-195; Session.cpp:76-79).
// The window W takes its ack leg at the idle interval the controller
// stated for the request's session and its receipt leg at this node's
// active interval; the budget takes its ack leg at this node's advertised
// idle interval (on an exchange's first message chip uses the active one
// only while the node was active within the threshold,
// ReliableMessageProtocolConfig.cpp:145-152) and its
// receipt leg at the active interval the controller stated for the
// session.
func mrpRound(base time.Duration) time.Duration {
	var d time.Duration
	for i := 0; i <= mrp.MaxRetransmissions; i++ {
		d += mrp.BackoffDuration(base, i, func() float64 { return 1 })
	}
	return d
}

// activeInterval is the active interval this node advertises.
func (rec *cmdRecorder) activeInterval() time.Duration {
	if a := resolvedSessions(rec.n.cfg.Sessions).Active; a > 0 {
		return a
	}
	return mrp.SessionActiveIntervalDefault
}

// idleInterval is the idle interval this node advertises.
func (rec *cmdRecorder) idleInterval() time.Duration {
	if i := resolvedSessions(rec.n.cfg.Sessions).Idle; i > 0 {
		return i
	}
	return mrp.SessionIdleIntervalDefault
}

// budget is the controller's likely wait for an answer: ack timeout plus
// processing plus receipt timeout (chip ComputeRoundTripTimeout,
// Session.cpp:68-80 at 043d5633); the ack leg at this node's advertised
// idle interval (on an exchange's first message chip uses the active one
// only while the node was active within the threshold,
// ReliableMessageProtocolConfig.cpp:145-152) and the
// receipt leg at peerActive, the active interval the controller stated
// for the session.
func (rec *cmdRecorder) budget(peerActive time.Duration) time.Duration {
	return mrpRound(rec.idleInterval()) + cmdProcessing + mrpRound(peerActive)
}

// peerIntervals are the idle and active intervals the controller of
// session stated, each the default when the session is gone or stated
// none.
func (rec *cmdRecorder) peerIntervals(session uint16) (idle, active time.Duration) {
	idle, active = mrp.SessionIdleIntervalDefault, mrp.SessionActiveIntervalDefault
	if sec := rec.n.sec; sec != nil && sec.sessions != nil {
		if e, err := sec.sessions.Get(datatype.SessionID(session)); err == nil {
			i, a, _ := e.PeerMRPIntervals()
			if i > 0 {
				idle = time.Duration(i) * time.Millisecond
			}
			if a > 0 {
				active = time.Duration(a) * time.Millisecond
			}
		}
	}
	return idle, active
}

// windowLocked is W(S) of fact note §E.4 for fabric: the largest
// MinIntervalFloor of its live subscriptions (at least the processing
// allowance) plus one MRP round each way — the ack leg at peerIdle, the
// receipt leg at this node's active interval; without a subscription the
// processing allowance alone.
func (rec *cmdRecorder) windowLocked(fabric uint8, peerIdle time.Duration) time.Duration {
	floor, live := cmdProcessing, false
	for _, s := range rec.subs {
		if s.fabric == fabric {
			live = true
			floor = max(floor, s.floor)
		}
	}
	if !live {
		return cmdProcessing
	}
	return floor + mrpRound(peerIdle) + mrpRound(rec.activeInterval())
}

// hash is a payload's redacted bytes keyed with the recorder's salt.
func (rec *cmdRecorder) hash(b []byte) string {
	if len(b) == 0 {
		return ""
	}
	m := hmac.New(sha256.New, rec.salt)
	m.Write(b)
	return hex.EncodeToString(m.Sum(nil)[:8])
}

// summary is a payload's summary as the ring keeps it.
func (rec *cmdRecorder) summary(p *pairsignal.Payload) *diagreport.PayloadSummary {
	if p == nil {
		return nil
	}
	return &diagreport.PayloadSummary{Fields: slices.Clone(p.Fields), Size: p.Size, Hash: rec.hash(p.Scrubbed), Value: capText(p.Value, cmdValueMax)}
}

func capText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// reachableOf is ep's served Reachable, nil without one.
func (rec *cmdRecorder) reachableOf(ep uint16) *bool {
	topo := rec.n.br.Topology()
	if topo == nil {
		return nil
	}
	e := topo.FindByID(datatype.EndpointNumber(ep))
	if e == nil {
		return nil
	}
	if v, ok := servedValue(e, bdbidef.ClusterID, bdbidef.AttrReachable).(bool); ok {
		return &v
	}
	return nil
}

// heldServer is the server of cluster on ep when it holds its attribute
// state itself, nil otherwise: only such a server is read and watched.
func (rec *cmdRecorder) heldServer(ep uint16, cluster uint32) contract.ClusterServer {
	topo := rec.n.br.Topology()
	if topo == nil {
		return nil
	}
	e := topo.FindByID(datatype.EndpointNumber(ep))
	if e == nil {
		return nil
	}
	for _, srv := range endpoint.ClusterServers(e) {
		if srv == nil || srv.MatterDescribe().ID != datatype.ClusterID(cluster) {
			continue
		}
		if _, held := srv.(contract.AttributeChangeNotifier); held {
			return srv
		}
		return nil
	}
	return nil
}

// heldRead is attr's value on srv as [pairsignal.Canon] renders it.
//
//nolint:contextcheck // a local read of a server's own state, with no request behind it
func heldRead(srv contract.ClusterServer, attr datatype.AttributeID) (string, bool) {
	v, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), attr)
	if !ok {
		return "", false
	}
	return pairsignal.Canon(v)
}

// signal takes the interactions to the queue and records the
// subscriptions' floors.
func (rec *cmdRecorder) signal(e pairsignal.Event) {
	switch e.Kind {
	case pairsignal.Interaction:
		rec.enqueue(func() { rec.interaction(e) })
	case pairsignal.InteractionRefused:
		rec.enqueue(func() { rec.refused(e) })
	case pairsignal.SubscriptionEstablished:
		rec.mu.Lock()
		rec.subs[e.SubscriptionID] = cmdSub{fabric: e.FabricIndex, floor: time.Duration(e.MinInterval) * time.Second}
		rec.mu.Unlock()
	case pairsignal.SubscriptionClosed:
		rec.mu.Lock()
		delete(rec.subs, e.SubscriptionID)
		rec.mu.Unlock()
	default:
	}
}

// enqueue runs fn on the queue, or drops and counts it when cmdPending
// signals already wait.
func (rec *cmdRecorder) enqueue(fn func()) {
	if rec.pending.Add(1) > cmdPending {
		rec.pending.Add(-1)
		rec.mu.Lock()
		rec.signalsDropped++
		rec.mu.Unlock()
		return
	}
	rec.queue.run(func() {
		rec.pending.Add(-1)
		fn()
	})
}

// interaction records one answered command or written attribute; it runs
// on the queue.
func (rec *cmdRecorder) interaction(e pairsignal.Event) {
	if e.Op != pairsignal.OpInvoke && e.Op != pairsignal.OpWrite {
		return
	}
	reach := rec.reachableOf(e.Endpoint)
	var request, response *pairsignal.Payload
	if e.Payloads != nil {
		request, response = e.Payloads()
	}
	at := e.At
	if at.IsZero() {
		at = rec.clk.Now()
	}
	ent := diagreport.CommandEntry{
		At: at, Op: e.Op, Cluster: e.Cluster, Element: e.Element, FabricIndex: e.FabricIndex, Subject: nodeHex(e.PeerNodeID),
		Timed: e.Timed, Status: e.Status, ClusterStatus: e.ClusterCode, Origin: string(e.Origin), HostError: e.HostError,
		HandlerMS: e.Duration.Milliseconds(), Reachable: reach, Request: rec.summary(request), Response: rec.summary(response),
		Text: capText(e.DebugText, cmdTextMax),
	}
	succeeded := e.Status == 0 && e.ClusterCode == nil
	var (
		srv     contract.ClusterServer
		current string
		read    bool
	)
	if t := e.Target; t != nil && succeeded && t.Expect != t.Before {
		if srv = rec.heldServer(e.Endpoint, t.Cluster); srv != nil {
			current, read = heldRead(srv, datatype.AttributeID(t.Attribute))
		}
	}
	peerIdle, peerActive := rec.peerIntervals(e.SessionID)
	budget := rec.budget(peerActive)
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if rec.stopped {
		return
	}
	rec.untraced += e.Count
	seq := rec.addLocked(e.Endpoint, ent, budget)
	if t := e.Target; t != nil && succeeded {
		rec.supersedeLocked(e.Endpoint, t.Cluster, t.Attribute)
		if read && len(rec.watches) < cmdWatches {
			rec.watchLocked(e, seq, srv, current, rec.windowLocked(e.FabricIndex, peerIdle))
		}
	}
	if hostFailure(&ent, budget) {
		rec.autoCutLocked(e.Endpoint)
	}
}

// supersedeLocked ends the watches of the attribute a newer element
// targets: one whose attribute changed is applied, any other superseded —
// the newer element decides its value from now on.
func (rec *cmdRecorder) supersedeLocked(ep uint16, cluster, attr uint32) {
	for w := range rec.watches {
		if w.endpoint != ep || w.cluster != cluster || uint32(w.attr) != attr {
			continue
		}
		verdict := diagreport.AppliedSuperseded
		if w.changed {
			verdict = diagreport.AppliedYes
		}
		rec.finishLocked(w, verdict)
	}
}

// watchLocked starts watching e's target on srv, current its value now:
// every change srv reports is judged on the queue, and the window's end
// decides.
func (rec *cmdRecorder) watchLocked(e pairsignal.Event, seq uint64, srv contract.ClusterServer, current string, window time.Duration) {
	t := e.Target
	w := &cmdWatch{
		endpoint: e.Endpoint, seq: seq, fabric: e.FabricIndex, srv: srv, attr: datatype.AttributeID(t.Attribute), cluster: t.Cluster,
		before: t.Before, expect: t.Expect, window: window, deadline: rec.clk.Now().Add(window), last: t.Before,
	}
	rec.watches[w] = true
	if p := rec.entryLocked(e.Endpoint, seq); p != nil {
		p.Target = &diagreport.CommandTarget{
			Cluster: t.Cluster, Attribute: t.Attribute, Before: t.Before, Expect: t.Expect, Applied: diagreport.AppliedPending, WindowMS: window.Milliseconds(),
		}
	}
	if n, ok := srv.(contract.AttributeChangeNotifier); ok {
		w.unsub = n.OnAttributeChange(func(_ context.Context, c contract.Change) {
			if slices.Contains(c.Attributes, w.attr) {
				byRequest := c.Origin == contract.OriginCommand || c.Origin == contract.OriginControllerWrite
				rec.enqueue(func() { rec.observe(w, byRequest) }) //nolint:contextcheck // judged on the recorder's queue; a cut runs under the node's lifetime, not the change's context
			}
		})
	}
	rec.judgeLocked(w, current, false)
	if rec.watches[w] {
		rec.armLocked(w)
	}
}

// armLocked schedules w's window end.
func (rec *cmdRecorder) armLocked(w *cmdWatch) {
	rec.clk.AfterFunc(max(w.deadline.Sub(rec.clk.Now()), time.Millisecond), func() { rec.queue.run(func() { rec.expire(w) }) })
}

// observe judges w's attribute after its server reported a change of it;
// byRequest reports a change a controller's command or write made. Such a
// change that takes the attribute back to its value before is a newer
// request, not a revert: its own entry carries the verdict, and w ends
// applied when it had changed, superseded otherwise.
func (rec *cmdRecorder) observe(w *cmdWatch, byRequest bool) {
	val, ok := heldRead(w.srv, w.attr)
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if rec.stopped || !rec.watches[w] || !ok {
		return
	}
	if byRequest && val == w.before {
		verdict := diagreport.AppliedSuperseded
		if w.changed {
			verdict = diagreport.AppliedYes
		}
		w.last = val
		rec.finishLocked(w, verdict)
		return
	}
	rec.judgeLocked(w, val, true)
}

// judgeLocked judges val, w's attribute now; fired reports that its server
// reported a change, so it left the value it had even when val is that
// value again. A first departure from the value before restarts the
// window (fact note §E.4, "restart at the first change"); a return to it
// is a revert.
func (rec *cmdRecorder) judgeLocked(w *cmdWatch, val string, fired bool) {
	w.last = val
	if !w.changed && (fired || val != w.before) {
		w.changed = true
		w.deadline = rec.clk.Now().Add(w.window)
		if p := rec.entryLocked(w.endpoint, w.seq); p != nil && p.Target != nil {
			p.Target.Changed = true
		}
	}
	if w.changed && val == w.before {
		rec.finishLocked(w, diagreport.AppliedReverted)
	}
}

// expire ends w at its window's end, or waits on when a change restarted
// the window.
func (rec *cmdRecorder) expire(w *cmdWatch) {
	val, ok := heldRead(w.srv, w.attr)
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if rec.stopped || !rec.watches[w] {
		return
	}
	if ok {
		rec.judgeLocked(w, val, false)
		if !rec.watches[w] {
			return
		}
	}
	if rec.clk.Now().Before(w.deadline) {
		rec.armLocked(w)
		return
	}
	verdict := diagreport.AppliedYes
	if !w.changed {
		verdict = diagreport.AppliedNo
	}
	rec.finishLocked(w, verdict)
}

// hostFailure reports an entry the host refused or failed, or answered
// after the controller's budget.
func hostFailure(e *diagreport.CommandEntry, budget time.Duration) bool {
	return e.Origin == diagreport.OriginHost || time.Duration(e.HandlerMS)*time.Millisecond > budget
}

// refused records a request the interaction refused as a whole, on each
// endpoint it named; it runs on the queue.
func (rec *cmdRecorder) refused(e pairsignal.Event) {
	if e.Op != pairsignal.OpInvoke && e.Op != pairsignal.OpWrite {
		return
	}
	at := e.At
	if at.IsZero() {
		at = rec.clk.Now()
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if rec.stopped {
		return
	}
	for _, ep := range e.Endpoints {
		rec.addLocked(ep, diagreport.CommandEntry{
			At: at, Op: e.Op, Whole: true, FabricIndex: e.FabricIndex, Subject: nodeHex(e.PeerNodeID), Status: e.Status,
			Origin: string(e.Origin), LateByMS: e.Duration.Milliseconds(),
		}, 0)
	}
}

// addLocked appends ent, judged against budget (zero: no handler ran), to
// ep's ring and returns its sequence number.
func (rec *cmdRecorder) addLocked(ep uint16, ent diagreport.CommandEntry, budget time.Duration) uint64 {
	r := rec.rings[ep]
	if r == nil {
		if len(rec.rings) >= cmdEndpoints {
			rec.evictLocked()
		}
		r = &cmdRing{}
		rec.rings[ep] = r
	}
	rec.seq++
	r.touched = ent.At
	r.entries = append(r.entries, cmdEntry{seq: rec.seq, e: ent, budget: budget})
	if len(r.entries) > cmdEntries {
		r.entries = slices.Delete(r.entries, 0, len(r.entries)-cmdEntries)
		r.dropped++
	}
	return rec.seq
}

// evictLocked drops the least recently used ring.
func (rec *cmdRecorder) evictLocked() {
	var (
		oldest uint16
		at     time.Time
		found  bool
	)
	for ep, r := range rec.rings {
		if !found || r.touched.Before(at) {
			oldest, at, found = ep, r.touched, true
		}
	}
	if found {
		delete(rec.rings, oldest)
	}
}

// entryLocked is the ring entry seq of ep, nil once it left the ring.
func (rec *cmdRecorder) entryLocked(ep uint16, seq uint64) *diagreport.CommandEntry {
	r := rec.rings[ep]
	if r == nil {
		return nil
	}
	for i := range r.entries {
		if r.entries[i].seq == seq {
			return &r.entries[i].e
		}
	}
	return nil
}

// finishLocked ends w with verdict.
func (rec *cmdRecorder) finishLocked(w *cmdWatch, verdict string) {
	rec.dropWatchLocked(w)
	if p := rec.entryLocked(w.endpoint, w.seq); p != nil && p.Target != nil {
		p.Target.Applied, p.Target.After, p.Target.Changed = verdict, w.last, w.changed
	}
	if verdict == diagreport.AppliedNo || verdict == diagreport.AppliedReverted {
		rec.autoCutLocked(w.endpoint)
	}
}

// dropWatchLocked ends w's subscription to its server's changes. The
// callback takes no lock of the recorder's, so ending it here waits for
// nothing the recorder holds (contract.ChangeNotifier).
func (rec *cmdRecorder) dropWatchLocked(w *cmdWatch) {
	delete(rec.watches, w)
	if w.unsub != nil {
		w.unsub()
		w.unsub = nil
	}
}

// autoCutLocked cuts ep's report on the queue, at most once per
// cmdAutoCutEvery.
func (rec *cmdRecorder) autoCutLocked(ep uint16) {
	now := rec.clk.Now()
	if last, ok := rec.cutAt[ep]; ok && now.Sub(last) < cmdAutoCutEvery {
		return
	}
	rec.cutAt[ep] = now
	if len(rec.cutAt) > cmdEndpoints {
		for k := range rec.cutAt {
			if k != ep {
				delete(rec.cutAt, k)
				break
			}
		}
	}
	rec.queue.run(func() {
		// Under the node's lifetime, as the reachability recorder's: a
		// host's section source sees node.New's values on this trigger
		// too (issue 810).
		if _, err := rec.report(context.WithoutCancel(rec.n.life), ep, time.Time{}, diagreport.TriggerHostFailure); err != nil {
			rec.log.Debug(nodeReportLogs+".command_cut", slog.Any("err", err))
		}
	})
}

// endpointsGone drops the rings and watches of the endpoints served no
// longer serves.
func (rec *cmdRecorder) endpointsGone(served *endpoint.Topology) {
	if rec == nil || served == nil {
		return
	}
	keep := func(ep uint16) bool { return served.FindByID(datatype.EndpointNumber(ep)) != nil }
	rec.mu.Lock()
	defer rec.mu.Unlock()
	for ep := range rec.rings {
		if !keep(ep) {
			delete(rec.rings, ep)
			delete(rec.cutAt, ep)
		}
	}
	for w := range rec.watches {
		if !keep(w.endpoint) {
			rec.dropWatchLocked(w)
		}
	}
}

// fabricGone drops a removed fabric's subscriptions, entries and watches:
// a later fabric at the same index inherits none of them, and the values
// its requests carried (a label, a network name) leave with it. It drops
// them at once and again on the queue: an interaction of the fabric
// answered before the removal may still wait there, and the queue runs
// it before the second drop — a later fabric's requests come after.
func (rec *cmdRecorder) fabricGone(fabric datatype.FabricIndex) {
	if rec == nil {
		return
	}
	rec.dropFabric(uint8(fabric))
	rec.queue.run(func() { rec.dropFabric(uint8(fabric)) })
}

// dropFabric is fabricGone's drop.
func (rec *cmdRecorder) dropFabric(f uint8) {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	for id, s := range rec.subs {
		if s.fabric == f {
			delete(rec.subs, id)
		}
	}
	for w := range rec.watches {
		if w.fabric == f {
			rec.dropWatchLocked(w)
		}
	}
	for ep, r := range rec.rings {
		r.entries = slices.DeleteFunc(r.entries, func(e cmdEntry) bool { return e.e.FabricIndex == f })
		if len(r.entries) == 0 && r.dropped == 0 {
			delete(rec.rings, ep)
		}
	}
}

// stop ends the recording: the watches end and the queue drains.
func (rec *cmdRecorder) stop() {
	if rec == nil {
		return
	}
	rec.mu.Lock()
	rec.stopped = true
	for w := range rec.watches {
		rec.dropWatchLocked(w)
	}
	rec.mu.Unlock()
	rec.queue.stop()
}

// report cuts ep's report — its entries since since (zero: all) — and
// keeps it.
func (rec *cmdRecorder) report(ctx context.Context, ep uint16, since time.Time, trigger string) (*diagreport.Report, error) {
	reach := rec.reachableOf(ep)
	now := rec.clk.Now()
	b := &diagreport.CommandRecord{Trigger: trigger, Endpoint: ep, Since: since, Reachable: reach}
	budget := time.Duration(0)
	dropped := 0
	rec.mu.Lock()
	signalsDropped, untraced := rec.signalsDropped, rec.untraced
	if r := rec.rings[ep]; r != nil {
		dropped = r.dropped
		for i := range r.entries {
			e := r.entries[i].e
			if !since.IsZero() && e.At.Before(since) {
				continue
			}
			if e.Target != nil {
				t := *e.Target
				e.Target = &t
			}
			b.Entries = append(b.Entries, e)
			budget = max(budget, r.entries[i].budget)
		}
	}
	rec.mu.Unlock()
	if budget == 0 {
		budget = rec.budget(mrp.SessionActiveIntervalDefault)
	}
	b.BudgetMS = budget.Milliseconds()
	if topo := rec.n.br.Topology(); topo == nil || topo.FindByID(datatype.EndpointNumber(ep)) == nil {
		if len(b.Entries) == 0 {
			return nil, ErrUnknownEndpoint
		}
	}
	r := &diagreport.Report{
		Schema: diagreport.SchemaID, Kind: diagreport.KindCommand, Variant: diagreport.Full, ID: diagrecord.NewReportID(),
		Role: diagreport.RoleDevice, Start: now, End: now, Outcome: diagreport.OutcomeSucceeded,
		Module: diagrecord.ModuleInfo(), Salt: diagrecord.NewSalt(), Steps: []diagreport.Step{}, Command: b,
	}
	switch {
	case !since.IsZero():
		r.Start = since
	case len(b.Entries) > 0:
		r.Start = b.Entries[0].At
	}
	fabrics := map[uint8]bool{}
	for i := range b.Entries {
		if f := b.Entries[i].FabricIndex; f != 0 && !fabrics[f] {
			fabrics[f] = true
			info, present := rec.n.fabricInfo(ctx, datatype.FabricIndex(f))
			r.Fabrics = append(r.Fabrics, reachFabric(f, uint16(info.VendorID), present, info))
		}
	}
	r.NoteTruncated("command.entries", dropped)
	r.NoteTruncated("command.signals", signalsDropped)
	r.NoteTruncated("command.origins", untraced)
	r.Environment = diagrecord.Environment(rec.n.advertiserName(), rec.n.cfg.Network.hasBLE(), rec.n.cfg.Clock != nil)
	r.Diagnosis = diagreport.Classify(r)
	if r.Diagnosis.Code != "" {
		r.Outcome = diagreport.OutcomeFailed
		r.Error = r.Diagnosis.Summary
	}
	r.Fit(diagreport.MaxBytes)
	r.Sections = rec.keep.Sections(ctx, r)
	rec.keep.Add(context.WithoutCancel(ctx), r)
	return r.Clone(), nil
}

// ErrUnknownEndpoint is [Node.DiagnoseCommand]'s answer for an endpoint
// the node neither serves nor holds a record of.
var ErrUnknownEndpoint = errors.New("node: no endpoint with this number")

// DiagnoseCommand cuts a [diagreport.KindCommand] report of endpoint ep now
// and keeps it: the Invokes and Writes the endpoint received since since
// (zero: every one the record holds) — each with its status and the layer
// that created it (the access check, the path, the timed interaction, the
// payload's validation, the interaction, the device's cluster logic, the
// host), how long the cluster server and the host ran, the payloads'
// field names, sizes and hashes with every secret field redacted, and for
// a command that implies an attribute's value whether the attribute took
// it within the window a subscriber could learn it in — classified into
// a diagnosis of who refused, failed or did not apply it. With since set
// and no request since then, the diagnosis is that none arrived. The
// node also cuts such a report on its own when the host refused or failed
// a request, answered it later than a controller waits, or a target
// attribute did not follow, at most once a minute per endpoint. An
// endpoint the node neither serves nor recorded is [ErrUnknownEndpoint];
// a node [New] did not build answers [diagreport.ErrNoRecorder].
// The report is the full variant; [diagreport.Report.Public] is the one
// fit for a public issue.
func (n *Node) DiagnoseCommand(ctx context.Context, ep datatype.EndpointNumber, since time.Time) (*DiagnosticReport, error) {
	if n.cmdRec == nil {
		return nil, diagreport.ErrNoRecorder
	}
	// The requests answered before the call are in the report: their
	// signals wait on the recorder's queue until it ran them.
	n.cmdRec.queue.settle(ctx)
	return n.cmdRec.report(ctx, uint16(ep), since, diagreport.TriggerOnDemand)
}
