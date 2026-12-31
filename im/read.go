// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package im

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/readpass"
	"thingfabric.dev/go-fabric/schema"
	"thingfabric.dev/go-fabric/tlv"
)

// ReadRequestMessage tag numbers (Matter Core Spec §10.7.2).
const (
	tagReadReqAttributeRequests  uint8 = 0
	tagReadReqEventRequests      uint8 = 1
	tagReadReqEventFilters       uint8 = 2
	tagReadReqFabricFiltered     uint8 = 3
	tagReadReqDataVersionFilters uint8 = 4
)

// ReportDataMessage tag numbers (Matter Core Spec §10.7.3).
const (
	tagReportSubscriptionID      uint8 = 0
	tagReportAttributeReports    uint8 = 1
	tagReportEventReports        uint8 = 2
	tagReportMoreChunkedMessages uint8 = 3
	tagReportSuppressResponse    uint8 = 4
)

// AttributeReportIB / AttributeDataIB tag numbers.
const (
	tagAttributeReportStatus uint8 = 0 // AttributeStatusIB
	tagAttributeReportData   uint8 = 1 // AttributeDataIB

	tagAttributeDataDataVersion uint8 = 0
	tagAttributeDataPath        uint8 = 1
	tagAttributeDataValue       uint8 = 2

	tagAttributeStatusPath   uint8 = 0
	tagAttributeStatusStatus uint8 = 1
)

// Errors.
var (
	// ErrInvalidReadRequest is returned for malformed read requests.
	ErrInvalidReadRequest = errors.New("im: invalid ReadRequest")

	// ErrUnencodableValue is the error an [AttributeValueWriter] returns
	// for a value it cannot encode: a Go type it has no encoding for. The
	// path then answers FAILURE on a read or a report, the event is not
	// recorded, and a client's write fails before anything is sent.
	ErrUnencodableValue = errors.New("im: the value writer cannot encode the value")
)

// DataVersionFilter is a single (endpoint, cluster, version) triple
// the controller sends to tell the bridge "I have this version cached;
// skip encoding attributes for this cluster if your DataVersion still
// matches". Matter Core Spec §10.6.3.
type DataVersionFilter struct {
	Endpoint    datatype.EndpointNumber
	Cluster     datatype.ClusterID
	DataVersion datatype.DataVersion
	// NodeID is the node the filter's ClusterPathIB names (tag 0) when
	// HasNodeID is set; a filter for another node is ignored
	// ([DataVersionFiltersFor]).
	NodeID    datatype.NodeID
	HasNodeID bool
}

// ReadRequest is the in-memory form of a ReadRequestMessage.
// EventRequests carries the §10.7.2.2 EventPathIB list when the
// controller requests historical events (e.g. chip-tool's
// `read-event-by-id`). AttributeRequests and EventRequests may both
// be present in the same ReadRequest.
type ReadRequest struct {
	AttributeRequests []ConcreteAttributePath
	EventRequests     []ConcreteEventPath
	// EventFilters carries per-source minimum-event-number hints per
	// Matter §10.7.2.3 EventFilterIB. The bridge skips events with
	// Number < EventMin in [NewEventReports] (EventMin is an inclusive
	// lower bound — see [EventLog.Query]).
	EventFilters       []EventMinimumNumber
	FabricFiltered     bool
	DataVersionFilters []DataVersionFilter
}

// MarshalTLV encodes r at the top level (always anonymous tag) as a
// client sends it. Mirrors matter.js
// packages/types/src/protocol/messages/TlvReadRequest.ts:19-35 at
// 2fc8945be with the request action/request/Read.ts:40-89 builds: the
// optional lists — AttributeRequests (0), EventRequests (1), EventFilters
// (2) — when the request has them, IsFabricFiltered (3) always,
// DataVersionFilters (4) when it has them, and InteractionModelRevision
// (0xFF), here rev, in field order. A list
// without members is left out here (the marshal helpers in im/client.go
// write nothing for an empty list); Read.ts:75-89
// sets every list that is not undefined, so an empty array its caller
// passed, or one a selector with an empty attributes or events list
// creates (:137-139, :179-181), is set, and its encoder writes an empty
// array (packages/types/src/tlv/TlvObject.ts:128-134, :143,
// packages/types/src/tlv/TlvArray.ts:73-77). See notes/parity/by_design.md
// BD-Matter-ReadRequest-EmptyListLeftOut.
func (r ReadRequest) MarshalTLV(enc *tlv.Encoder, rev datatype.InteractionModelRevision) {
	enc.StartStruct(tlv.AnonymousTag())
	marshalAttributePaths(enc, tagReadReqAttributeRequests, r.AttributeRequests)
	marshalEventPaths(enc, tagReadReqEventRequests, r.EventRequests)
	marshalEventFilters(enc, tagReadReqEventFilters, r.EventFilters)
	enc.PutBool(tlv.ContextTag(tagReadReqFabricFiltered), r.FabricFiltered)
	marshalDataVersionFilters(enc, tagReadReqDataVersionFilters, r.DataVersionFilters)
	putRevision(enc, rev)
	_ = enc.EndContainer()
}

