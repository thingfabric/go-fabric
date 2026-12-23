// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package im

import (
	"context"
	"errors"
	"fmt"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/pairsignal"
	"thingfabric.dev/go-fabric/internal/thobserve"
	"thingfabric.dev/go-fabric/schema"

	"thingfabric.dev/go-fabric/tlv"
)

// InvokeRequestMessage tag numbers (Matter Core Spec §10.7.9).
const (
	tagInvokeReqSuppressResponse uint8 = 0
	tagInvokeReqTimedRequest     uint8 = 1
	tagInvokeReqInvokeRequests   uint8 = 2
	// tagInvokeReqDelayReportData is Matter 1.7's DelayReportData
	// (matter.js packages/types/src/protocol/messages/TlvInvokeRequest.ts:36
	// at effbe2151): decoded and validated by the server, written by the
	// client — see [InvokeRequest.DelayReportData].
	tagInvokeReqDelayReportData uint8 = 3
)

// InvokeResponseMessage tag numbers.
const (
	tagInvokeRespSuppressResponse uint8 = 0
	tagInvokeRespResponses        uint8 = 1
	tagInvokeRespMoreChunked      uint8 = 2
)

// DefaultMaxPathsPerInvoke is the ceiling on CommandDataIBs a single
// InvokeRequest batch may carry. Mirrors matter.js
// packages/types/src/protocol/definitions/interaction.ts
// DEFAULT_MAX_PATHS_PER_INVOKE — the same value the bridge advertises
// via BasicInformation.MaxPathsPerInvoke (0x0016,
// cluster/core/basic_information.go) and the CASE SessionParameters
// negotiation. Defined here (the protocol layer) rather than in
// cluster/core so [ValidateInvokeBatch] can enforce the exact number
// the bridge advertises without an import cycle.
const DefaultMaxPathsPerInvoke = 10

// CommandDataIB / CommandStatusIB tag numbers.
const (
	tagCmdDataPath   uint8 = 0
	tagCmdDataFields uint8 = 1
	tagCmdDataRef    uint8 = 2

	tagCmdStatusPath   uint8 = 0
	tagCmdStatusStatus uint8 = 1
	tagCmdStatusRef    uint8 = 2

	// InvokeResponseIB choice tags.
	tagInvokeRespCommandData   uint8 = 0
	tagInvokeRespCommandStatus uint8 = 1
)

// Errors.
var (
	// ErrInvalidInvokeRequest is returned for malformed invokes.
	ErrInvalidInvokeRequest = errors.New("im: invalid InvokeRequest")
)

// InvokeRequest is the in-memory form of an InvokeRequestMessage.
type InvokeRequest struct {
	// SuppressResponse and TimedRequest are optional on the wire: the
	// decoder reads an absent flag as false, as matter.js does
	// (TlvInvokeRequest.ts:23, :30 at effbe2151; its server answers an
	// absent SuppressResponse, InteractionServer.ts:1114-1119, and defaults
	// TimedRequest to false, :981). [MarshalInvokeRequestTLV] writes both;
	// [MarshalInvokeRequestTLVWith] may leave a false one out.
	SuppressResponse bool
	TimedRequest     bool
	Invokes          []CommandInvocation
	// DelayReportData is the request's DelayReportData field, nil when
	// absent. matter.js always decodes it and refuses a malformed one; the
	// bridge defers the subscription reports it asks for
	// (BD-Matter-DelayReportData).
	DelayReportData *DelayReportData
	// InteractionModelRevision is the request's InteractionModelRevision
	// (tag 0xFF, TlvInvokeRequest.ts:38 at effbe2151):
	// [MarshalInvokeRequestTLV] writes it, 0 writing
	// [MatterInteractionModelRevision]; [UnmarshalInvokeRequestTLV] fills
	// it, 0 when the field is absent. The server acts on neither.
	InteractionModelRevision uint8
}

// DelayReportData is the DelayReportData structure of an InvokeRequest
// (matter.js TlvDelayReportData): both fields uint16 milliseconds,
// default 0.
type DelayReportData struct {
	DelayMinMs          uint16
	DelayJitterWindowMs uint16
}

// invokeDecodeStatusError is a malformed InvokeRequest field with the
// status matter.js answers it with: a wrong type ends the decode with an
// UnexpectedDataError, which carries no status, so the answer is Failure
// (packages/types/src/tlv/TlvObject.ts:206-207, TlvNumber.ts:125-131,
// packages/protocol/src/interaction/InteractionMessenger.ts:447-474 at
// effbe2151); a value outside the field's range is a ValidationError
// (ConstraintError).
type invokeDecodeStatusError struct {
	msg    string
	status contract.Status
}

func (e invokeDecodeStatusError) Error() string                     { return e.msg }
func (e invokeDecodeStatusError) MatterStatusCode() contract.Status { return e.status }
func (invokeDecodeStatusError) Is(target error) bool                { return target == ErrInvalidInvokeRequest }

// readDelayReportData decodes the DelayReportData structure whose opening
// element el is.
func readDelayReportData(dec *tlv.Decoder, el tlv.Element) (*DelayReportData, error) {
	if !el.IsContainer || el.Type != tlv.TypeStructure {
		if el.IsContainer {
			_ = skipContainer(dec)
		}
		return nil, invokeDecodeStatusError{"im: invalid InvokeRequest: DelayReportData not a structure", contract.StatusFailure}
	}
	out := &DelayReportData{}
	var later laterErrors
	for {
		f, err := dec.Next()
		if err != nil {
			return nil, fmt.Errorf("%w: DelayReportData: %w", ErrInvalidInvokeRequest, err)
		}
		if f.IsEndContainer {
			if later.first != nil {
				return nil, later.first
			}
			return out, nil
		}
		if f.IsContainer {
			if err := skipContainer(dec); err != nil {
				return nil, err
			}
		}
		if f.Tag.Kind != tlv.TagKindContext || f.Tag.Number > 1 {
			continue
		}
		if f.Type < tlv.TypeUnsignedInt1 || f.Type > tlv.TypeUnsignedInt8 {
			return nil, invokeDecodeStatusError{"im: invalid InvokeRequest: DelayReportData field is not an unsigned integer", contract.StatusFailure}
		}
		if f.Uint > 0xFFFF {
			_ = later.keep(invokeDecodeStatusError{"im: invalid InvokeRequest: DelayReportData field exceeds uint16", contract.StatusConstraintError})
			continue
		}
		if f.Tag.Number == 0 {
			out.DelayMinMs = uint16(f.Uint)
		} else {
			out.DelayJitterWindowMs = uint16(f.Uint)
		}
	}
}

