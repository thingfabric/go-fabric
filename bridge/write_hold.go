// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"
	"slices"
	"sync"

	"thingfabric.dev/go-fabric/contract"

	"thingfabric.dev/go-fabric/datatype"
	endpointpkg "thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/internal/inflight"
	"thingfabric.dev/go-fabric/internal/sessionturn"
)

// writeRecord is the verdict of one write message, read from the
// dispatcher's results ([im.WriteOutcome.Results]): the attributes its
// writes changed, by [im.WriteResult.Commit], and the paths it wrote
// without a verdict.
type writeRecord struct {
	// changed are the attributes a successful write's Commit named,
	// without a list index, in the order the results named them.
	changed []im.ConcreteAttributePath
	// unjudged are the written paths of successful writes that carried
	// no Commit: each is taken to have changed for its report, and is not
	// among the changed ones a held notification is settled against.
	unjudged []im.ConcreteAttributePath
}

// recordOf is the record of a write message's results.
func recordOf(results []im.WriteResult) writeRecord {
	var r writeRecord
	for _, res := range results {
		if res.Status != contract.StatusSuccess || !res.Path.HasEndpoint || !res.Path.HasCluster || !res.Path.HasAttribute {
			continue
		}
		if res.Commit == nil {
			r.unjudged = append(r.unjudged, attributeOf(res.Path.Endpoint, res.Path.Cluster, res.Path.Attribute))
			continue
		}
		for _, id := range res.Commit.Changed {
			p := attributeOf(res.Path.Endpoint, res.Path.Cluster, id)
			if !slices.Contains(r.changed, p) {
				r.changed = append(r.changed, p)
			}
		}
	}
	return r
}

// attributeOf is the concrete path of one attribute.
func attributeOf(endpoint datatype.EndpointNumber, cluster datatype.ClusterID, attribute datatype.AttributeID) im.ConcreteAttributePath {
	return im.ConcreteAttributePath{
		Endpoint: endpoint, Cluster: cluster, Attribute: attribute,
		HasEndpoint: true, HasCluster: true, HasAttribute: true,
	}
}

// changedAt reports whether the record names p's attribute changed.
func (r writeRecord) changedAt(p im.ConcreteAttributePath) bool {
	return slices.Contains(r.changed, attributeOf(p.Endpoint, p.Cluster, p.Attribute))
}

// endpoints are the endpoints the record changed an attribute of, each
// once.
func (r writeRecord) endpoints() []datatype.EndpointNumber {
	var out []datatype.EndpointNumber
	for _, p := range r.changed {
		if !slices.Contains(out, p.Endpoint) {
			out = append(out, p.Endpoint)
		}
	}
	return out
}

// merged is the record of every write in rs: the attributes any of them
// changed.
func merged(rs []writeRecord) writeRecord {
	if len(rs) == 1 {
		return rs[0]
	}
	var out writeRecord
	for _, r := range rs {
		for _, p := range r.changed {
			if !slices.Contains(out.changed, p) {
				out.changed = append(out.changed, p)
			}
		}
	}
	return out
}

// writeHoldTable makes a controller's write one commit per attribute data
// beside a host's change notifier, as [invokeCommitTable] makes a command one. The dispatcher advances a
// cluster's DataVersion for each written attribute its server says it
// changed (endpoint/dispatcher.go WriteAuthorized) and
// [Bridge.reportWrittenAttributes] reports it; a host notifier that fires
// for the same change — inside the write, or later against a memory that
// still holds the value before it — advanced and reported it a second
// time. While a write is applied to an endpoint, a notification's changed
// paths of that endpoint update the notifier's memory and are held here,
// neither advanced nor marked dirty; [Bridge.settleWrite] settles them when
// the last write that holds the endpoint ends, against the records of
// every write that ended while the hold was open. matter.js gives each attribute data its own transaction
// (packages/protocol/src/action/server/AttributeWriteResponse.ts:433-445
// at 2fc8945be, openForWrite then commit), and a commit advances the
// version once for whatever it changed
// (packages/node/src/behavior/state/managed/Datasource.ts:1662-1673 at
// 2fc8945be).
type writeHoldTable struct {
	mu sync.Mutex
	// running counts the writes being applied per endpoint they name;
	// wildcard counts those with a path that names no endpoint, which
	// hold every endpoint.
	running  map[datatype.EndpointNumber]int
	wildcard int
	held     map[datatype.EndpointNumber]*heldWrite
	// overlap are, per endpoint, the records of the writes that changed
	// one of its attributes and ended while another write still held the
	// endpoint: the hold is settled against them too when it closes.
	overlap map[datatype.EndpointNumber][]writeRecord
	// phase numbers the attribute data of the writes being applied
	// ([writeHoldTable.beginAttributeData]); it only grows.
	phase uint64
	// open are the attribute data being applied, with the endpoint each
	// names; a held change is stamped by [writeHoldTable.stampFor]. None
	// is open before the first, between two, after the last, or for a
	// dispatcher that does not number them (a group write), so such a
	// change is settled against the whole record. Writes of two sessions
	// apply their attribute data at once, so the open ones are a list, not
	// one value.
	open []openAttributeData
	// changedIn are the clusters each attribute data changed, which the
	// dispatcher advanced with it; kept while a write holds the cluster's
	// endpoint ([writeHoldTable.end]).
	changedIn map[phasedCluster]struct{}
}