// UnmarshalReadRequestTLV reads a ReadRequestMessage: its attribute and
// event paths, its event filters, FabricFiltered and its data-version
// filters. A field it does not know is skipped.
func UnmarshalReadRequestTLV(dec *tlv.Decoder) (ReadRequest, error) { //nolint:gocognit,gocyclo // wire/dispatch table over many attribute/opcode cases
	open, err := dec.Next()
	if err != nil {
		return ReadRequest{}, err
	}
	if !open.IsContainer || open.Type != tlv.TypeStructure {
		return ReadRequest{}, fmt.Errorf("%w: expected struct, got 0x%02X", ErrInvalidReadRequest, open.Type)
	}
	var req ReadRequest
	hasFabricFiltered := false
	var later laterErrors
	for {
		el, err := dec.Next()
		if err != nil {
			return ReadRequest{}, fmt.Errorf("%w: %w", ErrInvalidReadRequest, err)
		}
		if el.IsEndContainer {
			if later.first != nil {
				return ReadRequest{}, later.first
			}
			// IsFabricFiltered is mandatory: matter.js
			// packages/types/src/protocol/messages/TlvReadRequest.ts:30
			// (TlvField); chip src/app/ReadHandler.cpp:498.
			if !hasFabricFiltered {
				return ReadRequest{}, fmt.Errorf("%w: %w", ErrInvalidReadRequest, missingField(tagReadReqFabricFiltered, "IsFabricFiltered"))
			}
			return req, nil
		}
		if err := contextMember(el); err != nil {
			return ReadRequest{}, fmt.Errorf("%w: %w", ErrInvalidReadRequest, err)
		}
		switch uint8(el.Tag.Number & 0xFF) {
		case tagReadReqAttributeRequests:
			if !el.IsContainer || el.Type != tlv.TypeArray {
				return ReadRequest{}, fmt.Errorf("%w: AttributeRequests not array", ErrInvalidReadRequest)
			}
			paths, err := readPathArray(dec)
			if err := later.keep(err); err != nil {
				return ReadRequest{}, err
			}
			req.AttributeRequests = paths
		case tagReadReqEventRequests:
			if !el.IsContainer || el.Type != tlv.TypeArray {
				return ReadRequest{}, fmt.Errorf("%w: EventRequests not array", ErrInvalidReadRequest)
			}
			paths, err := readEventPathArray(dec)
			if err := later.keep(err); err != nil {
				return ReadRequest{}, err
			}
			req.EventRequests = paths
		case tagReadReqEventFilters:
			// EventFilters: Array of EventFilterIB structs per Matter §10.6.6.
			// Each entry carries NodeID (tag 0, optional) and EventMin (tag 1,
			// mandatory) — matter.js
			// packages/types/src/protocol/types/TlvEventFilter.ts:16-17.
			// Mirrors chip src/app/ReadHandler.cpp:591 ProcessEventFilters.
			if !el.IsContainer || el.Type != tlv.TypeArray {
				// Refused, not read as no filter: the report would hold
				// events the client asked to leave out.
				return ReadRequest{}, fmt.Errorf("%w: EventFilters not array", ErrInvalidReadRequest)
			}
			filters, err := readEventFilterArray(dec)
			if err := later.keep(err); err != nil {
				return ReadRequest{}, err
			}
			req.EventFilters = filters
		case tagReadReqFabricFiltered:
			if req.FabricFiltered, err = requestBoolField(el, "FabricFiltered"); err != nil {
				return ReadRequest{}, fmt.Errorf("%w: %w", ErrInvalidReadRequest, err)
			}
			hasFabricFiltered = true
		case tagReadReqDataVersionFilters:
			// DataVersionFilters is an Array of structs per Matter §10.7.2.4.
			if !el.IsContainer || el.Type != tlv.TypeArray {
				return ReadRequest{}, fmt.Errorf("%w: DataVersionFilters not array", ErrInvalidReadRequest)
			}
			filters, err := readDataVersionFilterArray(dec)
			if err := later.keep(err); err != nil {
				return ReadRequest{}, err
			}
			req.DataVersionFilters = filters
		default:
			// Skip unknown / future fields per Matter forward-compat rules.
			if el.IsContainer {
				if err := skipContainer(dec); err != nil {
					return ReadRequest{}, err
				}
			}
		}
	}
}

// readPathArray walks an Array of AttributePathIB elements until
// EndContainer.
func readPathArray(dec *tlv.Decoder) ([]ConcreteAttributePath, error) {
	var paths []ConcreteAttributePath
	var later laterErrors
	for {
		// Peek the next element via Next; if it's the array's end,
		// return. Otherwise the element must be a List opener — the
		// path decoder consumes it.
		el, err := dec.Next()
		if err != nil {
			return nil, err
		}
		if el.IsEndContainer {
			if later.first != nil {
				return nil, later.first
			}
			return paths, nil
		}
		if taggedArrayElement(el) || !el.IsContainer || el.Type != tlv.TypeList {
			return nil, fmt.Errorf("%w: AttributePathIB not list, got 0x%02X", ErrInvalidPath, el.Type)
		}
		// Re-construct the path from the already-opened list. We
		// inline the field-loop body of UnmarshalAttributePathTLV
		// because the opener has been consumed.
		p, err := readAttributePathFields(dec)
		if err := later.keep(err); err != nil {
			return nil, err
		}
		paths = append(paths, p)
	}
}

// readAttributePathFields is the inner half of UnmarshalAttributePathTLV
// — used when the caller has already consumed the list opener.
func readAttributePathFields(dec *tlv.Decoder) (ConcreteAttributePath, error) {
	var p ConcreteAttributePath
	var later laterErrors
	for {
		el, err := dec.Next()
		if err != nil {
			return ConcreteAttributePath{}, fmt.Errorf("%w: %w", ErrInvalidPath, err)
		}
		if el.IsEndContainer {
			if later.first != nil {
				return ConcreteAttributePath{}, later.first
			}
			return p, nil
		}
		if err := readAttributePathField(dec, el, &p); err != nil {
			if err := later.keep(fmt.Errorf("%w: %w", ErrInvalidPath, err)); err != nil {
				return ConcreteAttributePath{}, err
			}
		}
	}
}

// readAttributePathField decodes one field of an AttributePathIB into p.
// Every integer is type- and range-checked, never masked: an endpoint of
// 65536 or -1 would otherwise read as endpoint 0. Mirrors matter.js
// packages/types/src/protocol/types/TlvAttributePath.ts:19-26 (bounded
// TlvEndpointNumber / TlvClusterId / TlvAttributeId, nullable TlvUInt16 listIndex)
// and chip src/app/MessageDef/AttributePathIB.cpp:220-275 at 043d5633. A member
// with a context tag the switch does not know is skipped whole, a member of any
// other tag refuses the path ([contextMember]): the path is a TlvTaggedList
// (TlvAttributePath.ts:19), the same ObjectSchema as TlvObject
// (packages/types/src/tlv/TlvObject.ts:381-382), whose decoder refuses a profile
// and an anonymous tag (:205-214 at 2fc8945be).
func readAttributePathField(dec *tlv.Decoder, el tlv.Element, p *ConcreteAttributePath) error {
	if err := contextMember(el); err != nil {
		return err
	}
	var err error
	switch uint8(el.Tag.Number & 0xFF) {
	case tagAttrPathNode:
		p.Node, err = idField[datatype.NodeID](el)
		p.HasNode = true
	case tagAttrPathEndpoint:
		p.Endpoint, err = idField[datatype.EndpointNumber](el)
		p.HasEndpoint = true
	case tagAttrPathCluster:
		p.Cluster, err = idField[datatype.ClusterID](el)
		p.HasCluster = true
	case tagAttrPathAttribute:
		p.Attribute, err = idField[datatype.AttributeID](el)
		p.HasAttribute = true
	case tagAttrPathListIndex:
		p.HasListIndex = true
		if el.IsNull {
			p.ListAppend = true
			return nil
		}
		p.ListIndex, err = uint16Field(el)
	case tagAttrPathWildcardPathFlags:
		// TlvBitmap(TlvUInt32, WildcardPathFlagsBitmap), TlvAttributePath.ts:27.
		var flags uint32
		flags, err = uint32Field(el)
		p.WildcardPathFlags = WildcardPathFlags(flags)
	case tagAttrPathWildcardFilterCfgVer:
		// TlvUInt32, TlvAttributePath.ts:28.
		p.WildcardFilterConfigurationVersion, err = uint32Field(el)
		p.HasWildcardFilterConfigurationVersion = true
	case tagAttrPathEnableTagCompression:
		// An encoder-side optimisation a receiver may ignore (§A.7), but
		// typed: TlvOptionalField(0, TlvBoolean), TlvAttributePath.ts:21.
		_, err = requestBoolField(el, "EnableTagCompression")
	default:
		// Unknown tags: forward compatibility.
		err = skipField(dec, el)
	}
	return err
}

