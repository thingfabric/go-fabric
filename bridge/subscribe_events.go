// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"
	"log/slog"
	"reflect"
	"slices"
	"sync"

	"thingfabric.dev/go-fabric/cluster/measurement"
	"thingfabric.dev/go-fabric/cluster/spec"
	eemdef "thingfabric.dev/go-fabric/cluster/spec/electricalenergymeasurement"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	endpointpkg "thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/internal/readpass"
)

// eventReadAuthorizer builds the ACL + fabric-sensitive gate for event reads
// and subscriptions from the requesting session's identity, using dispatcher's
// optional [im.ACLChecker]. A PASE session (fabricIndex==0 before AddNOC,
// pase==true after it adopted the session onto the new fabric) passes the
// ACL gate inside [im.AuthorizeEventReports]; any other session is judged
// by the dispatcher's access check, the zero subject reading no event; its
// fabric-sensitive drop applies to every
// session — a fabric-sensitive record reaches only the fabric that owns it,
// none for a PASE session before AddNOC. Shared by
// the plain event read (receive_dispatch), the Subscribe-Initial priming report
// (subscribe_dispatch), and the ongoing event fan-out (authorizedEventReports)
// so all three enforce identical event authorization.
func (b *Bridge) eventReadAuthorizer(dispatcher im.Dispatcher, subject contract.Subject) im.EventReadAuthorizer {
	paths, _ := dispatcher.(im.EventPathChecker)
	return im.EventReadAuthorizer{
		Version: b.cfg.Version,
		Checker: dispatcher,
		Paths:   paths,
		Subject: subject,
	}
}

// authorizedEventReports filters events down to those the subscribing subject
// (captured on target) is permitted to read AND drops fabric-sensitive records
// owned by another fabric, as [im.AuthorizeEventReports] does. A PASE session
// passes the ACL gate, any other session is judged by the dispatcher's
// access check; the fabric-sensitive drop applies to every
// session. Each event is gated at its
// read privilege — View, the Matter default, for most clusters — and a
// fabric-sensitive record (AccessControl's among them, Matter §8.4.3.2 /
// §9.10.9.1) is dropped when its FabricIndex differs from the subscribing
// fabric: path-ACL alone does not stop cross-fabric disclosure of such a
// record. Closes the event half of the subscribe-path ACL bypass.
// dispatcher is the report pass's ([Bridge.requestDispatcher]), so the
// events are judged at the same cluster servers as the pass's attributes.
func (b *Bridge) authorizedEventReports(ctx context.Context, dispatcher im.Dispatcher, target subTarget, events []im.EventReport) []im.EventReport {
	auth := b.eventReadAuthorizer(dispatcher, target.subject)
	return im.AuthorizeEventReports(ctx, auth, events)
}

