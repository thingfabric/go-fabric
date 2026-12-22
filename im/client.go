// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package im

import (
	"errors"
	"fmt"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/tlv"
)

// The client side of the Interaction Model messages: the encoders of the
// requests a controller sends and the decoders of the answers it receives
// (ADR 0020, stage 3). The shapes are matter.js's TLV message definitions,
// packages/types/src/protocol/messages/Tlv*.ts and the information blocks
// of packages/types/src/protocol/types/ at effbe2151; the tags are the
// server side's.

// Errors of the client decoders.
var (
	// ErrInvalidWriteResponse is returned for a malformed WriteResponse.
	ErrInvalidWriteResponse = errors.New("im: invalid WriteResponse")
	// ErrInvalidSubscribeResponse is returned for a malformed
	// SubscribeResponse.
	ErrInvalidSubscribeResponse = errors.New("im: invalid SubscribeResponse")
	// ErrInvalidReportData is returned for a malformed ReportData.
	ErrInvalidReportData = errors.New("im: invalid ReportData")
)

// marshalAttributePaths writes the AttributePathIB array at tag, nothing
// for an empty list (TlvOptionalField(TlvArray(TlvAttributePath))).
func marshalAttributePaths(enc *tlv.Encoder, tag uint8, paths []ConcreteAttributePath) {
	if len(paths) == 0 {
		return
	}
	enc.StartArray(tlv.ContextTag(tag))
	for _, p := range paths {
		p.MarshalTLV(enc, tlv.AnonymousTag())
	}
	_ = enc.EndContainer()
}

// marshalEventPaths writes the EventPathIB array at tag, nothing for an
// empty list.
func marshalEventPaths(enc *tlv.Encoder, tag uint8, paths []ConcreteEventPath) {
	if len(paths) == 0 {
		return
	}
	enc.StartArray(tlv.ContextTag(tag))
	for _, p := range paths {
		p.MarshalTLV(enc, tlv.AnonymousTag())
	}
	_ = enc.EndContainer()
}

// marshalEventFilters writes the EventFilterIB array at tag, nothing for
// an empty list: each a structure of NodeId (0, optional) and EventMin (1)
// — matter.js packages/types/src/protocol/types/TlvEventFilter.ts.
func marshalEventFilters(enc *tlv.Encoder, tag uint8, filters []EventMinimumNumber) {
	if len(filters) == 0 {
		return
	}
	enc.StartArray(tlv.ContextTag(tag))
	for _, f := range filters {
		enc.StartStruct(tlv.AnonymousTag())
		if f.HasNodeID {
			enc.PutUint(tlv.ContextTag(0), uint64(f.NodeID))
		}
		enc.PutUint(tlv.ContextTag(1), uint64(f.EventMin))
		_ = enc.EndContainer()
	}
	_ = enc.EndContainer()
}

// marshalDataVersionFilters writes the DataVersionFilterIB array at tag,
// nothing for an empty list: each a structure of Path (0, a ClusterPathIB
// list of EndpointId (1) and ClusterId (2)) and DataVersion (1) — matter.js
// TlvDataVersionFilter.ts and TlvClusterPath.ts.
func marshalDataVersionFilters(enc *tlv.Encoder, tag uint8, filters []DataVersionFilter) {
	if len(filters) == 0 {
		return
	}
	enc.StartArray(tlv.ContextTag(tag))
	for _, f := range filters {
		marshalDataVersionFilter(enc, f)
	}
	_ = enc.EndContainer()
}

func marshalDataVersionFilter(enc *tlv.Encoder, f DataVersionFilter) {
	enc.StartStruct(tlv.AnonymousTag())
	enc.StartList(tlv.ContextTag(0))
	if f.HasNodeID {
		enc.PutUint(tlv.ContextTag(0), uint64(f.NodeID))
	}
	enc.PutUint(tlv.ContextTag(1), uint64(f.Endpoint))
	enc.PutUint(tlv.ContextTag(2), uint64(f.Cluster))
	_ = enc.EndContainer()
	enc.PutUint(tlv.ContextTag(1), uint64(f.DataVersion))
	_ = enc.EndContainer()
}