// skipContainer drains every nested element until a balancing
// EndContainer is reached. Used to skip the fields a decoder does not
// read.
func skipContainer(dec *tlv.Decoder) error {
	depth := 1
	for depth > 0 {
		el, err := dec.Next()
		if err != nil {
			return err
		}
		if el.IsContainer {
			depth++
		}
		if el.IsEndContainer {
			depth--
		}
	}
	return nil
}

// ReportData is the encoder side: the device assembles a
// ReportDataMessage from the dispatcher's [ReadResult] slice and ships
// it.
type ReportData struct {
	SubscriptionID  uint32
	HasSubscription bool
	Reports         []AttributeReport
	// EventReports carries the §10.6.10 EventReportIB list. Bridge
	// emits these when a subscribed cluster fires an event (e.g.
	// GenericSwitch InitialPress, DoorLock LockOperation).
	EventReports []EventReport
	// MoreChunkedMessages signals that this ReportDataMessage is one
	// of several chunks for the same logical report. Per Matter
	// §10.7.3.2 the sender splits oversized ReportData into multiple
	// datagrams, sets the flag on every chunk except the last, and
	// the receiver re-assembles by concatenating attribute / event
	// arrays in arrival order.
	MoreChunkedMessages bool
	SuppressResponse    bool
}

// AttributeReport is one (path, value | status) tuple inside the
// AttributeReports array.
type AttributeReport struct {
	Path   ConcreteAttributePath
	Status StatusIB
	Value  AttributeValue
	// IsStatus distinguishes a "status-only" entry (Status meaningful,
	// Value ignored) from a data entry (Value meaningful, Status zero).
	IsStatus bool
	// DataVersion is the per-cluster version tag chip emits in
	// AttributeDataIB.DataVersion (Matter §10.6.4.1), encoded as it is.
	DataVersion datatype.DataVersion
	// HasDataVersion reports that a received AttributeDataIB carried a
	// DataVersion — it is optional on the wire (TlvAttributeReportData.ts).
	// Set by [UnmarshalReportDataTLV]; the encoder ignores it.
	HasDataVersion bool
	// TagCompression is the received path's EnableTagCompression flag
	// (TlvAttributePath.ts tag 0): the omitted path fields are the
	// previous path's (InputChunk.ts:261-275). Set by
	// [UnmarshalReportDataTLV]; the encoder ignores it.
	TagCompression bool
	// FabricScope is the [ReadResult.FabricScope] the report was built
	// from: the encoder applies it to Value ([MaskFabricScoped]) and
	// answers the path FAILURE when the value cannot be scoped. A sender
	// that splits a list across messages applies it before the split and
	// clears it. Never set on a received report.
	FabricScope *FabricScope
}

// AttributeValueWriter is the function the Dispatcher's caller
// supplies for writing a cluster-native value into TLV. The IM layer
// stays cluster-blind; the writer translates Value into the right
// TLV-encoded shape (uint8, int16, struct, …).
//
// A value the writer cannot encode is an error, never a stand-in: it
// returns [ErrUnencodableValue] (wrapped, naming the Go type) and the
// caller drops whatever the writer wrote. A report answers the path's
// AttributeStatusIB or EventStatusIB FAILURE in the value's place, and
// [WriteRequest.MarshalTLVWith] fails.
type AttributeValueWriter func(enc *tlv.Encoder, tag tlv.Tag, v AttributeValue) error

// MarshalTLV encodes r as a ReportDataMessage with rev as its
// InteractionModelRevision. valueWriter writes
// each [AttributeValue] into TLV; the IM layer does not own
// cluster-native type encoding. Event payload writing reuses
// valueWriter — events surface their data with the same cluster-native
// shapes that attributes do.
func (r ReportData) MarshalTLV(enc *tlv.Encoder, rev datatype.InteractionModelRevision, valueWriter AttributeValueWriter) {
	enc.StartStruct(tlv.AnonymousTag())
	if r.HasSubscription {
		// SubscriptionId is `TlvUInt32` per Matter §10.7.3.
		// Apple Home was observed to drop the message when this slot arrives as
		// TypeUnsignedInt1, which the magnitude-driven PutUint emits for
		// sub-IDs ≤ 0xFF (notes/parity/by_design.md L5-Apple-Width; no public
		// source: connectedhomeip reads any width). Use the explicit-width
		// helper to lock the wire type.
		enc.PutUint32(tlv.ContextTag(tagReportSubscriptionID), r.SubscriptionID)
	}
	// Each report array is written only when it has an entry: a
	// keep-alive, an event-only report and an empty read response carry no
	// attributeReports field. Mirrors matter.js
	// packages/protocol/src/interaction/InteractionMessenger.ts:504-505 at
	// 2fc8945be (`attributeReports: undefined, eventReports: undefined`),
	// :778-781 and :796-799 (an array is created with its first entry) and
	// :526-527 (both deleted once a chunk went out) — for every message
	// sendDataReport sends, the read response, the priming report and the
	// subscription's reports alike. A receiver takes an absent array and
	// an empty one alike ([UnmarshalReportDataTLV]; chip
	// src/app/ReadClient.cpp:721-745 at 043d5633).
	if len(r.Reports) > 0 {
		enc.StartArray(tlv.ContextTag(tagReportAttributeReports))
		for _, rep := range r.Reports {
			rep.marshal(enc, valueWriter)
		}
		_ = enc.EndContainer()
	}
	if len(r.EventReports) > 0 {
		enc.StartArray(tlv.ContextTag(tagReportEventReports))
		for _, ev := range r.EventReports {
			ev.marshal(enc, EventDataWriter(valueWriter))
		}
		_ = enc.EndContainer()
	}
	if r.MoreChunkedMessages {
		enc.PutBool(tlv.ContextTag(tagReportMoreChunkedMessages), true)
	}
	// Always emit SuppressResponse, including the explicit `false`. matter.js
	// (packages/types/src/protocol/messages/TlvDataReportForSend.ts:27)
	// declares this as a TlvOptionalField that ServerSubscription always
	// fills with a concrete value: `false` for every ongoing report, the
	// keep-alive included
	// (packages/node/src/node/server/ServerSubscription.ts:952, :966 at
	// 2fc8945be). For connectedhomeip an absent field is `false`
	// (src/app/MessageDef/ReportDataMessage.cpp:136-146 at 043d5633), and it
	// answers either with a StatusResponse (src/app/ReadClient.cpp:780-784).
	// Always-emitting locks the wire shape to matter.js HEAD's behavior.
	enc.PutBool(tlv.ContextTag(tagReportSuppressResponse), r.SuppressResponse)
	// Global IM revision marker (Matter 1.x §10.2.2.2, Tag 0xFF). matter.js
	// emits this on every IM message
	// (packages/types/src/protocol/messages/TlvDataReportForSend.ts:28 at
	// 2fc8945be).
	putRevision(enc, rev)
	_ = enc.EndContainer()
}

