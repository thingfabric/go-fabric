// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/protocol/src/action/client/InputChunk.ts (matter.js) — pin lifts are followed function by function.

package interaction

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"unsafe"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/schema"
	"thingfabric.dev/go-fabric/tlv"
)

// AttributeData is one attribute value of a report.
type AttributeData struct {
	// Path is the attribute's concrete path (node, endpoint, cluster,
	// attribute; no list index).
	Path im.ConcreteAttributePath
	// DataVersion is the cluster's data version the report stated for the
	// value, nil when it stated none; 0 is a version like any other. A
	// conforming node always states one (Core §8.9.2.8). A value without one
	// can back neither a conditional write nor a DataVersionFilter. Each
	// AttributeData has its own. matter.js reads an absent version as 0
	// (dataVersion, InputChunk.ts:318-319 at 2fc8945be).
	DataVersion *datatype.DataVersion
	// Value is the value as a node tree; a list reassembled from its chunks.
	Value spec.Node
}

// AttributeStatus is one attribute status of a report.
type AttributeStatus struct {
	Path          im.ConcreteAttributePath
	Status        contract.Status
	ClusterStatus *uint8
}

// EventData is one event of a report — matter.js ReadResult.EventValue as
// InputChunk.ts:417-478 builds it.
type EventData struct {
	Path     im.ConcreteEventPath
	Number   datatype.EventNumber
	Priority im.EventPriority
	// Timestamp is the lossy convenience of InputChunk.ts:452-453: the
	// epoch timestamp, else the system one, else the delta epoch one, else
	// the delta system one, else 0.
	Timestamp uint64
	// ResolvedTimestamp is when the event happened, in milliseconds of the
	// clock its timestamp names, the epoch's or the peer's since boot. A
	// delta is added to the ResolvedTimestamp of its predecessor in the
	// message. Nil says the time is not known: the event has no timestamp, or
	// a delta whose predecessor has none on that clock. Mirrors matter.js
	// ReadResult.EventValue.resolvedTimestamp (ReadResult.ts:78-88 at
	// 2fc8945be).
	ResolvedTimestamp *uint64
	// The four timestamps as the event carried them, nil when absent.
	EpochTimestamp       *uint64
	SystemTimestamp      *uint64
	DeltaEpochTimestamp  *uint64
	DeltaSystemTimestamp *uint64
	// Value is the event's data, HasValue false when it carried none.
	Value    spec.Node
	HasValue bool
}

// EventStatus is one event status of a report.
type EventStatus struct {
	Path          im.ConcreteEventPath
	Status        contract.Status
	ClusterStatus *uint8
}

// Report is the data of a read or of one subscription report, its chunks
// merged.
type Report struct {
	// SubscriptionID is the report's subscription id, 0 for a read's
	// report: the first chunk's — matter.js hands each chunk's DataReport,
	// subscriptionId included, to InputChunk (action/client/InputChunk.ts:169-172)
	// and the handler reads the id off the initial report
	// (ClientSubscriptionHandler.ts:77) at 2fc8945be.
	SubscriptionID uint32
	// Session is the session the report arrived over — the exchange's
	// session matter.js takes the peer from and hands to reportStarted
	// (ClientSubscriptionHandler.ts:89, :112-114).
	Session *exchange.Session
	// Version is the profile of the Matter version the peer's data is
	// described in ([PeerVersion] of Session): [Report.Values] hands its
	// definition on.
	Version *schema.VersionProfile
	// Attributes are the attribute values, in report order; [Report.Values]
	// collects one cluster's for the generated <cluster>def.StateFrom.
	Attributes []AttributeData
	// Statuses are the attribute paths answered with a status in place of
	// a value (an unsupported attribute, an access refusal).
	Statuses []AttributeStatus
	// Events are the event records, in report order.
	Events []EventData
	// EventStatuses are the event paths answered with a status.
	EventStatuses []EventStatus
}

// Values returns the values the report carries for one cluster of one
// endpoint, by attribute id — the input of a generated
// <cluster>def.StateFrom. A later value of an attribute replaces an
// earlier one; a report without the cluster gives empty values. The values
// carry the cluster's definition of the report's Version.
func (r *Report) Values(endpoint datatype.EndpointNumber, cluster datatype.ClusterID) spec.AttributeValues {
	v := spec.AttributeValues{Nodes: map[datatype.AttributeID]spec.Node{}}
	if r == nil {
		return v
	}
	v.Cluster = spec.DefinitionsOf(r.Version).Cluster(cluster)
	for i := range r.Attributes {
		if a := &r.Attributes[i]; a.Path.Endpoint == endpoint && a.Path.Cluster == cluster {
			v.Nodes[a.Path.Attribute] = a.Value
		}
	}
	return v
}

