// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package diagevent keeps a bounded, in-memory trace of the Matter
// events that explain a failed pairing.
//
// The existing diagnostics report state: which sessions are open, what
// mDNS advertises, which endpoints exist. State answers "what is wrong
// now" and cannot answer "what happened thirty seconds ago", which is
// the question an operator has after a controller refused to pair and
// then went quiet. The daemon logged those moments and nothing else —
// reaching them meant having log access, knowing what to grep for, and
// still having the log.
//
// The trace is deliberately small and lossy. It is a diagnostic, not an
// audit trail: the alarm journal and the audit log are the durable
// records, and neither should be competed with by something that sits on
// the receive path.
package diagevent

import (
	"context"
	"maps"
	"slices"
	"strconv"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/datatype"
)

// Kind buckets an event so a reader can filter without parsing prose.
type Kind string

// Kind values.
const (
	// KindPairing covers commissioning: window open and close, PASE
	// refusals, fabric added and removed.
	KindPairing Kind = "pairing"
	// KindSession covers secure sessions opening and closing: a
	// completed CASE handshake, and a peer's CloseSession.
	KindSession Kind = "session"
	// KindDiscovery covers mDNS advertisement changes, such as the
	// re-announce that follows a peer losing its last session, and on the
	// controller the operational records and border routers its DNS-SD
	// cache sees appear and disappear.
	KindDiscovery Kind = "discovery"
	// KindReachability covers the controller's reachability probes of a
	// peer: a session that answered on its address or an alternate, and
	// one given up because no probe answered.
	KindReachability Kind = "reachability"
	// KindICD covers an intermittently connected peer's Check-Ins: one
	// accepted, and one the controller expected and did not receive.
	KindICD Kind = "icd"
	// KindOTA covers the software-update statuses a peer's update moves
	// through, as the controller's OTA provider reports them.
	KindOTA Kind = "ota"
	// KindCamera covers the camera controller's WebRTC signalling a peer
	// refused.
	KindCamera Kind = "camera"
)

// Severity separates the entries that explain a failure from the ones
// that merely record progress.
type Severity string

// Severity values.
const (
	SeverityInfo    Severity = "info"
	SeverityWarning Severity = "warning"
	SeverityError   Severity = "error"
)

// Detail keys a session event carries. They are the names a host reading
// [Ring.Snapshot] and the node's DiagnosticLogs provider share; the
// values are decimal or the address's text.
const (
	// DetailPeer is the network address of the controller at the other
	// end of the session or the handshake.
	DetailPeer = "peer"
	// DetailSessionID is the secure session's local id (decimal).
	DetailSessionID = "session_id"
	// DetailFabricIndex is the session's fabric (decimal FabricIndex),
	// set when the bridge can name it: a PASE session and one it cannot
	// resolve carry none. The node's DiagnosticLogs provider serves a
	// controller [DetailPeer] and [DetailSessionID] only for an event of
	// its own fabric (review II, R2-C2-sec-2451, decision 524).
	// [Ring.ForgetFabric] removes it when its fabric is removed.
	DetailFabricIndex = "fabric_index"
)

// Event is one recorded moment.
type Event struct {
	At       time.Time
	Kind     Kind
	Severity Severity
	// Message is one sentence an operator can act on. It is not a log
	// line: it says what happened, not which function noticed.
	Message string
	// Detail carries the identifiers that make the message specific —
	// fabric index, peer node id, the refusal reason.
	Detail map[string]string
}

// Ring is a fixed-capacity trace. The oldest entry is dropped to make
// room, so a burst of noise cannot push out the entries that follow it.
//
// The zero value is not usable; a nil *Ring is, and does nothing. That
// asymmetry is deliberate: the recording points sit on the Matter
// receive path, taken for every packet, and a diagnostic that can panic
// there is worse than no diagnostic.
type Ring struct {
	// mu guards clock, events, full and next.
	mu     sync.RWMutex
	events []Event
	next   int
	full   bool
	clock  clock.Clock // stamps an event recorded without At; nil is clock.System

	// obsMu guards observers and nextObserver; it is never held while an
	// observer runs.
	obsMu        sync.Mutex
	observers    map[uint64]func(context.Context, Event)
	nextObserver uint64
}

// Observe registers fn to receive every event [Ring.Record] records from
// now on, stamped and defaulted as the ring stores it. fn runs inline on
// the recording goroutine — the receive path — after the ring's lock is
// released, so it may call [Ring.Snapshot] but must not block. ctx is the
// context [Ring.Record] was given, without its cancellation. It returns
// the function that removes fn. Safe on a nil receiver, which never calls
// fn.
func (r *Ring) Observe(fn func(ctx context.Context, e Event)) (unsubscribe func()) {
	if r == nil || fn == nil {
		return func() {}
	}
	r.obsMu.Lock()
	defer r.obsMu.Unlock()
	if r.observers == nil {
		r.observers = map[uint64]func(context.Context, Event){}
	}
	id := r.nextObserver
	r.nextObserver++
	r.observers[id] = fn
	return func() {
		r.obsMu.Lock()
		delete(r.observers, id)
		r.obsMu.Unlock()
	}
}