// DataVersionFilterSize is the encoded size of f as one member of the
// DataVersionFilters array — what matter.js's #shortenDataVersionFilters
// measures with TlvDataVersionFilter.encode
// (interaction/InteractionMessenger.ts:1242 at effbe2151).
func DataVersionFilterSize(f DataVersionFilter) int {
	enc := tlv.NewEncoder()
	marshalDataVersionFilter(enc, f)
	b, _ := enc.Bytes()
	return len(b)
}

// MarshalTLV encodes w as a client sends it: [WriteRequest.MarshalTLVWith]
// with the zero [RequestEncoding], every flag written.
func (w WriteRequest) MarshalTLV(enc *tlv.Encoder, valueWriter AttributeValueWriter) error {
	return w.MarshalTLVWith(enc, valueWriter, RequestEncoding{})
}

// RequestEncoding is how a client's Invoke or Write request flags go on
// the wire. It is an encoder argument, not a field of [InvokeRequest] or
// [WriteRequest]: those structs are shared with the server's decoders, and
// matter.js keeps the option off the server's request types too (it lives
// on the client's request options,
// packages/protocol/src/action/client/RequestFlagsOptions.ts:10-22 at
// effbe2151).
type RequestEncoding struct {
	// OmitFalseFlags leaves out a SuppressResponse and a TimedRequest that
	// are false; a true flag is written. Mirrors the copy
	// InteractionClientMessenger.requestFlagsForSending returns when it
	// omits (packages/protocol/src/interaction/InteractionMessenger.ts:1640-1664
	// at effbe2151, the copy :1656-1663). MoreChunkedMessages and InteractionModelRevision are
	// untouched. Whether to omit is the sender's decision
	// ([RequestFlagsForSending]), not the encoder's.
	OmitFalseFlags bool
}

// FalseRequestFlagsOmittedFromRevision is the Interaction Model revision
// from which a sender leaves out a SuppressResponse or TimedRequest that is
// false — matter.js
// InteractionClientMessenger.FALSE_REQUEST_FLAGS_OMITTED_FROM_REVISION
// (packages/protocol/src/interaction/InteractionMessenger.ts:1622 at
// effbe2151).
const FalseRequestFlagsOmittedFromRevision = 14

// RequestFlagsForSending is the sender's rule for the flags of an Invoke
// or Write request: a false flag is left out when omitFalseFlags is set
// (the caller forces it), or when this module's revision
// [MatterInteractionModelRevision] and the peer's revision peerRevision
// are both at least [FalseRequestFlagsOmittedFromRevision] and the request
// is not a group request (a group's members' revisions are unknown, so a
// group request keeps both flags unless forced). Otherwise the flags go as
// given. Every client sender of an Invoke or Write takes its
// [RequestEncoding] from here — client/interaction for unicast, groups for
// group requests — the Write before it is chunked, so chunk sizes and sent
// bytes agree. One sender does not yet: the OTA requestor's invokes
// (bridge.PeerSession.Invoke, bridge/ota_provider_link.go) write the zero
// encoding, equal on the wire
// while this module's revision is below 14, and must take the rule when
// the revision is raised (TestRequestFlagsForSendingParityMatterJS fails
// then). Mirrors matter.js InteractionClientMessenger.requestFlagsForSending
// (packages/protocol/src/interaction/InteractionMessenger.ts:1640-1664 at
// effbe2151, the rule :1647-1651), whose own revision is a defaulted
// parameter only tests set (:1645). With this module's revision (12) only
// omitFalseFlags omits.
func RequestFlagsForSending(omitFalseFlags, group bool, peerRevision uint16) RequestEncoding {
	return requestFlagsForSending(omitFalseFlags, group, peerRevision, uint16(MatterInteractionModelRevision))
}

// requestFlagsForSending is [RequestFlagsForSending] at the revision own,
// the seam of the parity rows.
func requestFlagsForSending(omitFalseFlags, group bool, peer, own uint16) RequestEncoding {
	return RequestEncoding{OmitFalseFlags: omitFalseFlags ||
		(own >= FalseRequestFlagsOmittedFromRevision && !group && peer >= FalseRequestFlagsOmittedFromRevision)}
}

