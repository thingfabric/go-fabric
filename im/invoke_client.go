// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package im

import (
	"fmt"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/tlv"
)

// The client side of Invoke: the encoder and decoder of every invoke this
// node initiates — the OTA Software Update Requestor's commands to its
// provider (ADR 0019) and every controller invoke of client/interaction
// (review II, R2-P6-doc-0563).
// The tags are the server side's; the shape is matter.js's TlvInvokeRequest
// / TlvInvokeResponse (packages/types/src/protocol/messages/).

// MarshalInvokeRequestTLV encodes req as an InvokeRequestMessage:
// [MarshalInvokeRequestTLVWith] with the zero [RequestEncoding], both
// flags written.
func MarshalInvokeRequestTLV(enc *tlv.Encoder, req InvokeRequest, fieldsWriter CommandFieldsWriter) {
	MarshalInvokeRequestTLVWith(enc, req, fieldsWriter, RequestEncoding{})
}

// MarshalInvokeRequestTLVWith encodes req as an InvokeRequestMessage, each
// command's fields through fieldsWriter, in matter.js TlvInvokeRequest's
// field order (packages/types/src/protocol/messages/TlvInvokeRequest.ts:17-39
// at effbe2151): SuppressResponse (0) and TimedRequest (1), each left out
// when it is false and how omits false flags, the DelayReportData (tag 3)
// when req carries one, both its fields written (TlvDelayReportData.ts,
// TlvField with a decode fallback only), then req's InteractionModelRevision — this module's
// [MatterInteractionModelRevision] when 0. fieldsWriter is required: it
// is called for every command data, and a nil one panics — unlike the
// reader of [UnmarshalInvokeResponseTLV], which may be nil (review II,
// R2-P6-api-0566).
func MarshalInvokeRequestTLVWith(enc *tlv.Encoder, req InvokeRequest, fieldsWriter CommandFieldsWriter, how RequestEncoding) {
	enc.StartStruct(tlv.AnonymousTag())
	if req.SuppressResponse || !how.OmitFalseFlags {
		enc.PutBool(tlv.ContextTag(tagInvokeReqSuppressResponse), req.SuppressResponse)
	}
	if req.TimedRequest || !how.OmitFalseFlags {
		enc.PutBool(tlv.ContextTag(tagInvokeReqTimedRequest), req.TimedRequest)
	}
	enc.StartArray(tlv.ContextTag(tagInvokeReqInvokeRequests))
	for _, inv := range req.Invokes {
		enc.StartStruct(tlv.AnonymousTag())
		marshalCommandPath(enc, tlv.ContextTag(tagCmdDataPath), inv.Path)
		fieldsWriter(enc, tlv.ContextTag(tagCmdDataFields), inv.Fields)
		if inv.HasCommandRef {
			enc.PutUint(tlv.ContextTag(tagCmdDataRef), uint64(inv.CommandRef))
		}
		_ = enc.EndContainer()
	}
	_ = enc.EndContainer()
	if d := req.DelayReportData; d != nil {
		enc.StartStruct(tlv.ContextTag(tagInvokeReqDelayReportData))
		enc.PutUint(tlv.ContextTag(0), uint64(d.DelayMinMs))
		enc.PutUint(tlv.ContextTag(1), uint64(d.DelayJitterWindowMs))
		_ = enc.EndContainer()
	}
	revision := req.InteractionModelRevision
	if revision == 0 {
		revision = MatterInteractionModelRevision
	}
	enc.PutUint(tlv.ContextTag(tagInteractionModelRevision), uint64(revision))
	_ = enc.EndContainer()
}

// UnmarshalInvokeResponseTLV decodes an InvokeResponseMessage, each
// command response's fields through fieldsReader (nil skips them).
// CommandFields that is no structure, and any error of fieldsReader — a
// typed [StatusCodeError] reject included — fails the whole response with
// an error wrapping [ErrInvalidInvokeRequest] and the reader's error; it is
// never an entry without fields nor a per-command status. A command
// response that carries no CommandFields while fieldsReader refuses {}
// with a typed reject is discarded: Responses holds no entry for it, as
// matter.js discards an invoke response without its mandated payload
// (decision 535).
func UnmarshalInvokeResponseTLV(dec *tlv.Decoder, fieldsReader CommandFieldsReader) (InvokeResponse, error) {
	open, err := dec.Next()
	if err != nil {
		return InvokeResponse{}, err
	}
	if !open.IsContainer || open.Type != tlv.TypeStructure {
		return InvokeResponse{}, fmt.Errorf("%w: InvokeResponse is not a struct", ErrInvalidInvokeRequest)
	}
	var resp InvokeResponse
	for {
		el, err := dec.Next()
		if err != nil {
			return InvokeResponse{}, err
		}
		if el.IsEndContainer {
			return resp, nil
		}
		if el.Tag.Kind != tlv.TagKindContext {
			if el.IsContainer {
				if err := skipContainer(dec); err != nil {
					return InvokeResponse{}, err
				}
			}
			continue
		}
		switch uint8(el.Tag.Number & 0xFF) {
		case tagInvokeRespSuppressResponse:
			if resp.SuppressResponse, err = boolField(el); err != nil {
				return InvokeResponse{}, fmt.Errorf("%w: %w", ErrInvalidInvokeRequest, err)
			}
		case tagInvokeRespMoreChunked:
			if resp.MoreChunkedMessages, err = boolField(el); err != nil {
				return InvokeResponse{}, fmt.Errorf("%w: %w", ErrInvalidInvokeRequest, err)
			}
		case tagInvokeRespResponses:
			if !el.IsContainer || el.Type != tlv.TypeArray {
				return InvokeResponse{}, fmt.Errorf("%w: InvokeResponses not array", ErrInvalidInvokeRequest)
			}
			if resp.Responses, err = readInvokeResponseIBs(dec, fieldsReader); err != nil {
				return InvokeResponse{}, err
			}
		default:
			if el.IsContainer {
				if err := skipContainer(dec); err != nil {
					return InvokeResponse{}, err
				}
			}
		}
	}
}