func (rep AttributeReport) marshal(enc *tlv.Encoder, valueWriter AttributeValueWriter) {
	var scoped []byte
	if rep.FabricScope != nil && !rep.IsStatus {
		var ok bool
		if scoped, ok = scopeAttributeValue(rep.Value, *rep.FabricScope, valueWriter); !ok {
			rep = rep.failure()
		}
	}
	mark := enc.Mark()
	enc.StartStruct(tlv.AnonymousTag())
	if rep.IsStatus {
		enc.StartStruct(tlv.ContextTag(tagAttributeReportStatus))
		rep.Path.MarshalTLV(enc, tlv.ContextTag(tagAttributeStatusPath))
		rep.Status.MarshalTLV(enc, tlv.ContextTag(tagAttributeStatusStatus))
		_ = enc.EndContainer()
	} else {
		enc.StartStruct(tlv.ContextTag(tagAttributeReportData))
		// DataVersion is mandatory in a report's AttributeDataIB per
		// Matter §8.9.2.8. chip-tool's ClusterStateCache expects to find
		// it at context tag 0 — without it the controller surfaces
		// CHIP_ERROR_KEY_NOT_FOUND on every read. Every cluster
		// instance has a version (endpoint.TopologyDispatcher), and it goes out
		// as it is, 0 included.
		dataVersion := rep.DataVersion
		// DataVersion is `TlvUInt32` per Matter §10.6.4.1. It keeps the 4-byte
		// form of notes/parity/by_design.md L5-Apple-Width: with the
		// magnitude-driven PutUint the constant 1 of v1.x rode as
		// TypeUnsignedInt1, and in this project's pairing runs Apple Home then
		// acknowledged every chunk but showed no report ("last report: (null)")
		// and failed with HAPErrorDomain Code=24. No public source:
		// connectedhomeip reads any width
		// (src/app/MessageDef/AttributeDataIB.cpp:101-104,
		// src/lib/core/TLVReader.cpp:219-262 at 043d5633).
		enc.PutUint32(tlv.ContextTag(tagAttributeDataDataVersion), uint32(dataVersion))
		rep.Path.MarshalTLV(enc, tlv.ContextTag(tagAttributeDataPath))
		if scoped != nil {
			_ = enc.PutRawElement(tlv.ContextTag(tagAttributeDataValue), scoped)
		} else if err := valueWriter(enc, tlv.ContextTag(tagAttributeDataValue), rep.Value); err != nil {
			// The writer refused the value: what it wrote is dropped and
			// the path answers FAILURE in its place, as the report
			// chunker answers a value it cannot encode
			// (internal/reportchunk, resolver.attribute) and as chip
			// answers an encoder error — checkpoint, rollback,
			// EncodeAttributeStatus (src/app/reporting/Engine.cpp:449-450,
			// Engine.cpp:487, Engine.cpp:498 at 043d5633). matter.js answers no path: its
			// throw aborts the whole report (by_design.md
			// BD-Matter-UnencodableValueIsAFailure).
			rewindOrPanic(enc, mark)
			rep.failure().marshal(enc, valueWriter)
			return
		}
		_ = enc.EndContainer()
	}
	_ = enc.EndContainer()
}

// rewindOrPanic returns enc to mark, where a value writer refused its
// value. A rewind fails only when the writer reset the encoder it was
// handed, against [tlv.Encoder.Reset]'s contract: the message before the
// report is gone then, and no status can stand in for it, so the broken
// writer surfaces as a panic — as a writer's own panic does on this path,
// which contains no encoder (the report chunker's isolation does).
func rewindOrPanic(enc *tlv.Encoder, mark tlv.Mark) {
	if err := enc.Rewind(mark); err != nil {
		panic(fmt.Errorf("im: a value writer reset the message's encoder: %w", err))
	}
}

// failure is rep as the AttributeStatusIB FAILURE of its path: the value
// could not be encoded or scoped. A list element's path names the whole
// attribute (no ListIndex, no append).
func (rep AttributeReport) failure() AttributeReport {
	f := AttributeReport{Path: rep.Path, IsStatus: true, Status: StatusIB{Status: contract.StatusFailure}}
	f.Path.ListAppend, f.Path.HasListIndex, f.Path.ListIndex = false, false, 0
	return f
}