// reportEventsWith assembles + ships the ReportData of a report of sub
// that carries events: the events, and in the same message the attribute
// changes that are due with them, which takePaths hands over once the
// report is going out. Called through the manager's engine tick. Mirrors matter.js
// packages/node/src/node/server/ServerSubscription.ts:543-560 at 2fc8945be
// (#sendUpdate takes the attribute filter and the events' minimum number
// together) and :898-925, :964-974 (#iterateDataUpdate yields the
// attributes, then the events, into one DataReport).
func (b *Bridge) reportEventsWith(ctx context.Context, sub *subscription.Subscription, events []im.EventReport, takePaths func() []im.ConcreteAttributePath) {
	if sub == nil || len(events) == 0 {
		return
	}
	st := reportStateOf(sub)
	target, ok := b.reportTarget(sub)
	if !ok {
		return
	}
	// One report is one request: the subject check, the events' and the
	// attributes' access verdicts and their data come from one
	// materialisation per endpoint.
	dispatcher := b.requestDispatcher()
	ctx, _ = readpass.Begin(ctx, target.subject)
	if dispatcher != nil && b.endIfSubjectReadsNothing(ctx, dispatcher, target, sub) {
		return
	}
	// The attribute changes due in this report are this reporter's from
	// here on: sent below, or owed again when the send fails.
	paths := takePaths()

	// Authorize each event against the subscribing subject: a CASE
	// subject only receives events on (endpoint, cluster) it holds at
	// least View privilege for (Matter §9.10 — events carry a read
	// privilege, default View; AccessControlEntryChanged is Administer).
	// Without this an ACE-less subject would stream every fired event.
	// A PASE subscriber passes the ACL gate (the auth mode, not fabric
	// index 0, which alone is refused); a dispatcher without an
	// ACLChecker grants any other subscriber nothing. The fabric-sensitive
	// drop applies to every subscriber.
	report := im.ReportData{
		HasSubscription: true,
		SubscriptionID:  sub.ID,
		EventReports:    b.authorizedEventReports(ctx, dispatcher, target, events),
	}
	generated := b.clk().Now()
	if dispatcher != nil && len(paths) > 0 {
		report.Reports = b.subscriptionAttributeReports(ctx, dispatcher, target, sub, paths)
	}
	// A pass whose data is all filtered for this subscriber — the access
	// check, a fabric-sensitive event of another fabric — sends the
	// ReportData empty and counts as the subscription's report, as the
	// attribute path does: one rule, both references'. matter.js sends the
	// DataReport empty here
	// (packages/node/src/node/server/ServerSubscription.ts:959-974 at
	// 2fc8945be, `suppressEmptyReport: onlyWithData`, false for the pass a
	// change or the send interval starts, :197-199; the messenger omits it
	// only with that flag set, InteractionMessenger.ts:808-810), and so
	// does connectedhomeip for a dirtied subscription whose pass encodes
	// nothing, restarting both the min and the max interval
	// (src/app/reporting/Engine.cpp:818-853, src/app/ReadHandler.cpp:352-362,
	// src/app/reporting/ReportScheduler.h:141-147 at 043d5633).

	// The engine's stop ends the wait for a chunk's answer, and so does the
	// subscription's close.
	abort, endAbort := st.abort(ctx)
	defer endAbort()
	send := reportSend{subTarget: target, abort: abort}

	// Same bridge-initiated exchange as the attribute path: the
	// commissioner closed its Subscribe exchange when the
	// SubscribeResponse landed, and a report sent there with
	// Initiator=false is an unsolicited message on an unknown exchange —
	// matter.js answers it with a standalone ack and drops it
	// (ExchangeManager.ts:490-500 at 2fc8945be), which the MRP layer here
	// would then mistake for delivery. Ongoing server reports are always
	// fresh server-initiated exchanges (ServerSubscription.ts:938).
	freshExch, sent := b.deliverOngoingReport(ctx, sub, send, report, &owedReport{paths: paths, generated: generated, eventsFrom: events[0].Number, hasEvents: true}, "event_report")
	if !sent {
		return
	}
	b.logger.DebugContext(ctx, "matter.tx.subscribe.event_report",
		slog.Int("subscription_id", int(sub.ID)),
		slog.Int("events", len(events)),
		slog.Int("reports", len(report.Reports)),
		slog.Int("exchange_id", int(freshExch)))
}