// Value returns the value the report carries for the attribute.
func (r *Report) Value(endpoint datatype.EndpointNumber, cluster datatype.ClusterID, attribute datatype.AttributeID) (spec.Node, bool) {
	for i := range r.Attributes {
		if a := &r.Attributes[i]; a.Path.Endpoint == endpoint && a.Path.Cluster == cluster && a.Path.Attribute == attribute {
			return a.Value, true
		}
	}
	return spec.Node{}, false
}

// Empty reports whether the report carries no attribute or event entry.
func (r *Report) Empty() bool {
	return len(r.Attributes) == 0 && len(r.Statuses) == 0 && len(r.Events) == 0 && len(r.EventStatuses) == 0
}

// errMalformedEntry is an entry InputChunk skips (UnexpectedDataError,
// InputChunk.ts:236-239, :321-329, :361-364).
var errMalformedEntry = errors.New("interaction: malformed report entry")

// resolvedPath is InputChunk's ResolvedAttributePath (InputChunk.ts:144-150).
type resolvedPath struct {
	path       im.ConcreteAttributePath
	version    datatype.DataVersion
	hasVersion bool
}

// assembler is InputChunk (action/client/InputChunk.ts:169-498 at
// 2fc8945be) with the leftover list one read or report keeps across its
// chunks (ClientInteraction.ts:349-355, :1413-1419;
// ClientSubscriptionHandler.ts:175-202).
type assembler struct {
	report   *Report
	leftover []im.AttributeReport
	log      *slog.Logger
	chunks   int
}

// newAssembler collects a report that arrives over session.
func newAssembler(session *exchange.Session, log *slog.Logger) *assembler {
	return &assembler{report: &Report{Session: session, Version: PeerVersion(session)}, log: log}
}

// PeerVersion is the Matter version the data of session's peer is described
// in ([schema.VersionProfileNearest]), from the SpecificationVersion the peer
// states in the session parameters. A nil session is a peer that stated none.
func PeerVersion(session *exchange.Session) *schema.VersionProfile {
	if session == nil {
		return schema.VersionProfileNearest(0)
	}
	return schema.VersionProfileNearest(session.Parameters().SpecificationVersion)
}

// modelOf is the version whose model says how a request for an element is
// sent: the peer's when has says it knows the element, else the newest served
// one that does. What a host asks for is sent whatever the peer's version; an
// element of a newer version is timed, or large, as that version states it.
func modelOf(peer *schema.VersionProfile, has func(*schema.VersionProfile) bool) *schema.VersionProfile {
	if has(peer) {
		return peer
	}
	for _, p := range slices.Backward(schema.VersionProfiles()) {
		if has(p) {
			return p
		}
	}
	return peer
}

// commandModel is [modelOf] a request command.
func commandModel(peer *schema.VersionProfile, cluster datatype.ClusterID, command datatype.CommandID) *schema.VersionProfile {
	return modelOf(peer, func(p *schema.VersionProfile) bool { _, ok := p.CommandName(cluster, command); return ok })
}

// add takes one DataReport chunk — InputChunk (InputChunk.ts:169-175 at 2fc8945be): the attributes,
// then the events.
func (a *assembler) add(rd *im.ReportData) {
	if a.chunks == 0 && rd.HasSubscription {
		a.report.SubscriptionID = rd.SubscriptionID
	}
	a.chunks++
	a.emitAttributes(rd)
	a.emitEvents(rd)
}

// group is AttributeDataGroup (InputChunk.ts:152-156 at 2fc8945be).
type group struct {
	path       resolvedPath
	hasVersion bool
	version    datatype.DataVersion
	entries    []*im.AttributeReport
}