// MarshalTLVWith encodes w as a client sends it, its flags as how says.
// Mirrors matter.js
// packages/types/src/protocol/messages/TlvWriteRequest.ts:16-35 at
// effbe2151 with the request action/request/Write.ts:51-198 at effbe2151 builds:
// SuppressResponse (0) only when set, TimedRequest (1) unless how omits
// it as false, WriteRequests (2)
// of AttributeDataIB — DataVersion (0) when set, Path (1), Data (2)
// through valueWriter (the attribute's own TLV schema, Write.ts:172-193
// at effbe2151) — MoreChunkedMessages (3), always written, false
// when no chunk follows (Write.ts:86-88 at effbe2151), and
// InteractionModelRevision (0xFF).
//
// A value valueWriter cannot encode fails the request: the error names
// the attribute's path and wraps the writer's ([ErrUnencodableValue]),
// and enc holds a partial request the caller discards — a client never
// sends a value in place of the one it was asked to write.
func (w WriteRequest) MarshalTLVWith(enc *tlv.Encoder, valueWriter AttributeValueWriter, how RequestEncoding) error {
	enc.StartStruct(tlv.AnonymousTag())
	if w.SuppressResponse {
		enc.PutBool(tlv.ContextTag(tagWriteReqSuppressResponse), true)
	}
	if w.TimedRequest || !how.OmitFalseFlags {
		enc.PutBool(tlv.ContextTag(tagWriteReqTimedRequest), w.TimedRequest)
	}
	enc.StartArray(tlv.ContextTag(tagWriteReqWriteRequests))
	for _, a := range w.Writes {
		enc.StartStruct(tlv.AnonymousTag())
		if a.HasDataVersion {
			enc.PutUint(tlv.ContextTag(tagAttributeDataDataVersion), uint64(a.DataVersion))
		}
		a.Path.MarshalTLV(enc, tlv.ContextTag(tagAttributeDataPath))
		if err := valueWriter(enc, tlv.ContextTag(tagAttributeDataValue), a.Value); err != nil {
			return fmt.Errorf("im: write request: attribute %d/0x%04X/0x%04X: %w", a.Path.Endpoint, uint32(a.Path.Cluster), uint32(a.Path.Attribute), err)
		}
		_ = enc.EndContainer()
	}
	_ = enc.EndContainer()
	enc.PutBool(tlv.ContextTag(tagWriteReqMoreChunked), w.MoreChunkedMessages)
	enc.PutUint(tlv.ContextTag(tagInteractionModelRevision), uint64(MatterInteractionModelRevision))
	return enc.EndContainer()
}

// MarshalTLV encodes r as a client sends it — matter.js
// packages/types/src/protocol/messages/TlvTimedRequest.ts:13-17 (Timeout
// (0) in milliseconds, InteractionModelRevision (0xFF)), as
// InteractionClientMessenger.sendTimedRequest fills it
// (interaction/InteractionMessenger.ts:1553-1565 at effbe2151).
func (r TimedRequest) MarshalTLV(enc *tlv.Encoder) {
	enc.StartStruct(tlv.AnonymousTag())
	enc.PutUint(tlv.ContextTag(tagTimedReqTimeout), uint64(r.TimeoutMs))
	enc.PutUint(tlv.ContextTag(tagTimedReqInteractionModelRevision), uint64(MatterInteractionModelRevision))
	_ = enc.EndContainer()
}

// openStruct reads the anonymous structure that opens a message.
func openStruct(dec *tlv.Decoder, class error) error {
	open, err := dec.Next()
	if err != nil {
		return fmt.Errorf("%w: %w", class, err)
	}
	if !open.IsContainer || open.Type != tlv.TypeStructure {
		return fmt.Errorf("%w: expected a structure, got 0x%02X", class, open.Type)
	}
	return nil
}

// isUnsigned reports whether el is an unsigned integer of any width.
func isUnsigned(el tlv.Element) bool {
	return el.Type >= tlv.TypeUnsignedInt1 && el.Type <= tlv.TypeUnsignedInt8
}

// skipElement drains el when it opened a container.
func skipElement(dec *tlv.Decoder, el tlv.Element) error {
	if el.IsContainer {
		return skipContainer(dec)
	}
	return nil
}