// HandleReadRequest dispatches a parsed ReadRequest through d and
// returns the assembled ReportData. The caller marshals the result.
// Wildcard expansion is the Dispatcher's responsibility; this layer
// only routes paths, one at a time ([AttributeExpansion]).
//
// DataVersionFilter evaluation: for each (endpoint, cluster) pair in
// req.DataVersionFilters, if the cluster's current DataVersion matches
// the cached version the controller sent, the cluster's attributes are
// omitted from the report — the controller already has a fresh copy.
// Matter §10.7.2.4 / mirrors matter.js
// packages/protocol/src/action/server/AttributeReadResponse.ts:69-85,
// :366-386 at 2fc8945be (process, readClusterForWildcard).
//
// ACL gate: when d implements [ACLChecker], every RESOLVED result is
// authorized at its concrete (endpoint, cluster) using the resolved
// attribute's read privilege — run per result AFTER path expansion so a
// wildcard-endpoint read is authorized per concrete endpoint, not once
// against endpoint 0. A FULLY-CONCRETE path (endpoint + cluster + attribute
// all named) that is denied returns an AttributeStatusIB carrying
// UnsupportedAccess (0x7e); a WILDCARD-expanded result that is denied is
// SILENTLY OMITTED — a wildcard read discloses only authorized paths (Matter
// §8.4.3.2). PASE sessions bypass the check — commissioning reads must
// succeed before the fabric's ACL entry exists, and keep succeeding after
// AddNOC adopted the session onto the new fabric (matter.js
// packages/protocol/src/interaction/FabricAccessControl.ts:190 at 2fc8945be
// keys the implicit Administer grant on the auth mode, not on the fabric —
// `isCommissioning`, its second term, is set only in the PASE branch of
// #getIsdFromMessage, :320-323, so the auth mode is the whole condition), so the
// bypass is keyed on the subject's auth mode alone ([datatype.AuthModePASE]):
// a request without a fabric that is not PASE, and the zero subject, are
// refused (checkSubjectACL). Mirrors matter.js
// packages/protocol/src/action/server/AttributeReadResponse.ts:238-274
// at 2fc8945be (addConcrete → error status) and readAttributeForWildcard
// (:408-415, bare return).
func HandleReadRequest(ctx context.Context, d Dispatcher, subject contract.Subject, req ReadRequest) ReportData {
	// The gates run per result in [ReadReports]; this is its drained
	// form. A responder that sends the reports chunk by chunk pulls them
	// from [NewReadReports] instead.
	var rd ReportData
	ctx, _ = readpass.Begin(ctx, subject)
	reports := NewReadReports(ctx, d, subject, req)
	for rep, ok := reports.Next(); ok; rep, ok = reports.Next() {
		rd.Reports = append(rd.Reports, rep)
	}
	// A plain (non-subscribe) Read's ReportData carries SuppressResponse=true:
	// the controller answers the final chunk with only a Standalone MRP-Ack, not
	// an IM StatusResponse. Mirrors matter.js
	// packages/node/src/node/server/InteractionServer.ts:358-363, :383-389 at 2fc8945be
	// (handleReadRequest returns `dataReport: { suppressResponse: true }`) and
	// chip src/app/ReadHandler.cpp:333 at 043d5633 (`responseExpected = IsType(Subscribe) ||
	// aMoreChunks` → false on a read's final chunk). The chunker propagates this
	// to the terminal chunk only; intermediate chunks keep SuppressResponse=false
	// so the per-chunk StatusResponse handshake still runs. Subscribe priming
	// builds its own report and is unaffected — HandleReadRequest is only called
	// from the plain-read path.
	rd.SuppressResponse = true
	return rd
}

// DataVersionFiltersFor returns the DataVersionFilters that apply to the
// node whose operational node id on the accessing fabric is localNodeID:
// every filter without a NodeID or with NodeID == localNodeID. A filter
// addressed to another node is ignored. Mirrors matter.js
// packages/protocol/src/action/server/AttributeReadResponse.ts:73-77
// (`if (filterNodeId !== undefined && filterNodeId !== nodeId) continue;`).
func DataVersionFiltersFor(filters []DataVersionFilter, localNodeID datatype.NodeID) []DataVersionFilter {
	out := filters[:0:0]
	for _, f := range filters {
		if !f.HasNodeID || f.NodeID == localNodeID {
			out = append(out, f)
		}
	}
	return out
}

// eventFloor is the lowest event number a request asks for of the node whose
// operational node id on the accessing fabric is localNodeID (0 without a
// fabric): the EventMin of the first EventFilterIB without a NodeID or with this
// one, 0 when none applies. The others are ignored: one addressed to
// another node (a controller managing several sends one per node) does not
// lower the floor. Mirrors matter.js
// packages/protocol/src/action/server/EventReadResponse.ts:68-77 (the
// first matching filter sets #eventMinVersion, then break; nodeId is
// UNSPECIFIED_NODE_ID without a fabric), a value that alone bounds the query
// (packages/protocol/src/events/OccurrenceManager.ts:250-254).
func eventFloor(filters []EventMinimumNumber, localNodeID datatype.NodeID) datatype.EventNumber {
	for _, f := range filters {
		if !f.HasNodeID || f.NodeID == localNodeID {
			return f.EventMin
		}
	}
	return 0
}

// buildEventReports evaluates paths against log and returns a slice of
// [EventReport] suitable for embedding into a [ReportData].
//
// This is the event-only counterpart of [HandleReadRequest] for
// attributes. It mirrors the path-expansion + deduplication logic in
// matter.js packages/protocol/src/action/server/EventReadResponse.ts
// (EventReadResponse.process → #readAllowedEvents) and the event
// retrieval in matter.js packages/protocol/src/events/OccurrenceManager.ts:250-285
// at 2fc8945be (get). Wildcard-expand-then-filter semantics and sort-by-Number ascending output order
// match the matter.js reference implementation.
//
// The log is walked once, whatever the number of paths, so a record several
// paths select is reported once and the order is the log's, ascending by
// number.
//
// floor is the lowest event number returned (Matter §10.6.6; [eventFloor]), 0
// for all buffered events.
// The returned [EventReport].Timestamp is sourced from
// [EventRecord].EpochMS (POSIX milliseconds — Matter §7.14.1.2
// EpochTimestamp, encoded at tag 3), matching the millisecond timestamp
// the subscribe path emits so the same event reads identically live and
// out-of-band. [NewEventReports] is its one caller.
func buildEventReports(paths []ConcreteEventPath, log *EventLog, floor datatype.EventNumber) []EventReport {
	if log == nil || len(paths) == 0 {
		return nil
	}
	var out []EventReport
	for _, rec := range log.selected(paths, floor) {
		out = append(out, rec.Report())
	}
	return out
}

// EventPathsForNode returns the event paths that select this node's
// events: a path naming another node is left out, the node of a path
// naming this node (localNodeID, its id on the session's fabric, 0
// without one) is cleared, a path naming no node is kept.
// [NewEventReports] hands the result to buildEventReports and the
// request's own paths to deniedEventPathStatuses, which answers a
// concrete path naming another node; a subscription's stored paths take
// the result directly ([ConcreteEventPath.Matches] does not look at the
// node). Mirrors matter.js
// packages/protocol/src/action/server/EventReadResponse.ts:138-140 and
// :159-162 at 2fc8945be (#addWildcard / #addConcrete: a path naming
// another node registers nothing), the node id per DataResponse.ts:57-62;
// the attribute paths' twin is [AttributeExpansion].
func EventPathsForNode(paths []ConcreteEventPath, localNodeID datatype.NodeID) []ConcreteEventPath {
	if !slices.ContainsFunc(paths, func(p ConcreteEventPath) bool { return p.HasNode }) {
		return paths
	}
	out := make([]ConcreteEventPath, 0, len(paths))
	for _, p := range paths {
		if p.HasNode {
			if p.Node != localNodeID {
				continue
			}
			p.HasNode, p.Node = false, 0
		}
		out = append(out, p)
	}
	return out
}