// CommandInvocation is one entry in InvokeRequests. Path is a
// [ConcreteCommandPath] or a [WildcardCommandPath]; it must be set.
type CommandInvocation struct {
	Path          CommandPath
	Fields        any // cluster-native struct produced by [CommandFieldsReader]
	CommandRef    uint16
	HasCommandRef bool
	// DecodeStatus is non-Success when the [CommandFieldsReader] rejected
	// the command's fields with a typed [StatusCodeError] (a value outside
	// its schema type, for instance). Fields is nil then, and
	// [HandleInvokeRequest] answers the command with that status instead
	// of invoking it — the per-command outcome matter.js produces when
	// requestTlv.validate throws (packages/protocol/src/action/server/
	// CommandInvokeResponse.ts:484-487 at effbe2151, the failure the
	// command's status :509-546).
	DecodeStatus contract.Status
	// fieldsNotStructure records that CommandFields was no structure —
	// DecodeStatus is INVALID_COMMAND then, the reader not called: a
	// client decoding a response refuses it ([readInvokeResponseIB]).
	fieldsNotStructure bool
	// fieldsReject is the reader's typed reject of CommandFields the
	// CommandDataIB carries (DecodeStatus is its status): a client decoding
	// a response refuses it ([readInvokeResponseIB]). Nil for absent
	// CommandFields read as {}.
	fieldsReject error
	// absentFieldsRejected records that the CommandDataIB carried no
	// CommandFields and the reader refused them read as {} (DecodeStatus
	// is its status): a client decoding a response discards the entry
	// ([readInvokeResponseIB], decision 535).
	absentFieldsRejected bool
}

// CommandFieldsReader extracts the cluster-native fields struct from
// the TLV stream. The IM layer does not own cluster-native decoding;
// the implementation switches on `path.ClusterID()` / `path.CommandID()` and
// pulls elements from `dec` until the matching EndContainer arrives.
//
// `el` is the FIELDS container's opening element (TLV TypeStructure);
// `dec` is positioned just inside that container — calling
// `dec.Next()` returns the first field. Path is supplied so a single
// reader can dispatch across all cluster commands without an
// out-of-band cluster registry.
//
// Implementations that don't recognise the (cluster, command)
// pair MUST drain the container via the decoder's skip helper and
// return (nil, nil); the IM layer treats that as "fields skipped"
// and propagates path-only Invoke to the cluster server.
//
// A typed reject (an error carrying a [StatusCodeError]) normally leaves
// `dec` inside the fields container and the IM layer drains the rest. A
// reject the reader can only reach at the container's EndContainer — a
// mandatory field found missing — has consumed it already; such an error
// also implements [FieldsContainerConsumed] so the container is not
// drained twice.
type CommandFieldsReader func(path CommandPath, dec *tlv.Decoder, el tlv.Element) (any, error)

// FieldsContainerConsumed is implemented by a [CommandFieldsReader] reject
// returned after the reader consumed the fields container's EndContainer.
type FieldsContainerConsumed interface {
	error
	FieldsContainerConsumed() bool
}

// fieldsContainerConsumed reports whether err says the reader already
// consumed the fields container.
func fieldsContainerConsumed(err error) bool {
	c, ok := errors.AsType[FieldsContainerConsumed](err)
	return ok && c.FieldsContainerConsumed()
}

// UnmarshalInvokeRequestTLV decodes an InvokeRequestMessage.
func UnmarshalInvokeRequestTLV(dec *tlv.Decoder, fieldsReader CommandFieldsReader) (InvokeRequest, error) {
	open, err := dec.Next()
	if err != nil {
		return InvokeRequest{}, err
	}
	if !open.IsContainer || open.Type != tlv.TypeStructure {
		return InvokeRequest{}, fmt.Errorf("%w: expected struct, got 0x%02X", ErrInvalidInvokeRequest, open.Type)
	}
	var req InvokeRequest
	var hasInvokes bool
	var later laterErrors
	for {
		el, err := dec.Next()
		if err != nil {
			return InvokeRequest{}, fmt.Errorf("%w: %w", ErrInvalidInvokeRequest, err)
		}
		if el.IsEndContainer {
			if later.first != nil {
				return InvokeRequest{}, later.first
			}
			// InvokeRequests is mandatory (TlvField); SuppressResponse and
			// TimedRequest are optional and read as false when absent:
			// matter.js
			// packages/types/src/protocol/messages/TlvInvokeRequest.ts:23,
			// :30 (TlvOptionalField), :33 (TlvField) at effbe2151.
			if !hasInvokes {
				return InvokeRequest{}, fmt.Errorf("%w: %w", ErrInvalidInvokeRequest, missingField(tagInvokeReqInvokeRequests, "InvokeRequests"))
			}
			return req, nil
		}
		if err := contextMember(el); err != nil {
			return InvokeRequest{}, fmt.Errorf("%w: %w", ErrInvalidInvokeRequest, err)
		}
		switch uint8(el.Tag.Number & 0xFF) {
		case tagInvokeReqSuppressResponse:
			// TlvOptionalField(0, TlvBoolean): a SuppressResponse of another
			// type fails the decode, and the request is answered
			// (packages/types/src/protocol/messages/TlvInvokeRequest.ts:23
			// at effbe2151; SuppressResponseTest.ts:337-343 at effbe2151).
			if req.SuppressResponse, err = requestBoolField(el, "SuppressResponse"); err != nil {
				return InvokeRequest{}, fmt.Errorf("%w: %w", ErrInvalidInvokeRequest, err)
			}
		case tagInvokeReqTimedRequest:
			// TlvOptionalField(1, TlvBoolean), TlvInvokeRequest.ts:30 at
			// effbe2151: a TimedRequest of another type fails the decode
			// (FAILURE), never reads as false.
			if req.TimedRequest, err = requestBoolField(el, "TimedRequest"); err != nil {
				return InvokeRequest{}, fmt.Errorf("%w: %w", ErrInvalidInvokeRequest, err)
			}
		case tagInvokeReqInvokeRequests:
			if !el.IsContainer || el.Type != tlv.TypeArray {
				return InvokeRequest{}, fmt.Errorf("%w: InvokeRequests not array", ErrInvalidInvokeRequest)
			}
			invokes, err := readCommandData(dec, fieldsReader)
			if err := later.keep(err); err != nil {
				return InvokeRequest{}, err
			}
			req.Invokes = invokes
			hasInvokes = true
		case tagInvokeReqDelayReportData:
			drd, err := readDelayReportData(dec, el)
			if err := later.keep(err); err != nil {
				return InvokeRequest{}, err
			}
			req.DelayReportData = drd
		case tagInteractionModelRevision:
			if el.Type >= tlv.TypeUnsignedInt1 && el.Type <= tlv.TypeUnsignedInt8 && el.Uint <= 0xFF {
				req.InteractionModelRevision = uint8(el.Uint)
			}
		default:
			if el.IsContainer {
				if err := skipContainer(dec); err != nil {
					return InvokeRequest{}, err
				}
			}
		}
	}
}