// emitAttributes is InputChunk.ts:177-254: the leftover of the previous
// chunk first; adjacent data entries of one path form a group; tag
// compression resolves against the last complete path; a malformed entry
// is skipped; a group at the end of a chunk with more to come that may
// continue is kept for the next chunk.
func (a *assembler) emitAttributes(rd *im.ReportData) {
	attrs := make([]im.AttributeReport, 0, len(a.leftover)+len(rd.Reports))
	attrs = append(attrs, a.leftover...)
	attrs = append(attrs, rd.Reports...)
	a.leftover = nil
	if len(attrs) == 0 {
		return
	}
	var last *resolvedPath
	var g *group
	for i := range attrs {
		entry := &attrs[i]
		if !entry.IsStatus {
			resolved, err := resolvePath(entry, last)
			if err != nil {
				a.log.Warn("matter.controller.interaction.malformed_attribute_entry", slog.Any("err", err))
				continue
			}
			// InputChunk.ts:198-204: a compressed entry without a version takes the
			// last path's.
			if entry.TagCompression && !entry.HasDataVersion && last != nil && last.hasVersion {
				entry.DataVersion, entry.HasDataVersion = last.version, true
			}
			if !entry.TagCompression {
				last = &resolvedPath{path: resolved.path, version: entry.DataVersion, hasVersion: entry.HasDataVersion}
			}
			if g != nil && !samePath(g.path.path, resolved.path) {
				a.flush(g)
				g = nil
			}
			if g == nil {
				g = &group{path: resolved, hasVersion: entry.HasDataVersion, version: entry.DataVersion}
			} else if !g.hasVersion {
				g.version, g.hasVersion = entry.DataVersion, entry.HasDataVersion
			}
			g.entries = append(g.entries, entry)
			continue
		}
		resolved, err := resolvePath(entry, last)
		if err != nil {
			a.log.Warn("matter.controller.interaction.malformed_attribute_entry", slog.Any("err", err))
			continue
		}
		if !entry.TagCompression {
			next := resolvedPath{path: resolved.path}
			if last != nil {
				next.version, next.hasVersion = last.version, last.hasVersion
			}
			last = &next
		}
		// A SUCCESS status carries nothing for the consumer: it is dropped
		// after its path took part in tag compression and before the open
		// group is flushed, so it neither reaches the report nor splits a
		// chunked list. Mirrors matter.js
		// packages/protocol/src/action/client/InputChunk.ts:224-229 (at
		// 2fc8945be).
		if entry.Status.Status == contract.StatusSuccess {
			a.log.Debug("matter.controller.interaction.success_status_ignored",
				slog.Uint64("endpoint", uint64(resolved.path.Endpoint)),
				slog.Uint64("cluster", uint64(resolved.path.Cluster)),
				slog.Uint64("attribute", uint64(resolved.path.Attribute)))
			continue
		}
		if g != nil {
			a.flush(g)
			g = nil
		}
		s := AttributeStatus{Path: resolved.path, Status: entry.Status.Status}
		if entry.Status.HasClusterStatus {
			cs := entry.Status.ClusterStatus
			s.ClusterStatus = &cs
		}
		a.report.Statuses = append(a.report.Statuses, s)
	}
	// InputChunk.ts:242-250: a group that may continue waits for the next chunk.
	if g != nil && rd.MoreChunkedMessages && mayContinueInNextReport(g.entries[len(g.entries)-1]) {
		for _, e := range g.entries {
			a.leftover = append(a.leftover, *e)
		}
		return
	}
	if g != nil {
		a.flush(g)
	}
}

// resolvePath is InputChunk.ts:261-282: a compressed path takes the
// missing fields of the last one (an error without one); an uncompressed
// path must name endpoint, cluster and attribute. The entry's path is
// completed in place, as matter.js mutates it.
func resolvePath(entry *im.AttributeReport, last *resolvedPath) (resolvedPath, error) {
	p := &entry.Path
	if entry.TagCompression {
		if last == nil {
			return resolvedPath{}, fmt.Errorf("%w: a compressed path follows none it could complete", errMalformedEntry)
		}
		if !p.HasNode && last.path.HasNode {
			p.Node, p.HasNode = last.path.Node, true
		}
		if !p.HasEndpoint {
			p.Endpoint, p.HasEndpoint = last.path.Endpoint, true
		}
		if !p.HasCluster {
			p.Cluster, p.HasCluster = last.path.Cluster, true
		}
		if !p.HasAttribute {
			p.Attribute, p.HasAttribute = last.path.Attribute, true
		}
	} else if !p.HasEndpoint || !p.HasCluster || !p.HasAttribute {
		return resolvedPath{}, fmt.Errorf("%w: an uncompressed path lacks its endpoint, cluster or attribute", errMalformedEntry)
	}
	out := im.ConcreteAttributePath{
		Node: p.Node, HasNode: p.HasNode,
		Endpoint: p.Endpoint, Cluster: p.Cluster, Attribute: p.Attribute,
		HasEndpoint: true, HasCluster: true, HasAttribute: true,
	}
	return resolvedPath{path: out}, nil
}

// samePath is InputChunk.ts:284-291.
func samePath(a, b im.ConcreteAttributePath) bool {
	return a.HasNode == b.HasNode && a.Node == b.Node && a.Endpoint == b.Endpoint && a.Cluster == b.Cluster && a.Attribute == b.Attribute
}

// mayContinueInNextReport is InputChunk.ts:293-298: a list action (a list
// index) or a value that is an array.
func mayContinueInNextReport(entry *im.AttributeReport) bool {
	if entry.Path.HasListIndex {
		return true
	}
	n, ok := entry.Value.Value.(spec.Node)
	return ok && n.El.Type == tlv.TypeArray
}

