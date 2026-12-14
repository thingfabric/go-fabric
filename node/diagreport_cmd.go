// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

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
	"time"

	bdbidef "thingfabric.dev/go-fabric/cluster/spec/bridgeddevicebasicinformation"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/diagreport"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/im"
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
	// cmdPoll is how often a watched attribute is read.
	cmdPoll = 250 * time.Millisecond
	// cmdProcessing is the references' allowance for processing a
	// request: chip kExpectedIMProcessingTime (InteractionModelTimeout.h:27
	// at 6170af84), matter.js DEFAULT_EXPECTED_PROCESSING_TIME (MRP.ts:55
	// at db91886c) — fact note §E.4.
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

	mu      sync.Mutex
	stopped bool
	rings   map[uint16]*cmdRing
	watches map[*cmdWatch]bool
	subs    map[uint32]cmdSub
	cutAt   map[uint16]time.Time
	seq     uint64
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
	seq uint64
	e   diagreport.CommandEntry
}

// cmdSub is one live subscription: its fabric and MinIntervalFloor.
type cmdSub struct {
	fabric uint8
	floor  time.Duration
}

// cmdWatch is one watched target attribute.
type cmdWatch struct {
	endpoint uint16
	seq      uint64
	path     im.ConcreteAttributePath
	before   string
	expect   string
	window   time.Duration
	deadline time.Time
	changed  bool
	last     string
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

// mrpRound is one MRP exchange's worst wait at this module's default
// idle interval: every transmission at its largest jitter (chip
// GetAckTimeout / GetMessageReceiptTimeout, Session.cpp:76-79 at
// 6170af84). The peer's negotiated parameters are not carried to the
// recorder; the default stands for them.
func mrpRound() time.Duration {
	var d time.Duration
	for i := 0; i <= mrp.MaxRetransmissions; i++ {
		d += mrp.BackoffDuration(mrp.SessionIdleIntervalDefault, i, func() float64 { return 1 })
	}
	return d
}

// cmdBudget is the controller's likely wait for an answer: ack timeout
// plus processing plus receipt timeout (chip ComputeRoundTripTimeout,
// Session.cpp:68-79 at 6170af84).
func cmdBudget() time.Duration { return 2*mrpRound() + cmdProcessing }

// windowLocked is W(S) of fact note §E.4 for fabric: the largest
// MinIntervalFloor of its live subscriptions (at least the processing
// allowance) plus one MRP round each way; without a subscription the
// processing allowance alone.
func (rec *cmdRecorder) windowLocked(fabric uint8) time.Duration {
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
	return floor + 2*mrpRound()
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
	return &diagreport.PayloadSummary{Fields: slices.Clone(p.Fields), Size: p.Size, Hash: rec.hash(p.Redacted), Value: capText(p.Value, cmdValueMax)}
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

// signal records the interactions and the subscriptions' floors.
func (rec *cmdRecorder) signal(e pairsignal.Event) {
	switch e.Kind {
	case pairsignal.Interaction:
		rec.interaction(e)
	case pairsignal.InteractionRefused:
		rec.refused(e)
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

// interaction records one answered command or written attribute.
func (rec *cmdRecorder) interaction(e pairsignal.Event) {
	if e.Op != pairsignal.OpInvoke && e.Op != pairsignal.OpWrite {
		return
	}
	reach := rec.reachableOf(e.Endpoint)
	at := e.At
	if at.IsZero() {
		at = rec.clk.Now()
	}
	ent := diagreport.CommandEntry{
		At: at, Op: e.Op, Cluster: e.Cluster, Element: e.Element, FabricIndex: e.FabricIndex, Subject: nodeHex(e.PeerNodeID),
		Timed: e.Timed, Status: e.Status, ClusterStatus: e.ClusterCode, Origin: string(e.Origin), HostError: e.HostError,
		HandlerMS: e.Duration.Milliseconds(), Reachable: reach, Request: rec.summary(e.Payload), Response: rec.summary(e.Answer),
		Text: capText(e.DebugText, cmdTextMax),
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if rec.stopped {
		return
	}
	seq := rec.addLocked(e.Endpoint, ent)
	if t := e.Target; t != nil && e.Status == 0 && e.ClusterCode == nil && t.Expect != t.Before && len(rec.watches) < cmdWatches {
		w := rec.windowLocked(e.FabricIndex)
		wt := &cmdWatch{
			endpoint: e.Endpoint, seq: seq, before: t.Before, expect: t.Expect, window: w, deadline: rec.clk.Now().Add(w), last: t.Before,
			path: im.ConcreteAttributePath{
				Endpoint: datatype.EndpointNumber(e.Endpoint), Cluster: datatype.ClusterID(t.Cluster), Attribute: datatype.AttributeID(t.Attribute),
				HasEndpoint: true, HasCluster: true, HasAttribute: true,
			},
		}
		rec.watches[wt] = true
		if p := rec.entryLocked(e.Endpoint, seq); p != nil {
			p.Target = &diagreport.CommandTarget{
				Cluster: t.Cluster, Attribute: t.Attribute, Before: t.Before, Expect: t.Expect, Applied: diagreport.AppliedPending, WindowMS: w.Milliseconds(),
			}
		}
		rec.armLocked(wt)
	}
	if hostFailure(&ent) {
		rec.autoCutLocked(e.Endpoint)
	}
}

// hostFailure reports an entry the host refused or failed, or answered
// after the controller's budget.
func hostFailure(e *diagreport.CommandEntry) bool {
	return e.Origin == diagreport.OriginHost || time.Duration(e.HandlerMS)*time.Millisecond > cmdBudget()
}

// refused records a request the interaction refused as a whole, on each
// endpoint it named.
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
		})
	}
}

// addLocked appends ent to ep's ring and returns its sequence number.
func (rec *cmdRecorder) addLocked(ep uint16, ent diagreport.CommandEntry) uint64 {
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
	r.entries = append(r.entries, cmdEntry{seq: rec.seq, e: ent})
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

// armLocked schedules w's next read.
func (rec *cmdRecorder) armLocked(w *cmdWatch) {
	rec.clk.AfterFunc(cmdPoll, func() { rec.queue.run(func() { rec.poll(w) }) })
}

// poll reads w's attribute and judges it: a first change restarts the
// window (fact note §E.4, "restart at the first change"), a return to
// the value before is a revert, the window's end without a change is
// "not applied".
func (rec *cmdRecorder) poll(w *cmdWatch) {
	val, ok := rec.read(w.path)
	now := rec.clk.Now()
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if rec.stopped || !rec.watches[w] {
		return
	}
	if ok {
		w.last = val
		switch {
		case !w.changed && val != w.before:
			w.changed = true
			w.deadline = now.Add(w.window)
			if p := rec.entryLocked(w.endpoint, w.seq); p != nil && p.Target != nil {
				p.Target.Changed = true
			}
		case w.changed && val == w.before:
			rec.finishLocked(w, diagreport.AppliedReverted)
			return
		}
	}
	if now.Before(w.deadline) {
		rec.armLocked(w)
		return
	}
	verdict := diagreport.AppliedYes
	if !w.changed {
		verdict = diagreport.AppliedNo
	}
	rec.finishLocked(w, verdict)
}

// finishLocked ends w with verdict.
func (rec *cmdRecorder) finishLocked(w *cmdWatch, verdict string) {
	delete(rec.watches, w)
	if p := rec.entryLocked(w.endpoint, w.seq); p != nil && p.Target != nil {
		p.Target.Applied, p.Target.After, p.Target.Changed = verdict, w.last, w.changed
	}
	if verdict != diagreport.AppliedYes {
		rec.autoCutLocked(w.endpoint)
	}
}

// read is the canonical value of path, false when it cannot be read.
func (rec *cmdRecorder) read(path im.ConcreteAttributePath) (string, bool) {
	res, err := rec.n.readServed(context.Background(), path)
	if err != nil {
		return "", false
	}
	if len(res) == 0 || res[0].Status != contract.StatusSuccess {
		return "", false
	}
	if res[0].Value.IsNull {
		return "null", true
	}
	return pairsignal.Canon(res[0].Value.Value)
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
		//nolint:contextcheck // a kept report is written under the node's lifetime, as the reachability recorder's
		if _, err := rec.report(context.Background(), ep, time.Time{}, diagreport.TriggerHostFailure); err != nil {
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
			delete(rec.watches, w)
		}
	}
}

// fabricGone drops a removed fabric's subscriptions and the subject of
// its entries.
func (rec *cmdRecorder) fabricGone(fabric datatype.FabricIndex) {
	if rec == nil {
		return
	}
	f := uint8(fabric)
	rec.mu.Lock()
	defer rec.mu.Unlock()
	for id, s := range rec.subs {
		if s.fabric == f {
			delete(rec.subs, id)
		}
	}
	for _, r := range rec.rings {
		for i := range r.entries {
			if e := &r.entries[i].e; e.FabricIndex == f {
				e.Subject = ""
			}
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
	clear(rec.watches)
	rec.mu.Unlock()
	rec.queue.stop()
}

// report cuts ep's report — its entries since since (zero: all) — and
// keeps it.
func (rec *cmdRecorder) report(ctx context.Context, ep uint16, since time.Time, trigger string) (*diagreport.Report, error) {
	reach := rec.reachableOf(ep)
	now := rec.clk.Now()
	b := &diagreport.CommandRecord{Trigger: trigger, Endpoint: ep, Since: since, Reachable: reach, BudgetMS: cmdBudget().Milliseconds()}
	dropped := 0
	rec.mu.Lock()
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
		}
	}
	rec.mu.Unlock()
	if topo := rec.n.br.Topology(); topo == nil || topo.FindByID(datatype.EndpointNumber(ep)) == nil {
		if len(b.Entries) == 0 {
			return nil, ErrEndpointNotFound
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

// errNoCmdRecorder is a node without its command recorder.
var errNoCmdRecorder = errors.New("node: no command recorder")

// ErrEndpointNotFound is [Node.DiagnoseCommand]'s answer for an endpoint
// the node neither serves nor holds a record of.
var ErrEndpointNotFound = errors.New("node: endpoint not served")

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
// endpoint the node neither serves nor recorded is [ErrEndpointNotFound].
// The report is the full variant; [diagreport.Report.Public] is the one
// fit for a public issue.
func (n *Node) DiagnoseCommand(ctx context.Context, ep datatype.EndpointNumber, since time.Time) (*DiagnosticReport, error) {
	if n.cmdRec == nil {
		return nil, errNoCmdRecorder
	}
	return n.cmdRec.report(ctx, uint16(ep), since, diagreport.TriggerOnDemand)
}