func readCommandData(dec *tlv.Decoder, fieldsReader CommandFieldsReader) ([]CommandInvocation, error) {
	var out []CommandInvocation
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
			return out, nil
		}
		if taggedArrayElement(el) || !el.IsContainer || el.Type != tlv.TypeStructure {
			return nil, fmt.Errorf("%w: CommandDataIB not struct", ErrInvalidInvokeRequest)
		}
		inv, err := readCommandInvocation(dec, fieldsReader)
		if err := later.keep(err); err != nil {
			return nil, err
		}
		out = append(out, inv)
	}
}

// readCommandInvocation reads one CommandDataIB after its opener. Its
// members are taken by tag in any order, and the CommandFields are decoded
// once the structure has ended, against the final path: the fields reader
// picks its decoder by the path, so CommandFields ahead of the
// CommandPath used to be decoded against the zero path (review #107; the
// attribute side is R2-P6-wire-0505, [readAttributeData]). matter.js takes
// the fields by id (packages/types/src/tlv/TlvObject.ts:215-233 at
// effbe2151) and keeps CommandFields as raw TLV
// (packages/types/src/protocol/types/TlvCommandData.ts:18 TlvAny at effbe2151),
// decoded later with the command's schema. The CommandFields member is
// replayed from a copy of the decoder taken before it.
func readCommandInvocation(dec *tlv.Decoder, fieldsReader CommandFieldsReader) (CommandInvocation, error) {
	var inv CommandInvocation
	hasPath, hasFields := false, false
	var fieldsAt tlv.Decoder
	var later laterErrors
	for {
		mark := *dec
		el, err := dec.Next()
		if err != nil {
			return CommandInvocation{}, err
		}
		if el.IsEndContainer {
			if later.first != nil {
				return CommandInvocation{}, later.first
			}
			// CommandPath is mandatory: matter.js
			// packages/types/src/protocol/types/TlvCommandData.ts:17 at
			// effbe2151 (TlvField).
			if !hasPath {
				return CommandInvocation{}, fmt.Errorf("%w: %w", ErrInvalidInvokeRequest, missingField(tagCmdDataPath, "CommandDataIB.CommandPath"))
			}
			if err := finishCommandFields(&inv, hasFields, fieldsAt, fieldsReader); err != nil {
				return CommandInvocation{}, err
			}
			return inv, nil
		}
		if err := contextMember(el); err != nil {
			return CommandInvocation{}, fmt.Errorf("%w: %w", ErrInvalidInvokeRequest, err)
		}
		switch uint8(el.Tag.Number & 0xFF) {
		case tagCmdDataPath:
			if !el.IsContainer || el.Type != tlv.TypeList {
				return CommandInvocation{}, fmt.Errorf("%w: CommandPathIB not list", ErrInvalidInvokeRequest)
			}
			p, err := readCommandPathFields(dec)
			if err := later.keep(err); err != nil {
				return CommandInvocation{}, err
			}
			inv.Path = p
			hasPath = true
		case tagCmdDataFields:
			// Read once the structure ends, with the final path.
			hasFields, fieldsAt = true, mark
			if err := skipField(dec, el); err != nil {
				return CommandInvocation{}, fmt.Errorf("%w: drain fields: %w", ErrInvalidInvokeRequest, err)
			}
		case tagCmdDataRef:
			ref, err := uint16Field(el)
			if err != nil {
				if err := later.keep(fmt.Errorf("%w: CommandRef: %w", ErrInvalidInvokeRequest, err)); err != nil {
					return CommandInvocation{}, err
				}
			}
			inv.CommandRef = ref
			inv.HasCommandRef = true
		default:
			if err := skipField(dec, el); err != nil {
				return CommandInvocation{}, fmt.Errorf("%w: %w", ErrInvalidInvokeRequest, err)
			}
		}
	}
}

// finishCommandFields decodes inv's CommandFields once its path is read:
// replayed from fieldsAt, the decoder taken before the member, when the
// CommandDataIB carried them ([readCommandInvocation]), else as absent.
func finishCommandFields(inv *CommandInvocation, hasFields bool, fieldsAt tlv.Decoder, fieldsReader CommandFieldsReader) error {
	if hasFields {
		fel, err := fieldsAt.Next()
		if err != nil {
			return fmt.Errorf("%w: fields: %w", ErrInvalidInvokeRequest, err)
		}
		return readCommandFields(&fieldsAt, fel, fieldsReader, inv)
	}
	if fieldsReader == nil {
		return nil
	}
	if err := readAbsentFields(fieldsReader, inv); err != nil {
		return err
	}
	// Absent fields are not a payload that failed to decode
	// (R2-C2-wire-0551 is about the latter); the reject stays
	// the DecodeStatus a server answers with, and a client
	// discards the response (decision 535).
	inv.absentFieldsRejected = inv.fieldsReject != nil
	inv.fieldsReject = nil
	return nil
}