// UnmarshalWriteResponseTLV decodes a WriteResponseMessage — matter.js
// TlvWriteResponse.ts:15-19: WriteResponses (0), an array of
// AttributeStatusIB (TlvAttributeStatus.ts: Path (0), Status (1)).
func UnmarshalWriteResponseTLV(dec *tlv.Decoder) (WriteResponse, error) {
	if err := openStruct(dec, ErrInvalidWriteResponse); err != nil {
		return WriteResponse{}, err
	}
	var wr WriteResponse
	for {
		el, err := dec.Next()
		if err != nil {
			return WriteResponse{}, fmt.Errorf("%w: %w", ErrInvalidWriteResponse, err)
		}
		if el.IsEndContainer {
			return wr, nil
		}
		if el.Tag.Kind != tlv.TagKindContext || el.Tag.Number != uint32(tagWriteRespResponses) {
			if err := skipElement(dec, el); err != nil {
				return WriteResponse{}, fmt.Errorf("%w: %w", ErrInvalidWriteResponse, err)
			}
			continue
		}
		if !el.IsContainer || el.Type != tlv.TypeArray {
			return WriteResponse{}, fmt.Errorf("%w: WriteResponses is not an array", ErrInvalidWriteResponse)
		}
		for {
			ib, err := dec.Next()
			if err != nil {
				return WriteResponse{}, fmt.Errorf("%w: %w", ErrInvalidWriteResponse, err)
			}
			if ib.IsEndContainer {
				break
			}
			if taggedArrayElement(ib) || !ib.IsContainer || ib.Type != tlv.TypeStructure {
				return WriteResponse{}, fmt.Errorf("%w: AttributeStatusIB is not a structure", ErrInvalidWriteResponse)
			}
			st, _, err := readAttributeStatusFields(dec)
			if err != nil {
				return WriteResponse{}, fmt.Errorf("%w: %w", ErrInvalidWriteResponse, err)
			}
			wr.Responses = append(wr.Responses, st)
		}
	}
}

// readAttributeStatusFields reads an AttributeStatusIB after its opener,
// with its path's EnableTagCompression flag.
// Its path and its status are mandatory (matter.js TlvAttributeStatus.ts:
// 16-17 at effbe2151, both TlvField; review II, R2-P1-req2-09).
func readAttributeStatusFields(dec *tlv.Decoder) (st AttributeStatus, compressed bool, err error) {
	sawPath, sawStatus := false, false
	for {
		el, err := dec.Next()
		if err != nil {
			return AttributeStatus{}, false, err
		}
		if el.IsEndContainer {
			if !sawPath || !sawStatus {
				return AttributeStatus{}, false, errors.New("im: AttributeStatusIB without its path or status")
			}
			return st, compressed, nil
		}
		switch {
		case el.Tag.Kind == tlv.TagKindContext && el.Tag.Number == uint32(tagAttributeStatusPath) && el.IsContainer && el.Type == tlv.TypeList:
			if st.Path, compressed, err = readReportPathFields(dec); err != nil {
				return AttributeStatus{}, false, err
			}
			sawPath = true
		case el.Tag.Kind == tlv.TagKindContext && el.Tag.Number == uint32(tagAttributeStatusStatus) && el.IsContainer && el.Type == tlv.TypeStructure:
			if err := readStatusIBFields(dec, &st.Status); err != nil {
				return AttributeStatus{}, false, err
			}
			sawStatus = true
		default:
			if err := skipElement(dec, el); err != nil {
				return AttributeStatus{}, false, err
			}
		}
	}
}

// readReportPathFields reads an AttributePathIB after its opener —
// TlvAttributePath.ts: EnableTagCompression (0), Node (1), Endpoint (2),
// Cluster (3), Attribute (4), ListIndex (5, nullable) — returning the
// EnableTagCompression flag beside the path.
func readReportPathFields(dec *tlv.Decoder) (p ConcreteAttributePath, compressed bool, err error) {
	for {
		el, err := dec.Next()
		if err != nil {
			return ConcreteAttributePath{}, false, fmt.Errorf("%w: %w", ErrInvalidPath, err)
		}
		if el.IsEndContainer {
			return p, compressed, nil
		}
		if el.Tag.Kind != tlv.TagKindContext {
			if err := skipElement(dec, el); err != nil {
				return ConcreteAttributePath{}, false, err
			}
			continue
		}
		// A path integer is never masked into range — a device's endpoint
		// 65536 is not endpoint 0 — as on the request side
		// ([readAttributePathField], [uintField]).
		switch uint8(el.Tag.Number & 0xFF) {
		case tagAttrPathEnableTagCompression:
			compressed, err = boolField(el)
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
				continue
			}
			p.ListIndex, err = uint16Field(el)
		default:
			err = skipElement(dec, el)
		}
		if err != nil {
			return ConcreteAttributePath{}, false, fmt.Errorf("%w: %w", ErrInvalidPath, err)
		}
	}
}