// flush is flushDataGroup / decodeAttributeGroup (InputChunk.ts:256-259,
// :300-330) without a schema — decodeUnknownAttributeValue
// (interaction/AttributeDataDecoder.ts:347-365): one entry without a list
// index is the value; otherwise the chunks build an array
// (ArraySchema.decodeFromChunkedArray, types/src/tlv/TlvArray.ts:137-161).
// A group that cannot be decoded is skipped.
func (a *assembler) flush(g *group) {
	value, err := decodeGroup(g.entries)
	if err != nil {
		a.log.Warn("matter.controller.interaction.malformed_attribute",
			slog.Int("endpoint", int(g.path.path.Endpoint)), slog.Uint64("cluster", uint64(g.path.path.Cluster)),
			slog.Uint64("attribute", uint64(g.path.path.Attribute)), slog.Any("err", err))
		return
	}
	version, hasVersion := g.version, g.hasVersion
	if best, ok := bestDuplicate(g.entries); ok {
		version, hasVersion = best.DataVersion, best.HasDataVersion
	}
	data := AttributeData{Path: g.path.path, Value: value}
	if hasVersion {
		data.DataVersion = new(version)
	}
	a.report.Attributes = append(a.report.Attributes, data)
}

func decodeGroup(entries []*im.AttributeReport) (spec.Node, error) {
	nodeOf := func(e *im.AttributeReport) spec.Node {
		n, _ := e.Value.Value.(spec.Node)
		n.El.Tag = tlv.AnonymousTag()
		return n
	}
	if len(entries) == 1 && !entries[0].Path.HasListIndex {
		return nodeOf(entries[0]), nil
	}
	if entries[0].Path.HasListIndex {
		return spec.Node{}, fmt.Errorf("%w: the first chunk of a list needs no list index", errMalformedEntry)
	}
	if best, ok := bestDuplicate(entries); ok {
		return nodeOf(best), nil
	}
	var list spec.Node
	for _, e := range entries {
		n := nodeOf(e)
		idx := int(e.Path.ListIndex)
		switch {
		case !e.Path.HasListIndex:
			// No list index replaces the whole list.
			if n.El.Type != tlv.TypeArray {
				return spec.Node{}, fmt.Errorf("%w: a list chunk that is not an array", errMalformedEntry)
			}
			list = n
		case e.Path.ListAppend:
			list.Children = append(list.Children, n)
		case n.El.Type == tlv.TypeNull || n.El.IsNull:
			// A null element removes the entry at the index; past the end
			// it removes nothing. Mirrors matter.js
			// packages/types/src/tlv/TlvArray.ts:153-154 (splice).
			if idx < len(list.Children) {
				list.Children = append(list.Children[:idx], list.Children[idx+1:]...)
			}
		case idx < len(list.Children):
			list.Children[idx] = n
		case idx == len(list.Children):
			// Setting the index at the list's length grows the list by one.
			// Mirrors matter.js packages/types/src/tlv/TlvArray.ts:156-157
			// (currentValue[listIndex] = …); an index past the length would
			// leave a hole, which a node list has no form for.
			list.Children = append(list.Children, n)
		default:
			return spec.Node{}, fmt.Errorf("%w: list index %d past the list", errMalformedEntry, e.Path.ListIndex)
		}
	}
	return list, nil
}

// bestDuplicate picks, among several entries of one path none of which
// is a list action or an array, the one with the highest data version —
// the first of them on a tie. Mirrors matter.js
// packages/protocol/src/interaction/AttributeDataDecoder.ts:310-344
// (decodeAttributeValueWithSchema for an attribute that is no list); the
// schema-blind assembler takes "no list" from the values' TLV type. An entry
// without a version comes after every one that states it, 0 included; matter.js
// ranks it as 0 (BD-Matter-Client-ReportVersionPresence).
func bestDuplicate(entries []*im.AttributeReport) (*im.AttributeReport, bool) {
	var best *im.AttributeReport
	for _, e := range entries {
		if e.Path.HasListIndex {
			return nil, false
		}
		if n, _ := e.Value.Value.(spec.Node); n.El.Type == tlv.TypeArray {
			return nil, false
		}
		if best == nil || e.HasDataVersion && (!best.HasDataVersion || e.DataVersion > best.DataVersion) {
			best = e
		}
	}
	return best, true
}