// readCommandFields reads the CommandFields element el of inv: the
// cluster-native fields, or the per-command status a refused payload
// carries.
func readCommandFields(dec *tlv.Decoder, el tlv.Element, fieldsReader CommandFieldsReader, inv *CommandInvocation) error {
	if fieldsReader == nil {
		// No cluster-native reader wired — skip the container.
		// The dispatcher fan-out can still route on path alone
		// (ArmFailSafe / disarm flows, where the path uniquely
		// identifies the command and fields carry only optional
		// arguments). Without this branch the nil-reader call
		// below panics.
		if el.IsContainer {
			if err := skipContainer(dec); err != nil {
				return fmt.Errorf("%w: skip fields: %w", ErrInvalidInvokeRequest, err)
			}
		}
		return nil
	}
	// CommandFields is a structure (Matter §10.6.12); a payload of
	// another type cannot decode against any command's schema and
	// is the command's INVALID_COMMAND, the rest of the batch
	// unaffected. Mirrors matter.js
	// packages/protocol/src/action/server/CommandInvokeResponse.ts:555-563
	// at effbe2151 (#decodeWithSchema: InvalidCommandError); the
	// reader read past it and the request failed as a whole.
	if notStruct, err := skipNonStructFields(dec, el); notStruct || err != nil {
		if err != nil {
			return err
		}
		inv.Fields, inv.DecodeStatus, inv.fieldsNotStructure = nil, contract.StatusInvalidCommand, true
		return nil
	}
	f, err := fieldsReader(inv.Path, dec, el)
	if err != nil {
		// A typed reject is a per-command outcome, not a malformed
		// request: drain the rest of the fields container so the
		// remaining commands of the batch still decode, and carry
		// the status to the dispatcher.
		var sce StatusCodeError
		if !errors.As(err, &sce) || sce.MatterStatusCode().IsSuccess() {
			return fmt.Errorf("%w: fields: %w", ErrInvalidInvokeRequest, err)
		}
		if el.IsContainer && !fieldsContainerConsumed(err) {
			if err := skipContainer(dec); err != nil {
				return fmt.Errorf("%w: fields: %w", ErrInvalidInvokeRequest, err)
			}
		}
		inv.Fields = nil
		inv.DecodeStatus = sce.MatterStatusCode()
		inv.fieldsReject = err
		return nil
	}
	inv.Fields = f
	return nil
}

// emptyFields is the TLV of an empty anonymous structure: CommandFields
// read for a CommandDataIB that carries none.
var emptyFields = []byte{0x15, 0x18}

// readAbsentFields reads the CommandFields of inv, whose CommandDataIB
// carries none, as an empty structure: the fields reader decodes it as it
// decodes an explicit {} — a command with a mandatory field answers the
// reader's status (INVALID_COMMAND for a missing field), a command without
// fields hands its reader's value on (nil for one the reader decodes by
// definition). Absent and empty CommandFields thus take one decode path
// (notes/parity/by_design.md, decision 334). matter.js reads an absent
// request as {} in its model check (packages/node/src/node/integration/ProtocolService.ts:617-618
// at effbe2151) and answers an explicit {} that lacks a mandatory field
// INVALID_COMMAND (packages/types/src/tlv/TlvObject.ts:253-261,
// packages/types/src/common/ValidationError.ts:45-47,
// packages/protocol/src/action/server/CommandInvokeResponse.ts:529-535); its
// TLV check of an absent payload of a command it does not model-validate
// fails with a TypeError, answered FAILURE (:510-521, :549-551,
// TlvObject.ts:256),
// which this module does not mirror.
func readAbsentFields(fieldsReader CommandFieldsReader, inv *CommandInvocation) error {
	dec := tlv.NewDecoder(emptyFields)
	el, err := dec.Next()
	if err != nil {
		return fmt.Errorf("%w: empty fields: %w", ErrInvalidInvokeRequest, err)
	}
	return readCommandFields(dec, el, fieldsReader, inv)
}

// skipNonStructFields reports whether the CommandFields element el is
// something other than a structure, consuming it when it is a container.
func skipNonStructFields(dec *tlv.Decoder, el tlv.Element) (bool, error) {
	if el.IsContainer && el.Type == tlv.TypeStructure {
		return false, nil
	}
	if el.IsContainer {
		if err := skipContainer(dec); err != nil {
			return true, fmt.Errorf("%w: fields: %w", ErrInvalidInvokeRequest, err)
		}
	}
	return true, nil
}

func readCommandPathFields(dec *tlv.Decoder) (CommandPath, error) {
	var p ConcreteCommandPath
	var hasEndpoint, hasCluster, hasCommand bool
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
			// Cluster and Command are mandatory: matter.js
			// packages/types/src/protocol/types/TlvCommandPath.ts:17-18 at
			// effbe2151 (TlvField). A path without one answers InvalidAction
			// ([ErrMissingField]), found when the request is validated, as
			// connectedhomeip answers it (src/app/CommandHandlerImpl.cpp:282,
			// CommandHandlerImpl.cpp:343-344 at 043d5633).
			if !hasCluster {
				return nil, fmt.Errorf("%w: %w", ErrInvalidPath, missingField(tagCmdPathCluster, "CommandPathIB.Cluster"))
			}
			if !hasCommand {
				return nil, fmt.Errorf("%w: %w", ErrInvalidPath, missingField(tagCmdPathCommand, "CommandPathIB.Command"))
			}
			if !hasEndpoint {
				return WildcardCommandPath{Cluster: p.Cluster, Command: p.Command}, nil
			}
			return p, nil
		}
		// A non-context member refuses the path, as for every path list
		// ([readAttributePathField]; TlvCommandPath.ts:14 is a TlvTaggedList).
		if err := contextMember(el); err != nil {
			return nil, fmt.Errorf("%w: %w", ErrInvalidPath, err)
		}
		// Type- and range-checked, never masked (review 2026-11
		// W2-wire-03): matter.js
		// packages/types/src/protocol/types/TlvCommandPath.ts:16-18 (bounded
		// TlvEndpointNumber / TlvClusterId / TlvCommandId); chip
		// src/app/MessageDef/CommandPathIB.cpp:119-132 GetConcreteCommandPath.
		switch uint8(el.Tag.Number & 0xFF) {
		case tagCmdPathEndpoint:
			p.Endpoint, err = idField[datatype.EndpointNumber](el)
			hasEndpoint = true
		case tagCmdPathCluster:
			p.Cluster, err = idField[datatype.ClusterID](el)
			hasCluster = true
		case tagCmdPathCommand:
			p.Command, err = idField[datatype.CommandID](el)
			hasCommand = true
		default:
			err = skipField(dec, el)
		}
		if err != nil {
			if err := later.keep(fmt.Errorf("%w: %w", ErrInvalidPath, err)); err != nil {
				return nil, err
			}
		}
	}
}

// InvokeResponse is the in-memory form of an InvokeResponseMessage.
type InvokeResponse struct {
	SuppressResponse bool
	Responses        []InvokeResponseEntry
	// MoreChunkedMessages marks every chunk of a chunked InvokeResponse
	// but the last (Matter §10.7.10.3; matter.js TlvInvokeResponse tag 2).
	MoreChunkedMessages bool
}

// InvokeResponseEntry is one element in InvokeResponses — either a
// CommandData (with response payload) or a CommandStatus.
type InvokeResponseEntry struct {
	Path          ConcreteCommandPath
	Response      any
	HasResponse   bool
	Status        StatusIB
	IsStatus      bool
	CommandRef    uint16
	HasCommandRef bool
}