// SetClock sets the clock that stamps an event recorded without At; nil
// is [clock.System]. Safe on a nil receiver.
func (r *Ring) SetClock(c clock.Clock) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.clock = c
}

// NewRing returns a ring holding at most capacity events.
//
// A capacity below one is raised to a small usable default rather than
// producing a ring that silently discards everything: the value reaches
// here from configuration, and an unset field must not switch the
// diagnostic off without saying so.
func NewRing(capacity int) *Ring {
	if capacity < 1 {
		capacity = defaultCapacity
	}
	return &Ring{events: make([]Event, capacity)}
}

// defaultCapacity is what an unset or nonsensical capacity becomes —
// enough to cover a pairing attempt and the minute around it. It is the
// same number as diag.DefaultDiagnosticsCapacity (package diag imports this
// one, so it cannot be named here); diag's tests hold the two equal.
const defaultCapacity = 256

// Record appends an event, dropping the oldest when full. ctx is the
// context of the work that observed the event; the observers get it
// without its cancellation ([Ring.Observe]).
//
// Safe on a nil receiver and safe to call concurrently, because both are
// properties the call sites need: they are optional wiring on a
// concurrent receive path.
//
//nolint:contextcheck // a nil ctx from an optional call site stands in as context.Background: the observers get no values then
func (r *Ring) Record(ctx context.Context, e Event) {
	if r == nil {
		return
	}
	if e.At.IsZero() {
		r.mu.RLock()
		c := r.clock
		r.mu.RUnlock()
		e.At = clock.Or(c).Now()
	}
	if e.Severity == "" {
		e.Severity = SeverityInfo
	}
	// The ring keeps its own Detail: the caller may reuse or change its
	// map after the call.
	e = cloneEvent(e)
	r.mu.Lock()
	r.events[r.next] = e
	r.next = (r.next + 1) % len(r.events)
	if r.next == 0 {
		r.full = true
	}
	r.mu.Unlock()
	// The observers run outside both locks, in registration order: one
	// that records or reads the ring does not deadlock it.
	r.obsMu.Lock()
	if len(r.observers) == 0 {
		r.obsMu.Unlock()
		return
	}
	ids := slices.Sorted(maps.Keys(r.observers))
	fns := make([]func(context.Context, Event), 0, len(ids))
	for _, id := range ids {
		fns = append(fns, r.observers[id])
	}
	r.obsMu.Unlock()
	if ctx == nil {
		ctx = context.Background()
	}
	ctx = context.WithoutCancel(ctx)
	for _, fn := range fns {
		fn(ctx, cloneEvent(e))
	}
}

// ForgetFabric removes fabricIndex from the events the ring holds: an
// event whose [DetailFabricIndex] names it loses that key and keeps the
// rest. A host calls it when the fabric is removed. The index is
// allocated again later to another fabric, and a reader that serves an
// event's own-fabric details ([DetailPeer], [DetailSessionID]) to the
// fabric the index names — the node's DiagnosticLogs provider does —
// would otherwise hand the removed fabric's peer and session to the
// index's next holder (review II, R3-sec-3403, decision 578).
//
// The key is removed rather than the event: an event without
// [DetailFabricIndex] is one no fabric reads as its own, so nothing the
// removed fabric alone could read stays readable to a fabric, and the
// host's trace keeps the moment it explains. An event recorded after the
// call is not touched. Index 0 names no fabric and changes nothing.
//
// Safe on a nil receiver and concurrently with [Ring.Record] and
// [Ring.Snapshot]; an observer already handed an event keeps its copy.
func (r *Ring) ForgetFabric(fabricIndex datatype.FabricIndex) {
	if r == nil || fabricIndex == 0 {
		return
	}
	idx := strconv.Itoa(int(fabricIndex))
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := range r.events {
		if r.events[i].Detail[DetailFabricIndex] != idx {
			continue
		}
		// Copy on write, never delete in place: Record hands its
		// observers a clone of the entry outside r.mu, and that clone
		// reads the very map stored here, so a write to it would race
		// the clone (a runtime fatal). The entry gets a new map instead.
		d := maps.Clone(r.events[i].Detail)
		delete(d, DetailFabricIndex)
		r.events[i].Detail = d
	}
}

// cloneEvent copies e's Detail, so the recording caller's map and an
// observer that keeps or changes its copy do not change the ring's entry.
func cloneEvent(e Event) Event {
	e.Detail = maps.Clone(e.Detail)
	return e
}

// Snapshot returns the recorded events, newest first.
//
// The result is a copy, each event's Detail included: the caller
// serialises or changes it while the receive path keeps recording, and
// the ring's entries stay as they were recorded.
func (r *Ring) Snapshot() []Event {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()

	count := r.next
	if r.full {
		count = len(r.events)
	}
	out := make([]Event, 0, count)
	for i := range count {
		idx := (r.next - 1 - i + len(r.events)*2) % len(r.events)
		out = append(out, cloneEvent(r.events[idx]))
	}
	return out
}