// NewEventReports is the event half of a Read and of a priming report:
// the one way to read events out of log for a subject. It runs the steps
// in a fixed order, each described at its function:
//
//  1. the node: a path naming another node selects no event, the node of
//     a path naming this node is cleared ([EventPathsForNode]), this
//     node's id being auth.Subject.LocalNodeID;
//  2. the filter: the one EventFilterIB that applies to this node
//     ([eventFloor]);
//  3. the build: the log's records the paths select from that floor on,
//     each once and in ascending event-number order
//     (buildEventReports);
//  4. the ACL verdict: each event at its read privilege, and the
//     fabric-sensitive drop ([AuthorizeEventReports]);
//  5. the statuses of the request's concrete paths the subject may not
//     read, that do not exist or that name another node
//     (deniedEventPathStatuses).
//
// paths and filters are the request's own (EventRequests and
// EventFilters), unmodified. statuses come before events on the wire; a
// re-established subscription's priming report leaves statuses out. A
// zero auth reads no event: the ACL verdict grants nothing without a
// Checker to a subject that is not PASE.
//
// Mirrors matter.js
// packages/protocol/src/action/server/EventReadResponse.ts:63-102 at
// 2fc8945be (process): the first EventFilterIB for this node sets the
// floor (:68-77), each path is registered or answered with its status
// (:84-95), then the allowed events are read (:97-101), statuses before
// values. Both walk the log once (#readAllowedEvents :335-367 over
// packages/protocol/src/events/OccurrenceManager.ts:250-285, get). One
// difference in form: matter.js checks access while it registers a path
// (EventReadResponse.ts:204-207 and :220-225, #addConcrete, and :305-311,
// #addEventForWildcard),
// where this function judges each record the paths select.
func NewEventReports(ctx context.Context, auth EventReadAuthorizer, log *EventLog, paths []ConcreteEventPath, filters []EventMinimumNumber) (statuses, events []EventReport) {
	localNodeID := auth.Subject.LocalNodeID
	selected := EventPathsForNode(paths, localNodeID)
	floor := eventFloor(filters, localNodeID)
	events = AuthorizeEventReports(ctx, auth, buildEventReports(selected, log, floor))
	statuses = deniedEventPathStatuses(ctx, auth, paths)
	return statuses, events
}

// EventReadAuthorizer bundles the accessing subject + ACL checker used to gate
// event reads and subscriptions, the subject the attribute read path hands
// [HandleReadRequest]. A PASE subject is the commissioning channel, before
// AddNOC (Fabric 0) and after it adopted the session onto the new fabric —
// the implicit Administer grant is keyed on that auth mode
// (matter.js packages/protocol/src/interaction/FabricAccessControl.ts:190 at
// 2fc8945be, `authMode === Pase && isCommissioning`; isCommissioning is set
// only in the PASE branch of #getIsdFromMessage, :320-323, so the auth mode
// is the whole condition), never on the fabric: a zero Fabric without PASE is no grant and is refused,
// as is the zero subject (checkSubjectACL). A nil Checker denies every event
// to a subject that is not PASE. PASE does not lift the fabric-sensitive drop of
// [AuthorizeEventReports], which compares a record's fabric with Subject.Fabric for every session.
type EventReadAuthorizer struct {
	// Version is the node's Matter version, whose model states the read
	// privilege of an event and whether it is fabric-sensitive; required.
	Version *schema.VersionProfile
	Checker ACLChecker
	Subject contract.Subject
	// Paths answers whether a concrete event path exists; nil takes every
	// path to exist.
	Paths EventPathChecker
}

// EventPathChecker is an optional interface a [Dispatcher] implements to
// answer the existence of a concrete event path: UNSUPPORTED_ENDPOINT,
// UNSUPPORTED_CLUSTER, UNSUPPORTED_EVENT, or Success — matter.js
// EventReadResponse.ts #addConcrete's existence checks, in their order.
// A path with its endpoint and cluster named and no event (HasEvent
// false) asks whether the cluster has an event a wildcard event path
// selects: UNSUPPORTED_EVENT when it has none, as matter.js registers a
// wildcard event path per event of the cluster
// (packages/protocol/src/action/server/EventReadResponse.ts:277-284 at
// 2fc8945be).
type EventPathChecker interface {
	EventPathStatus(path ConcreteEventPath) contract.Status
}

// EventAccessProvider is an optional interface an [EventPathChecker]
// implements to answer what the server at a path states of the access to its
// events beyond the model ([contract.ClusterDescription].EventAccess): the
// named event's, and for a path without an event the lowest privilege among
// the events the server serves and whether any is fabric-sensitive. Zero
// where it states nothing.
type EventAccessProvider interface {
	EventAccess(path ConcreteEventPath) contract.EventAccess
}

// Allows reports whether the accessing subject may read the events of
// (endpoint, cluster): the lowest read privilege among the cluster's events
// in the model ([schema.VersionProfile.ClusterEventScope]; View for a cluster it does not
// hold), or among those its server serves where that is higher, checked against the ACL. A PASE session allows, as
// AuthorizeEventReports does; without a Checker, or without an accessing
// fabric, a session that is not PASE is denied.
func (a EventReadAuthorizer) Allows(ctx context.Context, endpoint datatype.EndpointNumber, cluster datatype.ClusterID) bool {
	stated := a.statedAccess(ConcreteEventPath{HasEndpoint: true, HasCluster: true, Endpoint: endpoint, Cluster: cluster})
	return a.allowsAt(ctx, endpoint, cluster, raisedScope(a.Version.ClusterEventScope(cluster), stated).ReadPrivilege)
}

// allowsAt is Allows at privilege.
func (a EventReadAuthorizer) allowsAt(ctx context.Context, endpoint datatype.EndpointNumber, cluster datatype.ClusterID, privilege datatype.Privilege) bool {
	// PASE is the only implicit grant: matter.js
	// packages/protocol/src/interaction/FabricAccessControl.ts:190 at
	// 2fc8945be keys it on `authMode === Pase && isCommissioning`, never on
	// a missing fabric; isCommissioning is set only in the PASE branch of
	// #getIsdFromMessage, :320-323, so the auth mode is the whole
	// condition.
	if a.Subject.IsPASE() {
		return true
	}
	if a.Checker == nil {
		return false
	}
	return checkSubjectACL(ctx, a.Checker, a.Subject, endpoint, cluster, privilege).IsSuccess()
}

