// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package im

import (
	"fmt"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/tlv"
)

// EventPathIB tag numbers (Matter Core Spec §10.6.8 EventPathIB).
const (
	tagEventPathNode     uint8 = 0
	tagEventPathEndpoint uint8 = 1
	tagEventPathCluster  uint8 = 2
	tagEventPathEvent    uint8 = 3
	tagEventPathIsUrgent uint8 = 4
)

// EventDataIB tag numbers (Matter Core Spec §10.6.9, table 80).
// Mirrors matter.js `packages/types/src/protocol/types/TlvEventData.ts`.
// The previous (incorrect) layout used tag=3 for SystemTimestamp, tag=4 for
// EpochTimestamp, and tag=5 for Data — chip-tool's EventDataIB::Parser
// finds a member by its tag and refuses one of another type
// (`src/app/MessageDef/Parser.h:113-123` at 043d5633), so it
// fails the EventDataIB with `CHIP Error 0x26: Wrong TLV type` the
// moment it reads the wrong wire shape at tag 5 (expects uint64 for
// DeltaEpochTimestamp, gets a TLV null/struct from the data writer).
const (
	tagEventDataPath                 uint8 = 0
	tagEventDataNumber               uint8 = 1
	tagEventDataPriority             uint8 = 2
	tagEventDataEpochTimestamp       uint8 = 3
	tagEventDataSystemTimestamp      uint8 = 4
	tagEventDataDeltaEpochTimestamp  uint8 = 5
	tagEventDataDeltaSystemTimestamp uint8 = 6
	tagEventDataData                 uint8 = 7
)

// EventStatusIB tag numbers (Matter Core Spec §10.6.15).
const (
	tagEventStatusPath   uint8 = 0
	tagEventStatusStatus uint8 = 1
)

// EventReportIB tag numbers (Matter Core Spec §10.6.10).
const (
	tagEventReportStatus uint8 = 0
	tagEventReportData   uint8 = 1
)

// EventPriority is the Matter §7.14.1.3 priority enum.
type EventPriority uint8

const (
	// EventPriorityDebug — least important; controllers may drop.
	EventPriorityDebug EventPriority = 0
	// EventPriorityInfo — informational.
	EventPriorityInfo EventPriority = 1
	// EventPriorityCritical — must be delivered.
	EventPriorityCritical EventPriority = 2
)

// ConcreteEventPath identifies one event. Has* flags distinguish
// "field present, value below" from "wildcard".
type ConcreteEventPath struct {
	Node     datatype.NodeID
	Endpoint datatype.EndpointNumber
	Cluster  datatype.ClusterID
	Event    datatype.EventID

	HasNode     bool
	HasEndpoint bool
	HasCluster  bool
	HasEvent    bool
	// IsUrgent is the subscriber's per-path urgency flag: an event this
	// path covers asks for a report of the subscription, which goes out
	// once MinIntervalFloor has elapsed since the last one. An event no
	// urgent path covers waits for the subscription's next report. The
	// event's priority plays no part (matter.js
	// packages/node/src/node/server/ServerSubscription.ts:404-412 at
	// 2fc8945be).
	IsUrgent bool
}

// IsWildcardEndpoint reports whether the path matches every endpoint.
func (p ConcreteEventPath) IsWildcardEndpoint() bool { return !p.HasEndpoint }

// IsWildcardCluster reports whether the path matches every cluster.
func (p ConcreteEventPath) IsWildcardCluster() bool { return !p.HasCluster }

// IsWildcardEvent reports whether the path matches every event.
func (p ConcreteEventPath) IsWildcardEvent() bool { return !p.HasEvent }

// Matches returns true when this subscription path covers other.
// Wildcards in this path expand to match any concrete value in other.
func (p ConcreteEventPath) Matches(other ConcreteEventPath) bool {
	if p.HasEndpoint && p.Endpoint != other.Endpoint {
		return false
	}
	if p.HasCluster && p.Cluster != other.Cluster {
		return false
	}
	if p.HasEvent && p.Event != other.Event {
		return false
	}
	return true
}