// ValidateInvokeBatch enforces the batch-invoke path rules a controller may
// violate when it packs more than one CommandDataIB into a single
// InvokeRequest. Returns StatusInvalidAction on the first offending command,
// else StatusSuccess. A single-command invoke always passes. Mirrors matter.js
// packages/protocol/src/action/server/CommandInvokeResponse.ts:68-99 at
// effbe2151 (CommandInvokeResponse.process) and :196-212 (the duplicate
// checks of #processConcrete):
//   - the batch must not exceed [DefaultMaxPathsPerInvoke] paths, checked
//     before any per-command validation or dispatch (matter.js
//     packages/node/src/node/server/InteractionServer.ts:1022-1027
//     `if (invokeRequests.length > this.#maxPathsPerInvoke) throw
//     new StatusResponseError(..., Status.InvalidAction)`);
//   - a wildcard-endpoint path is illegal in a batch (matter.js "Wildcard path
//     must not be used with multiple invokes");
//   - every concrete path in a batch MUST carry a CommandRef ("The CommandRef
//     field must be specified for all commands in a batch invoke");
//   - duplicate concrete (endpoint, cluster, command) paths are rejected
//     ("Duplicate concrete command path on batch invoke");
//   - duplicate CommandRefs are rejected ("Duplicate commandRef on batch
//     invoke").
//
// The wire decoder guarantees every command path carries a cluster and a
// command, so a "wildcard" here is a path without a concrete endpoint.
//
// maxPaths is the node's own MaxPathsPerInvoke; 0 is
// [DefaultMaxPathsPerInvoke]. Mirrors matter.js
// packages/node/src/node/server/InteractionServer.ts:198
// (`#maxPathsPerInvoke = node.state.basicInformation.maxPathsPerInvoke ??
// DEFAULT_MAX_PATHS_PER_INVOKE`) and :1022, the limit the node advertises.
func ValidateInvokeBatch(req InvokeRequest, maxPaths int) contract.Status {
	if maxPaths <= 0 {
		maxPaths = DefaultMaxPathsPerInvoke
	}
	if len(req.Invokes) > maxPaths {
		return contract.StatusInvalidAction
	}
	multiple := len(req.Invokes) > 1
	seenPaths := make(map[[3]uint32]struct{}, len(req.Invokes))
	seenRefs := make(map[uint16]struct{}, len(req.Invokes))
	for i := range req.Invokes {
		inv := req.Invokes[i]
		if inv.Path == nil {
			// No path: no command to run or to answer (set programmatically
			// only; the decoder always yields one).
			return contract.StatusInvalidAction
		}
		p, concrete := inv.Path.(ConcreteCommandPath)
		if !concrete {
			// Wildcard-endpoint invoke: legal only as the sole command.
			if multiple {
				return contract.StatusInvalidAction
			}
			continue
		}
		if multiple && !inv.HasCommandRef {
			return contract.StatusInvalidAction
		}
		key := [3]uint32{uint32(p.Endpoint), uint32(p.Cluster), uint32(p.Command)}
		if _, dup := seenPaths[key]; dup {
			return contract.StatusInvalidAction
		}
		seenPaths[key] = struct{}{}
		if inv.HasCommandRef {
			if _, dup := seenRefs[inv.CommandRef]; dup {
				return contract.StatusInvalidAction
			}
			seenRefs[inv.CommandRef] = struct{}{}
		}
	}
	return contract.StatusSuccess
}

// CommandFieldsWriter is the encoder counterpart of [CommandFieldsReader].
type CommandFieldsWriter func(enc *tlv.Encoder, tag tlv.Tag, fields any)

// MarshalTLV encodes ir. fieldsWriter is invoked for each non-status
// response that carries a payload.
func (ir InvokeResponse) MarshalTLV(enc *tlv.Encoder, fieldsWriter CommandFieldsWriter) {
	enc.StartStruct(tlv.AnonymousTag())
	enc.PutBool(tlv.ContextTag(tagInvokeRespSuppressResponse), ir.SuppressResponse)
	enc.StartArray(tlv.ContextTag(tagInvokeRespResponses))
	for _, ent := range ir.Responses {
		ent.marshal(enc, fieldsWriter)
	}
	_ = enc.EndContainer()
	if ir.MoreChunkedMessages {
		enc.PutBool(tlv.ContextTag(tagInvokeRespMoreChunked), true)
	}
	enc.PutUint(tlv.ContextTag(tagInteractionModelRevision), uint64(MatterInteractionModelRevision))
	_ = enc.EndContainer()
}

func (ent InvokeResponseEntry) marshal(enc *tlv.Encoder, fieldsWriter CommandFieldsWriter) {
	enc.StartStruct(tlv.AnonymousTag())
	if ent.IsStatus {
		enc.StartStruct(tlv.ContextTag(tagInvokeRespCommandStatus))
		ent.Path.MarshalTLV(enc, tlv.ContextTag(tagCmdStatusPath))
		ent.Status.MarshalTLV(enc, tlv.ContextTag(tagCmdStatusStatus))
		if ent.HasCommandRef {
			enc.PutUint(tlv.ContextTag(tagCmdStatusRef), uint64(ent.CommandRef))
		}
		_ = enc.EndContainer()
	} else {
		enc.StartStruct(tlv.ContextTag(tagInvokeRespCommandData))
		ent.Path.MarshalTLV(enc, tlv.ContextTag(tagCmdDataPath))
		if ent.HasResponse {
			fieldsWriter(enc, tlv.ContextTag(tagCmdDataFields), ent.Response)
		}
		if ent.HasCommandRef {
			enc.PutUint(tlv.ContextTag(tagCmdDataRef), uint64(ent.CommandRef))
		}
		_ = enc.EndContainer()
	}
	_ = enc.EndContainer()
}

// pathStatusEntry is the CommandStatusIB answering the command of the
// concrete path p with status.
func pathStatusEntry(inv CommandInvocation, p ConcreteCommandPath, status contract.Status) InvokeResponseEntry {
	return InvokeResponseEntry{
		Path:          p,
		CommandRef:    inv.CommandRef,
		HasCommandRef: inv.HasCommandRef,
		IsStatus:      true,
		Status:        StatusIB{Status: status},
	}
}

