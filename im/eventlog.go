// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package im

import (
	"slices"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/schema"
)

// EventRecord is one persisted event entry.
// Mirrors matter.js packages/protocol/src/events/Occurrence.ts at 2fc8945be
// (Occurrence, NumberedOccurrence).
//
// EpochMS is milliseconds since the Unix epoch (Matter §7.14.1.2
// EpochTimestamp is POSIX milliseconds — matter.js TlvPosixMs); Priority
// mirrors the [EventPriority] constants.
type EventRecord struct {
	// Number is the bridge-wide monotonic event counter stamped onto
	// every emitted event. Matter §7.14.1.1 requires the number to be
	// globally monotonic across the node; a single bridge-wide counter
	// satisfies that constraint and is simpler than per-cluster counters.
	Number datatype.EventNumber
	// Priority is the Matter §7.14.1.3 priority class.
	Priority EventPriority
	// Endpoint is the Matter endpoint ID that emitted the event.
	Endpoint datatype.EndpointNumber
	// Cluster is the Matter cluster ID.
	Cluster datatype.ClusterID
	// EventID is the event ID within the cluster.
	EventID datatype.EventID
	// EpochMS is milliseconds since the Unix epoch (Matter §7.14.1.2
	// EpochTimestamp, POSIX milliseconds).
	EpochMS uint64
	// Payload is the cluster-specific event struct (e.g. StartUpEvent,
	// ReachableChangedEvent). Encoding is handled by the cluster-specific
	// value writer in [bridge/reply.go]. `any` is justified: event
	// payloads vary per (cluster, event) pair and cannot be expressed in
	// a single Go type without fragmenting the interface.
	Payload any
	// Fabric is the fabric the event states, while HasFabric; 0 is a statement
	// too, of no fabric. The node sets both where the event is emitted
	// ([contract.FabricEvent]). A record of a fabric-sensitive event without
	// a fabric, or of fabric 0, is disclosed to nobody ([AuthorizeEventReports]).
	Fabric    datatype.FabricIndex
	HasFabric bool
	// Access is what the event's server states of its access beyond the
	// model ([contract.ClusterDescription].EventAccess), as it did when the
	// event was emitted: a record keeps it when the server is gone.
	Access contract.EventAccess
}

// Report is the record as an event report. Every report of a record is made
// here, so none loses the record's fabric.
func (r EventRecord) Report() EventReport {
	return EventReport{
		Path: ConcreteEventPath{
			HasEndpoint: true, HasCluster: true, HasEvent: true,
			Endpoint: r.Endpoint, Cluster: r.Cluster, Event: r.EventID,
		},
		Number:    r.Number,
		Priority:  r.Priority,
		Timestamp: r.EpochMS,
		Data:      AttributeValue{Value: r.Payload},
		Fabric:    r.Fabric,
		HasFabric: r.HasFabric,
		Access:    r.Access,
	}
}

// ownedBy reports whether an event of the fabric f (while has) is the one of
// the accessing fabric. 0 is the accessing fabric of a PASE session before
// AddNOC and no event's fabric (BD-Matter-Event-FabricZeroOwnsNothing).
func ownedBy(f datatype.FabricIndex, has bool, accessing datatype.FabricIndex) bool {
	return has && f != datatype.NoFabric && f == accessing
}

// bufferConfig sizes the event buffer as matter.js's BufferConfig does
// (packages/protocol/src/events/OccurrenceManager.ts): one
// buffer across all priorities, harvested down to MinEventAllowance when it
// grows past MaxEventAllowance, with a floor under the non-critical classes
// so a burst of Debug traffic cannot starve Info entirely.
//
// The floors deliberately cover only Info and Debug. Critical has none
// because it needs none: the harvest drops Critical last, so it keeps
// whatever the other two classes leave — as Matter §7.14.2 ranks
// the classes when the buffer is full.
type bufferConfig struct {
	// MinEventAllowance is the size the buffer is harvested down to.
	MinEventAllowance int
	// MaxEventAllowance is the size at which harvesting starts.
	MaxEventAllowance int
	// MinInfoAllowance is the number of most-recent Info records the
	// harvest will not touch while any droppable record of a lower class
	// remains.
	MinInfoAllowance int
	// MinDebugAllowance is the same floor for Debug records.
	MinDebugAllowance int
}