// MarshalTLV encodes p as an EventPathIB (LIST).
func (p ConcreteEventPath) MarshalTLV(enc *tlv.Encoder, tag tlv.Tag) {
	enc.StartList(tag)
	if p.HasNode {
		enc.PutUint(tlv.ContextTag(tagEventPathNode), uint64(p.Node))
	}
	if p.HasEndpoint {
		enc.PutUint(tlv.ContextTag(tagEventPathEndpoint), uint64(p.Endpoint))
	}
	if p.HasCluster {
		enc.PutUint(tlv.ContextTag(tagEventPathCluster), uint64(p.Cluster))
	}
	if p.HasEvent {
		enc.PutUint(tlv.ContextTag(tagEventPathEvent), uint64(p.Event))
	}
	if p.IsUrgent {
		enc.PutBool(tlv.ContextTag(tagEventPathIsUrgent), true)
	}
	_ = enc.EndContainer()
}

// EventReport is one (path, value | status) tuple inside the
// EventReports array of a ReportDataMessage.
//
// Mirrors matter.js packages/protocol/src/action/server/EventReadResponse.ts:397,
// :412 at 2fc8945be (#asStatus, #asValue) — the two
// constructors that produce the ReadResult.EventValue / EventStatus shapes
// that the IM layer eventually encodes into EventDataIB / EventStatusIB.
type EventReport struct {
	Path      ConcreteEventPath
	Number    datatype.EventNumber // Monotonic event number per cluster
	Priority  EventPriority
	Timestamp uint64 // EpochTimestamp: POSIX milliseconds (encoded at tag 3)
	Data      AttributeValue
	Status    StatusIB
	IsStatus  bool

	// Fabric is the fabric the event states, while HasFabric
	// ([EventRecord].Fabric). It decides who is told and is not encoded; a
	// received report leaves it unset, its payload names the fabric.
	Fabric    datatype.FabricIndex
	HasFabric bool

	// Access is the record's ([EventRecord].Access). It decides who is told
	// and is not encoded; a received report leaves it zero.
	Access contract.EventAccess

	// Received is what [UnmarshalReportDataTLV] read of a received
	// EventDataIB beyond the fields above; nil on an event this node
	// builds, which the encoder writes with Timestamp as the
	// EpochTimestamp.
	Received *ReceivedEventData
}

// ReceivedEventData is the part of a received EventDataIB the encoder
// does not write (TlvEventData.ts): which timestamps were present — the
// EpochTimestamp is EventReport.Timestamp — the other three, and whether
// Data was.
type ReceivedEventData struct {
	HasEpochTimestamp       bool
	SystemTimestamp         uint64 // tag 4, milliseconds since boot
	HasSystemTimestamp      bool
	DeltaEpochTimestamp     uint64 // tag 5
	HasDeltaEpochTimestamp  bool
	DeltaSystemTimestamp    uint64 // tag 6
	HasDeltaSystemTimestamp bool
	// HasData reports that the EventDataIB carried Data (tag 7).
	HasData bool
}

// EventDataWriter writes the event-specific Data payload into TLV. It
// mirrors AttributeValueWriter — the IM layer stays cluster-blind — and
// fails as it does: a payload it cannot encode is [ErrUnencodableValue],
// and the event answers EventStatusIB FAILURE in its place.
type EventDataWriter func(enc *tlv.Encoder, tag tlv.Tag, v AttributeValue) error

// readEventPathArray walks an Array of EventPathIB elements until
// EndContainer.
func readEventPathArray(dec *tlv.Decoder) ([]ConcreteEventPath, error) {
	var paths []ConcreteEventPath
	var later laterErrors
	for {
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
			return nil, fmt.Errorf("%w: EventPathIB not list, got 0x%02X", ErrInvalidPath, el.Type)
		}
		p, err := readEventPathFields(dec)
		if err := later.keep(err); err != nil {
			return nil, err
		}
		paths = append(paths, p)
	}
}