// openAttributeData is one attribute data being applied: its phase and
// the endpoint its path names (none for a path without one, which the
// dispatcher applies to every endpoint).
type openAttributeData struct {
	phase       uint64
	endpoint    datatype.EndpointNumber
	hasEndpoint bool
}

// phaseUnattributed stamps a change held while attribute data of more
// than one write are open and none or several of them name its endpoint:
// it cannot be told which caused it, so it is settled as a change of its
// own — its cluster advanced once, whatever the record changed. An
// advance too many costs a subscriber one report of an unchanged
// version; one too few leaves a cache that filters on the version stale.
// [writeHoldTable.beginAttributeData] never reaches it.
const phaseUnattributed = ^uint64(0)

// stampFor is the phase a change of endpoint held now is stamped with:
// the one attribute data open, 0 when none is, and with several open the
// one that names endpoint (or names none), else [phaseUnattributed]. The
// caller holds t.mu.
//
// With several open the attribution is by endpoint, not by cause: a host
// that moves an attribute of endpoint 2 because write A changed endpoint
// 1, while write B's attribute data on endpoint 2 is open, has its change
// stamped with B's — and when B changed that cluster, not advanced again.
// The cause would have to travel with the write to the host's
// notification, which the host port does not carry.
func (t *writeHoldTable) stampFor(endpoint datatype.EndpointNumber) uint64 {
	switch len(t.open) {
	case 0:
		return 0
	case 1:
		return t.open[0].phase
	}
	stamp := uint64(0)
	for _, o := range t.open {
		if o.hasEndpoint && o.endpoint != endpoint {
			continue
		}
		if stamp != 0 {
			return phaseUnattributed
		}
		stamp = o.phase
	}
	if stamp == 0 {
		return phaseUnattributed
	}
	return stamp
}

// phasedCluster names a cluster of an endpoint in one attribute data.
type phasedCluster struct {
	phase    uint64
	endpoint datatype.EndpointNumber
	cluster  datatype.ClusterID
}

// heldWrite is what notifications reported for one endpoint while a
// write to it was applied.
type heldWrite struct {
	paths []heldPath
	quiet []heldQuiet
	// changedIn are the clusters of this endpoint each attribute data of
	// the writes changed, once the hold is handed out.
	changedIn map[phasedCluster]struct{}
	// record is, once the hold is handed out, the merged record of every
	// write that ended while it was open, the last one's included.
	record writeRecord
}

// heldPath is one changed path a notification held, with the wiring's
// endpoint and manager it would have advanced and marked it on.
type heldPath struct {
	ep   *endpointpkg.Endpoint
	mgr  *subscription.Manager
	path im.ConcreteAttributePath
	// advanceOnly is a change whose report goes out on its own (a
	// quieter attribute's, by its throttle): the hold settles its
	// cluster's version and marks nothing.
	advanceOnly bool
	// markOnly is a change whose version advanced elsewhere (a server's
	// report view): the hold marks it and advances nothing.
	markOnly bool
	// phase is the attribute data open when the change arrived (0: none
	// was; [phaseUnattributed]: several were, none of them its own).
	phase uint64
}

// heldQuiet is a quieter path whose check a write holds, with the
// attribute data being applied when its change arrived.
type heldQuiet struct {
	qp    *quietPath
	phase uint64
}