// UnmarshalSubscribeResponseTLV decodes a SubscribeResponseMessage —
// matter.js TlvSubscribeResponse.ts:13-21: SubscriptionId (0) and
// MaxInterval (2), both mandatory.
func UnmarshalSubscribeResponseTLV(dec *tlv.Decoder) (SubscribeResponse, error) {
	if err := openStruct(dec, ErrInvalidSubscribeResponse); err != nil {
		return SubscribeResponse{}, err
	}
	var sr SubscribeResponse
	var haveID, haveMax bool
	for {
		el, err := dec.Next()
		if err != nil {
			return SubscribeResponse{}, fmt.Errorf("%w: %w", ErrInvalidSubscribeResponse, err)
		}
		if el.IsEndContainer {
			break
		}
		switch {
		case el.Tag.Kind == tlv.TagKindContext && el.Tag.Number == uint32(tagSubRespSubscriptionID) && isUnsigned(el):
			if el.Uint > 0xFFFFFFFF {
				return SubscribeResponse{}, fmt.Errorf("%w: SubscriptionId exceeds uint32", ErrInvalidSubscribeResponse)
			}
			sr.SubscriptionID, haveID = uint32(el.Uint), true
		case el.Tag.Kind == tlv.TagKindContext && el.Tag.Number == uint32(tagSubRespMaxInterval) && isUnsigned(el):
			if el.Uint > 0xFFFF {
				return SubscribeResponse{}, fmt.Errorf("%w: MaxInterval exceeds uint16", ErrInvalidSubscribeResponse)
			}
			sr.MaxInterval, haveMax = uint16(el.Uint), true
		default:
			if err := skipElement(dec, el); err != nil {
				return SubscribeResponse{}, fmt.Errorf("%w: %w", ErrInvalidSubscribeResponse, err)
			}
		}
	}
	if !haveID || !haveMax {
		return SubscribeResponse{}, fmt.Errorf("%w: SubscriptionId and MaxInterval are mandatory", ErrInvalidSubscribeResponse)
	}
	return sr, nil
}

// EventDataReader extracts an event's Data from the TLV stream, as
// [AttributeValueReader] does an attribute value: dec is positioned after
// el, and a container's members are the reader's to drain.
type EventDataReader func(path ConcreteEventPath, el tlv.Element, dec *tlv.Decoder) (AttributeValue, error)