// readEventPathFields is the inner half of EventPathIB decoding —
// used when the caller has already consumed the list opener.
func readEventPathFields(dec *tlv.Decoder) (ConcreteEventPath, error) {
	var p ConcreteEventPath
	var later laterErrors
	for {
		el, err := dec.Next()
		if err != nil {
			return ConcreteEventPath{}, fmt.Errorf("%w: %w", ErrInvalidPath, err)
		}
		if el.IsEndContainer {
			if later.first != nil {
				return ConcreteEventPath{}, later.first
			}
			return p, nil
		}
		// A non-context member refuses the path, as for every path list
		// ([readAttributePathField]; TlvEventPath.ts:16 is a TlvTaggedList).
		if err := contextMember(el); err != nil {
			return ConcreteEventPath{}, fmt.Errorf("%w: %w", ErrInvalidPath, err)
		}
		// Type- and range-checked, never masked: matter.js
		// packages/types/src/protocol/types/TlvEventPath.ts:18-21 (bounded
		// TlvEndpointNumber / TlvClusterId / TlvEventId); chip
		// src/app/MessageDef/EventPathIB.cpp:160 ParsePath.
		switch uint8(el.Tag.Number & 0xFF) {
		case tagEventPathNode:
			p.Node, err = idField[datatype.NodeID](el)
			p.HasNode = true
		case tagEventPathEndpoint:
			p.Endpoint, err = idField[datatype.EndpointNumber](el)
			p.HasEndpoint = true
		case tagEventPathCluster:
			p.Cluster, err = idField[datatype.ClusterID](el)
			p.HasCluster = true
		case tagEventPathEvent:
			p.Event, err = idField[datatype.EventID](el)
			p.HasEvent = true
		case tagEventPathIsUrgent:
			// TlvOptionalField(4, TlvBoolean), TlvEventPath.ts:22.
			p.IsUrgent, err = requestBoolField(el, "IsUrgent")
		default:
			err = skipField(dec, el)
		}
		if err != nil {
			if err := later.keep(fmt.Errorf("%w: %w", ErrInvalidPath, err)); err != nil {
				return ConcreteEventPath{}, err
			}
		}
	}
}

func (rep EventReport) marshal(enc *tlv.Encoder, valueWriter EventDataWriter) {
	mark := enc.Mark()
	enc.StartStruct(tlv.AnonymousTag())
	if rep.IsStatus {
		enc.StartStruct(tlv.ContextTag(tagEventReportStatus))
		rep.Path.MarshalTLV(enc, tlv.ContextTag(tagEventStatusPath))
		rep.Status.MarshalTLV(enc, tlv.ContextTag(tagEventStatusStatus))
		_ = enc.EndContainer()
	} else {
		enc.StartStruct(tlv.ContextTag(tagEventReportData))
		// IsUrgent is a SubscribeRequest path qualifier; it must not appear in
		// an EventDataIB path. Mirrors matter.js
		// packages/protocol/src/interaction/AttributeDataEncoder.ts:137 at
		// 2fc8945be (#3988, Matter §8.9.3.4), which deletes isUrgent before
		// encoding the data path.
		dataPath := rep.Path
		dataPath.IsUrgent = false
		dataPath.MarshalTLV(enc, tlv.ContextTag(tagEventDataPath))
		// EventNumber and EpochTimestamp at the smallest fitting width.
		// Mirrors matter.js packages/types/src/protocol/types/TlvEventData.ts:20,22
		// at 2fc8945be (TlvEventNumber / TlvPosixMs, both TlvUInt64, whose
		// length follows the value — TlvNumber.ts:295-299); chip reads the
		// two through TLVReader::Get(uint64_t&), which takes any unsigned
		// width (src/app/MessageDef/EventDataIB.cpp:169-177,
		// src/lib/core/TLVReader.cpp:243-258 at 043d5633).
		enc.PutUint(tlv.ContextTag(tagEventDataNumber), uint64(rep.Number))
		enc.PutUint(tlv.ContextTag(tagEventDataPriority), uint64(rep.Priority))
		enc.PutUint(tlv.ContextTag(tagEventDataEpochTimestamp), rep.Timestamp)
		// Tag 7 carries the cluster-specific event payload (TlvAny).
		// Omit entirely when there is no payload — matter.js treats the
		// field as optional and an explicit `null` at tag 7 is still
		// preferable to emitting at the wrong tag.
		if !rep.Data.IsNull && rep.Data.Value != nil {
			if err := valueWriter(enc, tlv.ContextTag(tagEventDataData), rep.Data); err != nil {
				// The payload cannot be encoded: the event answers
				// EventStatusIB FAILURE, as the report chunker answers
				// it (internal/reportchunk, resolver.event).
				rewindOrPanic(enc, mark)
				EventReport{Path: rep.Path, IsStatus: true, Status: StatusIB{Status: contract.StatusFailure}}.marshal(enc, valueWriter)
				return
			}
		}
		_ = enc.EndContainer()
	}
	_ = enc.EndContainer()
}