// emitEvents is InputChunk.ts:346-365 with decodeEventValue (:417-478)
// and buildEventStatus (:480) at 2fc8945be: an entry without a complete path is
// skipped. The timestamps of one ReportData message form one chain
// (:350, :354): an event's timestamps are resolved before its path is
// checked, so an entry with an invalid path keeps the chain as matter.js's
// does, and a status entry does not touch it.
func (a *assembler) emitEvents(rd *im.ReportData) {
	var chain eventTimestampChain
	for i := range rd.EventReports {
		ev := &rd.EventReports[i]
		// An entry with neither data nor a status (Received nil) is
		// skipped without touching the chain, as matter.js yields nothing
		// for it (InputChunk.ts:350-360 at 2fc8945be); its missing path
		// drops it below.
		var resolved *uint64
		if !ev.IsStatus && ev.Received != nil {
			resolved = chain.resolve(ev)
		}
		if !ev.Path.HasEndpoint || !ev.Path.HasCluster || !ev.Path.HasEvent {
			a.log.Warn("matter.controller.interaction.malformed_event_entry",
				slog.Int("endpoint", int(ev.Path.Endpoint)), slog.Uint64("cluster", uint64(ev.Path.Cluster)), slog.Uint64("event", uint64(ev.Path.Event)))
			continue
		}
		if ev.IsStatus {
			s := EventStatus{Path: ev.Path, Status: ev.Status.Status}
			if ev.Status.HasClusterStatus {
				cs := ev.Status.ClusterStatus
				s.ClusterStatus = &cs
			}
			a.report.EventStatuses = append(a.report.EventStatuses, s)
			continue
		}
		d := EventData{Path: ev.Path, Number: ev.Number, Priority: ev.Priority, ResolvedTimestamp: resolved}
		if r := ev.Received; r != nil {
			if r.HasEpochTimestamp {
				d.EpochTimestamp = ptr(ev.Timestamp)
			}
			if r.HasSystemTimestamp {
				d.SystemTimestamp = ptr(r.SystemTimestamp)
			}
			if r.HasDeltaEpochTimestamp {
				d.DeltaEpochTimestamp = ptr(r.DeltaEpochTimestamp)
			}
			if r.HasDeltaSystemTimestamp {
				d.DeltaSystemTimestamp = ptr(r.DeltaSystemTimestamp)
			}
			if r.HasData {
				d.Value, d.HasValue = ev.Data.Value.(spec.Node)
			}
		}
		for _, ts := range []*uint64{d.EpochTimestamp, d.SystemTimestamp, d.DeltaEpochTimestamp, d.DeltaSystemTimestamp} {
			if ts != nil {
				d.Timestamp = *ts
				break
			}
		}
		a.report.Events = append(a.report.Events, d)
	}
}

func ptr[T any](v T) *T { return &v }

// eventClock is the clock of an event timestamp.
type eventClock uint8

const (
	clockEpoch eventClock = iota + 1
	clockSystem
)

// eventTimestampChain gives the events of one ReportData message their
// [EventData].ResolvedTimestamp, in order. It keeps the last one resolved
// and its clock, and a delta on that clock is added to it (Matter Core
// §10.7.3.1). An event without a timestamp empties the chain, as does a
// delta that finds it empty or on the other clock. connectedhomeip opens
// every message with an absolute time, so a message starts with an empty
// chain. Mirrors matter.js EventTimestampChain
// (packages/protocol/src/action/client/InputChunk.ts:368-415 at 2fc8945be,
// matter.js #4832); the sum wraps where matter.js's Number arithmetic loses
// precision, both far beyond any real clock.
type eventTimestampChain struct {
	clock eventClock // 0: no prior absolute time
	value uint64
}

// resolve is EventTimestampChain.resolve (InputChunk.ts:382-401): the
// epoch timestamp, else the system one, else the epoch delta, else the
// system delta. ev carries what the decoder read (Received non-nil).
func (c *eventTimestampChain) resolve(ev *im.EventReport) *uint64 {
	r := ev.Received
	switch {
	case r.HasEpochTimestamp:
		return c.advance(clockEpoch, ev.Timestamp)
	case r.HasSystemTimestamp:
		return c.advance(clockSystem, r.SystemTimestamp)
	case r.HasDeltaEpochTimestamp:
		return c.advanceBy(clockEpoch, r.DeltaEpochTimestamp)
	case r.HasDeltaSystemTimestamp:
		return c.advanceBy(clockSystem, r.DeltaSystemTimestamp)
	}
	c.clock = 0
	return nil
}

// advance is InputChunk.ts:403-406.
func (c *eventTimestampChain) advance(clock eventClock, v uint64) *uint64 {
	c.clock, c.value = clock, v
	return ptr(v)
}

// advanceBy is InputChunk.ts:408-414: a delta on the other clock than the
// prior event's resolves to nothing and breaks the chain.
func (c *eventTimestampChain) advanceBy(clock eventClock, delta uint64) *uint64 {
	if c.clock != clock {
		c.clock = 0
		return nil
	}
	return c.advance(clock, c.value+delta)
}