// Default buffer sizing. The shape is matter.js's; the numbers are scaled
// down from its 10 000 / 11 000 / 2 000 / 2 000, which target a generic node
// rather than a daemon that also holds a full CCU device model. The
// divergence is recorded in notes/parity/by_design.md.
//
// The predecessor of this buffer was three fixed FIFOs (critical 64, info 32,
// debug 16). A per-class cap drops a Critical record while the Info class
// sits empty: one CCU interface flap flips every bridged device's Reachable
// at once, and 64 of those were enough to evict the StartUp and BootReason
// events a controller reads at Subscribe-Initial.
const (
	defaultMinEventAllowance = 2000
	defaultMaxEventAllowance = 2200
	defaultMinInfoAllowance  = 400
	defaultMinDebugAllowance = 200
)

// defaultBufferConfig returns the sizing [NewEventLog] uses.
func defaultBufferConfig() bufferConfig {
	return bufferConfig{
		MinEventAllowance: defaultMinEventAllowance,
		MaxEventAllowance: defaultMaxEventAllowance,
		MinInfoAllowance:  defaultMinInfoAllowance,
		MinDebugAllowance: defaultMinDebugAllowance,
	}
}

// normalized returns cfg with any unset or contradictory field replaced by a
// usable value, so a caller cannot construct a buffer that harvests to a size
// above the one that triggers harvesting (which would loop) or to zero.
func (c bufferConfig) normalized() bufferConfig {
	if c.MinEventAllowance <= 0 {
		c.MinEventAllowance = defaultMinEventAllowance
	}
	if c.MaxEventAllowance <= c.MinEventAllowance {
		c.MaxEventAllowance = c.MinEventAllowance + max(1, c.MinEventAllowance/10)
	}
	if c.MinInfoAllowance < 0 {
		c.MinInfoAllowance = 0
	}
	if c.MinDebugAllowance < 0 {
		c.MinDebugAllowance = 0
	}
	return c
}