// add holds p once: a host that notifies the same path again while a
// write is applied — a server that waits on its backend under a wildcard
// write holds every endpoint — grows the table by distinct paths, not by
// its notification rate; a path is held once per attribute data it arrived
// in, so a hold is bounded by its distinct paths times the attribute data
// applied while it is open (writes that overlap on the endpoint keep it
// open). Settlement is one advance per cluster and attribute data and one
// mark per path either way. The caller holds the table's mutex.
func (h *heldWrite) add(p heldPath) {
	if !slices.Contains(h.paths, p) {
		h.paths = append(h.paths, p)
	}
}

// writeScope is the endpoints one write message names.
type writeScope struct {
	endpoints []datatype.EndpointNumber
	wildcard  bool
}

// writeScopeOf is the endpoints req's paths name; a path without one
// names every endpoint.
func writeScopeOf(req im.WriteRequest) writeScope {
	var s writeScope
	for _, w := range req.Writes {
		if !w.Path.HasEndpoint {
			s.wildcard = true
			continue
		}
		if !slices.Contains(s.endpoints, w.Path.Endpoint) {
			s.endpoints = append(s.endpoints, w.Path.Endpoint)
		}
	}
	return s
}

// begin opens the hold of every endpoint s names.
func (t *writeHoldTable) begin(s writeScope) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if s.wildcard {
		t.wildcard++
	}
	if len(s.endpoints) > 0 && t.running == nil {
		t.running = make(map[datatype.EndpointNumber]int, len(s.endpoints))
	}
	for _, id := range s.endpoints {
		t.running[id]++
	}
}

// holding reports whether a write to endpoint is being applied; the
// caller holds t.mu.
func (t *writeHoldTable) holding(endpoint datatype.EndpointNumber) bool {
	return t.wildcard > 0 || t.running[endpoint] > 0
}

// entry is endpoint's held record, made on first use; the caller holds
// t.mu.
func (t *writeHoldTable) entry(endpoint datatype.EndpointNumber) *heldWrite {
	h, ok := t.held[endpoint]
	if !ok {
		if t.held == nil {
			t.held = make(map[datatype.EndpointNumber]*heldWrite, 1)
		}
		h = &heldWrite{}
		t.held[endpoint] = h
	}
	return h
}

