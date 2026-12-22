// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridge

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"reflect"
	"sync"
	"sync/atomic"
	"time"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	endpointpkg "thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/internal/pairsignal"
	"thingfabric.dev/go-fabric/transport/message"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// subTarget captures the per-subscription routing metadata needed to
// ship ongoing ReportData datagrams. Populated by
// handleSubscribeRequest when Subscribe succeeds; consumed by
// [Bridge.reportSubscription] from the manager's tick.
//
// peerSourceNodeID is the value the commissioner stamped into
// SourceNodeID on the original SubscribeRequest header — the bridge
// echoes it as DestNodeID in every outbound report (Matter §4.4.1.2).
// sessionID is the secure session under which the reports travel,
// AES-CCM-sealed via [channel.Session] — a CASE or a PASE one ([subTarget.subject]
// tells them apart). Session 0 is the unsecured session, which carries no
// IM ([Bridge.sessionSubject]); review II, R2-P6-doc-0515.
type subTarget struct {
	// src is where the peer is reached; a *foreignRoute when another
	// stack of the node keeps the session (foreign_session.go).
	src                 net.Addr
	hasPeerSourceNodeID bool
	peerSourceNodeID    datatype.NodeID
	exchangeID          datatype.ExchangeID
	sessionID           datatype.SessionID
	peerInitiator       bool // true if peer opened the exchange (always true for Subscribe inbound)

	// Authorization context captured at Subscribe time, so ongoing
	// reports enforce the SAME ACL + fabric projection as the initial
	// read (Matter §8.5 / §6.6; matter.js ServerSubscription re-applies
	// the read-response authority on every update). Without these the
	// engine tick would ship attribute/event data the subject is no
	// longer (or never was) permitted to see. A subscription established
	// over a PASE session keeps the PASE auth mode, so ongoing reports keep
	// the commissioning channel's implicit Administer grant even after
	// AddNOC adopted the session onto a fabric. The zero subject is refused
	// every report.
	subject contract.Subject

	// hasAck / ackCounter piggyback an acknowledgement on the next
	// message sent for this target. Set only per chunk by the priming
	// report of a re-established subscription, which answers the peer's
	// StatusResponse to the previous chunk on the same exchange.
	hasAck     bool
	ackCounter datatype.MessageCounter

	// flush marks the report a subscription sends as its fabric leaves
	// ([Bridge.reportSubscriptionFlush]): the peer's answer to each of
	// its chunks is awaited [flushStatusResponseTimeout], not the chunk
	// StatusResponse bound, and each chunk is sent once — it asks for an
	// ack but is not handed to the outbound reliable tracker
	// ([Bridge.sendUnsolicitedIM]).
	flush bool
	// trace is the span of the report being sent, nil when none
	// ([Bridge.sendSubscriptionReport]): the copy a reporter sends with
	// notes its chunks there. Never stored in the routing table.
	trace *imTrace
	// abort, when it closes, ends the wait for the peer's answer to a
	// chunk of the report being sent ([errChunkWaitAborted]). The ongoing
	// reporters set it to their context's Done on the copy they send
	// with — the subscription engine's stop — the flush reporter to its
	// flush's ctx (Stop's budget, a fabric removal), and it is never
	// stored in the routing table. Nil: the wait ends with its answer or
	// its timer.
	abort <-chan struct{}
}

// subscriptionTargetOf returns the routing target captured for sub at
// Subscribe time; false when sub has none (never routed, or reaped).
func (b *Bridge) subscriptionTargetOf(sub *subscription.Subscription) (subTarget, bool) {
	raw, ok := b.reports.targets.Load(sub.ID)
	if !ok {
		return subTarget{}, false
	}
	target, ok := raw.(subTarget)
	if !ok || isNilRoute(target.src) {
		return subTarget{}, false
	}
	return target, true
}

// reportSubscription assembles + ships a ReportData for sub. Called
// by the manager's engine tick.
//
// One report is one request: its subject check, access verdicts and data
// come from one materialisation per endpoint ([Bridge.requestDispatcher],
// review E17, finding 138).
func (b *Bridge) reportSubscription(ctx context.Context, sub *subscription.Subscription, paths []im.ConcreteAttributePath) {
	dispatcher := b.requestDispatcher()
	if dispatcher == nil || sub == nil {
		return
	}
	target, ok := b.subscriptionTargetOf(sub)
	if !ok {
		return
	}
	if b.endIfSubjectReadsNothing(ctx, dispatcher, target, sub) {
		return
	}

	// The engine's stop ends the wait for a chunk's answer (W2-conc-06),
	// and so does the subscription's close (R2-P6-fsm-0513).
	abort, endAbort := b.reportAbort(ctx, sub.ID)
	defer endAbort()
	target.abort = abort

	generated := b.clk().Now()
	report := im.ReportData{
		HasSubscription: true,
		SubscriptionID:  sub.ID,
		Reports:         b.subscriptionAttributeReports(ctx, dispatcher, target, sub, paths),
	}

	// An empty report is a max-interval keep-alive (nothing changed, or
	// every dirty path was dropped by the ACL gate). It asks for the peer's
	// StatusResponse like a report with data — SuppressResponse stays
	// false — and waits for it as a report with data does
	// ([Bridge.deliverOngoingReport]), so the peer's INVALID_SUBSCRIPTION
	// answer ends the subscription and a keep-alive left unanswered is a
	// failed update. Mirrors matter.js
	// packages/node/src/node/server/ServerSubscription.ts:951-952 at
	// effbe2151 (the keep-alive's `suppressResponse: false`, "Requested so
	// the peer's INVALID_SUBSCRIPTION answer (Core § 8.5) is read on every
	// transport") and :976-988 (an error status ends it).
	freshExch, sent := b.deliverOngoingReport(ctx, sub, target, report, &owedReport{paths: paths, generated: generated}, "report")
	if !sent {
		return
	}
	b.logger.DebugContext(ctx, "matter.tx.subscribe.report",
		slog.Int("subscription_id", int(sub.ID)),
		slog.Int("paths", len(paths)),
		slog.Int("reports", len(report.Reports)),
		slog.Int("exchange_id", int(freshExch)))
}

// endIfSubjectReadsNothing ends sub, terminated, when the subject it was
// established for may read none of its paths any more
// ([Bridge.subjectReadsNothing]) and reports whether it did: a report finds
// the subject without a readable path after an ACL change, and the
// subscription gives its place in the fabric's quota back instead of
// living on on keep-alives (review II, R2-P3-admin-03, owner decision 53).
// The rule is the module's own, beside its own quota; it mirrors no
// reference line.
func (b *Bridge) endIfSubjectReadsNothing(ctx context.Context, dispatcher im.Dispatcher, target subTarget, sub *subscription.Subscription) bool {
	if !b.subjectReadsNothing(ctx, dispatcher, target, sub) {
		return false
	}
	b.reports.targets.Delete(sub.ID)
	b.resetFailedUpdates(sub.ID)
	b.reports.access.Delete(sub.ID)
	b.forgetReportExchange(sub.ID)
	b.signalSubscription(pairsignal.SubscriptionEnding, sub.ID, "subject-reads-nothing", 0)
	if m := b.subscriptionManagerLocked(); m != nil {
		_ = m.Close(sub.ID) // ErrNotFound is fine — racing with peer Close
	}
	if b.logger != nil {
		b.logger.InfoContext(ctx, "matter.subscribe.subject_reads_nothing",
			slog.Int("subscription_id", int(sub.ID)),
			slog.Int("fabric_index", int(target.subject.Fabric)))
	}
	return true
}

// subjectAccess is what [Bridge.subjectReadsNothing] remembers of one
// subscription between its reports. The remembered ACLs are compared by
// the entries' content, not by the stored rows' ids: a rewrite with the
// same content is the same ACL (#713).
type subjectAccess struct {
	mu sync.Mutex
	// passed: the subject last read a path of the subscription under
	// passedACL, the fabric's entries, and the served topology passedGen.
	passed    bool
	passedACL []contract.ACLEntry
	passedGen uint64
	// refused: a first observation found every path refused under
	// refusedACL, the paths the node served then fingerprinted by
	// refusedServed; a second one under the same ends the subscription.
	refused       bool
	refusedACL    []contract.ACLEntry
	refusedServed [sha256.Size]byte
}