// UnmarshalReportDataTLV decodes a ReportDataMessage as a client receives
// it — matter.js packages/types/src/protocol/messages/TlvDataReport.ts:17-31
// at effbe2151: SubscriptionId (0), AttributeReports (1), EventReports (2),
// MoreChunkedMessages (3), SuppressResponse (4). An AttributeReportIB is
// a status (AttributeStatusIB) or data (AttributeDataIB: DataVersion (0,
// optional), Path (1), Data (2), the value read through valueReader); an
// EventReportIB a status (EventStatusIB) or data (EventDataIB: Path (0),
// EventNumber (1), Priority (2), the four optional timestamps (3-6), Data
// (7, optional) through eventReader) — TlvAttributeReport.ts,
// TlvAttributeReportData.ts, TlvEventReport.ts, TlvEventData.ts. A nil
// reader skips the values. The path's EnableTagCompression flag is kept on
// the report for the client to resolve (InputChunk.ts:252-273).
func UnmarshalReportDataTLV(dec *tlv.Decoder, valueReader AttributeValueReader, eventReader EventDataReader) (ReportData, error) {
	if err := openStruct(dec, ErrInvalidReportData); err != nil {
		return ReportData{}, err
	}
	var rd ReportData
	for {
		el, err := dec.Next()
		if err != nil {
			return ReportData{}, fmt.Errorf("%w: %w", ErrInvalidReportData, err)
		}
		if el.IsEndContainer {
			return rd, nil
		}
		if el.Tag.Kind != tlv.TagKindContext {
			if err := skipElement(dec, el); err != nil {
				return ReportData{}, fmt.Errorf("%w: %w", ErrInvalidReportData, err)
			}
			continue
		}
		switch uint8(el.Tag.Number & 0xFF) {
		case tagReportSubscriptionID:
			// A scalar field of another type is refused, not read as zero
			// or entered (review II, R2-P1-req2-09).
			if rd.SubscriptionID, err = uint32Field(el); err != nil {
				return ReportData{}, fmt.Errorf("%w: SubscriptionId: %w", ErrInvalidReportData, err)
			}
			rd.HasSubscription = true
		case tagReportAttributeReports:
			if !el.IsContainer || el.Type != tlv.TypeArray {
				return ReportData{}, fmt.Errorf("%w: AttributeReports is not an array", ErrInvalidReportData)
			}
			if rd.Reports, err = readAttributeReports(dec, valueReader); err != nil {
				return ReportData{}, fmt.Errorf("%w: %w", ErrInvalidReportData, err)
			}
		case tagReportEventReports:
			if !el.IsContainer || el.Type != tlv.TypeArray {
				return ReportData{}, fmt.Errorf("%w: EventReports is not an array", ErrInvalidReportData)
			}
			if rd.EventReports, err = readEventReports(dec, eventReader); err != nil {
				return ReportData{}, fmt.Errorf("%w: %w", ErrInvalidReportData, err)
			}
		case tagReportMoreChunkedMessages:
			if rd.MoreChunkedMessages, err = boolField(el); err != nil {
				return ReportData{}, fmt.Errorf("%w: MoreChunkedMessages: %w", ErrInvalidReportData, err)
			}
		case tagReportSuppressResponse:
			if rd.SuppressResponse, err = boolField(el); err != nil {
				return ReportData{}, fmt.Errorf("%w: SuppressResponse: %w", ErrInvalidReportData, err)
			}
		default:
			if err := skipElement(dec, el); err != nil {
				return ReportData{}, fmt.Errorf("%w: %w", ErrInvalidReportData, err)
			}
		}
	}
}

// readAttributeReports reads the AttributeReportIB array after its opener.
func readAttributeReports(dec *tlv.Decoder, valueReader AttributeValueReader) ([]AttributeReport, error) {
	var out []AttributeReport
	for {
		ib, err := dec.Next()
		if err != nil {
			return nil, err
		}
		if ib.IsEndContainer {
			return out, nil
		}
		if taggedArrayElement(ib) || !ib.IsContainer || ib.Type != tlv.TypeStructure {
			return nil, errors.New("im: AttributeReportIB is not a structure")
		}
		rep, err := readAttributeReport(dec, valueReader)
		if err != nil {
			return nil, err
		}
		out = append(out, rep)
	}
}

// readAttributeReport reads one AttributeReportIB after its opener.
// Exactly one of AttributeStatus and AttributeData is present; a block
// with neither or both is refused (review II, R2-P1-req2-09).
func readAttributeReport(dec *tlv.Decoder, valueReader AttributeValueReader) (AttributeReport, error) {
	var rep AttributeReport
	members := 0
	for {
		el, err := dec.Next()
		if err != nil {
			return AttributeReport{}, err
		}
		if el.IsEndContainer {
			if members != 1 {
				return AttributeReport{}, fmt.Errorf("im: AttributeReportIB carries %d of AttributeStatusIB and AttributeDataIB, want one", members)
			}
			return rep, nil
		}
		switch {
		case el.Tag.Kind == tlv.TagKindContext && el.Tag.Number == uint32(tagAttributeReportStatus) && el.IsContainer && el.Type == tlv.TypeStructure:
			st, compressed, err := readAttributeStatusFields(dec)
			if err != nil {
				return AttributeReport{}, err
			}
			rep.IsStatus, rep.Path, rep.Status, rep.TagCompression = true, st.Path, st.Status, compressed
			members++
		case el.Tag.Kind == tlv.TagKindContext && el.Tag.Number == uint32(tagAttributeReportData) && el.IsContainer && el.Type == tlv.TypeStructure:
			if err := readAttributeReportData(dec, &rep, valueReader); err != nil {
				return AttributeReport{}, err
			}
			members++
		default:
			if err := skipElement(dec, el); err != nil {
				return AttributeReport{}, err
			}
		}
	}
}