// EmitEvent is the bridge-side [contract.EventEmitter]
// implementation. Cluster servers (or model-side cluster servers
// that implement [contract.EventReceiver]) call this when
// the underlying DP fires an event that should surface to
// subscribers. Non-blocking — the manager records what each subscription
// owes; the engine sends it with the subscription's next report. The
// priority does not decide when: an event that an urgent path (isUrgent)
// of the subscriber covers asks for a report, which honours the
// subscription's MinIntervalFloor; any other event leaves with the next
// report — an attribute change's, an urgent event's or the keep-alive's
// ([subscription.Manager.OnEventFired]).
//
// In addition to the live subscription fan-out, EmitEvent appends
// the event to the bridge's persistent [im.EventLog] so controllers
// that send a ReadRequest with EventRequests (e.g. chip-tool's
// `read-event-by-id`) can retrieve historical events: the node buffers them
// whether or not a subscription is live (Matter §7.14.2).
//
// `endpoint` is the Matter endpoint ID hosting the cluster
// (assigned by the topology assembler). `cluster` is the cluster
// ID (e.g. 0x003B Switch). `event` is the event ID per the cluster
// spec (e.g. 0x00 InitialPress).
//
// The payload is encoded once, in isolation, before the event is
// recorded: a payload of a type the writer cannot encode
// (im.ErrUnencodableValue), or whose encoder panics, leaves a container
// open, writes other than one element or tags a container's members
// against the container's rule is not recorded at all — no event number
// is consumed, no subscriber is told — and is logged at ERROR. As chip,
// which encodes the payload when the event is logged and vends the number
// only on success (src/app/EventManagement.cpp:468-469, :473-478, :479-483
// at 043d5633); matter.js encodes at report time instead (#625,
// notes/parity/by_design.md).
//
// Nor is an event recorded that the bridge's Matter version does not have and
// another one has ([schema.VersionProfile.Foreign]), whichever server emits
// it, nor a payload that carries a field the bridge's Matter version
// does not state ([specserver.CheckEventFields]), whichever server emits it:
// the payload's Go type has the fields of every version and its encoder writes
// each one that is set. Both are logged at ERROR
// (BD-Matter-VersionGate-Refuses).
//
// ctx is the context of the work that emits the event
// ([contract.EventEmitter]). No value of it decides anything here, and
// the event is encoded, appended to the log and fanned out whatever
// becomes of it; the [Bridge.SetOnEvent] hook sees it without its
// cancellation and deadline (a nil ctx as the run's values). The report
// goes out under the subscription's own context.
func (b *Bridge) EmitEvent(ctx context.Context, endpoint datatype.EndpointNumber, cluster datatype.ClusterID, event datatype.EventID, data any, priority contract.EventPriority) {
	if f := b.Version().Foreign(cluster); f != nil && (f.Cluster || slices.Contains(f.Events, event)) {
		b.logger.ErrorContext(ctx, "matter.event.foreign",
			slog.Int("endpoint", int(endpoint)),
			slog.Uint64("cluster", uint64(cluster)),
			slog.Uint64("event", uint64(event)),
			slog.String("version", b.Version().Line()))
		return
	}
	if data != nil {
		if def := spec.DefinitionsOf(b.Version()).Cluster(cluster); def != nil {
			if err := specserver.CheckEventFields(def, event, data); err != nil {
				b.logger.ErrorContext(ctx, "matter.event.foreign_field",
					slog.Int("endpoint", int(endpoint)),
					slog.Uint64("cluster", uint64(cluster)),
					slog.Uint64("event", uint64(event)),
					slog.String("version", b.Version().Line()),
					slog.Any("err", err))
				return
			}
		}
		if _, err := encodeValueIsolated(im.AttributeValue{Value: data}); err != nil {
			logEncodeFailure(b.logger, "matter.event.encode_failed", err,
				slog.Int("endpoint", int(endpoint)),
				slog.Uint64("cluster", uint64(cluster)),
				slog.Uint64("event", uint64(event)))
			return
		}
	}
	// Append to the persistent log first (always, even with no active
	// subscriptions) so retrospective Read-Event requests see the event.
	// The log allocates its own monotonic number internally; we read it
	// back to use the same number in the live fan-out so the
	// EventNumber is consistent across both delivery paths.
	rec := im.EventRecord{
		Priority: im.EventPriority(priority),
		Endpoint: endpoint,
		Cluster:  cluster,
		EventID:  event,
		Payload:  data,
		Access:   b.wiring.eventAccessOf(endpoint, cluster, event),
	}
	if e, ok := data.(contract.FabricEvent); ok && !nilPointer(data) {
		rec.Fabric, rec.HasFabric = e.EventFabric(), true
	}
	// Append and fan-out as one step: subscriptions see numbers in
	// ascending order, so a report never skips an event that lost the
	// race to a later one. The manager is read before emitMu is taken,
	// so emitMu is never held while waiting for b.mu.
	m := b.subscriptionManagerLocked()
	rec, ok := b.recordAndFanOut(m, rec)
	if !ok {
		// The fabric went while the event was on its way.
		b.logger.DebugContext(ctx, "matter.event.fabric_gone", slog.Int("fabric_index", int(rec.Fabric)),
			slog.Int("endpoint", int(endpoint)), slog.Uint64("cluster", uint64(cluster)), slog.Uint64("event", uint64(event)))
		return
	}
	if hook := b.onEvent.Load(); hook != nil {
		(*hook)(b.hookContext(ctx), rec)
	}
}