// EventLog buffers emitted events for retrospective Read-Event queries.
// Bounded: one buffer holds the events of every priority; once it is
// full the harvest drops the least valuable records first, the oldest of
// a class before its newer ones ([EventLog.harvestLocked]). Thread-safe.
//
// Matter §7.14.2 has a node buffer its events by priority; this
// implementation is an in-memory buffer (survives the session, not
// reboots). The records are not persisted. What is, once the host wires
// [EventLog.SetCeilingPersistence] and seeds the log from the stored
// value ([EventLog.SeedNumber]), is the event number's ceiling, so the
// numbering continues after a reboot instead of restarting.
//
// Mirrors matter.js packages/protocol/src/events/OccurrenceManager.ts at
// 2fc8945be (OccurrenceManager, over BaseEventStore.ts for the
// numbering).
type EventLog struct {
	// version is the node's Matter version, whose model says which events
	// are fabric-sensitive.
	version *schema.VersionProfile

	// ceilingMu serialises the persistence of a new counter ceiling
	// (persistFn): Append and DropBuffered take it before mu when the
	// ceiling has to move, hold it across persistFn — the host's store —
	// and hand out no number the stored ceiling does not cover. Nothing
	// else takes it.
	ceilingMu sync.Mutex
	// mu guards the fields below; it is not held while persistFn runs
	// (ADR 0026 P6), so a query never waits for the store.
	mu   sync.RWMutex
	next datatype.EventNumber // next event number; incremented before use so first event is 1
	// occurrences holds every buffered record across all priorities, in
	// append order and therefore ascending by Number. One list rather than
	// one per class is what lets the harvest spend a full-buffer budget on
	// the least valuable records wherever they sit. Mirrors matter.js
	// OccurrenceManager.ts #occurrences.
	occurrences []EventRecord
	buf         bufferConfig
	// gone marks the fabric indexes dropped and not admitted since
	// ([EventLog.DropFabric], [EventLog.AdmitFabric]). It is as volatile as
	// the records.
	gone [256]bool

	// persistCeiling / persistEpoch / persistFn implement the
	// crash-safe monotonic EventNumber (Matter §7.14.1.1: event
	// numbers shall be monotonic and shall not reset on reboot —
	// controllers use EventMin filters keyed on the last number they
	// saw, so a reset makes them silently drop every fresh event).
	// Whenever the counter reaches persistCeiling, a new ceiling
	// (next + persistEpoch) is persisted BEFORE the number is handed
	// out; after a crash the log reseeds from the ceiling, skipping at
	// most one epoch of numbers but never reusing one. Mirrors chip's
	// EventManagement counter-epoch pattern
	// (CHIP_DEVICE_CONFIG_EVENT_ID_COUNTER_EPOCH) and the durable
	// numbering matter.js delegates to its EventStore
	// (OccurrenceManager.ts).
	// A ceiling the store refuses does not move persistCeiling: the
	// number is handed out (an Append cannot fail) and the next Append
	// tries the write again, as an owner does with [EventLog.PersistCeiling],
	// so the stored ceiling covers the numbers
	// once the store takes a write again.
	persistCeiling datatype.EventNumber
	persistEpoch   datatype.EventNumber
	persistFn      func(ceiling datatype.EventNumber) error

	// clock stamps a record that carries no timestamp; nil is
	// [clock.System]. See [EventLog.SetClock].
	clock clock.Clock
	// utcClock, when set, is the node's UTC, which stamps a record while
	// it is not null ([EventLog.SetUTCClock]).
	utcClock func() (time.Time, bool)
}

// NewEventLog constructs the EventLog of a node at version, whose model says
// which events are fabric-sensitive, with [defaultBufferConfig].
func NewEventLog(version *schema.VersionProfile) *EventLog {
	return newEventLogWithBuffer(version, defaultBufferConfig())
}

// newEventLogWithBuffer constructs an EventLog with custom buffer sizing.
// Unset or contradictory fields fall back to the defaults; see
// [bufferConfig.normalized].
func newEventLogWithBuffer(version *schema.VersionProfile, cfg bufferConfig) *EventLog {
	return &EventLog{version: version, buf: cfg.normalized()}
}

// AppendRecord records an event with a freshly-allocated monotonic Number
// and, when rec carried none, the current wall-clock epoch timestamp, and
// returns the record as the log stamped it. The record joins the one
// buffer; a full buffer is harvested ([EventLog.harvestLocked]).
//
// A fabric-sensitive record of a fabric the log dropped and nobody admitted
// since ([EventLog.DropFabric], [EventLog.AdmitFabric]) is refused: ok is
// false, nothing is recorded and no number is used. An emitter may still be
// on its way with an event of a fabric that is gone, and the fabric index is
// handed out again.
func (l *EventLog) AppendRecord(rec EventRecord) (stamped EventRecord, ok bool) {
	l.mu.Lock()
	if l.refusesLocked(rec) { // before a ceiling is raised for it
		l.mu.Unlock()
		return rec, false
	}
	// Persist a fresh ceiling BEFORE handing the number out so a crash
	// can never reuse it (see the persistCeiling field doc). The write
	// happens at most once per epoch, not per event, and with mu released
	// (PersistCeiling); an Append meanwhile waits for it there.
	for l.persistFn != nil && l.next+1 >= l.persistCeiling {
		l.mu.Unlock()
		err := l.PersistCeiling()
		l.mu.Lock()
		if err != nil {
			break
		}
	}
	defer l.mu.Unlock()
	if l.refusesLocked(rec) { // the fabric went while the ceiling was raised
		return rec, false
	}
	l.next++
	rec.Number = l.next
	if rec.EpochMS == 0 {
		now := clock.Or(l.clock).Now()
		if l.utcClock != nil {
			if utc, ok := l.utcClock(); ok {
				now = utc
			}
		}
		rec.EpochMS = uint64(now.UnixMilli()) //nolint:gosec // the clock's time is non-negative; see #20
	}
	l.occurrences = append(l.occurrences, rec)
	l.harvestLocked()
	return rec, true
}