// HandleInvokeRequest dispatches a parsed InvokeRequest through d and
// returns the assembled InvokeResponse.
//
// ACL gate: mirrors matter.js's access passes of an invoke,
// packages/protocol/src/action/server/CommandInvokeResponse.ts:257-260 (the
// Operate pass before existence) and :273-279 (the command's privilege) at
// effbe2151, and connectedhomeip's order,
// src/app/InteractionModelEngine.cpp:1821-1862 at 043d5633
// (ValidateCommandCanBeDispatched).
// When d implements [ACLChecker], the requesting fabric's privilege is
// verified before each command path is dispatched. The required
// privilege for a plain Invoke is Operate (3) per Matter §7.6;
// individual cluster servers may enforce additional Manage/Admin gates
// internally for sensitive commands such as RemoveFabric. subject is the
// requesting subject; the zero value — no subject — is refused at the ACL
// gate with UnsupportedAccess (checkSubjectACL). A PASE subject bypasses
// the ACL check by its auth mode ([datatype.AuthModePASE]) so commissioning
// invokes (ArmFailSafe, CommissioningComplete) arrive before the fabric's
// ACL entry exists — before AddNOC and after it adopted the session onto
// the new fabric. subject.Timed and subject.LargeMessage answer the
// command's timed and Large Message qualities.
func HandleInvokeRequest(ctx context.Context, d Dispatcher, subject contract.Subject, req InvokeRequest) InvokeResponse {
	g := newInvokeGate(ctx, d, subject)
	// The access check a cluster server may consult for a privilege
	// beyond the command's own ([AuthorityAt]): the same gate the command
	// itself passed — PASE holds the implicit Administer, a CASE subject
	// what the ACL grants, and nothing is granted without an ACL source:
	// fabric 0 without PASE is no grant either, the implicit Administer is
	// keyed on the auth mode alone (matter.js
	// packages/protocol/src/interaction/FabricAccessControl.ts:190 at
	// effbe2151, `authMode === Pase && isCommissioning`; isCommissioning is
	// set only in the PASE branch of #getIsdFromMessage, :320-323, so the
	// auth mode is the whole condition).
	ctx = WithAuthority(ctx, func(endpoint datatype.EndpointNumber, clusterID datatype.ClusterID, privilege datatype.Privilege) contract.Status {
		if g.pase {
			return contract.StatusSuccess
		}
		return checkSubjectACL(g.ctx, g.aclChecker, g.subject, endpoint, clusterID, privilege)
	})

	var ir InvokeResponse
	// The InvokeResponseMessage.SuppressResponse field is deprecated and matter.js
	// always emits it as false (packages/node/src/node/server/InteractionServer.ts:1124 at effbe2151
	// `emptyInvokeResponse.suppressResponse: false`). The controller's suppress-response
	// intent governs whether the bridge sends the InvokeResponse at all (handled at the
	// dispatch layer: a suppressed invoke is never answered, matter.js
	// InteractionServer.ts:1114-1119 at effbe2151), not the
	// value of this wire field — so it stays at its zero value here.
	for i, inv := range req.Invokes {
		pairsignal.Enter(ctx, i)
		// A wildcard-endpoint command runs on every endpoint that serves
		// the cluster, accepts the command and on which the session may
		// invoke it; an endpoint it may not is skipped, not reported.
		// Mirrors matter.js
		// packages/protocol/src/action/server/CommandInvokeResponse.ts:131-173
		// (#processWildcard), :330-361 (#processEndpointForWildcard) and
		// :367-398 (#wildcardTargetOf: the command's privilege :380, its
		// Large Message quality :384-386, its fabric scope :388-390, its
		// timed quality :392-394) at effbe2151. It answered
		// UNSUPPORTED_ENDPOINT.
		wp, isWildcard := inv.Path.(WildcardCommandPath)
		if wild, ok := d.(AuthorizingInvoker); ok && isWildcard {
			if !inv.DecodeStatus.IsSuccess() {
				entries := undecodedWildcardEntries(ctx, wild, g, inv, wp)
				ir.Responses = append(ir.Responses, entries...)
				pairsignal.Answered(ctx, len(entries))
				continue
			}
			for _, res := range wild.InvokeAuthorized(ctx, subject, wp, inv.Fields, g.wildcardTarget) {
				if res.Status == contract.StatusSuccess && isNoResponse(res.Response) {
					// Answered with nothing at this endpoint ([NoResponse]),
					// as a concrete command below (Fable's read of sub
					// round 1, C-1).
					continue
				}
				ir.Responses = append(ir.Responses, resultEntry(inv, res))
				pairsignal.Answered(ctx, 1)
			}
			continue
		}
		at, isConcrete := inv.Path.(ConcreteCommandPath)
		if !isConcrete {
			// d expands no wildcard endpoint ([AuthorizingInvoker]): the
			// command runs on no endpoint and nothing answers it — never on
			// endpoint 0. A nil path (set programmatically only) is skipped
			// alike.
			continue
		}
		if status := g.concrete(at); !status.IsSuccess() {
			ir.Responses = append(ir.Responses, pathStatusEntry(inv, at, status))
			pairsignal.Answered(ctx, 1)
			continue
		}
		// Fields the reader rejected never reach the cluster server: the
		// command owes the status the reader attached (ConstraintError for
		// an out-of-range value), the way matter.js answers a failed
		// requestTlv.validate (CommandInvokeResponse.ts:484-487, :509-546).
		if !inv.DecodeStatus.IsSuccess() {
			g.refuse(at, inv.DecodeStatus, pairsignal.OriginValidation)
			ir.Responses = append(ir.Responses, pathStatusEntry(inv, at, inv.DecodeStatus))
			pairsignal.Answered(ctx, 1)
			continue
		}
		res := d.Invoke(ctx, subject, at, inv.Fields)
		if res.Status == contract.StatusSuccess && isNoResponse(res.Response) {
			// The handler answers the command with nothing ([NoResponse]).
			continue
		}
		ir.Responses = append(ir.Responses, resultEntry(inv, res))
		pairsignal.Answered(ctx, 1)
	}
	if sink := thobserve.From(ctx); sink != nil {
		observeAnswers(sink, subject, req, ir)
	}
	return ir
}

// observeAnswers hands each answer of ir to a test harness's sink
// (internal/thobserve) with the command it answers: the one of its command
// path, which a batch names once ([ValidateInvokeBatch]). A command answered
// with nothing is not seen.
func observeAnswers(sink func(thobserve.Invoke), subject contract.Subject, req InvokeRequest, ir InvokeResponse) {
	for i := range ir.Responses {
		ent := &ir.Responses[i]
		for _, inv := range req.Invokes {
			if inv.Path == nil || inv.HasCommandRef != ent.HasCommandRef || inv.CommandRef != ent.CommandRef {
				continue
			}
			seen := thobserve.Invoke{
				Subject: subject, Endpoint: ent.Path.Endpoint, Cluster: inv.Path.ClusterID(), Command: inv.Path.CommandID(), Request: inv.Fields,
			}
			if ent.IsStatus {
				seen.Status = ent.Status.Status
			} else {
				seen.Response = ent.Response
			}
			sink(seen)
			break
		}
	}
}