// nilPointer reports whether a payload is a typed nil pointer: it has no
// fields to read a fabric from, so the event has no owner.
func nilPointer(data any) bool {
	v := reflect.ValueOf(data)
	return v.Kind() == reflect.Pointer && v.IsNil()
}

// recordAndFanOut appends rec to the event log and tells the subscriptions
// under emitMu, and returns the record as the log stamped it (its number
// and timestamp); false, with nobody told, for one the log refused
// ([im.EventLog.AppendRecord]).
func (b *Bridge) recordAndFanOut(m *subscription.Manager, rec im.EventRecord) (stamped im.EventRecord, ok bool) {
	b.reports.withEmitLock(func() { stamped, ok = b.fanOutLocked(m, rec) })
	return stamped, ok
}

// fanOutLocked is [Bridge.recordAndFanOut] under emitMu.
func (b *Bridge) fanOutLocked(m *subscription.Manager, rec im.EventRecord) (stamped im.EventRecord, ok bool) {
	rec, ok = b.eventLog.AppendRecord(rec)
	if !ok || m == nil {
		return rec, ok
	}
	m.OnEventFired(subscription.EventFiring{
		Path: im.ConcreteEventPath{
			HasEndpoint: true, HasCluster: true, HasEvent: true,
			Endpoint: rec.Endpoint, Cluster: rec.Cluster, Event: rec.EventID,
		},
		Number:   rec.Number,
		Priority: rec.Priority,
	})
	return rec, true
}

// MatterEmitEvent is an alias of [Bridge.EmitEvent] satisfying
// [contract.EventEmitter] — the cluster-side hook signature
// the bridge passes to model-side receivers via SetMatterEventEmitter.
func (b *Bridge) MatterEmitEvent(ctx context.Context, endpoint datatype.EndpointNumber, cluster datatype.ClusterID, event datatype.EventID, data any, priority contract.EventPriority) {
	b.EmitEvent(ctx, endpoint, cluster, event, data, priority)
}

// readAuthorizedResults runs dispatcher.Read for path and returns only
// the results the requesting subject (carried in ctx,
// [contract.SubjectOf]) is authorized to read, mirroring the per-result
// ACL gate in [im.HandleReadRequest]. A PASE session — fabricIndex==0
// before AddNOC, [datatype.AuthModePASE] after it adopted the session
// onto the new fabric — returns every result; the zero subject none; any
// other session what the dispatcher's access check grants it.
//
// This closes the subscribe-path ACL bypass: unlike HandleReadRequest,
// the subscription read paths (initial + ongoing) call dispatcher.Read
// directly, so without this gate a View-only or ACE-less subject could
// subscribe to fabric-sensitive attributes (AccessControl.ACL,
// OperationalCredentials.NOCs) and have the engine tick stream them.
// matter.js gates every subscription report through the same read
// authorization (ServerSubscription re-applies the read-response
// authority check). Unauthorized attributes are dropped from the report
// — a subscription simply does not cover paths the subject cannot read.
func (b *Bridge) readAuthorizedResults(ctx context.Context, dispatcher im.Dispatcher, path im.ConcreteAttributePath) []im.ReadResult {
	// A wildcard path's WildcardPathFlags skip their paths in the
	// subscription's reports as in a read (AttributeReadResponse.ts:149-197).
	subject := contract.SubjectOf(ctx)
	results := im.ApplyWildcardPathFlags(ctx, dispatcher, subject, path, dispatcher.Read(ctx, subject, path))
	allow := readResultAuthorizer(ctx, dispatcher)
	if allow == nil {
		return results
	}
	authorized := make([]im.ReadResult, 0, len(results))
	for _, rr := range results {
		if allow(rr) {
			authorized = append(authorized, rr)
		}
	}
	return authorized
}