// refusesLocked reports whether rec is a fabric-sensitive record of a fabric
// that is gone. The caller holds mu.
func (l *EventLog) refusesLocked(rec EventRecord) bool {
	return rec.HasFabric && l.gone[rec.Fabric] && eventScope(l.version, rec.Cluster, rec.EventID, rec.Access).Sensitive
}

// AdmitFabric takes records of fabricIndex again after [EventLog.DropFabric]:
// a new fabric has the index. An index nobody dropped is admitted already.
// Whatever installs a fabric at an index has to admit it, before the fabric's
// first event: AddNOC's way does (bridge, rootAdminEntryLink; node,
// observedFabricInstalled), and any further one must.
func (l *EventLog) AdmitFabric(fabricIndex datatype.FabricIndex) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.gone[fabricIndex] = false
}

// DropBuffered discards every buffered record and keeps the numbering, so
// the next Append continues where the log left off. This log is volatile —
// it does not survive a restart — and the bridge calls this when it goes
// offline, so an in-process Stop/Start loses its events exactly as a
// process restart does. Mirrors matter.js
// packages/node/src/behavior/system/events/EventsBehavior.ts, which clears
// a volatile event store when the node goes offline (#4594).
//
// With a counter persistence wired, the current numbering is persisted as
// the ceiling first, so a restart continues right after the last number
// handed out rather than past the rest of the reserved epoch. Mirrors
// matter.js packages/protocol/src/events/BaseEventStore.ts:62-67, :141-147
// (clear with keepNumbering: reserveCurrentNumbering before the events go).
func (l *EventLog) DropBuffered() {
	l.ceilingMu.Lock()
	defer l.ceilingMu.Unlock()
	l.mu.Lock()
	fn, ceiling := l.persistFn, l.next
	if fn != nil {
		l.persistCeiling = ceiling
	}
	l.occurrences = nil
	l.mu.Unlock()
	if fn != nil {
		// A refused write leaves the higher ceiling stored before, which
		// still covers every number handed out; the lowered one in memory
		// makes the next Append write a ceiling again.
		_ = fn(ceiling)
	}
}

// PersistCeiling persists the ceiling the next number needs, unless the stored one
// covers it. An Append does so itself; it is for an owner whose store refused one:
// until a ceiling is stored, a process that ends gives the numbers handed out since
// again, whether or not another event comes. The error is the persist function's, and
// the ceiling stays where it was.
func (l *EventLog) PersistCeiling() error {
	// Under ceilingMu, with mu released across persist. The ceiling in memory moves
	// once the store holds it.
	l.ceilingMu.Lock()
	defer l.ceilingMu.Unlock()
	l.mu.Lock()
	fn := l.persistFn
	if fn == nil || l.next+1 < l.persistCeiling {
		l.mu.Unlock()
		return nil
	}
	ceiling := l.next + 1 + l.persistEpoch
	l.mu.Unlock()
	if err := fn(ceiling); err != nil {
		return err
	}
	l.mu.Lock()
	if ceiling > l.persistCeiling {
		l.persistCeiling = ceiling
	}
	l.mu.Unlock()
	return nil
}