// subjectReadsNothing reports whether the subscription's subject is
// refused every attribute and every event cluster its paths resolve to,
// at least one of them, at two consecutive observations of one unchanged
// ACL of its fabric and one set of the subscription's paths the node
// serves — not a count of reassemblies, which moves without a change
// (review II, R2-P3-rr-dev-03) — one observation is not
// enough, since a list write of the ACL stores its REPLACE before its
// appends and an observation between them finds the entries missing
// (review II, R2-P3-dr-dev-01). It decides nothing while a chunked write
// of the fabric's ACL is in progress (the write's hold, owner decision
// 52), nor on a fabric ACL it cannot list: the walk over the paths is
// judged against the entries listed for it, never against a second read
// that may fail (R2-P3-dr-dev-05). A path that resolves to no attribute
// the node serves is no refusal (R2-P3-dr-dev-04). The walk runs only when
// the fabric's entries or the served topology differ from those the
// subject last passed under, not before every report (R2-P3-dr-dev-06);
// the entries are read at each report, the one store read the decision
// costs. A PASE subscription, a dispatcher without an ACL, a session
// without an accessing fabric, a bridge without an ACL source, and any
// answer of the access check other than UNSUPPORTED_ACCESS leave the
// subscription alone.
func (b *Bridge) subjectReadsNothing(ctx context.Context, dispatcher im.Dispatcher, target subTarget, sub *subscription.Subscription) bool {
	checker := dispatcher
	if target.subject.IsPASE() || !target.subject.IsPeer() || !im.HasAccessingFabric(target.subject.Fabric) {
		return false
	}
	b.mu.RLock()
	lister := b.aclLister
	gen := b.servedGen
	b.mu.RUnlock()
	if lister == nil || b.aclWriteInProgress(target.subject.Fabric) {
		return false
	}
	entries, err := lister.ListACL(ctx, target.subject.Fabric)
	if err != nil {
		return false
	}
	raw, _ := b.reports.access.LoadOrStore(sub.ID, &subjectAccess{})
	if sub.IsClosed() {
		// Closed meanwhile: its routing release may have run before the
		// entry was stored, and nothing else would drop it (review II,
		// R2-P6-conc-0512). A close after this check releases it.
		b.reports.access.Delete(sub.ID)
		return false
	}
	st, ok := raw.(*subjectAccess)
	if !ok {
		return false
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.passed && st.passedGen == gen && reflect.DeepEqual(st.passedACL, entries) {
		return false
	}
	refused, served := b.subjectRefusedEveryPath(withPinnedACL(ctx, target.subject.Fabric, entries), checker, dispatcher, target, sub)
	if ctx.Err() != nil {
		return false
	}
	if !refused {
		st.passed, st.passedACL, st.passedGen = true, entries, gen
		st.refused, st.refusedACL = false, nil
		return false
	}
	if st.refused && st.refusedServed == served && reflect.DeepEqual(st.refusedACL, entries) && !b.aclWriteInProgress(target.subject.Fabric) {
		return true
	}
	st.passed, st.passedACL = false, nil
	st.refused, st.refusedACL, st.refusedServed = true, entries, served
	return false
}

// aclWriteInProgress reports whether a chunked write of fabricIndex's ACL
// (AccessControl, endpoint 0, attribute ACL) holds the attribute.
func (b *Bridge) aclWriteInProgress(fabricIndex datatype.FabricIndex) bool {
	return b.routing.writeHolds.Held(fabricIndex, 0, accessControlClusterID, accessControlACLAttributeID)
}

// accessControlClusterID and accessControlACLAttributeID name the
// AccessControl cluster's ACL attribute, the ids im/write_chunking.go
// names (accessControlCluster, accessControlACL).
const (
	accessControlClusterID      datatype.ClusterID   = 0x001F
	accessControlACLAttributeID datatype.AttributeID = 0x0000
)

// subjectRefusedEveryPath walks the subscription's paths, as ctx's subject
// under its pinned ACL, and reports whether at least one is refused and
// none may be read; it stops at the first path the subject may read. For
// a refusal, served fingerprints the locations the walk judged — the
// (endpoint, cluster, privilege) of every attribute location and the
// (endpoint, cluster) of every event cluster, in walk order.
//
// The walk judges a location without reading the server there: it stamps
// a recording access check ([im.WithAuthority]) that the dispatcher asks
// before each read ([im.LookupAuthority]), so a denied location is noted
// and not read, and the first granted one ends the walk (Fable's read of
// sub round 1, A-1; decision 162). The dispatcher asks once the endpoint
// and the cluster exist, so a path to an endpoint or cluster the node does
// not serve stays no refusal (R2-P3-dr-dev-04); a concrete attribute the
// cluster does not serve is judged by the cluster's access, as a Read
// answers it (Fable's read of sub round 2, A-2). A dispatcher that never
// asks the check has read each location already; its results are judged
// as they come.
func (b *Bridge) subjectRefusedEveryPath(ctx context.Context, checker im.ACLChecker, dispatcher im.Dispatcher, target subTarget, sub *subscription.Subscription) (refused bool, served [sha256.Size]byte) {
	digest := sha256.New()
	note := func(kind byte, endpoint datatype.EndpointNumber, cluster datatype.ClusterID, detail uint32) {
		var rec [11]byte
		rec[0] = kind
		binary.BigEndian.PutUint16(rec[1:], uint16(endpoint))
		binary.BigEndian.PutUint32(rec[3:], uint32(cluster))
		binary.BigEndian.PutUint32(rec[7:], detail)
		digest.Write(rec[:])
	}
	readCtx := contract.WithSubject(ctx, target.subject)
	granted, asked := false, false
	attrCtx := im.WithAuthority(readCtx, func(endpoint datatype.EndpointNumber, clusterID datatype.ClusterID, privilege datatype.Privilege) contract.Status {
		asked = true
		if granted {
			// The walk's answer is known; read nothing more.
			return contract.StatusUnsupportedAccess
		}
		st := checker.CheckACL(readCtx, target.subject, endpoint, clusterID, privilege)
		if st != contract.StatusUnsupportedAccess {
			granted = true
			return st
		}
		note('a', endpoint, clusterID, uint32(privilege))
		refused = true
		return st
	})
	exp := im.NewAttributeExpansion(im.WithElementQualities(attrCtx, specElementQualities{}), dispatcher, target.subject, sub.AttributePaths)
	for !granted {
		_, rr, ok := exp.Next()
		if !ok {
			break
		}
		if asked || notServed(rr.Status) {
			continue
		}
		// A dispatcher that never asks the stamped check (not an
		// [endpoint.TopologyDispatcher]) has read the location already;
		// the result is judged as it comes back.
		priv := dispatcher.MinReadPrivilege(rr.Path.Endpoint, rr.Path.Cluster, rr.Path.Attribute)
		if checker.CheckACL(readCtx, target.subject, rr.Path.Endpoint, rr.Path.Cluster, priv) != contract.StatusUnsupportedAccess {
			return false, served
		}
		note('a', rr.Path.Endpoint, rr.Path.Cluster, uint32(rr.Path.Attribute))
		refused = true
	}
	if granted {
		return false, served
	}
	auth := b.eventReadAuthorizer(dispatcher, target.subject)
	eventCtx := im.WithAuthority(readCtx, func(endpoint datatype.EndpointNumber, clusterID datatype.ClusterID, _ datatype.Privilege) contract.Status {
		asked = true
		if granted {
			return contract.StatusUnsupportedAccess
		}
		if auth.Allows(readCtx, endpoint, clusterID) {
			granted = true
			return contract.StatusSuccess
		}
		note('e', endpoint, clusterID, 0)
		refused = true
		return contract.StatusUnsupportedAccess
	})
	for _, p := range sub.EventPaths {
		probe := im.ConcreteAttributePath{
			Endpoint: p.Endpoint, HasEndpoint: p.HasEndpoint,
			Cluster: p.Cluster, HasCluster: p.HasCluster,
			Attribute: clusterRevisionAttributeID, HasAttribute: true,
		}
		for _, rr := range dispatcher.Read(eventCtx, target.subject, probe) {
			if granted {
				return false, served
			}
			if asked || rr.Status != contract.StatusSuccess {
				continue
			}
			if auth.Allows(readCtx, rr.Path.Endpoint, rr.Path.Cluster) {
				return false, served
			}
			note('e', rr.Path.Endpoint, rr.Path.Cluster, 0)
			refused = true
		}
		if granted {
			return false, served
		}
	}
	digest.Sum(served[:0])
	return refused, served
}

// notServed reports whether a read result's status says that its path
// resolves to nothing the node serves.
func notServed(st contract.Status) bool {
	return st == contract.StatusUnsupportedNode || st == contract.StatusUnsupportedEndpoint ||
		st == contract.StatusUnsupportedCluster || st == contract.StatusUnsupportedAttribute
}

// pinnedACL is a fabric's ACL as one listing returned it, attached to a
// context by [withPinnedACL].
type pinnedACL struct {
	fabricIndex datatype.FabricIndex
	entries     []contract.ACLEntry
}

type pinnedACLKey struct{}

// ModuleRequestKey marks pinnedACLKey as a module-owned context key
// (internal/hostcall.RequestKey): a host call's entry masks it.
func (pinnedACLKey) ModuleRequestKey() {}

// withPinnedACL has every access check made under ctx judge fabricIndex
// against entries instead of reading the ACL source again.
func withPinnedACL(ctx context.Context, fabricIndex datatype.FabricIndex, entries []contract.ACLEntry) context.Context {
	return context.WithValue(ctx, pinnedACLKey{}, pinnedACL{fabricIndex: fabricIndex, entries: entries})
}

// pinnedACLSource is the ACL source the bridge hands its dispatcher: the
// attached one, except for a context that carries a pinned ACL of the
// fabric asked for ([withPinnedACL]).
type pinnedACLSource struct{ inner endpointpkg.ACLLister }

func (s pinnedACLSource) ListACL(ctx context.Context, fabricIndex datatype.FabricIndex) ([]contract.ACLEntry, error) {
	if pin, ok := ctx.Value(pinnedACLKey{}).(pinnedACL); ok && pin.fabricIndex == fabricIndex {
		return pin.entries, nil
	}
	return s.inner.ListACL(ctx, fabricIndex)
}

// pinnableACL wraps l for the dispatcher; nil stays nil, so a bridge
// without an ACL source keeps denying every operational request.
func pinnableACL(l endpointpkg.ACLLister) endpointpkg.ACLLister {
	if l == nil {
		return nil
	}
	return pinnedACLSource{inner: l}
}

// subscriptionAttributeReports reads paths for sub — the changed ones its
// wildcard flags do not skip — and returns the attribute reports the
// subscribing subject may read, under the identity captured on target.
// Shared by the ongoing report and the flush.
//
// A change report carries values only: a changed path whose read no longer
// succeeds — its endpoint removed, an attribute no longer served — is left
// out (review II, R2-P4-imread-09). Mirrors matter.js
// packages/protocol/src/action/server/AttributeSubscriptionResponse.ts:91-93
// at effbe2151 (addStatus suppressed "For Filtered responses"), through which
// packages/node/src/node/server/ServerSubscription.ts:898-906 builds every
// update.
func (b *Bridge) subscriptionAttributeReports(ctx context.Context, dispatcher im.Dispatcher, target subTarget, sub *subscription.Subscription, paths []im.ConcreteAttributePath) []im.AttributeReport {
	// Authorize + fabric-project every ongoing report against the
	// identity captured at Subscribe time, so a CASE subject cannot
	// keep receiving attributes it is not permitted to read (or another
	// fabric's fabric-scoped rows). Mirrors the subCtx stamping the
	// initial read applies in handleSubscribeRequest.
	readCtx := withReadAuthority(contract.WithSubject(ctx, b.reportSubject(target)), dispatcher)
	var reports []im.AttributeReport
	for _, path := range b.unskippedChangedPaths(readCtx, dispatcher, sub, paths) {
		for _, rr := range b.readAuthorizedResults(readCtx, dispatcher, path) {
			if rr.Status != contract.StatusSuccess {
				continue
			}
			reports = append(reports, im.AttributeReport{Path: rr.Path, DataVersion: rr.DataVersion, Value: rr.Value, FabricScope: rr.FabricScope})
		}
	}
	return reports
}

// reportSubscriptionFlush ships what sub owes as its fabric leaves — the
// drained events and dirty attributes, authorized as the ongoing reports
// are — in one ReportData on a fresh exchange, and waits for the peer's
// answer ([Bridge.awaitFlushedReport]) so the CloseSession that follows
// cannot overtake it. Mirrors matter.js
// packages/node/src/node/server/ServerSubscription.ts:773-783 at effbe2151
// (#flush: one #triggerSendUpdate), :538-556 (#sendUpdate takes the
// attribute filter and the events' minimum number together) and :931-975
// (#sendUpdateMessage: one DataReport carrying both, suppressed when
// empty, :973 suppressEmptyReport), reached from Fabric.ts:456-466
// (leave) through NodeSession.ts:383-395 (closeSubscriptions(true)). A
// failed send owes the events and attributes again, as the ongoing paths
// do; the subscription closes with its session right after.
//
// An error status the peer answers to any chunk of the flush report
// terminates the subscription — its persisted record forgotten — also
// during the shutdown flush ([Bridge.closeRefusedFlush]): matter.js
// ServerSubscription.ts:976-989 at effbe2151 ("The peer refused the report,
// which ends the subscription even during a shutdown close"), every
// chunk's answer awaited (InteractionMessenger.ts:523-524, :808-810). A
// flush report left unanswered for [flushStatusResponseTimeout] ends
// nothing (ServerSubscription.ts:980, :564-567).
func (b *Bridge) reportSubscriptionFlush(ctx context.Context, sub *subscription.Subscription, events []im.EventReport, paths []im.ConcreteAttributePath) {
	if sub == nil {
		return
	}
	target, ok := b.subscriptionTargetOf(sub)
	if !ok {
		return
	}
	report := im.ReportData{
		HasSubscription: true,
		SubscriptionID:  sub.ID,
	}
	// One flush report is one request (review E17, finding 138).
	generated := b.clk().Now()
	dispatcher := b.requestDispatcher()
	if dispatcher != nil && len(paths) > 0 {
		report.Reports = b.subscriptionAttributeReports(ctx, dispatcher, target, sub, paths)
	}
	if len(events) > 0 {
		report.EventReports = b.authorizedEventReports(ctx, dispatcher, target, events)
	}
	if len(report.Reports) == 0 && len(report.EventReports) == 0 {
		return
	}
	target.flush = true
	trace := b.imTraceOf(ctx)
	trace.noteReports(len(report.Reports), len(report.EventReports))
	target.trace = trace
	// ctx ends every chunk's wait, not only the last one's
	// (awaitFlushedReport): Stop's stopSessionCloseBudget and a fabric
	// removal's ctx bound the whole flush however many chunks it takes
	// (review II, R2-P2-dr-req-01).
	target.abort = ctx.Done()
	_, freshExch, wait, err := b.sendInitiatedReportArmed(target, report, true)
	if err != nil && !errors.Is(err, errChunkWaitAborted) {
		trace.noteFail(err)
	}
	if err != nil {
		if errors.Is(err, errChunkRejected) {
			b.closeRefusedFlush(sub.ID, 0, err)
			return
		}
		aborted := errors.Is(err, errChunkWaitAborted)
		if len(events) > 0 {
			if aborted {
				sub.RequeueAbortedEvents(events[0].Number)
			} else {
				sub.RequeueEvents(events[0].Number)
			}
		}
		if len(paths) > 0 {
			if aborted {
				sub.RequeueAbortedAttributes(paths)
			} else {
				sub.RequeueAttributes(paths)
			}
		}
		if aborted {
			// ctx ended the flush (Stop's budget, a removal's ctx): the
			// peer did nothing wrong, as for the ongoing reporters (review
			// II, R2-P2-rr-dev-05) — owed again uncounted (R2-P7-req-06).
			return
		}
		b.noteSubscriptionSendError(sub.ID, "flush", err)
		return
	}
	// The flushed chunks are untracked, so no counter comes back and no
	// counter→subscription entry is owed: nothing retransmits them, and
	// their acks find no entry (outboundReliableTracker.Ack is a no-op).
	b.noteUpdateDelivered(sub.ID, partsListEndpoints(paths), generated)
	trace.noteExchange(target.sessionID, freshExch)
	b.rememberReportExchange(sub.ID, target.sessionID, freshExch)
	b.releaseReportOfClosed(sub)
	b.logger.DebugContext(ctx, "matter.tx.subscribe.flush",
		slog.Int("subscription_id", int(sub.ID)),
		slog.Int("events", len(report.EventReports)),
		slog.Int("reports", len(report.Reports)),
		slog.Int("exchange_id", int(freshExch)))
	answer, answered := b.awaitFlushedReport(ctx, "subscribe.flush", target.sessionID, freshExch, wait)
	switch {
	case !answered && ctx.Err() == nil: // ctx's end is no verdict on the peer
		trace.noteFail(fmt.Errorf("%w: exchange %d", errChunkUnanswered, freshExch))
	case !answered:
	case answer.undecodable:
		trace.noteFail(fmt.Errorf("%w: exchange %d", errChunkAnswerUndecodable, freshExch))
	case !answer.status.IsSuccess():
		trace.noteStatus(answer.status)
		trace.noteFail(fmt.Errorf("%w: %s", errChunkRejected, answer.status))
	}
	if answered && !answer.undecodable && !answer.status.IsSuccess() {
		b.closeRefusedFlush(sub.ID, freshExch, fmt.Errorf("%w: %s", errChunkRejected, answer.status))
	}
}

// closeRefusedFlush terminates subID, whose flush report the peer answered
// with an error status, as [Bridge.closeRefusedSubscription] does — its
// persisted record is forgotten — but starts no re-announce: a flush runs
// while its session closes, and matter.js drops the subscriptionsChanged
// emit of a closing session (packages/protocol/src/session/SessionManager.ts
// :316-319 at effbe2151); at shutdown the advertiser's close is started
// before the sessions are flushed
// (packages/node/src/behavior/system/network/ServerNetworkRuntime.ts
// :449-459), and a closing advertiser advertises nothing
// (DeviceAdvertiser.ts:331-332, :356-357).
func (b *Bridge) closeRefusedFlush(subID uint32, exchangeID datatype.ExchangeID, cause error) {
	b.reports.quietTerminations.Store(subID, struct{}{})
	defer b.reports.quietTerminations.Delete(subID)
	b.closeRefusedSubscription(subID, exchangeID, cause)
}

// sendErrorRetryLimit is how many consecutive failed updates an ongoing
// report path tolerates before the subscription is reaped: the third
// ends it. matter.js requeues while `#sendUpdateErrorCounter <= 2`
// (packages/node/src/node/server/ServerSubscription.ts:584 at effbe2151);
// at the third it closes for a communication failure only (:586-607) —
// here every kind closes ([Bridge.noteSubscriptionSendError]).
const sendErrorRetryLimit = 2

// noteSubscriptionSendError records one failed ongoing report for subID
// and reaps the subscription once [sendErrorRetryLimit] consecutive
// failures have accumulated. Both ongoing report paths (attributes and
// events) funnel through here: a transient socket-write hiccup, a
// fabric-reload race or a session being re-adopted must not unroute an
// otherwise-healthy subscription, because the routing entry is written
// only by captureSubTarget on a fresh SubscribeRequest — once dropped,
// nothing recreates it and every later report silently returns at the
// subTargets lookup, keep-alives included. A peer that truly vanished
// is still reaped; its sessions are left alone. Every kind of failed
// update counts here: a send that fails at once, a report whose
// StatusResponse does not come within the wait, and one whose last
// message ran out of retransmissions ([Bridge.noteReportUndelivered]).
// A subscription has one report in flight ([Bridge.deliverOngoingReport]),
// so its failures arrive in order, one per update. matter.js counts every
// failed update on the session the subscription reports on and owes its
// data again while the count is at most 2
// (packages/node/src/node/server/ServerSubscription.ts:579, :584-585 with
// #requeueUpdate :629-644 at effbe2151; a failure on a session it has left
// is requeued without counting, :569-577); at the third it closes the
// subscription, leaving the session alone, only when the failure is one of
// its four communication classes (:586-604) — no answer, retransmissions
// run out, the session closed, a network error — and otherwise keeps the
// subscription with the update's data dropped (:606). Here the third failure closes the subscription
// whatever its kind: the communication kinds as matter.js, the local ones
// (an encode or chunking failure, a message above the TCP limit, a missing
// listener, an encryption failure) by the module's own rule, so that a
// subscriber is not left with data it will never receive.
//
// op names the reporter for the log line ("report" / "event_report").
func (b *Bridge) noteSubscriptionSendError(subID uint32, op string, err error) {
	b.reports.updateMu.Lock()
	if _, live := b.reports.targets.Load(subID); !live {
		// Closed while the report was being sent: nothing is left to
		// count against. Taken under updateMu, which every release
		// takes after it drops the routing target
		// ([Bridge.resetFailedUpdates]), so no count is stored after the
		// release has reset it.
		b.reports.updateMu.Unlock()
		return
	}
	var failures int
	if raw, ok := b.reports.sendErrorCount.Load(subID); ok {
		if n, ok := raw.(int); ok {
			failures = n
		}
	}
	failures++
	if failures <= sendErrorRetryLimit {
		b.reports.sendErrorCount.Store(subID, failures)
	} else {
		// The routing target goes under the lock, so a failure taken at
		// the same moment finds the subscription closed and counts
		// nothing.
		b.reports.targets.Delete(subID)
		b.reports.sendErrorCount.Delete(subID)
	}
	b.reports.updateMu.Unlock()
	if failures <= sendErrorRetryLimit {
		if b.logger != nil {
			b.logger.Debug("matter.tx.subscribe."+op,
				slog.Int("subscription_id", int(subID)),
				slog.Int("send_failures", failures),
				slog.Int("retry_limit", sendErrorRetryLimit),
				slog.Any("err", err))
		}
		return
	}
	// Cap reached — the routing target is dropped; evict the subscription
	// from the manager so the engine stops ticking a dead subscription.
	b.forgetReportExchange(subID)
	b.signalSubscription(pairsignal.SubscriptionEnding, subID, "report-unacknowledged", failures)
	if m := b.subscriptionManagerLocked(); m != nil {
		_ = m.Close(subID) // ErrNotFound is fine — racing with peer or ACK-pump Close
	}
	if b.logger != nil {
		b.logger.Info("matter.subscribe.peer_unreachable",
			slog.Int("subscription_id", int(subID)),
			slog.Int("send_failures", failures),
			slog.String("op", op),
			slog.String("hint", "consecutive send-error cap reached; subscription reaped"))
	}
}

// resetFailedUpdates drops subID's count of failed updates: the
// subscription ended. Every change of the count is taken under
// updateMu, so a reset is never overwritten by a failed update counted
// from another goroutine at the same moment — the reporter and the ACK
// pump each change it.
func (b *Bridge) resetFailedUpdates(subID uint32) {
	b.reports.updateMu.Lock()
	b.reports.sendErrorCount.Delete(subID)
	b.reports.updateMu.Unlock()
}

// noteUpdateDelivered takes an update of subID as delivered: the count of
// failed updates starts again — matter.js ServerSubscription.ts:560-562 at
// effbe2151 resets #sendUpdateErrorCounter once #sendUpdateMessage
// returned, which is after the peer's Success StatusResponse.
//
// parts are the endpoints whose Descriptor PartsList the update carried,
// generated when its data was read: the device side's composition report
// takes it as the delivery of a composition change made before generated
// (fact note §A.4).
func (b *Bridge) noteUpdateDelivered(subID uint32, parts []uint16, generated time.Time) {
	b.reports.updateMu.Lock()
	b.reports.sendErrorCount.Delete(subID)
	b.reports.updateMu.Unlock()
	if b.pairSignalsOn() {
		b.pairSignal(pairsignal.Event{Kind: pairsignal.ReportDelivered, SubscriptionID: subID, Parts: parts, Generated: generated})
	}
}

// owedReport is what an ongoing report owes its subscription until the
// update is settled: the attribute paths it carried and, when it carried
// events, the number of its first one. Recorded in
// [reporter.counterOwner] under the report's last message's counter
// while its reporter waits ([Bridge.deliverOngoingReport]).
type owedReport struct {
	subID uint32
	// generated is when the report's data was read: the device side's
	// composition report compares it with a composition change's time.
	generated  time.Time
	exchangeID datatype.ExchangeID // the report's exchange, whose wait the ACK pump ends
	paths      []im.ConcreteAttributePath
	eventsFrom datatype.EventNumber
	hasEvents  bool
	// settled is taken by whoever settles the update — the reporter at
	// the end of its wait, or the ACK pump when the report's last message
	// ran out of retransmissions — so it is counted and owed again once.
	settled atomic.Bool
}

// requeue owes what the report carried again: the next report of sub
// carries it. Mirrors matter.js
// packages/node/src/node/server/ServerSubscription.ts:584-585 and
// #requeueUpdate :629-644 at effbe2151 (the attribute filter and
// #outstandingEventsMinNumber put back while #sendUpdateErrorCounter <= 2).
func (o *owedReport) requeue(sub *subscription.Subscription) {
	if o.hasEvents {
		sub.RequeueEvents(o.eventsFrom)
	}
	sub.RequeueAttributes(o.paths)
}

// requeueAborted owes what the report carried again, as
// [owedReport.requeue], for a report that was aborted — the engine's
// stop, the subscription's close, the session's close ended its wait —
// not failed: no failed update is counted on sub, so a flush that waited
// for the report still sends (review II, R2-P7-req-06, decision 274).
func (o *owedReport) requeueAborted(sub *subscription.Subscription) {
	if o.hasEvents {
		sub.RequeueAbortedEvents(o.eventsFrom)
	}
	sub.RequeueAbortedAttributes(o.paths)
}

// deliverOngoingReport sends report, an ongoing report of sub that owes
// owed, on a fresh exchange and returns once the update is settled, so a
// subscription has one report in flight: the engine starts no report of
// sub while its reporter runs, and what changes meanwhile stays owed on
// the subscription — one set of attribute paths and the lowest event
// number — for the next report to carry together
// ([subscription.Manager] tick). The update is settled by the peer's
// StatusResponse to the report's last message: Success delivers it; any
// other status ends the subscription at once; none within the wait — or
// the last message's retransmissions running out, or the session's close
// — is a failed update, its data owed again and the third in a row
// ending the subscription ([Bridge.noteSubscriptionSendError]). The wait
// is bounded as a chunk's ([Bridge.chunkStatusResponseTimeout]) and by
// the engine's stop, which owes the data again without counting. A
// keep-alive waits as a report with data does. It returns the report's
// exchange and whether the report was delivered.
//
// Mirrors matter.js at effbe2151: #triggerSendUpdate sends no update while
// one is in flight and only notes the next as due
// (packages/node/src/node/server/ServerSubscription.ts:524-533); changes
// meanwhile join one outstanding attribute set and one minimum event
// number (:349-360, :395-397), which the next report takes whole
// (:541-547, :612-624); #sendUpdateMessage sends with
// `suppressResponse: false`, the keep-alive included (:951-952, :966),
// and sendDataReport then awaits waitForSuccess
// (packages/protocol/src/interaction/InteractionMessenger.ts:852-859,
// :235-241); an error status ends the subscription
// (ServerSubscription.ts:976-988), a missing answer is a failed update
// (:563-610).
//
// A session's close disarms its waits ([Bridge.endSessionChunkWaits]): a
// chunk before the last then ends aborted and its data is owed again
// uncounted, while the last message's wait ends unanswered and counts as
// a failed update when the subscription still routes — the bridge's
// SessionClosed ran before the manager's CloseSession. The subscription
// closes with its session either way; the count reaches nothing on the
// wire (review II, DR5b-c1-06).
func (b *Bridge) deliverOngoingReport(ctx context.Context, sub *subscription.Subscription, target subTarget, report im.ReportData, owed *owedReport, op string) (exchangeID datatype.ExchangeID, delivered bool) {
	owed.subID = sub.ID
	// The report's span (concept v16 §E): what it carries, the exchange it
	// went out on, and — failing it — a send that failed or an update the
	// peer did not acknowledge.
	trace := b.imTraceOf(ctx)
	trace.noteReports(len(report.Reports), len(report.EventReports))
	target.trace = trace
	counters, exch, wait, err := b.sendInitiatedReportArmed(target, report, true)
	if err != nil {
		if !errors.Is(err, errChunkWaitAborted) {
			trace.noteFail(err)
		}
		switch {
		case errors.Is(err, errChunkWaitAborted):
			owed.requeueAborted(sub) // the engine stopped; the peer did nothing wrong
		case errors.Is(err, errChunkRejected):
			// An error status to a chunk ends the subscription as one to
			// the last message does.
			b.closeRefusedSubscription(sub.ID, 0, err)
		case b.leftSession(sub.ID, target.sessionID):
			b.requeueLeftSession(sub, owed, op, err)
		default:
			// Counted before the data is owed again: the report the
			// requeue starts is the next update.
			b.noteSubscriptionSendError(sub.ID, op, err)
			owed.requeue(sub)
		}
		return 0, false
	}
	owed.exchangeID = exch
	trace.noteExchange(target.sessionID, exch)
	b.rememberReportExchange(sub.ID, target.sessionID, exch)
	key := b.recordOngoingReport(target.sessionID, counters, owed)
	answer, answered, aborted := b.awaitReportAnswer(target, exch, wait, op)
	status := answer.status
	if key != 0 {
		b.reports.counterOwner.CompareAndDelete(key, owed)
	}
	if !owed.settled.CompareAndSwap(false, true) {
		// The ACK pump settled it: the last message ran out of
		// retransmissions.
		trace.noteFail(fmt.Errorf("%w: exchange %d", errChunkUnanswered, exch))
		b.releaseReportOfClosed(sub)
		return exch, false
	}
	switch {
	case aborted:
		owed.requeueAborted(sub)
	case (!answered || answer.undecodable) && b.leftSession(sub.ID, target.sessionID):
		err := fmt.Errorf("%w: exchange %d", errChunkUnanswered, exch)
		trace.noteFail(err)
		b.requeueLeftSession(sub, owed, op, err)
	case answered && answer.undecodable:
		// No status of the peer's, so no refusal: a failed update, its
		// data owed again (owner decision 176; [errChunkAnswerUndecodable]).
		err := fmt.Errorf("%w: exchange %d", errChunkAnswerUndecodable, exch)
		trace.noteFail(err)
		b.noteSubscriptionSendError(sub.ID, op, err)
		owed.requeue(sub)
	case answered && status.IsSuccess():
		b.noteUpdateDelivered(sub.ID, partsListEndpoints(owed.paths), owed.generated)
		b.releaseReportOfClosed(sub)
		return exch, true
	case answered:
		err := fmt.Errorf("%w: %s", errChunkRejected, status)
		trace.noteStatus(status)
		trace.noteFail(err)
		b.closeRefusedSubscription(sub.ID, exch, err)
	default:
		err := fmt.Errorf("%w: exchange %d", errChunkUnanswered, exch)
		trace.noteFail(err)
		b.noteSubscriptionSendError(sub.ID, op, err)
		owed.requeue(sub)
	}
	b.releaseReportOfClosed(sub)
	return exch, false
}

// recordOngoingReport records owed under the last of the report's
// tracked messages counters on sessionID, for the ACK pump to settle the
// update should that message run out of retransmissions
// ([Bridge.noteReportUndelivered]), and returns the record's key (0: no
// tracked message — no tracker, a reliable connection). A message the
// pump gave up before the record existed is settled here as it would have
// been then (review II, R2-P4-nv-07).
func (b *Bridge) recordOngoingReport(sessionID datatype.SessionID, counters []datatype.MessageCounter, owed *owedReport) uint64 {
	if len(counters) == 0 {
		return 0
	}
	last := counters[len(counters)-1]
	key := reportCounterKey(sessionID, last)
	b.reports.counterOwner.Store(key, owed)
	b.mu.RLock()
	tracker := b.outboundReliable
	b.mu.RUnlock()
	if tracker.Abandoned(sessionID, last) {
		b.noteReportUndelivered(sessionID, last)
	}
	return key
}

// reportAnswerBoundForTests, when set, replaces the bound of
// [Bridge.awaitReportAnswer] — set by this package's tests only, so the
// many that leave a report unanswered do not wait out the production bound.
// Zero in production.
var reportAnswerBoundForTests time.Duration

// awaitReportAnswer waits for the peer's StatusResponse to an ongoing
// report's last message, armed by [Bridge.sendInitiatedReportArmed]:
// answered with its status, or not — the wait ran out, or it was disarmed
// without an answer (the session's close, the ACK pump giving the message
// up) — or aborted by the engine's stop. An answer's standalone ack goes
// out at once: nothing of ours follows on the exchange to piggyback it on.
func (b *Bridge) awaitReportAnswer(target subTarget, exchangeID datatype.ExchangeID, wait <-chan statusAnswer, op string) (answer statusAnswer, answered, aborted bool) {
	// One timer from the send, on [Bridge.chunkStatusResponseTimeout]'s
	// bound: over UDP the sum of two schedule terms — this node's own
	// retransmissions (with its sender pad) and the peer's, summed on one
	// base interval and without a sender pad — plus the expected
	// processing time and the response buffer; over a reliable connection
	// 35 s. It differs from matter.js's bound in where the clock starts and
	// in the peer term (notes/parity/by_design.md,
	// BD-Matter-Subscription-ReportWaitBound); whether it can come out
	// shorter than matter.js's is not established.
	timeout := b.chunkStatusResponseTimeout(target.src, target.sessionID)
	if reportAnswerBoundForTests > 0 && b.reports.chunkTimeoutOverride == 0 {
		timeout = reportAnswerBoundForTests
	}
	timer := b.clk().NewTimer(timeout)
	defer timer.Stop()
	defer b.disarmStatusResponseWait(target.sessionID, exchangeID, true)
	select {
	case st, ok := <-wait:
		if !ok {
			b.logger.Debug("matter.tx.subscribe."+op+".unanswered",
				slog.Int("exchange_id", int(exchangeID)),
				slog.String("hint", "wait ended without an answer"))
			return statusAnswer{}, false, false
		}
		b.expediteDuplicateAck(target.sessionID, exchangeID, true)
		b.runAckPumpOnce(b.clk().Now())
		return st, true, false
	case <-target.abort:
		return statusAnswer{}, false, true
	case <-timer.C():
		b.logger.Debug("matter.tx.subscribe."+op+".unanswered",
			slog.Int("exchange_id", int(exchangeID)),
			slog.String("timeout", timeout.String()))
		return statusAnswer{}, false, false
	}
}

// noteReportUndelivered is called by the ACK pump when a message of
// sessionID ran out of retransmissions. When it is the last message of an
// ongoing report whose update is not settled yet, the report is one failed
// update of its subscription: the failure is counted, the third in a row
// ending the subscription ([Bridge.noteSubscriptionSendError]), what it
// carried is owed again, and its reporter's wait ends. It is no peer
// loss — the peer's sessions stay. Mirrors matter.js
// packages/node/src/node/server/InteractionServer.ts:96-97 at effbe2151
// (SUBSCRIPTION_EXCHANGE_OPTIONS = { suppressPeerLoss: true }, the options
// of every report exchange, :799-804); this file ports parts of matter.js
// packages/node/src/node/server/ServerSubscription.ts, here :584-585
// with #requeueUpdate :629-644, :586-604 (the failed update requeued while
// #sendUpdateErrorCounter <= 2;
// at the third, a failure of this communication kind gives the
// subscription up, "The session is left alone").
func (b *Bridge) noteReportUndelivered(sessionID datatype.SessionID, counter datatype.MessageCounter) {
	raw, ok := b.reports.counterOwner.LoadAndDelete(reportCounterKey(sessionID, counter))
	if !ok {
		return
	}
	owed, ok := raw.(*owedReport)
	if !ok || owed.subID == 0 || !owed.settled.CompareAndSwap(false, true) {
		return
	}
	m := b.subscriptionManagerLocked()
	var sub *subscription.Subscription
	if m != nil {
		sub, _ = m.Get(owed.subID)
	}
	switch {
	case sub != nil && b.leftSession(owed.subID, sessionID):
		b.requeueLeftSession(sub, owed, "report_undelivered", mrp.ErrMaxRetransmissionsReached)
	default:
		// Counted before the data is owed again: the report the requeue
		// starts is the next update.
		b.noteSubscriptionSendError(owed.subID, "report_undelivered", mrp.ErrMaxRetransmissionsReached)
		if sub != nil {
			owed.requeue(sub)
		}
	}
	if owed.exchangeID != 0 {
		b.disarmStatusResponseWait(sessionID, owed.exchangeID, true)
	}
}

// rememberReportExchange records that subID's latest ongoing report
// rides the bridge-initiated exchange (sessionID, exchangeID), replacing
// the record of the previous report so the table holds one entry per
// live subscription. Consulted by [Bridge.closeSubscriptionByExchange]
// when the peer answers on that exchange after its reporter stopped
// waiting.
func (b *Bridge) rememberReportExchange(subID uint32, sessionID datatype.SessionID, exchangeID datatype.ExchangeID) {
	key := mrp.ExchangeKey{SessionID: sessionID, ExchangeID: exchangeID, Initiator: true}
	if prev, loaded := b.reports.subExchange.Swap(subID, key); loaded {
		if prevKey, ok := prev.(mrp.ExchangeKey); ok && prevKey != key {
			b.reports.exchangeOwner.Delete(prevKey)
		}
	}
	b.reports.exchangeOwner.Store(key, subID)
}

// releaseReportOfClosed drops what a reporter just recorded for sub —
// the report's exchange and counters — when sub closed while the report
// was on its way. The reporter loaded sub's routing target before the
// send; a close landing after that has run
// [Bridge.releaseSubscriptionRouting] already, and nothing would forget
// what the reporter stored afterwards (review II, W2-conc-11). A close
// after this check finds the records and releases them itself.
func (b *Bridge) releaseReportOfClosed(sub *subscription.Subscription) {
	if sub.IsClosed() {
		b.releaseSubscriptionRouting(sub.ID)
	}
}

// forgetReportExchange drops both halves of subID's report-exchange
// record. Every reap path calls it so a reused exchange id can never be
// attributed to a subscription that is already gone.
func (b *Bridge) forgetReportExchange(subID uint32) {
	if prev, loaded := b.reports.subExchange.LoadAndDelete(subID); loaded {
		if prevKey, ok := prev.(mrp.ExchangeKey); ok {
			b.reports.exchangeOwner.Delete(prevKey)
		}
	}
}

// closeSubscriptionByExchange ends the subscription whose latest ongoing
// report rode the bridge-initiated exchange (sessionID, exchangeID),
// because the peer answered that report with the error status given —
// after the report's reporter stopped waiting, which ends it itself
// otherwise ([Bridge.deliverOngoingReport]). A report exchange nobody
// remembers (an initial-report chunk, a timed-request reply, a
// subscription already reaped) is ignored.
func (b *Bridge) closeSubscriptionByExchange(sessionID datatype.SessionID, exchangeID datatype.ExchangeID, status contract.Status) {
	raw, ok := b.reports.exchangeOwner.Load(mrp.ExchangeKey{SessionID: sessionID, ExchangeID: exchangeID, Initiator: true})
	if !ok {
		return
	}
	subID, ok := raw.(uint32)
	if !ok || subID == 0 {
		return
	}
	b.closeRefusedSubscription(subID, exchangeID, fmt.Errorf("%w: %s", errChunkRejected, status))
}

// closeRefusedSubscription ends subID because the peer answered one of
// its reports with an error status (cause): at once, without a retry.
// Mirrors matter.js ServerSubscription.ts:976-988 at effbe2151: every error
// status the peer answers a report with marks the subscription terminated
// (:985; InvalidSubscription and Failure differ from the others only in
// the log line, :977-982), and #closeFromUpdate cancels it (:988).
func (b *Bridge) closeRefusedSubscription(subID uint32, exchangeID datatype.ExchangeID, cause error) {
	b.reports.targets.Delete(subID)
	b.resetFailedUpdates(subID)
	b.forgetReportExchange(subID)
	b.signalSubscription(pairsignal.SubscriptionEnding, subID, "peer-refused", 0)
	if m := b.subscriptionManagerLocked(); m != nil {
		_ = m.Close(subID) // ErrNotFound is fine — racing with peer Close
	}
	if b.logger != nil {
		b.logger.Info("matter.subscribe.peer_rejected",
			slog.Int("subscription_id", int(subID)),
			slog.Int("exchange_id", int(exchangeID)),
			slog.Any("err", cause),
			slog.String("hint", "peer answered an ongoing report with an error status; subscription closed"))
	}
}

// releaseReportCounter takes the peer's acknowledgement of (sessionID,
// counter): the last message of an ongoing report reached the peer, so
// its retransmissions cannot run out and the ACK pump has nothing to
// settle; the update itself is settled by the peer's StatusResponse
// ([Bridge.deliverOngoingReport]). Caller is the inbound HasAck pipeline,
// which supplies the session from the received message header.
func (b *Bridge) releaseReportCounter(sessionID datatype.SessionID, counter datatype.MessageCounter) {
	if counter == 0 {
		return
	}
	b.reports.counterOwner.Delete(reportCounterKey(sessionID, counter))
}

// reportCounterKey composes (sessionID, counter) into the
// [reporter.counterOwner] map key. Two concurrent sessions can
// legitimately reuse the same 32-bit MRP counter (each is seeded from
// an independent random per Matter §4.6.1.1), so the subscription-owner
// lookup must be session-scoped — otherwise session A's ACK could
// release / reap the subscription session B owns.
func reportCounterKey(sessionID datatype.SessionID, counter datatype.MessageCounter) uint64 {
	return uint64(sessionID)<<32 | uint64(counter)
}

// captureSubTarget records the routing metadata for sub on the bridge
// so reportSubscription can find it later. Overwrites any prior entry
// with the same subID — recycled IDs are rare in practice but the
// engine guarantees ordering of Subscribe-then-tick on the same ID.
func (b *Bridge) captureSubTarget(subID uint32, src net.Addr, requestHdr *message.Header, proto message.ProtocolHeader, fabricFiltered bool) {
	if subID == 0 || isNilRoute(src) || requestHdr == nil {
		return
	}
	// Resolve the requesting fabric + subject the same way the initial
	// read did (handleSubscribeRequest), so ongoing reports authorize
	// against the exact identity that opened the subscription.
	b.reports.targets.Store(subID, subTarget{
		src:                 src,
		hasPeerSourceNodeID: requestHdr.HasSourceNodeID,
		peerSourceNodeID:    datatype.NodeID(requestHdr.SourceNodeID),
		exchangeID:          proto.ExchangeID,
		sessionID:           requestHdr.SessionID,
		peerInitiator:       proto.Initiator,
		subject:             b.sessionSubject(requestHdr.SessionID, fabricFiltered),
	})
}

// reportSubject is target's subject as one report of its subscription reads
// it: the identity captured at Subscribe time, with LargeMessage for the
// route this report goes out on ([Bridge.currentPeerAddr], the route
// [Bridge.reportSubscription] sends to). The transport is judged per
// report, not once at Subscribe: a session's route can move, and a server
// whose answer depends on the transport (TlsCertificateManagement's
// certificate fields, Core §14.4.5.2) must answer for the transport that
// carries it, as a Read is answered for its own.
func (b *Bridge) reportSubject(target subTarget) contract.Subject {
	s := target.subject
	s.LargeMessage = routeCarriesLargeMessages(b.currentPeerAddr(target.sessionID, target.src))
	return s
}

// nextOutboundExchangeID allocates the exchange identifier of a
// server-initiated exchange: the next value of a 16-bit counter that New
// seeds at random and that wraps past 0xFFFF to 0. Mirrors matter.js
// ExchangeCounter.getIncrementedCounter
// (packages/protocol/src/protocol/ExchangeManager.ts:794-808) and
// connectedhomeip src/messaging/ExchangeMgr.cpp:67, :128
// (`mNextExchangeId++` on a uint16). The exchange id is a full 16-bit
// field; the Initiator flag is a separate bit of the exchange flags.
//
// An id is re-used only after the whole 16-bit space has been consumed.
// matter.js also skips an id an open exchange it started on the same
// session still holds (ExchangeManager.ts:188-196 at effbe2151,
// #freeExchangeIdFor); the bridge does so for the exchanges it keeps a
// table of — the ones it opens on a secure session for BDX and Invoke
// ([Bridge.openInitiatedExchange]; review II, R2-P2-ctr-03).
func (b *Bridge) nextOutboundExchangeID() datatype.ExchangeID {
	return datatype.ExchangeID(b.outboundExchangeID.Add(1)) //nolint:gosec // G115: the truncation to 16 bits is the wrap past 0xFFFF to 0
}

// sendReportChunksNotify splits report into per-datagram chunks and ships
// them in order on target's exchange, returning the MRP counter of
// every chunk that was tracked (empty when the bridge sends
// best-effort). All chunks but the last carry MoreChunkedMessages
// (Matter §10.7.3.2), which [chunkReportData] stamps.
//
// Chunking is not optional on any ReportData path: the UDP listener
// rejects a datagram above its size cap outright, and the subscription
// engine has already drained and cleared the dirty set / event queue
// by the time a reporter runs — an oversized report therefore loses
// every change it carried, with no re-queue behind it. matter.js runs
// ongoing updates through the same chunking messenger as the initial
// report
// (packages/protocol/src/interaction/InteractionMessenger.ts:484
// sendDataReport at effbe2151).
//
// Like [Bridge.streamInitialReportChunks] it waits for the peer's IM
// StatusResponse to each chunk but the last before sending the next — the
// Matter chunking handshake (§10.2.3), and what matter.js does for an
// ongoing report too (InteractionMessenger.ts sendDataReport →
// waitForSuccess). It used to send every chunk back to back to keep the
// engine's tick goroutine free; a controller that is still waiting for
// the ack of its StatusResponse to chunk N then drops chunk N+1 ("Dropping
// message without piggyback ack when we are waiting for an ack"), and with
// it every change that chunk carried. The CHIP Python harness lost a dozen
// attribute reports to it (TC-IDM-4.3 step 10). A single-chunk report — the
// common case — still does not wait: its StatusResponse is consumed by the
// subscription's own report bookkeeping.
//
// With armFinal it also arms the wait for the peer's StatusResponse to the last chunk just
// before that chunk goes out and returns it as finalWait — the waits for
// the chunks before it are this loop's own, on the same key, so arming the
// final wait up front would have the first of them replace and close it.
// A failed send disarms it.
func (b *Bridge) sendReportChunksNotify(target subTarget, report im.ReportData, armFinal bool) (counters []datatype.MessageCounter, finalWait <-chan statusAnswer, err error) {
	limits := b.chunkLimitsFor(target.src, target.sessionID)
	chunks, err := chunkReportData(b.logger, report, limits.budget, limits.hardCap)
	if err != nil {
		debugReplyError(b.logger, "chunk_ongoing_report", target.src, err)
		return nil, nil, err
	}
	target.trace.noteChunks(len(chunks))
	counters = make([]datatype.MessageCounter, 0, len(chunks))
	ourRole := !target.peerInitiator
	op := "subscribe.ongoing"
	if target.flush {
		op = "subscribe.flush"
	}
	leg := chunkLeg{
		op: op, src: target.src,
		sessionID: target.sessionID, exchangeID: target.exchangeID, role: ourRole, opcode: im.OpcodeReportData,
		send: func(i int, body []byte) (datatype.MessageCounter, error) {
			if i > 0 {
				// Chunk N+1 piggybacks the ack of the peer's StatusResponse
				// to chunk N. chip's ReliableMessageMgr drops it otherwise
				// ("Dropping message without piggyback ack when we are
				// waiting for an ack") — the same rule a reply's chunks
				// honour ([Bridge.replyChunkLeg]). matter.js gets it for
				// free: its MessageExchange piggybacks the pending ack on
				// the next send (packages/protocol/src/protocol/MessageExchange.ts:725-730
				// at effbe2151, the pending ack taken for the message).
				target = b.piggybackOwedAck(target, ourRole)
			}
			return b.sendUnsolicitedIM(target, im.OpcodeReportData, body)
		},
		abort: target.abort,
	}
	if target.flush {
		leg.timeout = flushStatusResponseTimeout
	}
	for i, chunk := range chunks {
		body, err := EncodeReportData(chunk)
		if err != nil {
			debugReplyError(b.logger, "encode_ongoing_report", target.src, err)
			return nil, nil, err
		}
		wait := chunkNoWait
		switch {
		case chunk.MoreChunkedMessages:
			wait = chunkWaitHere
		case armFinal:
			// The last chunk's answer is awaited too, by the caller:
			// matter.js's sendDataReportMessage waits for the Success to
			// every chunk it sends, the last included — Millis(500) for a
			// closed subscription's report (packages/protocol/src/
			// interaction/InteractionMessenger.ts:813-858, :858 at
			// effbe2151). Armed before the send, so the answer cannot land
			// before the waiter exists.
			wait = chunkWaitCaller
		}
		res, err := b.sendChunk(leg, i, body, chunk, wait)
		if !res.sent {
			return nil, nil, err
		}
		if res.counter != 0 {
			counters = append(counters, res.counter)
		}
		if err != nil {
			return counters, nil, err
		}
		finalWait = res.armed
	}
	return counters, finalWait, nil
}

// sendInitiatedReportArmed ships report on a **fresh bridge-initiated
// exchange** instead of reusing the commissioner's Subscribe exchange.
// Use this for ongoing subscribe reports (matter.js's
// ServerSubscription.#sendUpdateMessage pattern,
// packages/node/src/node/server/ServerSubscription.ts:931-938 at
// effbe2151). Every
// chunk of one report rides the same exchange — a chunk sequence is a
// single IM transaction. Returns the allocated exchange ID so the
// caller can correlate the signalStatusResponseRX call back into the
// per-subscription state machine.
//
// Background: ongoing reports on the original Subscribe exchange are
// MRP-ACKed by Apple at the SecureChannel layer but never elicit the
// IM StatusResponse the spec mandates for non-empty ReportData
// (§8.6.1). Empirically Apple's HMOutlet projection trusts ongoing
// state-change reports only after the StatusResponse handshake
// completes, so reusing the Subscribe exchange leaves external state
// changes invisible in the UI. Opening a fresh exchange triggers the
// full IM handshake on Apple's side. matter.js handles the parallel
// "subscription stays alive across exchanges" expectation via the
// negotiated SubscriptionID — which matches the commissioner's
// expectation regardless of which exchange carries the report.
//
// With arm it also arms the wait for the peer's StatusResponse to the report's
// last chunk on the fresh exchange, just before that chunk goes out
// ([Bridge.sendReportChunksNotify] armFinal), so the answer cannot land
// before the waiter exists; the caller receives on wait through
// [Bridge.awaitFlushedReport], which disarms it. A failed send disarms
// it here.
func (b *Bridge) sendInitiatedReportArmed(target subTarget, report im.ReportData, arm bool) (counters []datatype.MessageCounter, exchangeID datatype.ExchangeID, wait <-chan statusAnswer, err error) {
	if r, ok := target.src.(*foreignRoute); ok {
		return b.sendForeignReport(r, target, report, arm)
	}
	freshExchangeID := b.nextOutboundExchangeID()
	freshTarget := target
	freshTarget.exchangeID = freshExchangeID
	// Set peerInitiator=false so sendUnsolicitedIM's
	// `Initiator: !target.peerInitiator` evaluates to true — we are the
	// exchange initiator on this fresh exchange.
	freshTarget.peerInitiator = false
	// A chunk the peer leaves unanswered fails the send here, through the
	// wait for its StatusResponse, and the reporter counts the failed
	// update; it is no peer loss (noteReportUndelivered).
	counters, wait, err = b.sendReportChunksNotify(freshTarget, report, arm)
	if err != nil {
		if arm {
			b.disarmStatusResponseWait(target.sessionID, freshExchangeID, true)
		}
		return nil, 0, nil, err
	}
	return counters, freshExchangeID, wait, nil
}

// flushStatusResponseTimeout bounds the wait for the peer's answer to a
// report flushed while its fabric leaves — each chunk and the report as a
// whole. matter.js's flushing subscription is already closed
// (ServerSubscription.ts:796-808 #close: :837-846 #markClosed sets
// #isClosed, then :853-873 #cancel flushes), so its DataReport goes out
// with `waitForAck: !this.#isClosed` = false (:957, :972), and
// sendDataReportMessage then waits `Millis(500)` for the Success instead
// of the MRP-derived bound (InteractionMessenger.ts:813-860, the timeout
// at :858; all at effbe2151). The bound does not depend on the transport, as
// matter.js's does not.
const flushStatusResponseTimeout = 500 * time.Millisecond

// awaitFlushedReport waits for the peer's StatusResponse to a flushed
// report — one sent while its fabric leaves, before the fabric's
// sessions close — so the peer has taken the report before the
// CloseSession follows it: a CloseSession overtaking the report leaves
// the report on a session the peer no longer knows, and the Leave in it
// never arrives. matter.js's flush awaits the update it triggered
// (ServerSubscription.ts:773-783 at effbe2151, #flush awaits
// #currentUpdatePromise) and the update awaits the answer to each
// DataReport (InteractionMessenger.ts:813-860, sendDataReportMessage
// ends in waitForSuccess). The wait ends with the answer, with ctx, or
// after [flushStatusResponseTimeout]; the answer's standalone ack goes
// out at once, as for a StatusResponse no chunk loop waited for
// (receive_dispatch's absorbStatusResponse). It returns the answer and
// whether one came.
func (b *Bridge) awaitFlushedReport(ctx context.Context, op string, sessionID datatype.SessionID, exchangeID datatype.ExchangeID, wait <-chan statusAnswer) (answer statusAnswer, answered bool) {
	timeout := flushStatusResponseTimeout
	timer := b.clk().NewTimer(timeout)
	defer timer.Stop()
	defer b.disarmStatusResponseWait(sessionID, exchangeID, true)
	select {
	case answer, answered = <-wait:
		b.expediteDuplicateAck(sessionID, exchangeID, true)
		b.runAckPumpOnce(b.clk().Now())
		b.logger.DebugContext(ctx, "matter.tx."+op+".flush_answered",
			slog.Int("exchange_id", int(exchangeID)),
			slog.String("status", answer.status.String()),
			slog.Bool("undecodable", answer.undecodable))
	case <-ctx.Done():
		b.logger.DebugContext(ctx, "matter.tx."+op+".flush_abandoned",
			slog.Int("exchange_id", int(exchangeID)),
			slog.Any("err", ctx.Err()))
	case <-timer.C():
		b.logger.DebugContext(ctx, "matter.tx."+op+".flush_unanswered",
			slog.Int("exchange_id", int(exchangeID)),
			slog.String("timeout", timeout.String()))
	}
	return answer, answered
}

// piggybackOwedAck returns target with the ack the bridge owes the peer on
// target's exchange attached, discharging the obligation so the ack pump
// does not also send it standalone. target is returned unchanged when
// nothing is owed or no tracker is wired.
func (b *Bridge) piggybackOwedAck(target subTarget, ourRole bool) subTarget {
	if counter, ok := b.takeOwedAck(target.sessionID, target.exchangeID, ourRole); ok {
		target.hasAck = true
		target.ackCounter = counter
	}
	return target
}

func (b *Bridge) sendUnsolicitedIM(target subTarget, opcode uint8, payload []byte) (datatype.MessageCounter, error) {
	b.load.imSent.Add(1)
	b.countIMRun(contract.MetricIMSent, target.sessionID, false)
	b.mu.RLock()
	listener := b.listener
	sessions := b.sessions
	tracker := b.outboundReliable
	b.mu.RUnlock()
	// Route to the address the peer most recently used on this session
	// with a new message counter, not the one frozen into the target at
	// Subscribe time: a controller whose source address rotates
	// mid-session keeps authenticating from the new one. matter.js adopts
	// the address of a non-duplicate initiator message that opens a new
	// exchange ("the new message wins", ExchangeManager.ts:474-480 at
	// effbe2151) and opens each report's exchange on the subscription's
	// session (ServerSubscription.ts:557, :938); this module moves the
	// route on every new counter, connectedhomeip's rule (the route
	// comment in receive.go; by_design BD-chip-SessionRouteByNewCounter).
	dest := b.currentPeerAddr(target.sessionID, target.src)
	if listener == nil && !isConnRoute(dest) {
		return 0, ErrUnsolicitedListenerMissing
	}
	// Over a reliable connection MRP is off: no R flag, no piggybacked
	// acknowledgement (matter.js MessageExchange.ts:665, :685-691).
	usesMRP := routeUsesMRP(dest)

	// sendUnsolicitedIM is the low-level primitive that ships an IM
	// datagram on whichever exchange the caller has prepared in `target`.
	// sendReportChunksNotify is the caller; both ongoing reporters
	// (attributes and events) and the flush reach it through
	// sendInitiatedReportArmed, which forges a fresh bridge-opened exchange
	// (target.peerInitiator=false → Initiator=true). A target with peerInitiator=true would answer on
	// the peer-opened exchange instead — only meaningful while that
	// exchange is still open on the peer's side.
	respProto := message.ProtocolHeader{
		Initiator:  !target.peerInitiator, // caller picks via target.peerInitiator
		Opcode:     opcode,
		ExchangeID: target.exchangeID,
		ProtocolID: im.InteractionModelProtocolID,
		// NeedsAck only when the bridge can track the obligation;
		// without a tracker the peer would block on a reply that
		// nothing rebroadcasts on loss.
		NeedsAck: tracker != nil && usesMRP,
	}
	if target.hasAck && usesMRP {
		respProto.HasAck = true
		respProto.AckCounter = target.ackCounter
	}
	body, err := payloadBytes(respProto, payload)
	if err != nil {
		return 0, err
	}

	respHdr := message.Header{
		SessionID: target.sessionID,
	}
	if target.hasPeerSourceNodeID {
		respHdr.DestSize = message.DestNodeID
		respHdr.DestNodeID = uint64(target.peerSourceNodeID)
	}

	var datagram []byte
	var counter datatype.MessageCounter
	if target.sessionID == 0 {
		counter = b.nextUnsecuredCounter()
		respHdr.MessageCounter = counter
		if datagram, err = packetBytes(respHdr, body); err != nil {
			return 0, err
		}
	} else {
		if sessions == nil {
			return 0, ErrUnsolicitedSessionMissing
		}
		sess, ok := sessions.Lookup(target.sessionID)
		if !ok {
			return 0, ErrUnsolicitedSessionMissing
		}
		// Stamp the peer's SessionID so their inbound table resolves;
		// see [Bridge.sendReply] for the parallel rationale.
		if peerID := sess.PeerSessionID(); peerID != 0 {
			respHdr.SessionID = peerID
		}
		enc, err := b.encryptSecureOutbound(sess, target.sessionID, &respHdr, body)
		if err != nil {
			return 0, fmt.Errorf("%w: %w", ErrUnsolicitedEncrypt, err)
		}
		// Encrypt allocates the message counter from the session's
		// Tx counter — read it back from the encoded header so the
		// retransmit tracker stores the canonical value.
		counter = respHdr.MessageCounter
		if datagram, err = packetBytes(respHdr, enc.Ciphertext); err != nil {
			return 0, err
		}
	}

	// Tracked before it is sent, so an ack handled before Send returns is
	// not lost (bridge/reply.go sendReplyReliable). A flushed report
	// ([subTarget.flush]) still asks for the ack but is sent once: no
	// retransmission, no ack wait — matter.js's `disableMrpLogic`
	// (packages/protocol/src/protocol/MessageExchange.ts:799-819 at
	// effbe2151: no retransmission timer and no ack promise for it), which
	// sendDataReportMessage sets for a closed subscription's report
	// (InteractionMessenger.ts:813-858, `disableMrpLogic: !waitForAck`).
	// The peer's ack then finds no
	// entry, a no-op ([outboundReliableTracker.Ack]).
	track := tracker != nil && respProto.NeedsAck && !target.flush
	if track {
		// Not sent while an earlier message of the exchange waits for its
		// acknowledgement ([outboundReliableTracker.TrackOnExchange]; hs 4b).
		if err := tracker.TrackOnExchange(counter, target.sessionID, target.exchangeID, !target.peerInitiator, datagram, dest, b.clk().Now()); err != nil {
			return 0, err
		}
	}
	if err := b.sendRouted(listener, dest, target.sessionID, datagram); err != nil {
		if track {
			tracker.Untrack(target.sessionID, counter)
		}
		return 0, err
	}
	if track {
		return counter, nil
	}
	return 0, nil
}

// unskippedChangedPaths drops from a report's changed paths each concrete
// path the subscription covers only through wildcard paths whose
// WildcardPathFlags skip it, so a change report omits what the priming
// report omitted (matter.js builds every report through
// AttributeReadResponse, packages/protocol/src/action/server/
// AttributeReadResponse.ts:149-197). A wildcard changed path is left to
// [Bridge.readAuthorizedResults].
func (b *Bridge) unskippedChangedPaths(ctx context.Context, dispatcher im.Dispatcher, sub *subscription.Subscription, paths []im.ConcreteAttributePath) []im.ConcreteAttributePath {
	flagged := false
	for _, sp := range sub.AttributePaths {
		if sp.WildcardPathFlags != 0 {
			flagged = true
			break
		}
	}
	if !flagged {
		return paths
	}
	qctx := im.WithElementQualities(ctx, specElementQualities{})
	// A flagged path with a WildcardFilterConfigurationVersion reads the
	// node's ConfigurationVersion each time its flags are asked; one
	// report asks once per (changed path × covering subscribed path), so
	// the reads are taken once per report (review II, R2-P6-bound-0565).
	reads := &reportReads{Dispatcher: dispatcher}
	out := make([]im.ConcreteAttributePath, 0, len(paths))
	for _, p := range paths {
		if !p.HasEndpoint || !p.HasCluster || !p.HasAttribute {
			out = append(out, p)
			continue
		}
		for _, sp := range sub.AttributePaths {
			if subscribedPathCovers(sp, p) && !im.WildcardPathFlagsSkip(qctx, reads, contract.SubjectOf(ctx), sp, p) {
				out = append(out, p)
				break
			}
		}
	}
	return out
}

// reportReads is a dispatcher whose reads are taken once for the one
// report it serves: a second read of a path answers the first's results.
// One goroutine uses it, for one report's path filter.
type reportReads struct {
	im.Dispatcher
	reads map[im.ConcreteAttributePath][]im.ReadResult
}

var _ im.Dispatcher = (*reportReads)(nil)

func (r *reportReads) Read(ctx context.Context, subject contract.Subject, path im.ConcreteAttributePath) []im.ReadResult {
	if res, ok := r.reads[path]; ok {
		return res
	}
	res := r.Dispatcher.Read(ctx, subject, path)
	if r.reads == nil {
		r.reads = make(map[im.ConcreteAttributePath][]im.ReadResult)
	}
	r.reads[path] = res
	return res
}

// subscribedPathCovers reports whether the subscribed (possibly wildcard)
// path covers the concrete path p.
func subscribedPathCovers(sp, p im.ConcreteAttributePath) bool {
	return (!sp.HasEndpoint || sp.Endpoint == p.Endpoint) &&
		(!sp.HasCluster || sp.Cluster == p.Cluster) &&
		(!sp.HasAttribute || sp.Attribute == p.Attribute)
}