// undecodedWildcardEntries answers a wildcard-endpoint command whose fields
// the reader refused: the decode status once for every endpoint the
// command targets, the command run nowhere. The endpoints are the ones its
// expansion admits ([invokeGate.wildcardTarget]); the authorizer answers
// the decode status for an admitted endpoint, which the dispatcher treats as
// "do not invoke", as the group path does ([HandleGroupInvoke]). Mirrors
// matter.js packages/protocol/src/action/server/CommandInvokeResponse.ts:330-361
// at effbe2151 (#processEndpointForWildcard selects the endpoints first) and
// :484-487, :509-546 (#invokeCommand validates per endpoint and adds the
// failure as that endpoint's status); no target, no status.
func undecodedWildcardEntries(ctx context.Context, wild AuthorizingInvoker, g *invokeGate, inv CommandInvocation, path WildcardCommandPath) []InvokeResponseEntry {
	var out []InvokeResponseEntry
	wild.InvokeAuthorized(ctx, g.subject, path, nil, func(endpoint datatype.EndpointNumber, clusterID datatype.ClusterID, commandID datatype.CommandID) contract.Status {
		if status := g.wildcardTarget(endpoint, clusterID, commandID); !status.IsSuccess() {
			return status
		}
		out = append(out, pathStatusEntry(inv, path.At(endpoint), inv.DecodeStatus))
		return inv.DecodeStatus
	})
	return out
}

// DispatchEndpoints returns the endpoints req would dispatch a command to
// in ctx: each concrete path that passes the checks [HandleInvokeRequest]
// makes before dispatching (access, existence, Large Message transport,
// fabric scope, timed quality), and every endpoint a wildcard path expands to. A path that
// fails a check contributes nothing, and nothing runs. It is matter.js's
// dispatch-endpoint set, collected in CommandInvokeResponse's validation
// pass (packages/protocol/src/action/server/CommandInvokeResponse.ts:159-165
// and :298 at effbe2151) and handed to its dispatch hook before any command
// runs (:101-103), the endpoints a DelayReportData defers.
func DispatchEndpoints(ctx context.Context, d Dispatcher, subject contract.Subject, req InvokeRequest) map[datatype.EndpointNumber]bool {
	g := newInvokeGate(ctx, d, subject)
	out := map[datatype.EndpointNumber]bool{}
	for _, inv := range req.Invokes {
		if wp, ok := inv.Path.(WildcardCommandPath); ok {
			if t, ok := d.(CommandTargeter); ok {
				for _, ep := range t.CommandTargets(wp, g.wildcardTarget) {
					out[ep] = true
				}
			}
			continue
		}
		if at, ok := inv.Path.(ConcreteCommandPath); ok && g.concrete(at).IsSuccess() {
			out[at.Endpoint] = true
		}
	}
	return out
}

// CommandTargeter is an optional interface a [Dispatcher] implements to
// name the endpoints a wildcard-endpoint command would run on, without
// running it: those [AuthorizingInvoker.InvokeAuthorized] dispatches to.
type CommandTargeter interface {
	CommandTargets(path WildcardCommandPath, authorize CommandAuthorizer) []datatype.EndpointNumber
}

// invokeGate holds what an invoke is checked against before a command is
// dispatched: the session's fabric, subject and auth mode, the timed
// interaction, and the dispatcher's access, privilege, timed and path
// sources.
type invokeGate struct {
	ctx           context.Context
	subject       contract.Subject
	fabricIndex   datatype.FabricIndex
	pase          bool
	aclChecker    ACLChecker
	privProvider  CommandInvokePrivilegeProvider
	pathChecker   CommandPathChecker
	timedProvider TimedCommandProvider
	timed         bool
	// largeMessage: [contract.Subject.LargeMessage].
	largeMessage bool
}

func newInvokeGate(ctx context.Context, d Dispatcher, subject contract.Subject) *invokeGate {
	fabric, _ := subject.AccessingFabric()
	g := &invokeGate{ctx: ctx, subject: subject, fabricIndex: fabric, pase: subject.IsPASE()}
	g.aclChecker, g.privProvider, g.pathChecker, g.timedProvider = d, d, d, d
	g.timed, g.largeMessage = subject.Timed, subject.LargeMessage
	return g
}

// refusesLargeMessage reports whether the command carries the Large
// Message quality and the session does not carry such messages
// ([contract.Subject.LargeMessage]).
func (g *invokeGate) refusesLargeMessage(clusterID datatype.ClusterID, commandID datatype.CommandID) bool {
	return !g.largeMessage && schema.CommandLargeMessage(clusterID, commandID)
}

// isTimed reports whether the command needs a timed interaction: the
// resolved server answers from its model ([TimedCommandProvider]).
func (g *invokeGate) isTimed(p ConcreteCommandPath) bool {
	return g.timedProvider.IsTimedCommand(p.Endpoint, p.Cluster, p.Command)
}

// invokePrivilege returns the minimum privilege needed to invoke the
// given command, Operate (3) — the Matter §7.6 default invoke
// privilege — for a command without an elevated requirement
// ([CommandInvokePrivilegeProvider]).
func (g *invokeGate) invokePrivilege(p ConcreteCommandPath) datatype.Privilege {
	return g.privProvider.MinInvokePrivilege(p.Endpoint, p.Cluster, p.Command)
}