// AuthorizeEventReports filters events down to those the accessing subject may
// read and drops the records of another fabric that are fabric-sensitive or that
// the request filters out.
// Denied paths/records are SILENTLY OMITTED — a wildcard event read discloses
// only authorized events (Matter §8.4.3.2), never an error status. A PASE
// subject ([datatype.AuthModePASE], also once AddNOC adopted it onto a
// fabric) passes the ACL gate (a) for every event; a subject that is not
// PASE reads none without a Checker or an accessing fabric. The
// fabric-sensitive drop (b) applies to every session.
//
// (a) ACL gate: each event is gated at its read privilege — the event's
//
//	effective read privilege in the model ([eventScope]).
//	Mirrors matter.js packages/protocol/src/action/server/EventReadResponse.ts
//	#addConcrete/#addEventForWildcard (authorize at event.limits.readLevel).
//
// (b) Fabric-sensitive drop: a record of an event whose access is
//
//	fabric-sensitive ("S" in the model, [eventScope]) is disclosed only to the
//
//	fabric that owns it, independent of the read's FabricFiltered flag and of
//	the auth mode: the accessing fabric is auth.Subject.Fabric — 0 for a PASE
//	session before AddNOC, the adopted fabric after it. In doubt it
//	is withheld: a record without a fabric, or of another one. The fabric is the record's own
//	([EventRecord].Fabric), never read out of the payload. Mirrors matter.js
//	packages/protocol/src/action/server/EventReadResponse.ts:79, :331 and
//	:344-352 at 2fc8945be — #accessingFabricIndex = session.fabric ??
//	NO_FABRIC, and for an event whose limits are fabric-sensitive
//	#readAllowedEvents skips a record whose payload.fabricIndex differs; the
//	file has no auth-mode exception.
//
// (c) Fabric filter: a record of an event that is not fabric-sensitive but
//
//	states a fabric goes to every fabric, and on a fabric-filtered
//	request (auth.Subject.FabricFiltered) only to a reader whose accessing
//	fabric is the stated one: one that states 0 goes to a session without a
//	fabric alone. One that states none goes to every reader. Mirrors #readAllowedEvents
//	(packages/protocol/src/action/server/EventReadResponse.ts:335-364 at
//	2fc8945be) but for a stated null, which reads as 0 here and so reaches a
//	filtered reader without a fabric; matter.js withholds it from every filtered
//	reader (:361). It discloses nothing: the event is not fabric-sensitive, and
//	that reader gets the record without the filter in both. The model has no such event; one of a host's own cluster can
//	be one ([contract.FabricEvent]).
//
// (d) Version: a record of an event auth.Version does not have and another
// Matter version has ([schema.VersionProfile.Foreign]) goes to nobody, however
// it came into the log ([EventLog.AppendRecord] takes any): the version's
// tables state no privilege for it.
func AuthorizeEventReports(ctx context.Context, auth EventReadAuthorizer, events []EventReport) []EventReport {
	aclBypass := auth.Subject.IsPASE()
	if !aclBypass && auth.Checker == nil {
		return []EventReport{} // no access check: nothing is granted
	}
	out := make([]EventReport, 0, len(events))
	for _, ev := range events {
		if f := auth.Version.Foreign(ev.Path.Cluster); f != nil && (f.Cluster || slices.Contains(f.Events, ev.Path.Event)) {
			continue // the version does not have the event — omit
		}
		scope := eventScope(auth.Version, ev.Path.Cluster, ev.Path.Event, ev.Access)
		if !aclBypass {
			priv := scope.ReadPrivilege
			if status := checkSubjectACL(ctx, auth.Checker, auth.Subject, ev.Path.Endpoint, ev.Path.Cluster, priv); !status.IsSuccess() {
				continue // subject not permitted to read this event — omit
			}
		}
		if scope.Sensitive {
			if !ownedBy(ev.Fabric, ev.HasFabric, auth.Subject.Fabric) {
				continue // of another fabric, or of none — omit
			}
		} else if auth.Subject.FabricFiltered && ev.HasFabric && ev.Fabric != auth.Subject.Fabric {
			continue // it states another fabric, or 0 to a reader that has one — omit
		}
		out = append(out, ev)
	}
	return out
}

// eventScope is the model's scope of the (cluster, event) pair: its read
// privilege and whether it is fabric-sensitive, generated per event from
// parity/schema.json ([schema.VersionProfile.EventReadScope]). An event the model does
// not hold takes its cluster's scope ([schema.VersionProfile.ClusterEventScope]): a
// cluster with a fabric-sensitive event treats an unknown one as
// fabric-sensitive too, and a cluster outside the model is View. stated is
// what the event's server states beyond that, which can only raise it
// ([contract.ClusterDescription].EventAccess).
func eventScope(version *schema.VersionProfile, cluster datatype.ClusterID, event datatype.EventID, stated contract.EventAccess) schema.EventScope {
	s, ok := version.EventReadScope(cluster, event)
	if !ok {
		s = version.ClusterEventScope(cluster)
	}
	return raisedScope(s, stated)
}

// raisedScope is s raised to what a server states.
func raisedScope(s schema.EventScope, stated contract.EventAccess) schema.EventScope {
	s.ReadPrivilege = max(s.ReadPrivilege, stated.ReadPrivilege)
	s.Sensitive = s.Sensitive || stated.FabricSensitive
	return s
}

// statedAccess is what the server of p states of its access, zero where
// Paths does not say.
func (a EventReadAuthorizer) statedAccess(p ConcreteEventPath) contract.EventAccess {
	if by, ok := a.Paths.(EventAccessProvider); ok {
		return by.EventAccess(p)
	}
	return contract.EventAccess{}
}

// MaxReadPaths bounds the work one Read or Subscribe can ask for, attribute
// and event paths together. It lies far above what CapabilityMinima promises,
// at the highest value CapabilityMinimaStruct could state.
// Mirrors matter.js packages/node/src/node/server/InteractionServer.ts:90-94
// at 2fc8945be (MAX_READ_PATHS / MAX_SUBSCRIBE_PATHS = 10 000); a request
// beyond it is answered with PathsExhausted (InteractionServer.ts:375-381,
// :645-651).
const MaxReadPaths = 10_000