// holdPaths holds paths of ep while a write to it is applied and returns
// none of them; otherwise it returns paths, left to the caller.
func (t *writeHoldTable) holdPaths(ep *endpointpkg.Endpoint, mgr *subscription.Manager, paths []im.ConcreteAttributePath) []im.ConcreteAttributePath {
	if len(paths) == 0 {
		return paths
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.holding(ep.ID) {
		return paths
	}
	h := t.entry(ep.ID)
	for _, p := range paths {
		h.add(heldPath{ep: ep, mgr: mgr, path: p, phase: t.stampFor(ep.ID)})
	}
	return nil
}

// holdAdvance holds the version advance of a change of attrs of cluster
// on ep, whose report goes out on its own, while a write to ep is applied
// and reports true; false when none is.
func (t *writeHoldTable) holdAdvance(ep *endpointpkg.Endpoint, cluster datatype.ClusterID, attrs []datatype.AttributeID) bool {
	if len(attrs) == 0 {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.holding(ep.ID) {
		return false
	}
	h := t.entry(ep.ID)
	for _, a := range attrs {
		h.add(heldPath{ep: ep, path: attributeOf(ep.ID, cluster, a), advanceOnly: true, phase: t.stampFor(ep.ID)})
	}
	return true
}

// holdMarks holds the marks of attrs of cluster on ep — a report view's,
// which advances nothing — while a write to ep is applied and reports
// true; false when none is.
func (t *writeHoldTable) holdMarks(ep *endpointpkg.Endpoint, mgr *subscription.Manager, cluster datatype.ClusterID, attrs []datatype.AttributeID) bool {
	if len(attrs) == 0 {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.holding(ep.ID) {
		return false
	}
	h := t.entry(ep.ID)
	for _, a := range attrs {
		h.add(heldPath{ep: ep, mgr: mgr, path: attributeOf(ep.ID, cluster, a), markOnly: true, phase: t.stampFor(ep.ID)})
	}
	return true
}

// holdQuiet leaves qp's check to the end of the write applied to
// endpoint and reports true; false when none is.
func (t *writeHoldTable) holdQuiet(endpoint datatype.EndpointNumber, qp *quietPath) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.holding(endpoint) {
		return false
	}
	h := t.entry(endpoint)
	if hq := (heldQuiet{qp: qp, phase: t.stampFor(endpoint)}); !slices.Contains(h.quiet, hq) {
		h.quiet = append(h.quiet, hq)
	}
	return true
}

// end closes the hold s opened, for the write whose record is rec, and
// returns what was held for every endpoint no write holds any longer —
// each entry with the merged record of the writes that ended while it was
// held. An endpoint another write still holds keeps its entry, and rec,
// when it changed one of the endpoint's attributes, waits with it for that
// write's end: a notification the other write caused is settled against
// that write's record, not against this one's.
func (t *writeHoldTable) end(s writeScope, rec writeRecord) map[datatype.EndpointNumber]*heldWrite {
	t.mu.Lock()
	defer t.mu.Unlock()
	if s.wildcard {
		t.wildcard--
	}
	for _, id := range s.endpoints {
		t.running[id]--
		if t.running[id] <= 0 {
			delete(t.running, id)
		}
	}
	// The endpoints rec changed an attribute of whose hold stays open
	// keep it for the write that closes the hold.
	for _, id := range rec.endpoints() {
		if !t.holding(id) {
			continue
		}
		if t.overlap == nil {
			t.overlap = make(map[datatype.EndpointNumber][]writeRecord, 1)
		}
		t.overlap[id] = append(t.overlap[id], rec)
	}
	var out map[datatype.EndpointNumber]*heldWrite
	for id, h := range t.held {
		if t.holding(id) {
			continue
		}
		if out == nil {
			out = make(map[datatype.EndpointNumber]*heldWrite, 1)
		}
		h.record = merged(append(t.overlap[id], rec))
		for pc := range t.changedIn {
			if pc.endpoint == id {
				if h.changedIn == nil {
					h.changedIn = make(map[phasedCluster]struct{}, 1)
				}
				h.changedIn[pc] = struct{}{}
			}
		}
		out[id] = h
		delete(t.held, id)
	}
	for id := range t.overlap {
		if !t.holding(id) {
			delete(t.overlap, id)
		}
	}
	// The attribute data of an endpoint no write holds any more are
	// settled: the holds handed out above carry their copies.
	for pc := range t.changedIn {
		if !t.holding(pc.endpoint) {
			delete(t.changedIn, pc)
		}
	}
	return out
}

// beginAttributeData starts the next attribute data of the writes being
// applied, the one of path, and returns its number.
func (t *writeHoldTable) beginAttributeData(path im.ConcreteAttributePath) uint64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.phase++
	t.open = append(t.open, openAttributeData{phase: t.phase, endpoint: path.Endpoint, hasEndpoint: path.HasEndpoint})
	return t.phase
}

// noteAttributeData records the clusters attribute data phase changed by
// its results — those the dispatcher advanced with it: a successful
// result whose verdict named a change, or that carried none — and closes
// it.
func (t *writeHoldTable) noteAttributeData(phase uint64, results []im.WriteResult) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, res := range results {
		if res.Status != contract.StatusSuccess || !res.Path.HasEndpoint || !res.Path.HasCluster {
			continue
		}
		if res.Commit != nil && len(res.Commit.Changed) == 0 {
			continue
		}
		if t.changedIn == nil {
			t.changedIn = make(map[phasedCluster]struct{}, 1)
		}
		t.changedIn[phasedCluster{phase, res.Path.Endpoint, res.Path.Cluster}] = struct{}{}
	}
	t.open = slices.DeleteFunc(t.open, func(o openAttributeData) bool { return o.phase == phase })
}

// phasedWriter is the bridge's dispatcher as a write message is applied
// through it: each attribute data — one Write or WriteAuthorized call —
// is numbered in the hold table before it runs and its changed clusters
// noted after, so a change a host notifies meanwhile is settled against
// the attribute data it arrived in ([Bridge.settleWrite]). Every other
// method is the dispatcher's.
type phasedWriter struct {
	*endpointpkg.TopologyDispatcher
	holds *writeHoldTable
	// work counts each write (internal/inflight AttributeWrite).
	work *inflight.Group
}