// DropFabric removes the records of fabric-sensitive events that belong to
// fabricIndex — a fabric the node no longer has — and returns how many
// went. From then on the log takes no such record of the index until
// [EventLog.AdmitFabric] (BD-Matter-Event-GoneFabric). A record of another event keeps its place, whatever its payload
// says (BasicInformation's Leave carries the index of the fabric it left).
// Mirrors matter.js
// packages/node/src/behavior/cluster/FabricScopedDataHandler.ts:111-159 at
// 2fc8945be (limitNodeDataToAllowedFabrics: the occurrences of events whose
// access is fabric-scoped or fabric-sensitive, bound to a fabric that is
// not allowed, are removed), run when a fabric is deleted
// (ServerEnvironment.ts:187-195).
func (l *EventLog) DropFabric(fabricIndex datatype.FabricIndex) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.gone[fabricIndex] = true
	kept := l.occurrences[:0]
	dropped := 0
	for _, rec := range l.occurrences {
		if eventScope(l.version, rec.Cluster, rec.EventID, rec.Access).Sensitive && ownedBy(rec.Fabric, rec.HasFabric, fabricIndex) {
			dropped++
			continue
		}
		kept = append(kept, rec)
	}
	clear(l.occurrences[len(kept):])
	l.occurrences = kept
	return dropped
}

// harvestLocked drops the least valuable records once the buffer has grown
// past MaxEventAllowance, bringing it back to MinEventAllowance. A no-op
// below that threshold, so the cost is paid once per MaxEventAllowance -
// MinEventAllowance appends rather than on every one.
//
// Follows matter.js
// packages/protocol/src/events/OccurrenceManager.ts:347-426 at 2fc8945be,
// #dropOldOccurrences, statement by statement.
// Two rules carry the behaviour:
//
//   - Classes are harvested in the order Debug, Info, Critical, so a
//     Critical record is dropped only once nothing else can be. This is what
//     keeps the boot-once StartUp / BootReason events readable while
//     ordinary traffic churns through the buffer.
//   - Within Debug and Info the most recent MinInfoAllowance /
//     MinDebugAllowance records are off limits while any older droppable
//     record remains, so a Debug flood cannot take the whole Info class with
//     it. Critical has no such floor and needs none — it is harvested last.
//
// Within one class the oldest record goes first.
func (l *EventLog) harvestLocked() {
	if len(l.occurrences) <= l.buf.MaxEventAllowance {
		return
	}
	toDrop := len(l.occurrences) - l.buf.MinEventAllowance
	if toDrop <= 0 {
		return
	}

	// Walk backwards to find, per protected class, the index at which its
	// floor begins: everything from there on is the most-recent run the
	// harvest must leave alone.
	floors := map[EventPriority]int{
		EventPriorityInfo:  l.buf.MinInfoAllowance,
		EventPriorityDebug: l.buf.MinDebugAllowance,
	}
	protectedFrom := map[EventPriority]int{
		EventPriorityInfo:  len(l.occurrences),
		EventPriorityDebug: len(l.occurrences),
	}
	counted := map[EventPriority]int{}
	for i, v := range slices.Backward(l.occurrences) {
		p := v.Priority
		floor, guarded := floors[p]
		if !guarded || counted[p] >= floor {
			continue
		}
		counted[p]++
		protectedFrom[p] = i
	}

	drop := make([]bool, len(l.occurrences))
	dropped := 0
	for _, p := range []EventPriority{EventPriorityDebug, EventPriorityInfo, EventPriorityCritical} {
		limit, guarded := protectedFrom[p]
		if !guarded {
			// Critical: the whole buffer is in reach, floors do not apply.
			limit = len(l.occurrences)
		}
		for i := 0; i < limit && dropped < toDrop; i++ {
			if l.occurrences[i].Priority == p && !drop[i] {
				drop[i] = true
				dropped++
			}
		}
		if dropped >= toDrop {
			break
		}
	}

	kept := l.occurrences[:0]
	for i, rec := range l.occurrences {
		if !drop[i] {
			kept = append(kept, rec)
		}
	}
	l.occurrences = kept
}