// readInvokeResponseIBs reads the InvokeResponses array after its opener.
func readInvokeResponseIBs(dec *tlv.Decoder, fieldsReader CommandFieldsReader) ([]InvokeResponseEntry, error) {
	var out []InvokeResponseEntry
	for {
		ib, err := dec.Next()
		if err != nil {
			return nil, err
		}
		if ib.IsEndContainer {
			return out, nil
		}
		if taggedArrayElement(ib) || !ib.IsContainer || ib.Type != tlv.TypeStructure {
			return nil, fmt.Errorf("%w: InvokeResponseIB not struct", ErrInvalidInvokeRequest)
		}
		ent, keep, err := readInvokeResponseIB(dec, fieldsReader)
		if err != nil {
			return nil, err
		}
		if keep {
			out = append(out, ent)
		}
	}
}

// readInvokeResponseIB reads one InvokeResponseIB after its opener: a
// CommandDataIB (tag 0) or a CommandStatusIB (tag 1).
//
// Exactly one of the two is present, as in every InvokeResponseIB
// matter.js decodes (TlvInvokeResponseData.ts); a block with neither or
// both is refused, not read as a success (review II, R2-P1-req2-09).
//
// keep is false for a command response that carries no CommandFields
// while fieldsReader refuses them read as {} — a response command with a
// mandatory field: the entry is discarded, as matter.js discards an invoke
// response without its mandated payload when commandFields is undefined
// and the response schema is not TlvVoid
// (packages/protocol/src/action/client/ClientInteraction.ts:573-578 at
// effbe2151); the command then has no response, which the client reports
// as NoCommandResponse (:638-666; decision 535).
func readInvokeResponseIB(dec *tlv.Decoder, fieldsReader CommandFieldsReader) (ent InvokeResponseEntry, keep bool, err error) {
	members := 0
	discard := false
	for {
		el, err := dec.Next()
		if err != nil {
			return InvokeResponseEntry{}, false, err
		}
		if el.IsEndContainer {
			if members != 1 {
				return InvokeResponseEntry{}, false, fmt.Errorf("%w: InvokeResponseIB carries %d of CommandDataIB and CommandStatusIB, want one", ErrInvalidInvokeRequest, members)
			}
			if discard {
				return InvokeResponseEntry{}, false, nil
			}
			return ent, true, nil
		}
		if el.Tag.Kind != tlv.TagKindContext || !el.IsContainer {
			if el.IsContainer {
				if err := skipContainer(dec); err != nil {
					return InvokeResponseEntry{}, false, err
				}
			}
			continue
		}
		switch uint8(el.Tag.Number & 0xFF) {
		case tagInvokeRespCommandData:
			inv, err := readCommandInvocation(dec, fieldsReader)
			if err != nil {
				return InvokeResponseEntry{}, false, err
			}
			// The server's per-command outcome is no client's: a command
			// response whose CommandFields is no structure does not decode —
			// the response is an error, never a Success without fields
			// (R2-C2-wire-0551).
			if inv.fieldsNotStructure {
				return InvokeResponseEntry{}, false, fmt.Errorf("%w: command response %v: CommandFields is not a structure",
					ErrInvalidInvokeRequest, inv.Path)
			}
			// A typed reject of the client's fields reader fails the
			// response as well, every command of it: matter.js's invoke
			// throws from the response's decodeTlv, whatever the error's
			// class, and maps none to a per-command status
			// (packages/protocol/src/action/client/ClientInteraction.ts:580
			// at effbe2151, no catch in #invokeSingle; #executeBatch rejects
			// every pending command of the batch, :1007-1012; R2-C2-wire-0551,
			// decision 531).
			if inv.fieldsReject != nil {
				return InvokeResponseEntry{}, false, fmt.Errorf("%w: command response %v: fields: %w",
					ErrInvalidInvokeRequest, inv.Path, inv.fieldsReject)
			}
			discard = inv.absentFieldsRejected
			ent.Path, ent.Response, ent.HasResponse = responsePath(inv.Path), inv.Fields, inv.Fields != nil
			ent.CommandRef, ent.HasCommandRef = inv.CommandRef, inv.HasCommandRef
			members++
		case tagInvokeRespCommandStatus:
			if err := readCommandStatusIB(dec, &ent); err != nil {
				return InvokeResponseEntry{}, false, err
			}
			ent.IsStatus = true
			members++
		default:
			if err := skipContainer(dec); err != nil {
				return InvokeResponseEntry{}, false, err
			}
		}
	}
}