// isGlobalAttributeID reports whether attrID is a universal global attribute
// (0xFFF8-0xFFFD): GeneratedCommandList, AcceptedCommandList, EventList,
// AttributeList, FeatureMap, ClusterRevision. These are legal on a
// wildcard-cluster read path; concrete non-global attributes are not.
func isGlobalAttributeID(attrID datatype.AttributeID) bool {
	return attrID >= 0xFFF8 && attrID <= 0xFFFD
}

// ValidateReadPaths enforces the Matter §8.4.3.2 path rules shared by Read and
// Subscribe: a wildcard cluster (HasCluster == false) combined with a concrete
// non-global attribute, or with a concrete event, is illegal — the whole action
// must be rejected up front with InvalidAction rather than silently expanded.
// Returns StatusInvalidAction on the first offending path, StatusPathsExhausted
// when the request names more than [MaxReadPaths] paths in total, else
// StatusSuccess. Mirrors a Read's order in matter.js
// packages/node/src/node/server/InteractionServer.ts at 2fc8945be:
// validateReadPaths (:138-141, over validateReadAttributesPath :118-128 and
// validateReadEventPath :130-136; #3926) at :373, then the path-count
// ceiling (:375-381). The read dispatcher runs this before building any
// report and answers with the returned status. A Subscribe checks in
// another order — the count first (:645-651), the paths at :709 after the
// KeepSubscriptions teardown and the no-paths check — so its dispatcher
// counts before it calls this.
func ValidateReadPaths(attrs []ConcreteAttributePath, events []ConcreteEventPath) contract.Status {
	for _, p := range attrs {
		if !p.HasCluster && p.HasAttribute && !isGlobalAttributeID(p.Attribute) {
			return contract.StatusInvalidAction
		}
	}
	for _, p := range events {
		if !p.HasCluster && p.HasEvent {
			return contract.StatusInvalidAction
		}
	}
	if len(attrs)+len(events) > MaxReadPaths {
		return contract.StatusPathsExhausted
	}
	return contract.StatusSuccess
}

// DedupAttributePaths returns paths with every repeat of an earlier
// AttributePathIB removed, first occurrence first. A repeated path
// expands to exactly the results the first one did, so reading it again
// only duplicates the report. Paths are compared by the fields the
// expansion uses: a ListIndex, and on a concrete path the
// WildcardPathFlags and the configuration version they were chosen for,
// make no other path. Overlapping wildcards are each expanded — what bounds
// the memory of a response is that it is generated chunk by chunk
// ([AttributeExpansion]), not this. Returns the input slice when nothing
// repeats.
func DedupAttributePaths(paths []ConcreteAttributePath) []ConcreteAttributePath {
	if len(paths) < 2 {
		return paths
	}
	seen := make(map[ConcreteAttributePath]struct{}, len(paths))
	out := make([]ConcreteAttributePath, 0, len(paths))
	for _, p := range paths {
		key := expansionKey(p)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, p)
	}
	if len(out) == len(paths) {
		return paths
	}
	return out
}

// expansionKey is p without the fields its expansion does not look at
// ([AttributeExpansion], wildcardFilterOf).
func expansionKey(p ConcreteAttributePath) ConcreteAttributePath {
	p.ListIndex, p.HasListIndex, p.ListAppend = 0, false, false
	if isConcreteAttributePath(p) || p.WildcardPathFlags == 0 {
		p.WildcardPathFlags = 0
		p.WildcardFilterConfigurationVersion, p.HasWildcardFilterConfigurationVersion = 0, false
	}
	return p
}

// deniedEventPathStatuses returns an UNSUPPORTED_ACCESS EventStatusIB for
// every concrete event path (endpoint, cluster and event named) whose
// events the subject may not read. A denied concrete path is answered with
// its status, a denied wildcard is skipped silently — matter.js
// EventReadResponse.ts #addConcrete returns #asStatus(path, denied) where
// the wildcard expansion just leaves the cluster out. TC-ACL-2.9 reads
// AccessControlEntryChanged without Administer and expects the status.
//
// A concrete path that does not exist answers its existence status —
// UNSUPPORTED_ENDPOINT, UNSUPPORTED_CLUSTER or UNSUPPORTED_EVENT — to a
// subject that passes the View pass, which comes first; the event's own
// read privilege is checked for an event that exists. Mirrors matter.js
// packages/protocol/src/action/server/EventReadResponse.ts:158-224 at
// 2fc8945be (#addConcrete, core spec §8.4.3.2); such a path used to be
// answered with nothing.
//
// A concrete path naming a node other than this node's id on the subject's
// fabric ([contract.Subject.LocalNodeID]) answers UNSUPPORTED_NODE before
// any other check, as
// matter.js's #addConcrete does (EventReadResponse.ts:159-162 at
// 2fc8945be); [EventPathsForNode] keeps its events out of the report.
//
// The last pass is the event's own read privilege, the one
// [AuthorizeEventReports] holds each of its records to ([eventScope]),
// never the cluster's lowest ([EventReadAuthorizer.Allows]): matter.js
// takes the event's own limits (EventReadResponse.ts:168-187 at 2fc8945be)
// and authorizes the concrete path at them (:220-225), so the status and
// the records cannot disagree.
func deniedEventPathStatuses(ctx context.Context, auth EventReadAuthorizer, paths []ConcreteEventPath) []EventReport {
	var out []EventReport
	for _, p := range paths {
		if !p.HasEndpoint || !p.HasCluster || !p.HasEvent {
			continue
		}
		if status := eventPathVerdict(ctx, auth, p, eventScope(auth.Version, p.Cluster, p.Event, auth.statedAccess(p)).ReadPrivilege); !status.IsSuccess() {
			out = append(out, EventReport{Path: p, IsStatus: true, Status: StatusIB{Status: status}})
		}
	}
	return out
}

// eventPathVerdict is the status of the concrete event path p: its node, then
// whether the subject may read the cluster at all, then whether the path
// exists, then the event's own read privilege.
func eventPathVerdict(ctx context.Context, auth EventReadAuthorizer, p ConcreteEventPath, privilege datatype.Privilege) contract.Status {
	if p.HasNode && p.Node != auth.Subject.LocalNodeID {
		return contract.StatusUnsupportedNode
	}
	if !auth.allowsAt(ctx, p.Endpoint, p.Cluster, datatype.PrivilegeView) {
		return contract.StatusUnsupportedAccess
	}
	if auth.Paths != nil {
		if status := auth.Paths.EventPathStatus(p); !status.IsSuccess() {
			return status
		}
	}
	if !auth.allowsAt(ctx, p.Endpoint, p.Cluster, privilege) {
		return contract.StatusUnsupportedAccess
	}
	return contract.StatusSuccess
}