// SeedNumber raises the event-number counter to at least base. Called
// at boot with the persisted ceiling so numbering resumes past every
// number that may have been handed out before the previous shutdown
// (Matter §7.14.1.1 monotonicity). A base at or below the current
// counter is ignored — the counter never moves backwards.
func (l *EventLog) SeedNumber(base datatype.EventNumber) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if base > l.next {
		l.next = base
	}
}

// SetClock sets the clock that stamps a record appended without a
// timestamp; nil is [clock.System].
func (l *EventLog) SetClock(c clock.Clock) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.clock = c
}

// SetUTCClock stamps a record appended without a timestamp with the
// node's UTC: utc returns its UTC time, false while it is null, when the
// record takes the clock's time ([EventLog.SetClock]) — the record has no
// system-time form. It takes the UTC as a time, not the participants'
// clock.MatterTime: the stamp is POSIX milliseconds, which Matter epoch
// seconds cannot carry. connectedhomeip stamps an event's EpochTimestamp from
// the one system clock SetUTCTime sets (src/app/EventManagement.cpp:433-439
// at 043d5633, GetClock_RealTimeMS), so after SetUTCTime the stamps
// follow the node's UTCTime (issue 445). nil detaches it.
func (l *EventLog) SetUTCClock(utc func() (time.Time, bool)) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.utcClock = utc
}

// SetCeilingPersistence wires the durable half of the EventNumber
// counter: persist is invoked (with the log's lock released, at most once
// per epoch; an Append that needs the new ceiling waits for it) with the
// new ceiling whenever the counter reaches the current one. epoch 0
// selects the default 0x10000, chip's
// CHIP_DEVICE_CONFIG_EVENT_ID_COUNTER_EPOCH. Pass nil to detach.
//
// An error from persist means the store does not hold the ceiling: the
// ceiling in memory stays where it was and the next Append writes it
// again. The Append that met the error still hands out its number.
func (l *EventLog) SetCeilingPersistence(persist func(ceiling datatype.EventNumber) error, epoch datatype.EventNumber) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if epoch == 0 {
		epoch = 0x10000
	}
	l.persistFn = persist
	l.persistEpoch = epoch
	// Force a persist on the next Append so the ceiling reflects the
	// freshly-seeded counter even when no prior ceiling existed.
	l.persistCeiling = l.next
}

// Query returns all EventRecords whose Number >= minNumber and that
// match the supplied (endpoint, cluster, eventID) filter.
//
// The lower bound is INCLUSIVE: minNumber is the EventFilterIB.EventMin
// the controller sent, and Matter §10.6.6 treats EventMin as the minimum
// EventNumber of interest — the record whose Number == EventMin is
// returned, not skipped.
// Mirrors matter.js packages/protocol/src/events/OccurrenceManager.ts
// #findMinEventNumberIndex and chip src/app/EventManagement.cpp
// IncludeEventInReport (drops only mCurrentEventNumber <
// mStartingEventNumber).
//
// Wildcard semantics follow connectedhomeip's invalid ids
// (src/lib/core/DataModelTypes.h:73, :84, :87 at 043d5633):
//   - endpoint == 0xFFFF → match any endpoint
//   - cluster  == 0xFFFFFFFF → match any cluster
//   - eventID  == 0xFFFFFFFF → match any event
//
// The sentinels cannot name a concrete endpoint 0xFFFF or a concrete
// cluster or event 0xFFFFFFFF; an EventPathIB, whose wildcards are its
// absent fields, is answered by buildEventReports, which takes them
// from the path's Has* flags.
//
// Results are returned in ascending Number order. Callers typically
// pass minNumber=0 to retrieve all buffered events.
//
// Query is host-local and checks no access: it answers every record the
// log holds, whatever its read privilege or fabric. A peer receives
// events only through [NewEventReports] (a Read, a priming report) and
// through the subscription's report senders, which judge each record
// with [AuthorizeEventReports]; a host that hands Query's records to a
// peer itself bypasses that verdict.
func (l *EventLog) Query(endpoint datatype.EndpointNumber, cluster datatype.ClusterID, eventID datatype.EventID, minNumber datatype.EventNumber) []EventRecord {
	l.mu.RLock()
	defer l.mu.RUnlock()

	// One buffer in append order, so the result is already ascending by
	// Number — the order the wire requires.
	var out []EventRecord
	for _, rec := range l.occurrences {
		if matchRecord(rec, endpoint, cluster, eventID, minNumber) {
			out = append(out, rec)
		}
	}
	return out
}