// readAttributeReportData reads an AttributeDataIB after its opener into
// rep. Its members are taken in any order; the Data is read once the
// structure ends, so the reader sees the final path whatever the order on
// the wire, as the server's write decoder ([readAttributeData]; review
// II, R2-P6-wire-0505).
func readAttributeReportData(dec *tlv.Decoder, rep *AttributeReport, valueReader AttributeValueReader) error {
	var dataAt tlv.Decoder
	hasData := false
	for {
		mark := *dec
		el, err := dec.Next()
		if err != nil {
			return err
		}
		if el.IsEndContainer {
			if !hasData || valueReader == nil {
				return nil
			}
			data, err := dataAt.Next()
			if err != nil {
				return err
			}
			rep.Value, err = valueReader(rep.Path, data, &dataAt)
			return err
		}
		if el.Tag.Kind != tlv.TagKindContext {
			if err := skipElement(dec, el); err != nil {
				return err
			}
			continue
		}
		switch uint8(el.Tag.Number & 0xFF) {
		case tagAttributeDataDataVersion:
			// TlvUInt32 (TlvAttributeReportData.ts:15): refused when wider,
			// never masked ([uintField]).
			if rep.DataVersion, err = idField[datatype.DataVersion](el); err != nil {
				return err
			}
			rep.HasDataVersion = true
		case tagAttributeDataPath:
			if !el.IsContainer || el.Type != tlv.TypeList {
				return errors.New("im: AttributeDataIB path is not a list")
			}
			if rep.Path, rep.TagCompression, err = readReportPathFields(dec); err != nil {
				return err
			}
		case tagAttributeDataValue:
			hasData, dataAt = true, mark
			if err := skipElement(dec, el); err != nil {
				return err
			}
		default:
			if err := skipElement(dec, el); err != nil {
				return err
			}
		}
	}
}

// readEventReports reads the EventReportIB array after its opener.
func readEventReports(dec *tlv.Decoder, eventReader EventDataReader) ([]EventReport, error) {
	var out []EventReport
	for {
		ib, err := dec.Next()
		if err != nil {
			return nil, err
		}
		if ib.IsEndContainer {
			return out, nil
		}
		if taggedArrayElement(ib) || !ib.IsContainer || ib.Type != tlv.TypeStructure {
			return nil, errors.New("im: EventReportIB is not a structure")
		}
		var rep EventReport
		// Exactly one of EventStatusIB and EventDataIB, as the
		// AttributeReportIB decoder holds its two ([readAttributeReport];
		// review II, R2-P6-wire-0516).
		members := 0
		for {
			el, err := dec.Next()
			if err != nil {
				return nil, err
			}
			if el.IsEndContainer {
				if members != 1 {
					return nil, fmt.Errorf("im: EventReportIB carries %d of EventStatusIB and EventDataIB, want one", members)
				}
				break
			}
			switch {
			case el.Tag.Kind == tlv.TagKindContext && el.Tag.Number == uint32(tagEventReportStatus) && el.IsContainer && el.Type == tlv.TypeStructure:
				if err := readEventStatusFields(dec, &rep); err != nil {
					return nil, err
				}
				rep.IsStatus = true
				members++
			case el.Tag.Kind == tlv.TagKindContext && el.Tag.Number == uint32(tagEventReportData) && el.IsContainer && el.Type == tlv.TypeStructure:
				if err := readEventDataFields(dec, &rep, eventReader); err != nil {
					return nil, err
				}
				members++
			default:
				if err := skipElement(dec, el); err != nil {
					return nil, err
				}
			}
		}
		out = append(out, rep)
	}
}