// A phased writer is the dispatcher it wraps, every capability included.
var (
	_ im.GroupDispatcher  = phasedWriter{}
	_ im.EndpointExpander = phasedWriter{}
	_ im.CommandTargeter  = phasedWriter{}
	_ im.EventPathChecker = phasedWriter{}
)

func (w phasedWriter) Write(ctx context.Context, subject contract.Subject, path im.ConcreteAttributePath, value im.AttributeValue) []im.WriteResult {
	w.work.Enter(inflight.AttributeWrite)
	defer w.work.Leave(inflight.AttributeWrite)
	phase := w.holds.beginAttributeData(path)
	results := w.TopologyDispatcher.Write(ctx, subject, path, value)
	w.holds.noteAttributeData(phase, results)
	return results
}

func (w phasedWriter) WriteAuthorized(ctx context.Context, subject contract.Subject, path im.ConcreteAttributePath, value im.AttributeValue, authorize im.WriteAuthorizer) []im.WriteResult {
	w.work.Enter(inflight.AttributeWrite)
	defer w.work.Leave(inflight.AttributeWrite)
	phase := w.holds.beginAttributeData(path)
	results := w.TopologyDispatcher.WriteAuthorized(ctx, subject, path, value, authorize)
	w.holds.noteAttributeData(phase, results)
	return results
}

// applyWriteHeld applies req through d, for the subject ctx carries
// ([contract.SubjectOf]; the zero subject is refused), with the
// notifications of the endpoints it names held for its duration
// ([Bridge.holdWrite]).
func (b *Bridge) applyWriteHeld(ctx context.Context, d im.Dispatcher, req im.WriteRequest) (out im.WriteOutcome) {
	if td, ok := d.(*endpointpkg.TopologyDispatcher); ok {
		d = phasedWriter{TopologyDispatcher: td, holds: b.wiring.holds(), work: inflight.Of(b.clk())}
	}
	b.holdWrite(ctx, writeScopeOf(req), func(ctx context.Context) []im.WriteResult {
		out = im.HandleWrite(ctx, d, contract.SubjectOf(ctx), req)
		return out.Results
	})
	return out
}

// holdWrite runs a write with the notifications of the endpoints scope
// names held for its duration ([writeHoldTable]), and settles them when it
// ends against the record of the results run returns
// ([im.WriteResult.Commit]) — after a panic too, with an empty record, so
// no hold outlives its write. ctx is the write's: the quieter paths it
// settles hand it to their throttles ([quietPath.check]); nothing of the
// hold or the settle is decided by it.
//
// A write that does not come back holds nothing for longer than the others wait for
// it ([sessionturn.Overdue]): what is held then is settled without a record, and a
// notification after that is reported at once, so a cluster's version may advance
// twice for one change.
func (b *Bridge) holdWrite(ctx context.Context, scope writeScope, run func(ctx context.Context) []im.WriteResult) {
	b.wiring.holds().begin(scope)
	var (
		results []im.WriteResult
		settled sync.Once
	)
	defer func() {
		rec, overdue := recordOf(results), true
		settled.Do(func() {
			overdue = false
			b.settleWrite(ctx, scope, rec)
		})
		if overdue {
			b.wiring.currentSet().rememberWritten(rec.changed)
		}
	}()
	results = run(sessionturn.OnOverdue(ctx, func() {
		b.contain("write_overdue", func() {
			settled.Do(func() { b.settleWrite(ctx, scope, writeRecord{}) })
		})
	}))
}