// readCommandStatusIB reads a CommandStatusIB after its opener. Its path
// and its status are mandatory (matter.js TlvCommandStatus.ts:16-17 at
// effbe2151, both TlvField).
func readCommandStatusIB(dec *tlv.Decoder, ent *InvokeResponseEntry) error {
	sawPath, sawStatus := false, false
	for {
		el, err := dec.Next()
		if err != nil {
			return err
		}
		if el.IsEndContainer {
			if !sawPath || !sawStatus {
				return fmt.Errorf("%w: CommandStatusIB without its path or status", ErrInvalidInvokeRequest)
			}
			return nil
		}
		if el.Tag.Kind != tlv.TagKindContext {
			if el.IsContainer {
				if err := skipContainer(dec); err != nil {
					return err
				}
			}
			continue
		}
		switch uint8(el.Tag.Number & 0xFF) {
		case tagCmdStatusPath:
			if !el.IsContainer || el.Type != tlv.TypeList {
				return fmt.Errorf("%w: CommandPathIB not list", ErrInvalidInvokeRequest)
			}
			p, err := readCommandPathFields(dec)
			if err != nil {
				return err
			}
			ent.Path, sawPath = responsePath(p), true
		case tagCmdStatusStatus:
			if !el.IsContainer || el.Type != tlv.TypeStructure {
				return fmt.Errorf("%w: StatusIB not struct", ErrInvalidStatusIB)
			}
			if err := readStatusIBFields(dec, &ent.Status); err != nil {
				return err
			}
			sawStatus = true
		case tagCmdStatusRef:
			// TlvUInt16 (TlvCommandStatus.ts:18): refused when wider, never
			// masked onto another command's reference ([uintField]).
			ref, err := uint16Field(el)
			if err != nil {
				return err
			}
			ent.CommandRef = ref
			ent.HasCommandRef = true
		default:
			if el.IsContainer {
				if err := skipContainer(dec); err != nil {
					return err
				}
			}
		}
	}
}

// readStatusIBFields reads a StatusIB's fields after its opener. Status
// is mandatory (matter.js TlvStatus.ts:15 at effbe2151), as
// [UnmarshalStatusIBTLV] holds it: a block without it is refused, not
// read as Success; a member it does not know is skipped whole (review
// II, R2-P1-req2-09).
func readStatusIBFields(dec *tlv.Decoder, st *StatusIB) error {
	sawStatus := false
	for {
		f, err := dec.Next()
		if err != nil {
			return err
		}
		if f.IsEndContainer {
			if !sawStatus {
				return fmt.Errorf("%w: missing Status", ErrInvalidStatusIB)
			}
			return nil
		}
		if f.Tag.Kind != tlv.TagKindContext {
			if err := skipElement(dec, f); err != nil {
				return err
			}
			continue
		}
		switch uint8(f.Tag.Number & 0xFF) {
		case tagStatusIBStatus:
			status, err := statusIBField(f)
			if err != nil {
				return err
			}
			st.Status = contract.Status(status)
			sawStatus = true
		case tagStatusIBClusterStatus:
			if st.ClusterStatus, err = statusIBField(f); err != nil {
				return err
			}
			st.HasClusterStatus = true
		default:
			if err := skipElement(dec, f); err != nil {
				return err
			}
		}
	}
}

// responsePath is the path of a response entry. An entry whose path names
// no endpoint is accepted and read on endpoint 0: matter.js decodes the
// response with the endpoint optional
// (packages/types/src/protocol/types/TlvCommandPath.ts:16,
// packages/protocol/src/interaction/InteractionMessenger.ts:1299 at
// effbe2151) and copies the path into its result unchecked
// (packages/protocol/src/action/client/ClientInteraction.ts:596-600,
// ClientInteraction.ts:625-629), the answer matched to its command by position or CommandRef
// (ClientInteraction.ts:557-558, ClientInteraction.ts:610-611), never by this path. connectedhomeip refuses the
// whole response (src/app/CommandSender.cpp:445, CommandSender.cpp:458, CommandSender.cpp:489 at 043d5633).
// Endpoint 0 stands where matter.js's result holds no endpoint.
func responsePath(p CommandPath) ConcreteCommandPath {
	switch p := p.(type) {
	case ConcreteCommandPath:
		return p
	case WildcardCommandPath:
		return p.At(0)
	}
	return ConcreteCommandPath{}
}