// readEventStatusFields reads an EventStatusIB after its opener
// (TlvEventStatus.ts: Path (0), Status (1)).
func readEventStatusFields(dec *tlv.Decoder, rep *EventReport) error {
	var hasPath, hasStatus bool
	for {
		el, err := dec.Next()
		if err != nil {
			return err
		}
		if el.IsEndContainer {
			// Path and Status are both required, as the attribute side
			// requires its status's (R2-P6-wire-0516).
			if !hasPath || !hasStatus {
				return errors.New("im: EventStatusIB without its path or its status")
			}
			return nil
		}
		switch {
		case el.Tag.Kind == tlv.TagKindContext && el.Tag.Number == uint32(tagEventStatusPath) && el.IsContainer && el.Type == tlv.TypeList:
			if rep.Path, err = readEventPathFields(dec); err != nil {
				return err
			}
			hasPath = true
		case el.Tag.Kind == tlv.TagKindContext && el.Tag.Number == uint32(tagEventStatusStatus) && el.IsContainer && el.Type == tlv.TypeStructure:
			if err := readStatusIBFields(dec, &rep.Status); err != nil {
				return err
			}
			hasStatus = true
		default:
			if err := skipElement(dec, el); err != nil {
				return err
			}
		}
	}
}

// readEventDataFields reads an EventDataIB after its opener
// (TlvEventData.ts: Path (0), EventNumber (1), Priority (2),
// EpochTimestamp (3), SystemTimestamp (4), DeltaEpochTimestamp (5),
// DeltaSystemTimestamp (6), Data (7)). Its members are taken in any
// order; the Data is read once the structure ends, so the event reader
// sees the final path whatever the order on the wire, as the attribute
// side's ([readAttributeReportData]; review #107). matter.js keeps the
// Data as raw TLV (packages/types/src/protocol/types/TlvEventData.ts:26
// TlvAny at effbe2151) and takes the members by id
// (packages/types/src/tlv/TlvObject.ts:215-233).
func readEventDataFields(dec *tlv.Decoder, rep *EventReport, eventReader EventDataReader) error {
	rep.Received = &ReceivedEventData{}
	var dataAt tlv.Decoder
	hasData := false
	for {
		mark := *dec
		el, err := dec.Next()
		if err != nil {
			return err
		}
		if el.IsEndContainer {
			if !hasData {
				return nil
			}
			data, err := dataAt.Next()
			if err != nil {
				return err
			}
			rep.Data, err = eventReader(rep.Path, data, &dataAt)
			return err
		}
		if el.Tag.Kind != tlv.TagKindContext {
			if err := skipElement(dec, el); err != nil {
				return err
			}
			continue
		}
		switch uint8(el.Tag.Number & 0xFF) {
		case tagEventDataPath:
			if !el.IsContainer || el.Type != tlv.TypeList {
				return errors.New("im: EventDataIB path is not a list")
			}
			if rep.Path, err = readEventPathFields(dec); err != nil {
				return err
			}
		case tagEventDataNumber:
			if rep.Number, err = idField[datatype.EventNumber](el); err != nil {
				return err
			}
		case tagEventDataPriority:
			// The priority is an 8-bit value here; one that does not fit is
			// refused, not masked into another priority.
			priority, err := uint8Field(el)
			if err != nil {
				return err
			}
			rep.Priority = EventPriority(priority)
		case tagEventDataEpochTimestamp:
			if rep.Timestamp, err = uint64Field(el); err != nil {
				return err
			}
			rep.Received.HasEpochTimestamp = true
		case tagEventDataSystemTimestamp:
			if rep.Received.SystemTimestamp, err = uint64Field(el); err != nil {
				return err
			}
			rep.Received.HasSystemTimestamp = true
		case tagEventDataDeltaEpochTimestamp:
			if rep.Received.DeltaEpochTimestamp, err = uint64Field(el); err != nil {
				return err
			}
			rep.Received.HasDeltaEpochTimestamp = true
		case tagEventDataDeltaSystemTimestamp:
			if rep.Received.DeltaSystemTimestamp, err = uint64Field(el); err != nil {
				return err
			}
			rep.Received.HasDeltaSystemTimestamp = true
		case tagEventDataData:
			// Read once the structure ends, with the final path.
			rep.Received.HasData = true
			hasData, dataAt = eventReader != nil, mark
			if err := skipElement(dec, el); err != nil {
				return err
			}
		default:
			if err := skipElement(dec, el); err != nil {
				return err
			}
		}
	}
}