// readResultAuthorizer is the gate [Bridge.readAuthorizedResults] applies
// to each result, for the subject ctx carries ([contract.SubjectOf]): nil
// when every result passes (PASE), else a func reporting whether the
// subject may read the result's attribute — one that refuses every result
// for a subject that is no peer, the zero subject above all.
func readResultAuthorizer(ctx context.Context, dispatcher im.Dispatcher) func(im.ReadResult) bool {
	subject := contract.SubjectOf(ctx)
	if subject.IsPASE() {
		return nil // PASE — commissioning channel, implicit Administer
	}
	if !subject.IsPeer() || !im.HasAccessingFabric(subject.Fabric) {
		// No subject, or no accessing fabric and not PASE: no subject the ACL could grant
		// anything to (matter.js FabricAccessControl.ts:190 at 2fc8945be
		// keys the implicit grant on the PASE auth mode only —
		// isCommissioning is set only in its PASE branch, :320-323). An index the bridge
		// could not resolve (endpoint.FabricIndexUnresolvable) is no accessing fabric
		// either, as at every gate of im: the filter does not rest on the access-control
		// source knowing that index.
		return func(im.ReadResult) bool { return false }
	}
	return func(rr im.ReadResult) bool {
		priv := dispatcher.MinReadPrivilege(rr.Path.Endpoint, rr.Path.Cluster, rr.Path.Attribute)
		// A subject not permitted to read this attribute — drop.
		return dispatcher.CheckACL(ctx, subject, rr.Path.Endpoint, rr.Path.Cluster, priv).IsSuccess()
	}
}

// withReadAuthority stamps on ctx the subject's read check
// ([im.WithAuthority]) that [readResultAuthorizer] applies to the
// results, so the dispatcher authorises a location before it reads the
// server there ([im.LookupAuthority]): a subscriber without the grant
// drives no server read in its priming report or its reports, as a
// Read's subject drives none. The per-result filter stays the gate of what is reported. The
// subject is the one ctx carries ([contract.SubjectOf]). A PASE session gets no stamp —
// nothing is checked for it; a subject that is no peer and a session without an accessing
// fabric get one that refuses every location, as the filter refuses every result.
func withReadAuthority(ctx context.Context, dispatcher im.Dispatcher) context.Context {
	subject := contract.SubjectOf(ctx)
	if subject.IsPASE() {
		return ctx
	}
	refuse := func(datatype.EndpointNumber, datatype.ClusterID, datatype.Privilege) contract.Status {
		return contract.StatusUnsupportedAccess
	}
	if !subject.IsPeer() || !im.HasAccessingFabric(subject.Fabric) {
		return im.WithAuthority(ctx, refuse)
	}
	base := ctx
	return im.WithAuthority(ctx, func(endpoint datatype.EndpointNumber, clusterID datatype.ClusterID, privilege datatype.Privilege) contract.Status {
		return dispatcher.CheckACL(base, subject, endpoint, clusterID, privilege)
	})
}