// readAttributeValue keeps a report's value as a node tree.
func readAttributeValue(_ im.ConcreteAttributePath, el tlv.Element, dec *tlv.Decoder) (im.AttributeValue, error) {
	return readNode(el, dec)
}

// readEventValue keeps an event's data as a node tree.
func readEventValue(_ im.ConcreteEventPath, el tlv.Element, dec *tlv.Decoder) (im.AttributeValue, error) {
	return readNode(el, dec)
}

// readNode reads a reported value and marks it as one ([spec.InReport]), so that
// a decoder does not hold it to the model.
func readNode(el tlv.Element, dec *tlv.Decoder) (im.AttributeValue, error) {
	if !el.IsContainer {
		return im.AttributeValue{Value: spec.Received(spec.Node{El: el}, spec.InReport)}, nil
	}
	n, err := spec.InReport.ReadContainer(dec, el)
	return im.AttributeValue{Value: n}, err
}

// decodeReport decodes one ReportData message.
func decodeReport(payload []byte) (*im.ReportData, error) {
	rd, err := im.UnmarshalReportDataTLV(tlv.NewDecoder(payload), readAttributeValue, readEventValue)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrUnexpectedMessage, err)
	}
	return &rd, nil
}

// errStopReports ends readDataReports without an error once the consumer
// answered the chunk itself.
var errStopReports = errors.New("interaction: reports stopped")

// ErrReportTooLarge is the error of a read, subscription report or invoke
// whose chunks would take the report bytes the session's interactions
// hold (their payloads and decoded elements) past their bound ([DefaultMaxReportBytesPerSession],
// [Config].MaxReportBytesPerSession); the peer was answered
// ResourceExhausted and the partial report dropped.
var ErrReportTooLarge = errors.New("interaction: report too large")

// DefaultMaxReportBytesPerSession is how many bytes of report chunks the
// interactions of one session may hold while the rest of their chunks
// arrive: reads, subscription reports and invoke responses together, so
// the 30 exchanges a session may have open do not multiply it. A chunk is
// charged what it holds — its message payload, the struct of each entry
// (an attribute report, an event report, an invoke response entry) and
// [decodedNodeBytes] for every decoded element of its values; on a 64-bit
// platform 96, 48 and 120 bytes — so the bound is one on memory: the heap
// the kept entries hold stays within twice the charge for the shapes
// TestReportChargeBoundsTheHeap measures (values of one-byte elements,
// scalar values, attribute and command statuses). The charge follows the
// decode: while one chunk is decoded its nodes are held uncharged — bounded
// by the message: one of 64 000 bytes, the most a TCP peer sends, that is a list
// of one-byte elements holds about 9 MiB once it is read
// (TestDecodedReportIsOneTree), and while a list grows the slice it grows out of
// as well, per exchange decoding at that moment. The chunk that would pass the
// bound ends its interaction with a StatusResponse ResourceExhausted and
// [ErrReportTooLarge]; the bytes are released when an interaction ends. A peer reaches it only with its own
// interactions: an attribute of a scalar value is charged at most 248 bytes,
// so a wildcard read of some 67 000 such attributes stays below it. 16 MiB
// since the charge counts memory (it was 2 MiB of payload), half of what a
// node's image may hold (controller/client.DefaultMaxImageBytesPerNode),
// which charges the same spec.Node. This module's own rule. matter.js's
// messenger does not collect a read's chunks — it hands each report on as it
// arrives
// (packages/protocol/src/interaction/InteractionMessenger.ts:1038-1075 at
// 2fc8945be) — and accumulates only the chunks of an invoke response,
// without a bound (InteractionMessenger.ts:1294-1317). connectedhomeip's
// ReadClient does not collect a read's chunks either: each ReportData is
// processed as it arrives and each AttributeReportIB handed to the callback
// (src/app/ReadClient.cpp:665, ReadClient.cpp:890, ReadClient.cpp:946 at
// 043d5633), the end reported when no chunk is pending
// (ReadClient.cpp:753-756); only BufferedReadCallback collects, the items of
// one chunked list, one packet buffer each
// (src/app/BufferedReadCallback.cpp:120-134), with no count or byte limit in
// that file. The bound is configurable ([Config].MaxReportBytesPerSession,
// [SubscriptionsConfig].MaxReportBytesPerSession), this its default.
const DefaultMaxReportBytesPerSession = 16 << 20

// assemblies is the report bytes each session's interactions hold.
var assemblies = struct {
	sync.Mutex
	held map[*exchange.Session]int
}{held: map[*exchange.Session]int{}}