// concrete returns Success when the command of a concrete path may be
// dispatched, otherwise the status its path answers.
func (g *invokeGate) concrete(at ConcreteCommandPath) contract.Status {
	// ACL gate. PASE skips ACL: commissioning invokes arrive before
	// the fabric's ACL entry exists (fabricIndex==0) and continue
	// over the same PASE channel after AddNOC adopted it onto the
	// new fabric ([datatype.AuthModePASE]) — matter.js
	// packages/protocol/src/interaction/FabricAccessControl.ts:190 at
	// effbe2151 keys the implicit Administer grant on the auth mode
	// (`authMode === Pase && isCommissioning`; isCommissioning is set
	// only in the PASE branch of #getIsdFromMessage, :320-323, so the
	// auth mode is the whole condition). The
	// required privilege is per-command (RemoveFabric,
	// OpenCommissioningWindow, … → Administer) rather than a flat
	// Operate, so an Operate-only subject cannot invoke an
	// administrative command.
	// No fabric and not PASE fails closed (checkSubjectACL).
	if !g.pase {
		if status := checkSubjectACL(g.ctx, g.aclChecker, g.subject, at.Endpoint, at.Cluster, g.invokePrivilege(at)); !status.IsSuccess() {
			return g.refuse(at, status, pairsignal.OriginACL)
		}
	}
	// Existence after the access check and before the command's flag
	// gates and the payload check: matter.js answers UnsupportedEndpoint /
	// UnsupportedCluster / UnsupportedCommand right after the Operate pass
	// and before the command privilege, the fabric scope and the timed
	// quality (packages/protocol/src/action/server/CommandInvokeResponse.ts:263-271
	// at effbe2151; connectedhomeip the same,
	// src/app/InteractionModelEngine.cpp:1857-1862 at 043d5633,
	// ValidateCommandCanBeDispatched returns the existence status before
	// CheckCommandFlags). The access check above uses the
	// Operate floor for a path that does not resolve
	// (CommandInvokePrivilegeProvider), so it discloses no more than
	// matter.js's Operate pass. A payload a generated decoder refused on a
	// cluster the endpoint does not serve still answers UnsupportedCluster
	// (TC-IDM-1.2).
	if status := g.pathChecker.CommandPathStatus(at); !status.IsSuccess() {
		return g.refuse(at, status, pairsignal.OriginPath)
	}
	// A Large Message command ("L") on a session that carries no large
	// messages answers InvalidTransportType for its path, after the
	// existence checks and the command's privilege and before the fabric
	// scope and the timed quality — matter.js
	// packages/protocol/src/action/server/CommandInvokeResponse.ts:281-285
	// at effbe2151 (existence :263-271, privilege :273-279, fabric scope
	// :287-290, timed :292); connectedhomeip CheckCommandFlags
	// (src/app/InteractionModelEngine.cpp:1886-1895 at 043d5633).
	if g.refusesLargeMessage(at.Cluster, at.Command) {
		return g.refuse(at, contract.StatusInvalidTransportType, pairsignal.OriginMessage)
	}
	// A fabric-scoped command needs an accessing fabric: invoked on a
	// session without one — PASE before AddNOC, or a session whose fabric
	// the caller could not resolve ([HasAccessingFabric]) — it answers
	// UnsupportedAccess. Mirrors matter.js
	// packages/protocol/src/action/server/CommandInvokeResponse.ts:287-290
	// at effbe2151 (`limits.fabricScoped && !this.session.fabric`). Found by
	// the CHIP Python harness: TC-IDM-1.2 step 5 sends KeySetRead over PASE.
	if !HasAccessingFabric(g.fabricIndex) && schema.IsFabricScopedInvoke(at.Cluster, at.Command) {
		return g.refuse(at, contract.StatusUnsupportedAccess, pairsignal.OriginMessage)
	}
	// A timed-required command ("T") outside a timed interaction answers
	// NeedsTimedInteraction for its own path, after the access and
	// fabric checks — matter.js CommandInvokeResponse.ts:292-295.
	if !g.timed && g.isTimed(at) {
		return g.refuse(at, contract.StatusNeedsTimedInteraction, pairsignal.OriginTimed)
	}
	return contract.StatusSuccess
}

// refuse marks origin as the creator of the status the command of at is
// refused with (pairsignal.MarkOrigin: the device side's command report
// keeps the layer next to the status) and returns the status.
func (g *invokeGate) refuse(at ConcreteCommandPath, status contract.Status, origin pairsignal.Origin) contract.Status {
	pairsignal.MarkOrigin(g.ctx, uint16(at.Endpoint), uint32(at.Cluster), uint32(at.Command), origin)
	return status
}

// wildcardTarget is the [CommandAuthorizer] of a wildcard path's
// endpoints: the command's privilege, its Large Message quality against the
// session, its fabric scope and its timed quality at the endpoint (#wildcardTargetOf,
// CommandInvokeResponse.ts:367-398 at effbe2151).
func (g *invokeGate) wildcardTarget(endpoint datatype.EndpointNumber, clusterID datatype.ClusterID, commandID datatype.CommandID) contract.Status {
	at := ConcreteCommandPath{Endpoint: endpoint, Cluster: clusterID, Command: commandID}
	if !g.pase {
		if status := checkSubjectACL(g.ctx, g.aclChecker, g.subject, endpoint, clusterID, g.invokePrivilege(at)); !status.IsSuccess() {
			return status
		}
	}
	// A Large Message command on a session without large-message support
	// is left out of the targets, after the authority check —
	// CommandInvokeResponse.ts:378-386 at effbe2151.
	if g.refusesLargeMessage(clusterID, commandID) {
		return contract.StatusInvalidTransportType
	}
	// CommandInvokeResponse.ts:388 at effbe2151, the same check at a
	// wildcard path's endpoint.
	if !HasAccessingFabric(g.fabricIndex) && schema.IsFabricScopedInvoke(clusterID, commandID) {
		return contract.StatusUnsupportedAccess
	}
	if !g.timed && g.isTimed(at) {
		return contract.StatusNeedsTimedInteraction
	}
	return contract.StatusSuccess
}

// resultEntry is the InvokeResponse entry of a dispatched command's
// result: its response, or its status. A cluster-specific status goes out
// under an outer FAILURE whatever the handler named — Matter §7.10.7,
// matter.js packages/protocol/src/action/server/CommandInvokeResponse.ts:448-451
// at effbe2151 (#addStatus); it went out under the handler's status.
func resultEntry(inv CommandInvocation, res InvokeResult) InvokeResponseEntry {
	ent := InvokeResponseEntry{
		Path:          res.Path,
		CommandRef:    inv.CommandRef,
		HasCommandRef: inv.HasCommandRef,
	}
	switch {
	case res.Status != contract.StatusSuccess:
		status := res.Status
		if res.HasClusterStatus {
			status = contract.StatusFailure
		}
		ent.IsStatus = true
		ent.Status = StatusIB{Status: status, ClusterStatus: res.ClusterStatus, HasClusterStatus: res.HasClusterStatus}
	case res.Response != nil:
		ent.Response = res.Response
		ent.HasResponse = true
	default:
		// Status-only success path: explicit StatusIB(Success).
		ent.IsStatus = true
		ent.Status = StatusIB{Status: contract.StatusSuccess}
	}
	return ent
}