// selected returns the buffered events with Number >= minNumber that at
// least one of paths selects, each once, in ascending Number order. A path's
// wildcards are its absent fields: a concrete id equal to one of
// [EventLog.Query]'s sentinels selects that id alone. The buffer is walked
// once and each record looked up in the paths' set, so neither a repeated
// nor an overlapping path adds a walk or a copy.
func (l *EventLog) selected(paths []ConcreteEventPath, minNumber datatype.EventNumber) []EventRecord {
	set := newEventPathSet(paths)
	l.mu.RLock()
	defer l.mu.RUnlock()
	var out []EventRecord
	for _, rec := range l.occurrences {
		if rec.Number >= minNumber && set.selects(rec) {
			out = append(out, rec)
		}
	}
	return out
}

// eventPathSet is the distinct paths of a request by what they select, and
// the shapes among them: which of endpoint, cluster and event a path names.
type eventPathSet struct {
	paths  map[ConcreteEventPath]struct{}
	shapes []ConcreteEventPath // the Has* flags alone, eight at most
}

func newEventPathSet(paths []ConcreteEventPath) eventPathSet {
	s := eventPathSet{paths: make(map[ConcreteEventPath]struct{}, min(len(paths), 64))}
	for _, p := range paths {
		shape := ConcreteEventPath{HasEndpoint: p.HasEndpoint, HasCluster: p.HasCluster, HasEvent: p.HasEvent}
		if !slices.Contains(s.shapes, shape) {
			s.shapes = append(s.shapes, shape)
		}
		s.paths[shape.at(p.Endpoint, p.Cluster, p.Event)] = struct{}{}
	}
	return s
}

// at is p, a shape, with the ids it names filled in.
func (p ConcreteEventPath) at(endpoint datatype.EndpointNumber, cluster datatype.ClusterID, event datatype.EventID) ConcreteEventPath {
	if p.HasEndpoint {
		p.Endpoint = endpoint
	}
	if p.HasCluster {
		p.Cluster = cluster
	}
	if p.HasEvent {
		p.Event = event
	}
	return p
}

// selects reports whether a path of s selects rec.
func (s eventPathSet) selects(rec EventRecord) bool {
	for _, shape := range s.shapes {
		if _, ok := s.paths[shape.at(rec.Endpoint, rec.Cluster, rec.EventID)]; ok {
			return true
		}
	}
	return false
}

// matchRecord returns true when rec matches the wildcard-aware filter
// and has a Number >= minNumber (EventMin is an inclusive lower bound —
// see [EventLog.Query]).
func matchRecord(rec EventRecord, endpoint datatype.EndpointNumber, cluster datatype.ClusterID, eventID datatype.EventID, minNumber datatype.EventNumber) bool {
	if rec.Number < minNumber {
		return false
	}
	if endpoint != 0xFFFF && rec.Endpoint != endpoint {
		return false
	}
	if cluster != 0xFFFFFFFF && rec.Cluster != cluster {
		return false
	}
	if eventID != 0xFFFFFFFF && rec.EventID != eventID {
		return false
	}
	return true
}