// electricalEnergyEvents emits ElectricalEnergyMeasurement's
// CumulativeEnergyMeasured when the CumulativeEnergyImported of an
// endpoint's measurement-projected server changes to a value: matter.js
// emits the event with each measurement its server's setMeasurement sets
// (packages/node/src/behaviors/electrical-energy-measurement/
// ElectricalEnergyMeasurementServer.ts:44-62 at 2fc8945be), connectedhomeip
// when a snapshot changes the attribute to a value that is not null
// (src/app/clusters/electrical-energy-measurement-server/
// ElectricalEnergyMeasurementCluster.cpp:442-469 at 043d5633). The
// projected server does not outlive a request and keeps no reading, so
// the change is observed here, where the host's notification arrives.
type electricalEnergyEvents struct {
	b  *Bridge
	ep *endpointpkg.Endpoint
	// mu guards last and parked and orders the readings.
	mu     sync.Mutex
	last   *int64
	parked bool
}

// energyOf returns the endpoint's energy events, nil unless notifier is the
// endpoint's measurement-projected ElectricalEnergyMeasurement server and it lists
// CumulativeEnergyMeasured. The server is wired as a notifier of its own
// once per endpoint ([Bridge.wireMeasurementNotifier]'s callers), while its
// paths may be in the path set of the endpoint's source as well: keyed to
// the server, one change emits one event. The reading goes on from the last one
// an earlier wiring of the same instance told, so one that came while nobody
// listened is told by this wiring ([Bridge.tellMissedChanges]).
func (w *wiredEndpoint) energyOf(b *Bridge, notifier contract.ChangeNotifier) *electricalEnergyEvents {
	srv, ok := notifier.(*measurement.ElectricalEnergyServer)
	if !ok || !slices.Contains(srv.MatterDescribe().Events, eemdef.EventCumulativeEnergyMeasured) {
		return nil
	}
	e := &electricalEnergyEvents{b: b, ep: w.ep}
	if w.before != nil && w.before.energy != nil {
		e.last = w.before.energy.parkedReading()
	} else if v, ok := e.read(); ok {
		e.last = &v
	}
	w.energy = e
	return e
}

// park ends the events of a wiring that is torn down: a notification that still
// reaches it is left to the next one. nil has none.
func (e *electricalEnergyEvents) park() {
	if e == nil {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.parked = true
}

// parkedReading is the last reading told.
func (e *electricalEnergyEvents) parkedReading() *int64 {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.last
}

// read is the endpoint's current CumulativeEnergyImported in mWh; false
// while the source has no reading (the attribute is null).
//
//nolint:contextcheck // a local read with no request behind it: no accessing fabric may filter what it sees
func (e *electricalEnergyEvents) read() (int64, bool) {
	for _, srv := range endpointpkg.ClusterServers(e.ep) {
		s, ok := srv.(*measurement.ElectricalEnergyServer)
		if !ok {
			continue
		}
		v, _ := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), eemdef.AttrCumulativeEnergyImported)
		m, isStruct := v.(eemdef.EnergyMeasurementStruct)
		return m.Energy, isStruct
	}
	return 0, false
}

// check emits CumulativeEnergyMeasured when CumulativeEnergyImported
// changed: read, compare, remember and emit under e.mu. A reading that becomes null emits
// nothing and is not remembered, as connectedhomeip skips a null snapshot.
// ctx is the notification's: the event is emitted under it; the reading
// takes nothing from it.
func (e *electricalEnergyEvents) check(ctx context.Context) {
	if e == nil {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.parked {
		return
	}
	v, ok := e.read()
	if !ok {
		return
	}
	changed := e.last == nil || *e.last != v
	e.last = &v
	if changed {
		e.b.MatterEmitEvent(ctx, e.ep.ID, eemdef.ClusterID, eemdef.EventCumulativeEnergyMeasured,
			eemdef.CumulativeEnergyMeasuredEvent{EnergyImported: &eemdef.EnergyMeasurementStruct{Energy: v}}, contract.EventPriorityInfo)
	}
}