// settleWrite ends the hold of a write and settles what it held, judged by
// the write's record (rec) — merged, for an endpoint whose hold outlasted
// it, with the records of the writes that ended while the hold was open:
//
//   - every attribute the write changed is read again into the current
//     wiring's memory, whether or not a notification arrived, so the next
//     notification compares with the written value;
//   - a held path a write changed was advanced by the dispatcher and is
//     reported by [Bridge.reportWrittenAttributes]: it is neither advanced
//     nor marked again;
//   - any other held path — an attribute the host moved with the written
//     one — is marked dirty, and its cluster's DataVersion advanced once
//     for the attribute data it arrived in, unless that attribute data
//     changed the cluster and the dispatcher advanced it already: matter.js
//     commits each attribute data on its own
//     (packages/protocol/src/action/server/AttributeWriteResponse.ts:433-445,
//     :454-461 at 2fc8945be), and a commit advances the version once if it
//     changed anything and not otherwise
//     (packages/node/src/behavior/state/managed/Datasource.ts:1662-1673,
//     :1692-1697). A change held while no attribute data was open (a
//     dispatcher that does not number them, a group write, or between two)
//     is settled against the whole record, once per cluster; one held while
//     the attribute data of several writes were open, none of them its own,
//     advances its cluster once ([phaseUnattributed]).
//
// The rule rests on the record alone: a verdict that did not name a value
// that moved leaves a notification's change of it to be advanced and
// reported here.
func (b *Bridge) settleWrite(ctx context.Context, scope writeScope, rec writeRecord) {
	held := b.wiring.holds().end(scope, rec)
	b.wiring.currentSet().rememberWritten(rec.changed)
	for epID, h := range held {
		// The clusters of this endpoint advanced already, per attribute
		// data; phase 0 holds those of the whole record.
		advanced := make(map[uint64]*versionAdvances, 1)
		advancedIn := func(phase uint64) *versionAdvances {
			a, ok := advanced[phase]
			if !ok {
				a = &versionAdvances{}
				advanced[phase] = a
			}
			return a
		}
		for _, p := range h.record.changed {
			if p.Endpoint == epID {
				advancedIn(0).note(p.Cluster)
			}
		}
		for pc := range h.changedIn {
			advancedIn(pc.phase).note(pc.cluster)
		}
		marks := make([]heldPath, 0, len(h.paths))
		for _, hp := range h.paths {
			if h.record.changedAt(hp.path) {
				continue
			}
			if !hp.markOnly {
				advancedIn(hp.phase).advance(hp.ep, hp.path.Cluster)
			}
			if !hp.advanceOnly && !slices.ContainsFunc(marks, func(m heldPath) bool { return m.path == hp.path && m.mgr == hp.mgr }) {
				marks = append(marks, hp)
			}
		}
		for len(marks) > 0 {
			mgr := marks[0].mgr
			var paths []im.ConcreteAttributePath
			var rest []heldPath
			for _, hp := range marks {
				if hp.mgr == mgr {
					paths = append(paths, hp.path)
				} else {
					rest = append(rest, hp)
				}
			}
			b.mark(ctx, mgr, paths)
			marks = rest
		}
		settleQuiet(ctx, h, advancedIn)
	}
}

// settleQuiet checks each quieter path h holds once: a path notified in
// several attribute data is checked against one of them that did not
// advance its cluster when there is one, else against the first — a second
// check could not see the change the first one stored. A path the write
// changed is read again instead.
func settleQuiet(ctx context.Context, h *heldWrite, advancedIn func(uint64) *versionAdvances) {
	done := make(map[*quietPath]struct{}, len(h.quiet))
	for _, hq := range h.quiet {
		if _, ok := done[hq.qp]; ok {
			continue
		}
		done[hq.qp] = struct{}{}
		if h.record.changedAt(hq.qp.path) {
			hq.qp.values.refresh(hq.qp.path)
			continue
		}
		phase := hq.phase
		for _, other := range h.quiet {
			if other.qp != hq.qp {
				continue
			}
			if !advancedIn(other.phase).has(hq.qp.path.Cluster) {
				phase = other.phase
				break
			}
		}
		hq.qp.check(ctx, advancedIn(phase))
	}
}

// rememberWritten reads every path of written the wiring remembers again
// into its memory: an endpoint's last values ([valueMemory]) and a quiet
// path's ([quietPath]). A nil wiring remembers nothing.
func (l *listenerSet) rememberWritten(written []im.ConcreteAttributePath) {
	if l == nil {
		return
	}
	for _, p := range written {
		w := l.endpoints[p.Endpoint]
		if w == nil {
			continue
		}
		if w.values != nil {
			w.values.refresh(p)
		}
		if qp := w.quiet[p]; qp != nil {
			qp.values.refresh(p)
		}
	}
}

// writeChunkContext is ctx for one message of the write that tx is of. The
// message that follows one with more to come goes on from the transaction this
// one leaves, so it is not handled beside it, whatever a cluster server waits
// for; the last one has the transaction to itself.
func writeChunkContext(ctx context.Context, tx *im.WriteTransaction, more bool) context.Context {
	if more {
		ctx = sessionturn.Keep(ctx)
	}
	return im.WithWriteTransaction(ctx, tx)
}