// reserveAssembly adds n bytes to what s's interactions hold, false when
// that would pass limit (zero or less is
// [DefaultMaxReportBytesPerSession]).
func reserveAssembly(s *exchange.Session, n, limit int) bool {
	if limit <= 0 {
		limit = DefaultMaxReportBytesPerSession
	}
	assemblies.Lock()
	defer assemblies.Unlock()
	if assemblies.held[s]+n > limit {
		return false
	}
	assemblies.held[s] += n
	return true
}

// releaseAssembly gives back n bytes reserveAssembly took for s.
func releaseAssembly(s *exchange.Session, n int) {
	if n == 0 {
		return
	}
	assemblies.Lock()
	defer assemblies.Unlock()
	if left := assemblies.held[s] - n; left > 0 {
		assemblies.held[s] = left
	} else {
		delete(assemblies.held, s)
	}
}

// decodedNodeBytes is what one decoded TLV element of a value costs while
// an interaction holds it: one spec.Node (unsafe.Sizeof, 120 bytes on a
// 64-bit platform, less on a 32-bit one), the form every attribute value, event datum and
// command field is kept in until the last chunk. A chunk is charged its
// payload and this for every element of its values, so the bound counts
// what is held, not what arrived: a value of one-byte elements holds some
// hundred times its payload. TestReportChargeBoundsTheHeap holds the charge to the heap
// within a factor of two.
const decodedNodeBytes = int(unsafe.Sizeof(spec.Node{}))

// nodeCount is the number of elements in v when it is a decoded value
// (spec.Node), zero otherwise.
func nodeCount(v any) int {
	n, ok := v.(spec.Node)
	if !ok {
		return 0
	}
	return countNodes(n)
}

func countNodes(n spec.Node) int {
	c := 1
	for i := range n.Children {
		c += countNodes(n.Children[i])
	}
	return c
}

// The struct sizes a chunk's entries are charged on top of their values'
// elements: an entry the interaction keeps costs at least its Go struct,
// and a status entry has no value to charge. unsafe.Sizeof, so the 64-bit
// figures (96, 48 and that of im.EventReport) are smaller on a 32-bit
// build.
const (
	attributeEntryBytes = int(unsafe.Sizeof(im.AttributeReport{}))
	eventEntryBytes     = int(unsafe.Sizeof(im.EventReport{}))
	invokeEntryBytes    = int(unsafe.Sizeof(im.InvokeResponseEntry{}))
)

// reportCharge is what a decoded ReportData chunk is charged against the
// report bound: its payload, each attribute and event entry's struct, and
// its values' elements ([decodedNodeBytes]).
func reportCharge(payload []byte, rd *im.ReportData) int {
	nodes := 0
	for i := range rd.Reports {
		if !rd.Reports[i].IsStatus {
			nodes += nodeCount(rd.Reports[i].Value.Value)
		}
	}
	for i := range rd.EventReports {
		nodes += nodeCount(rd.EventReports[i].Data.Value)
	}
	return len(payload) + nodes*decodedNodeBytes +
		len(rd.Reports)*attributeEntryBytes + len(rd.EventReports)*eventEntryBytes
}

// invokeCharge is reportCharge for a decoded InvokeResponse chunk: its
// payload, each entry's struct and its response commands' fields.
func invokeCharge(payload []byte, resp *im.InvokeResponse) int {
	nodes := 0
	for i := range resp.Responses {
		nodes += nodeCount(resp.Responses[i].Response)
	}
	return len(payload) + nodes*decodedNodeBytes + len(resp.Responses)*invokeEntryBytes
}

// holdChunk reserves charge bytes ([reportCharge], [invokeCharge]) of a
// received chunk for the interaction on m, which holds held bytes so far;
// at the bound it answers the peer ResourceExhausted and returns
// [ErrReportTooLarge].
func (m *messenger) holdChunk(ctx context.Context, held *int, charge int) error {
	if reserveAssembly(m.x.Session(), charge, m.maxReport) {
		*held += charge
		return nil
	}
	if err := m.sendStatus(ctx, contract.StatusResourceExhausted); err != nil {
		return fmt.Errorf("%w: %w", ErrReportTooLarge, err)
	}
	return ErrReportTooLarge
}

// readDataReports reads the DataReport chunks of an exchange as matter.js
// IncomingInteractionClientMessenger.readDataReports does
// (interaction/InteractionMessenger.ts:1038-1075 at 2fc8945be): the next
// message must be a ReportData (a StatusResponse error in its place is a
// *StatusError, waitFor :1011-1031); the consumer takes the chunk first; then a
// chunk with more to come is answered with a StatusResponse Success and
// the next one awaited, the last one with a Success unless it suppresses
// the response — sent before the exchange closes, a failure only logged
// (the tracked end message, :1056-1069). A status the peer never
// acknowledged is recorded on m (#sendReportStatus, :1088-1100 at
// 2fc8945be), and so is a continuation chunk that never came: when the wait
// for a chunk after one was taken ends in a
// [*exchange.PeerMessageMissingError], the interruption is chunk-missing
// and the error is returned unchanged (#nextDataReport, :1077-1086; the
// continuation flag, :1039-1042). first, when set, is the chunk
// already received, firstPayload its bytes, held to the report bound as
// every later chunk is — the wait after it is a continuation. A consumer
// returning errStopReports ends the reading with nil and no answer.
func readDataReports(ctx context.Context, log *slog.Logger, m *messenger, first *im.ReportData, firstPayload []byte, consume func(rd *im.ReportData) error) error {
	held := 0
	defer func() { releaseAssembly(m.x.Session(), held) }()
	if first != nil {
		if err := m.holdChunk(ctx, &held, reportCharge(firstPayload, first)); err != nil {
			return err
		}
	}
	rd := first
	continuation := first != nil
	for {
		if rd == nil {
			msg, err := m.nextReport(ctx)
			if err != nil {
				if interruption := waitInterruption(continuation, err); interruption != "" {
					m.reportInterruption = interruption
				}
				return err
			}
			continuation = true
			if rd, err = decodeReport(msg.Payload); err != nil {
				return err
			}
			if err := m.holdChunk(ctx, &held, reportCharge(msg.Payload, rd)); err != nil {
				return err
			}
		}
		// A report read owes its status until it is consumed, unless it
		// suppresses the response (InteractionMessenger.ts:1043-1049 at 2fc8945be).
		m.reportAwaitsStatus = !rd.SuppressResponse || rd.MoreChunkedMessages
		m.reportSubscriptionID = rd.SubscriptionID
		if err := consume(rd); err != nil {
			if errors.Is(err, errStopReports) {
				m.reportAwaitsStatus = false
				return nil
			}
			return err
		}
		// Aborted while the report was processed: its status stays owed,
		// for an abandoned subscribe to answer (ClientSubscribeTest.ts:1245-1274).
		if err := ctx.Err(); err != nil {
			return err
		}
		m.reportAwaitsStatus = false
		if rd.MoreChunkedMessages {
			if err := m.sendReportStatus(ctx, rd); err != nil {
				return err
			}
			rd = nil
			continue
		}
		if !rd.SuppressResponse {
			if err := m.sendReportStatus(context.WithoutCancel(ctx), rd); err != nil {
				log.InfoContext(ctx, "matter.controller.interaction.final_status_failed", slog.Any("err", err))
			}
		}
		return nil
	}
}

// waitInterruption is the interruption a failed wait for a report chunk
// records: chunk-missing when a chunk was taken before (continuation) and
// the wait ended in a [*exchange.PeerMessageMissingError], none otherwise —
// no report at all, or another failure (a [*exchange.PeerUnresponsiveError]
// included). Mirrors matter.js #nextDataReport
// (packages/protocol/src/interaction/InteractionMessenger.ts:1077-1086 at
// 2fc8945be).
func waitInterruption(continuation bool, err error) reportInterruption {
	if continuation && isMessageMissing(err) {
		return reportChunkMissing
	}
	return ""
}

// nextReport is IncomingInteractionClientMessenger.waitFor("DataReport"):
// a StatusResponse in place of the report is a *StatusError, Success
// included, any other message an ErrUnexpectedMessage. Mirrors matter.js
// packages/protocol/src/interaction/InteractionMessenger.ts:1011-1031 at
// 2fc8945be.
func (m *messenger) nextReport(ctx context.Context) (*exchange.Message, error) {
	msg, err := m.x.Next(ctx, exchange.ReceiveOptions{})
	if err != nil {
		return nil, err
	}
	if msg.ProtocolID == im.InteractionModelProtocolID && msg.Opcode == im.OpcodeStatusResponse {
		sr, err := im.UnmarshalStatusResponseTLV(tlv.NewDecoder(msg.Payload))
		if err != nil {
			return nil, fmt.Errorf("%w: StatusResponse: %w", ErrUnexpectedMessage, err)
		}
		return nil, &StatusError{Status: sr.Status, Received: true}
	}
	if msg.ProtocolID != im.InteractionModelProtocolID {
		return nil, fmt.Errorf("%w: protocol 0x%04X", ErrUnexpectedMessage, msg.ProtocolID)
	}
	if msg.Opcode != im.OpcodeReportData {
		return nil, fmt.Errorf("%w: message type 0x%02X, expected 0x%02X", ErrUnexpectedMessage, msg.Opcode, im.OpcodeReportData)
	}
	return msg, nil
}
