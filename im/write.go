// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package im

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/pairsignal"
	"thingfabric.dev/go-fabric/schema"
	"thingfabric.dev/go-fabric/tlv"
)

// WriteRequestMessage tag numbers (Matter Core Spec §10.7.6).
const (
	tagWriteReqSuppressResponse uint8 = 0
	tagWriteReqTimedRequest     uint8 = 1
	tagWriteReqWriteRequests    uint8 = 2
	tagWriteReqMoreChunked      uint8 = 3
)

// WriteResponseMessage tag numbers.
const (
	tagWriteRespResponses uint8 = 0
)

// Errors.
var (
	// ErrInvalidWriteRequest is returned for malformed write requests.
	ErrInvalidWriteRequest = errors.New("im: invalid WriteRequest")
)

// WriteRequest is the in-memory form of a WriteRequestMessage.
type WriteRequest struct {
	// SuppressResponse is the request's SuppressResponse flag, false when
	// absent; HasSuppressResponse says whether the field was present. The
	// two differ only on a group write: there an absent SuppressResponse
	// counts as true, an explicit false is refused (matter.js
	// InteractionServer.ts:410-413, :454-459 at 2fc8945be;
	// [HandleGroupWrite]). [UnmarshalWriteRequestTLV] sets both; a
	// hand-built request without HasSuppressResponse reads as absent.
	// [WriteRequest.MarshalTLV] writes SuppressResponse only when true and
	// does not read HasSuppressResponse.
	SuppressResponse    bool
	HasSuppressResponse bool
	// TimedRequest is optional on the wire and false when absent
	// (TlvWriteRequest.ts:29 at 2fc8945be, TlvOptionalField; the server
	// defaults it to false, InteractionServer.ts:399).
	TimedRequest bool
	Writes       []AttributeWrite
	// MoreChunkedMessages signals that further WriteRequest chunks
	// follow on the same exchange (Matter §10.7.6.2 tag 3). Each chunk
	// is answered with its own WriteResponse — matter.js
	// InteractionServer.ts:573-585 at 2fc8945be sends a per-chunk
	// WriteResponse and then reads the next chunk. The flag is invalid in
	// combination with SuppressResponse or a timed interaction
	// (InteractionServer.ts:415-420, :424-429 → InvalidAction).
	MoreChunkedMessages bool
}

// AttributeWrite is one entry in WriteRequests — a (path, value)
// pair the Dispatcher applies.
type AttributeWrite struct {
	Path  ConcreteAttributePath
	Value AttributeValue
	// DataVersion is optional per spec; when present (HasDataVersion,
	// 0 included) the device must surface DataVersionMismatch if its
	// current version differs.
	DataVersion    datatype.DataVersion
	HasDataVersion bool
}

// AttributeValueReader extracts an [AttributeValue] from the TLV
// stream at the decoder's current position. Cluster-native type
// decoding lives outside the IM layer; the reader is supplied by the
// caller — typically the endpoint assembler.
//
// The path argument carries the AttributeDataIB's path (decoded just
// before this call) so the reader can dispatch on (cluster, attribute)
// to a cluster-native decoder. dec is positioned at the value's first
// element when el.IsContainer is true — the reader is responsible for
// draining the container before returning.
type AttributeValueReader func(path ConcreteAttributePath, el tlv.Element, dec *tlv.Decoder) (AttributeValue, error)

// UnmarshalWriteRequestTLV decodes a WriteRequestMessage. valueReader
// is invoked for the Data field of each AttributeDataIB; pass a
// [DefaultValueReader]-style helper that captures the Element tree
// when cluster-aware decoding is not yet available.
func UnmarshalWriteRequestTLV(dec *tlv.Decoder, valueReader AttributeValueReader) (WriteRequest, error) {
	open, err := dec.Next()
	if err != nil {
		return WriteRequest{}, err
	}
	if !open.IsContainer || open.Type != tlv.TypeStructure {
		return WriteRequest{}, fmt.Errorf("%w: expected struct, got 0x%02X", ErrInvalidWriteRequest, open.Type)
	}
	var req WriteRequest
	var hasWrites bool
	var later laterErrors
	for {
		el, err := dec.Next()
		if err != nil {
			return WriteRequest{}, fmt.Errorf("%w: %w", ErrInvalidWriteRequest, err)
		}
		if el.IsEndContainer {
			if later.first != nil {
				return WriteRequest{}, later.first
			}
			// WriteRequests is mandatory: matter.js
			// packages/types/src/protocol/messages/TlvWriteRequest.ts:32
			// at 2fc8945be (TlvField; SuppressResponse :22 and TimedRequest
			// :29 are TlvOptionalField).
			if !hasWrites {
				return WriteRequest{}, fmt.Errorf("%w: %w", ErrInvalidWriteRequest, missingField(tagWriteReqWriteRequests, "WriteRequests"))
			}
			return req, nil
		}
		if err := contextMember(el); err != nil {
			return WriteRequest{}, fmt.Errorf("%w: %w", ErrInvalidWriteRequest, err)
		}
		switch uint8(el.Tag.Number & 0xFF) {
		case tagWriteReqSuppressResponse:
			// TlvOptionalField(0, TlvBoolean): a SuppressResponse of another
			// type fails the decode, and the request is answered
			// (packages/types/src/protocol/messages/TlvWriteRequest.ts:22
			// at 2fc8945be; SuppressResponseTest.ts:399-403 at 2fc8945be).
			if req.SuppressResponse, err = requestBoolField(el, "SuppressResponse"); err != nil {
				return WriteRequest{}, fmt.Errorf("%w: %w", ErrInvalidWriteRequest, err)
			}
			req.HasSuppressResponse = true
		case tagWriteReqTimedRequest:
			// TlvOptionalField(1, TlvBoolean), TlvWriteRequest.ts:29 at
			// 2fc8945be: a TimedRequest of another type fails the decode
			// (FAILURE), never reads as false.
			if req.TimedRequest, err = requestBoolField(el, "TimedRequest"); err != nil {
				return WriteRequest{}, fmt.Errorf("%w: %w", ErrInvalidWriteRequest, err)
			}
		case tagWriteReqMoreChunked:
			// TlvOptionalField(3, TlvBoolean), TlvWriteRequest.ts:33 at 2fc8945be.
			if req.MoreChunkedMessages, err = requestBoolField(el, "MoreChunkedMessages"); err != nil {
				return WriteRequest{}, fmt.Errorf("%w: %w", ErrInvalidWriteRequest, err)
			}
		case tagWriteReqWriteRequests:
			if !el.IsContainer || el.Type != tlv.TypeArray {
				return WriteRequest{}, fmt.Errorf("%w: WriteRequests not array", ErrInvalidWriteRequest)
			}
			ws, err := readAttributeWrites(dec, valueReader)
			if err := later.keep(err); err != nil {
				return WriteRequest{}, err
			}
			req.Writes = ws
			hasWrites = true
		default:
			if el.IsContainer {
				if err := skipContainer(dec); err != nil {
					return WriteRequest{}, err
				}
			}
		}
	}
}

func readAttributeWrites(dec *tlv.Decoder, valueReader AttributeValueReader) ([]AttributeWrite, error) {
	var out []AttributeWrite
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
			return nil, fmt.Errorf("%w: AttributeDataIB not struct", ErrInvalidWriteRequest)
		}
		w, err := readAttributeData(dec, valueReader)
		if err := later.keep(err); err != nil {
			return nil, err
		}
		out = append(out, w)
	}
}

// readAttributeData reads one AttributeDataIB after its opener. Its
// members are taken by tag in any order, and the Data is decoded once the
// structure has ended, against the final path: the bridge's value reader
// picks its decoder by the path, so a Data member ahead of its Path used
// to be decoded against the zero path. matter.js takes the fields by id and keeps the
// Data as raw TLV, decoded later with the path
// (packages/types/src/tlv/TlvObject.ts:215-233,
// packages/types/src/protocol/types/TlvAttributeData.ts:19 TlvAny,
// packages/protocol/src/action/server/AttributeWriteResponse.ts:436 at 2fc8945be). The
// Data member is replayed from a copy of the decoder taken before it —
// a [tlv.Decoder] is its buffer and a read position.
func readAttributeData(dec *tlv.Decoder, valueReader AttributeValueReader) (AttributeWrite, error) {
	var w AttributeWrite
	var hasPath, hasData bool
	var dataAt tlv.Decoder
	var later laterErrors
	for {
		mark := *dec
		el, err := dec.Next()
		if err != nil {
			return AttributeWrite{}, err
		}
		if el.IsEndContainer {
			if later.first != nil {
				return AttributeWrite{}, later.first
			}
			// Path and Data are mandatory: matter.js
			// packages/types/src/protocol/types/TlvAttributeData.ts:18-19 at
			// 2fc8945be (TlvField). Without the check an AttributeDataIB
			// without Data reached the server as a write of nil.
			switch {
			case !hasPath:
				return AttributeWrite{}, fmt.Errorf("%w: %w", ErrInvalidWriteRequest, missingField(tagAttributeDataPath, "AttributeDataIB.Path"))
			case !hasData:
				return AttributeWrite{}, fmt.Errorf("%w: %w", ErrInvalidWriteRequest, missingField(tagAttributeDataValue, "AttributeDataIB.Data"))
			}
			if valueReader == nil {
				// Without a cluster-aware reader the element tree cannot
				// become a Go value: the downstream Dispatcher.Write sees
				// a nil Value and answers UnsupportedWrite.
				return w, nil
			}
			data, err := dataAt.Next()
			if err != nil {
				return AttributeWrite{}, fmt.Errorf("%w: value: %w", ErrInvalidWriteRequest, err)
			}
			v, err := valueReader(w.Path, data, &dataAt)
			if err != nil {
				return AttributeWrite{}, fmt.Errorf("%w: value: %w", ErrInvalidWriteRequest, err)
			}
			w.Value = v
			return w, nil
		}
		if err := contextMember(el); err != nil {
			return AttributeWrite{}, fmt.Errorf("%w: %w", ErrInvalidWriteRequest, err)
		}
		switch uint8(el.Tag.Number & 0xFF) {
		case tagAttributeDataDataVersion:
			// TlvUInt32, never masked.
			v, err := idField[datatype.DataVersion](el)
			if err != nil {
				if err := later.keep(fmt.Errorf("%w: DataVersion: %w", ErrInvalidWriteRequest, err)); err != nil {
					return AttributeWrite{}, err
				}
			}
			w.DataVersion = v
			w.HasDataVersion = true
		case tagAttributeDataPath:
			if !el.IsContainer || el.Type != tlv.TypeList {
				return AttributeWrite{}, fmt.Errorf("%w: path not list", ErrInvalidWriteRequest)
			}
			p, err := readAttributePathFields(dec)
			if err := later.keep(err); err != nil {
				return AttributeWrite{}, err
			}
			w.Path = p
			hasPath = true
		case tagAttributeDataValue:
			// Read once the structure ends, with the final path.
			hasData, dataAt = true, mark
			if err := skipField(dec, el); err != nil {
				return AttributeWrite{}, fmt.Errorf("%w: drain value: %w", ErrInvalidWriteRequest, err)
			}
		default:
			if err := skipField(dec, el); err != nil {
				return AttributeWrite{}, fmt.Errorf("%w: %w", ErrInvalidWriteRequest, err)
			}
		}
	}
}

// WriteResponse is the in-memory form of a WriteResponseMessage.
type WriteResponse struct {
	Responses []AttributeStatus
	// Status is not Success when the interaction ended at a data element
	// with this status ([HandleWrite]): the elements before it were
	// handled and Responses holds their statuses, the elements after it
	// were not, and the server answers a StatusResponse with Status in
	// place of the WriteResponse. matter.js throws a StatusResponseError out
	// of AttributeWriteResponse.process there
	// (packages/protocol/src/action/server/AttributeWriteResponse.ts:66-73
	// at 2fc8945be), which the messenger answers as a StatusResponse. It is
	// not part of the wire message.
	Status contract.Status
}

// AttributeStatus is one entry in WriteResponses.
type AttributeStatus struct {
	Path   ConcreteAttributePath
	Status StatusIB
}

// MarshalTLV encodes wr with rev as its InteractionModelRevision.
func (wr WriteResponse) MarshalTLV(enc *tlv.Encoder, rev datatype.InteractionModelRevision) {
	enc.StartStruct(tlv.AnonymousTag())
	enc.StartArray(tlv.ContextTag(tagWriteRespResponses))
	for _, st := range wr.Responses {
		enc.StartStruct(tlv.AnonymousTag())
		st.Path.MarshalTLV(enc, tlv.ContextTag(tagAttributeStatusPath))
		st.Status.MarshalTLV(enc, tlv.ContextTag(tagAttributeStatusStatus))
		_ = enc.EndContainer()
	}
	_ = enc.EndContainer()
	putRevision(enc, rev)
	_ = enc.EndContainer()
}

// WriteOutcome is what [HandleWrite] returns: the response for the wire
// and the dispatcher's results behind it.
type WriteOutcome struct {
	// Response is the WriteResponse for the wire.
	Response WriteResponse
	// Results are the results the dispatcher returned for the request's
	// writes, in the order it returned them, each with the status the
	// response carries for it and the write's verdict
	// ([WriteResult.Commit]). A path the interaction answered before the
	// dispatcher was asked — BUSY, an access refusal, a stale
	// DataVersion — is in Response only.
	Results []WriteResult
}

// HandleWrite dispatches a parsed WriteRequest through d and
// returns the assembled WriteResponse in a [WriteOutcome].
//
// DataVersion mismatch check: mirrors matter.js
// packages/protocol/src/action/server/AttributeWriteResponse.ts:261-264 at
// 2fc8945be (the DataVersion check before the value is written), and chip
// src/app/WriteHandler.cpp:765 at 043d5633 (CheckWriteAllowed; the comparison
// is at :817-825). When the caller supplies a DataVersion in an
// AttributeDataIB (0 included) and d implements [DataVersionReader], the
// cluster's current version is queried; a mismatch returns StatusDataVersionMismatch (0x92) instead of dispatching the write.
// ACL gate: mirrors matter.js's access passes of a write,
// packages/protocol/src/action/server/AttributeWriteResponse.ts:222-225 (the
// View pass before existence) and :243-248 (the write privilege) at 2fc8945be,
// and the order of chip's src/app/WriteHandler.cpp:769 at 043d5633. When d
// implements [ACLChecker], the requesting fabric's privilege is verified
// before each write path is dispatched, at the location the path resolves
// to. The required privilege for a plain Write is Operate (3) per Matter
// §7.6, raised per attribute by [AttributeWritePrivilegeProvider].
// subject is the requesting subject; the zero value — no subject — is
// refused at the ACL gate with UnsupportedAccess (checkSubjectACL). A PASE
// subject bypasses the ACL check by its auth mode
// ([datatype.AuthModePASE]), before AddNOC and after it, mirroring matter.js
// packages/protocol/src/interaction/FabricAccessControl.ts:190 at 2fc8945be,
// which keys the implicit Administer grant on the session's auth mode
// (`authMode === Pase && isCommissioning`; isCommissioning is set only in
// the PASE branch of #getIsdFromMessage, :320-323, so the auth mode is the
// whole condition).
//
// The outcome carries the dispatcher's results with the response: a
// transport that reports the written attributes to its subscribers, or settles a host's notifications
// against the write, reads which attributes changed from
// [WriteResult.Commit].
func HandleWrite(ctx context.Context, d Dispatcher, subject contract.Subject, req WriteRequest) WriteOutcome {
	h := newWriteHandler(ctx, d, subject, req)
	defer func() { h.tx.lastWritten = h.lastWritten }()
	for i, w := range req.Writes {
		pairsignal.Enter(ctx, i)
		if h.writeElement(w) == elementEnd {
			break
		}
	}
	// A WriteRequest without AttributeDataIBs that expects a response ends
	// the interaction with FAILURE, every hold released (§8.7.2.1 requires
	// one or more). Mirrors matter.js
	// packages/node/src/node/server/InteractionServer.ts:handleWriteRequest
	// (:555-563 at 2fc8945be); a suppressed one is answered by nobody.
	if len(req.Writes) == 0 && !req.SuppressResponse {
		h.wr.Status = contract.StatusFailure
	}
	// The chunk's writes are done: a chunk that announces more keeps only
	// the hold of its last accepted attribute, the interaction's final
	// message releases every hold (InteractionServer.ts:565-570 at 2fc8945be
	// releaseHeldPaths(previousProcessedAttributePath), :474 the disposal).
	// An interaction that ended at an element releases every hold too: the
	// error leaves handleWriteRequest through the same disposal.
	if req.MoreChunkedMessages && h.wr.Status.IsSuccess() {
		h.tx.releaseHolds(h.tx.lastQueued)
	} else {
		h.tx.releaseHolds(nil)
	}
	return WriteOutcome{Response: h.wr, Results: h.applied}
}

// writeHandler is one write interaction on its way through [HandleWrite]:
// what every element is judged against and the response assembled so far.
// Each element passes the named steps in order —
// [writeHandler.interactionGate] (BUSY, the path's shape, the node it
// names), [writeHandler.accessGate] (ACL, accessing fabric, the chunked
// write's hold, DataVersion) — before [writeHandler.dispatch] writes it
// and [writeHandler.record] answers it.
type writeHandler struct {
	ctx         context.Context
	d           Dispatcher
	subject     contract.Subject
	req         WriteRequest
	fabricIndex datatype.FabricIndex
	localNodeID datatype.NodeID
	aclChecker  ACLChecker
	authWriter  AuthorizingWriter
	// hasAuthWriter says whether d authorizes every location a wildcard
	// resolves to.
	hasAuthWriter bool
	aclActive     bool
	// writePrivilege returns the minimum privilege needed to write the
	// given resolved (endpoint, cluster, attribute), Operate (3) — the
	// Matter §7.6 default write privilege — for an attribute without
	// an elevated requirement ([AttributeWritePrivilegeProvider]).
	writePrivilege func(datatype.EndpointNumber, datatype.ClusterID, datatype.AttributeID) datatype.Privilege
	tx             *WriteTransaction
	// lastWritten is the concrete attribute the previous data element of
	// this request was written to successfully. A data element for the
	// same attribute right after it is not re-authorized: chip
	// WriteHandler::CheckWriteAccess validates the ACL "only if path has
	// changed" from mLastSuccessfullyWrittenPath, so a chunked list write —
	// a REPLACE-ALL followed by ListIndex=null appends — is authorized once,
	// against the ACL in force when it began. Without it an administrator
	// who rewrites the ACL in chunks loses the write to its own empty
	// replace (TC-ACL-2.6, 2.8). matter.js checks every element
	// (BD-Matter-ChunkedWriteAuthorizedOnce).
	lastWritten *ConcreteAttributePath
	wr          WriteResponse
	applied     []WriteResult
}

// elementStep is a step's verdict on one write element.
type elementStep int

const (
	// elementNext: the element passed the step; the next step follows.
	elementNext elementStep = iota
	// elementDone: the element is answered or dropped; the next element
	// follows.
	elementDone
	// elementEnd: the interaction ends at the element, with wr.Status.
	elementEnd
)

// newWriteHandler sets up the interaction's handler: the subject's accessing
// fabric, whether the ACL gate is active, the write transaction.
func newWriteHandler(ctx context.Context, d Dispatcher, subject contract.Subject, req WriteRequest) *writeHandler {
	fabricIndex, _ := subject.AccessingFabric()
	pase := subject.IsPASE()
	h := &writeHandler{ctx: ctx, d: d, subject: subject, req: req, fabricIndex: fabricIndex, localNodeID: subject.LocalNodeID}
	h.aclChecker = d
	h.authWriter, h.hasAuthWriter = d.(AuthorizingWriter)
	// PASE skips ACL: commissioning writes arrive before the fabric's ACL
	// entry exists, and the commissioner keeps writing (AccessControl.ACL
	// above all) over the same PASE channel after AddNOC adopted it onto
	// the new fabric — hence the auth-mode term. Without a fabric and
	// without PASE the gate stays active and fails closed
	// (checkSubjectACL).
	h.aclActive = !pase
	h.writePrivilege = d.MinWritePrivilege
	h.tx = writeTransactionFromContext(ctx)
	h.lastWritten = h.tx.lastWritten
	return h
}

// authorizeWildcard gates each location a wildcard-endpoint write
// resolves to: an attribute another interaction holds is skipped
// (AttributeWriteResponse.ts:362-365 at 2fc8945be), then the ACL decides.
func (h *writeHandler) authorizeWildcard(endpoint datatype.EndpointNumber, clusterID datatype.ClusterID, attrID datatype.AttributeID) contract.Status {
	if h.tx.heldByOther(h.d.Version(), h.fabricIndex, endpoint, clusterID, attrID) {
		return contract.StatusBusy
	}
	if !h.aclActive {
		return contract.StatusSuccess
	}
	return checkSubjectACL(h.ctx, h.aclChecker, h.subject, endpoint, clusterID, h.writePrivilege(endpoint, clusterID, attrID))
}

// answer answers the element at path with status, created by origin
// (pairsignal.MarkOrigin: the device side's command report keeps the
// layer next to the status).
func (h *writeHandler) answer(path ConcreteAttributePath, status contract.Status, origin pairsignal.Origin) elementStep {
	pairsignal.MarkOrigin(h.ctx, uint16(path.Endpoint), uint32(path.Cluster), uint32(path.Attribute), origin)
	h.wr.Responses = append(h.wr.Responses, AttributeStatus{
		Path:   path,
		Status: StatusIB{Status: status},
	})
	pairsignal.Answered(h.ctx, 1)
	return elementDone
}

// writeElement runs one data element through the steps.
func (h *writeHandler) writeElement(w AttributeWrite) elementStep {
	if s := h.interactionGate(w); s != elementNext {
		return s
	}
	if s := h.accessGate(w); s != elementNext {
		return s
	}
	return h.dispatch(w)
}

// interactionGate is the element's BUSY check, the checks of its path's
// shape and of the node it names, and the interaction's acceptance of it.
func (h *writeHandler) interactionGate(w AttributeWrite) elementStep {
	// The interaction's BUSY checks come first (busyBefore).
	if h.tx.busyBefore(h.d.Version(), w.Path, h.fabricIndex) {
		return h.answer(w.Path, contract.StatusBusy, pairsignal.OriginMessage)
	}
	// WildcardPathFlags belong to Read and Subscribe only: a write path
	// that carries them ends the interaction with InvalidAction when it
	// is reached, the elements before it written. Mirrors matter.js
	// packages/protocol/src/action/server/AttributeWriteResponse.ts:66-73
	// at 2fc8945be (InvalidAction), the first check of each element of process(),
	// which runs after the interaction's BUSY checks
	// (packages/node/src/node/server/InteractionServer.ts:510-536).
	if w.Path.WildcardPathFlags != 0 {
		h.wr.Status = contract.StatusInvalidAction
		pairsignal.MarkEnd(h.ctx, pairsignal.OriginMessage)
		return elementEnd
	}
	// A path that names another node is not written. A wildcard path
	// — one without its endpoint, cluster or attribute — is dropped
	// without a status (matter.js
	// packages/protocol/src/action/server/AttributeWriteResponse.ts:128-130
	// at 2fc8945be, #processWildcard); a concrete one answers
	// UnsupportedNode below, once the interaction has accepted it.
	// The node is this node's id on the session's fabric
	// ([contract.Subject.LocalNodeID]; DataResponse.ts:54-63).
	otherNode := w.Path.HasNode && w.Path.Node != h.localNodeID
	if otherNode && (!w.Path.HasEndpoint || !w.Path.HasCluster || !w.Path.HasAttribute) {
		return elementDone
	}
	// A write path must name a cluster and an attribute: a
	// wildcard-attribute write has no per-attribute privilege to gate on,
	// so it would apply one value — under one flat Operate check — to every
	// attribute the cluster exposes, AccessControl.ACL included. It ends
	// the interaction with InvalidAction when it is reached, the elements
	// before it written. Mirrors matter.js
	// packages/protocol/src/action/server/AttributeWriteResponse.ts:287-292
	// at 2fc8945be (#writeEndpointForWildcard); the call stands under the
	// node's having the endpoint (:163-170, writeEndpointForWildcard), so a
	// path whose endpoint it lacks is dropped.
	if !w.Path.HasCluster || !w.Path.HasAttribute {
		if h.endpointMissing(w.Path) {
			return elementDone
		}
		h.wr.Status = contract.StatusInvalidAction
		pairsignal.MarkEnd(h.ctx, pairsignal.OriginMessage)
		return elementEnd
	}
	// A concrete path this interaction accepts becomes the marker a
	// following ADD is checked against (matter.js
	// InteractionServer.ts:539-542 at 2fc8945be); it is held only once
	// the access checks below have granted the write ([WriteTransaction.hold]).
	h.tx.accept(h.d.Version(), w.Path, h.fabricIndex)
	// A concrete path naming another node: UnsupportedNode, the first
	// check of #writeConcrete (AttributeWriteResponse.ts:178-180).
	if otherNode {
		return h.answer(w.Path, contract.StatusUnsupportedNode, pairsignal.OriginPath)
	}
	return elementNext
}

// endpointMissing reports whether the node lacks the endpoint of path,
// whatever else path names.
func (h *writeHandler) endpointMissing(path ConcreteAttributePath) bool {
	if !path.HasEndpoint {
		return false
	}
	// A global list, so that no attribute is read for the answer.
	path.HasCluster, path.HasAttribute, path.Attribute = true, true, globalAttributeList
	return h.d.AttributePathStatus(h.ctx, h.subject, path) == contract.StatusUnsupportedEndpoint
}

// accessGate is the element's ACL and accessing-fabric gate, the chunked
// write's hold and the DataVersion check.
func (h *writeHandler) accessGate(w AttributeWrite) elementStep {
	// ACL gate for a concrete path. The required privilege is
	// per-attribute (AccessControl.ACL → Administer,
	// BasicInformation.NodeLabel → Manage) rather than a flat Operate,
	// so an Operate-only subject cannot escalate via a privileged
	// write. A wildcard-endpoint path is authorized further down, at
	// every endpoint it resolves to.
	sameAsLast := h.lastWritten != nil && w.Path.HasEndpoint &&
		h.lastWritten.Endpoint == w.Path.Endpoint && h.lastWritten.Cluster == w.Path.Cluster && h.lastWritten.Attribute == w.Path.Attribute
	if !sameAsLast {
		h.lastWritten = nil
	}
	if h.aclActive && w.Path.HasEndpoint && !sameAsLast {
		priv := h.writePrivilege(w.Path.Endpoint, w.Path.Cluster, w.Path.Attribute)
		if status := checkSubjectACL(h.ctx, h.aclChecker, h.subject, w.Path.Endpoint, w.Path.Cluster, priv); !status.IsSuccess() {
			return h.answer(w.Path, status, pairsignal.OriginACL)
		}
	}
	// A fabric-scoped attribute needs an accessing fabric: without one
	// the write is refused here, before a cluster server sees it — after
	// the existence, writability, privilege and timed answers, before
	// the DataVersion. Mirrors matter.js
	// packages/protocol/src/action/server/AttributeWriteResponse.ts:255-258
	// at 2fc8945be (`limits.fabricScoped && !this.session.fabric` →
	// Status.UnsupportedAccess); chip src/app/WriteHandler.cpp:803-811
	// at 043d5633 answers the same status, for a fabric-scoped list.
	// A PASE session has no fabric until the commissioning gives it one
	// (OperationalCredentialsServer.ts:281-283 at 2fc8945be, `session.fabric
	// = fabric`; chip OperationalCredentialsCluster.cpp:543-546
	// AdoptFabricIndex), so the implicit Administer of the commissioning
	// channel does not pass this gate. matter.js's wildcard path
	// (AttributeWriteResponse.ts:333-368) carries no such check and
	// leaves the write to its behaviours; here the attribute is skipped,
	// as that path skips whatever its other gates refuse — the cluster
	// servers' own refusals remain behind both.
	if !HasAccessingFabric(h.fabricIndex) && h.d.Version().IsFabricScopedWrite(w.Path.Cluster, w.Path.Attribute) {
		if !w.Path.HasEndpoint {
			return elementDone
		}
		if reachesWriteGates(h.ctx, h.d, h.subject, w.Path) {
			return h.answer(w.Path, contract.StatusUnsupportedAccess, pairsignal.OriginMessage)
		}
	}
	// The hold of a chunked write is taken here, once the subject's
	// access to write the path is granted and before the write is
	// applied: a path the ACL or the accessing-fabric gate refuses
	// holds nothing. matter.js takes the hold before the batch that
	// checks access (InteractionServer.ts:541-548, :553 at 2fc8945be);
	// this order departs from it (BD-chip-ChunkedWritesBounded). Another
	// interaction that took the hold since busyBefore makes the path BUSY.
	if !h.tx.hold(h.d.Version(), w.Path, h.fabricIndex, h.req.MoreChunkedMessages) {
		return h.answer(w.Path, contract.StatusBusy, pairsignal.OriginMessage)
	}
	// A DataVersion on a wildcard-endpoint path is ignored: Matter
	// §8.9.2.8.1 forbids a client to send one (the controller refuses
	// to, client/interaction/write.go formulateWrite), and the
	// server stays lenient — matter.js writes a wildcard path without
	// looking at the version (packages/protocol/src/action/server/AttributeWriteResponse.ts:75-78
	// at 2fc8945be, "dataVersion silently ignored for Wildcard";
	// AttributeWriteResponseTest.ts "writes version mismatch wildcard
	// attribute where mismatch got ignored"). It used to be refused with
	// InvalidAction, after the client-side guard.
	//
	// DataVersion mismatch check on a concrete endpoint. Mirrors
	// matter.js AttributeWriteResponse.ts:261-264 at 2fc8945be and chip
	// src/app/WriteHandler.cpp:817-825 at 043d5633: a DataVersion that is present
	// is compared, 0 included.
	if namesStaleDataVersion(h.ctx, h.d, h.subject, w) {
		return h.answer(w.Path, contract.StatusDataVersionMismatch, pairsignal.OriginMessage)
	}
	return elementNext
}

// dispatch writes the element through the dispatcher and records its
// results.
func (h *writeHandler) dispatch(w AttributeWrite) elementStep {
	// Dispatch. A wildcard-endpoint write expands inside the
	// dispatcher and mutates state as it goes, so every resolved
	// location has to be authorized there — a check on the returned
	// results would run after the value already landed. Mirrors
	// matter.js AttributeWriteResponse.ts:338-353 at 2fc8945be.
	//
	// A wildcard write skips, silently, an attribute another
	// interaction's chunked write holds (matter.js
	// AttributeWriteResponse.ts:362-365 #isHeldByOtherWrite at 2fc8945be).
	//
	// A path with a numeric ListIndex, and a value its attribute's type
	// cannot decode, is never written: where its value would be written
	// — past every other gate, the dispatcher's existence, writability,
	// access, timed and fabric checks included — the interaction ends
	// ([valueGate]).
	var results []WriteResult
	gate := valueGateFor(w)
	switch {
	case w.Path.HasEndpoint && gate != nil && h.hasAuthWriter:
		results = h.authWriter.WriteAuthorized(h.ctx, h.subject, w.Path, w.Value, gate.wrap(nil))
	case gate != nil && !h.hasAuthWriter:
		// No dispatcher gate to wait for: the element ends here.
		gate.reached = true
	case w.Path.HasEndpoint:
		results = h.d.Write(h.ctx, h.subject, w.Path, w.Value)
	case h.hasAuthWriter && gate != nil:
		results = h.authWriter.WriteAuthorized(h.ctx, h.subject, w.Path, w.Value, gate.wrap(h.authorizeWildcard))
	case h.hasAuthWriter:
		results = h.authWriter.WriteAuthorized(h.ctx, h.subject, w.Path, w.Value, h.authorizeWildcard)
	case !h.aclActive:
		results = h.d.Write(h.ctx, h.subject, w.Path, w.Value)
	default:
		// ACL enforcement is on but this dispatcher cannot authorize
		// the endpoints a wildcard resolves to. Fail closed rather
		// than write everywhere on the strength of one check against
		// a zero-value endpoint.
		return h.answer(w.Path, contract.StatusUnsupportedAccess, pairsignal.OriginACL)
	}
	if gate != nil && gate.reached {
		h.wr.Status = gate.status
		pairsignal.MarkEnd(h.ctx, gate.origin)
		return elementEnd
	}
	h.record(w, results)
	return elementDone
}

// record answers the element's results and notes whether it was written
// successfully.
func (h *writeHandler) record(w AttributeWrite, results []WriteResult) {
	h.lastWritten = nil
	if w.Path.HasEndpoint && len(results) > 0 && allSucceeded(results) {
		p := w.Path
		h.lastWritten = &p
	}
	for _, res := range results {
		// With a code of the cluster's own the general part is FAILURE.
		// Mirrors matter.js
		// packages/protocol/src/action/server/AttributeWriteResponse.ts:394-397
		// at 2fc8945be (#3988, Matter §7.10.7).
		if res.HasClusterStatus && res.Status != contract.StatusSuccess {
			res.Status = contract.StatusFailure
		}
		h.applied = append(h.applied, res)
		h.wr.Responses = append(h.wr.Responses, AttributeStatus{
			Path:   res.Path,
			Status: StatusIB{Status: res.Status, ClusterStatus: res.ClusterStatus, HasClusterStatus: res.HasClusterStatus},
		})
	}
	pairsignal.Answered(h.ctx, len(results))
}

// valueGate ends a write interaction at the point a path's value would be
// written, with status. Two kinds of element take it:
//
//   - a path with a numeric ListIndex: matter.js answers such a path in
//     writeValue, after the existence, writability, access, timed and
//     DataVersion checks and outside the try that turns errors into a path
//     status, so the interaction ends with StatusResponse(InvalidAction)
//     and nothing is written for the path
//     (packages/protocol/src/action/server/AttributeWriteResponse.ts:426-431
//     at 2fc8945be, "Unsupported Write path provided: listIndex"); on a
//     wildcard or group path the first endpoint that reaches writeValue
//     ends it (:367);
//   - an [UndecodableValue], which ends it with FAILURE (the matter.js lines
//     at [UndecodableValue]). A numeric ListIndex is answered first
//     (:426-431, before #decodeWithSchema :436).
//
// The gate rides on the dispatcher's authorizer, which
// endpoint.TopologyDispatcher asks for such a path after its timed and
// accessing-fabric checks, not before them.
type valueGate struct {
	reached bool
	status  contract.Status
	// origin is the layer the device side's command report names for
	// status: the path's shape, or the value's decoding.
	origin pairsignal.Origin
}

// valueGateFor is the gate of w, nil for an element that takes none.
func valueGateFor(w AttributeWrite) *valueGate {
	switch {
	case w.Path.HasListIndex && !w.Path.ListAppend:
		return &valueGate{status: contract.StatusInvalidAction, origin: pairsignal.OriginMessage}
	case IsUndecodable(w.Value):
		return &valueGate{status: contract.StatusFailure, origin: pairsignal.OriginValidation}
	}
	return nil
}

// wrap returns the authorizer the dispatcher asks where the value would be
// written: inner's verdict first, then the end of the interaction.
func (g *valueGate) wrap(inner WriteAuthorizer) WriteAuthorizer {
	return func(endpoint datatype.EndpointNumber, clusterID datatype.ClusterID, attrID datatype.AttributeID) contract.Status {
		if inner != nil {
			if status := inner(endpoint, clusterID, attrID); !status.IsSuccess() {
				return status
			}
		}
		g.reached = true
		return g.status
	}
}

// namesStaleDataVersion is the DataVersion gate of [HandleWrite],
// whose comment at the call gives its sources: a write to a concrete
// endpoint that names a DataVersion other than the cluster's current one
// is refused with DataVersionMismatch — when the dispatcher reads versions
// (hasDV, dvReader), the write carries a DataVersion (HasDataVersion; 0 is
// an ordinary version), the cluster has a version, and the write reaches
// the gate at all ([reachesWriteGates], asked last). Mirrors matter.js
// packages/protocol/src/action/server/AttributeWriteResponse.ts:261-264
// at 2fc8945be (`if (version !== undefined && version !== cluster.version)`)
// and connectedhomeip src/app/WriteHandler.cpp:817-825 at 043d5633
// (`if (aPath.mDataVersion.HasValue())`).
func namesStaleDataVersion(ctx context.Context, d Dispatcher, subject contract.Subject, w AttributeWrite) bool {
	if w.HasDataVersion && w.Path.HasEndpoint {
		if current, ok := d.CurrentDataVersion(ctx, w.Path.Endpoint, w.Path.Cluster); ok {
			if current != w.DataVersion && reachesWriteGates(ctx, d, subject, w.Path) {
				return true
			}
		}
	}
	return false
}

// reachesWriteGates reports whether a write's accessing fabric and
// DataVersion are judged at all: matter.js answers a path that does not
// exist, an attribute that is not writable and a timed attribute outside a
// timed interaction with their own statuses before it looks at either
// (packages/protocol/src/action/server/AttributeWriteResponse.ts:222-264 —
// existence, writable, write privilege, timed, then the accessing fabric and
// the version), so the dispatcher's answer is left to those.
// InteractionProtocolTest.ts:558-627 (WRITE_REQUEST: the read-only
// ProductName with a version is UNSUPPORTED_WRITE).
func reachesWriteGates(ctx context.Context, d Dispatcher, subject contract.Subject, p ConcreteAttributePath) bool {
	if writable, known := d.Version().AttributeWritable(p.Cluster, p.Attribute); known && !writable {
		return false
	}
	if !subject.Timed && d.Version().IsTimedWrite(p.Cluster, p.Attribute) {
		return false
	}
	for _, r := range d.Read(ctx, subject, p) {
		switch r.Status {
		case contract.StatusUnsupportedEndpoint, contract.StatusUnsupportedCluster, contract.StatusUnsupportedAttribute:
			return false
		default:
		}
	}
	return true
}

// allSucceeded reports whether every result of a write is Success.
func allSucceeded(results []WriteResult) bool {
	for _, r := range results {
		if r.Status != contract.StatusSuccess {
			return false
		}
	}
	return true
}

// WriteTransaction carries what one Write interaction remembers across the
// WriteRequest messages of a chunked write: the attribute its last data
// element was written to successfully (chip WriteHandler
// mLastSuccessfullyWrittenPath, which lives as long as the interaction),
// and the attributes it holds in the node's [WriteHolds].
// The transport keeps one per chunked write and hands it to every chunk
// through [WithWriteTransaction]; the zero value starts a transaction that
// holds nothing, [NewWriteTransaction] one that takes part in holds.
type WriteTransaction struct {
	lastWritten *ConcreteAttributePath

	holds *WriteHolds
	// held are the attributes this transaction holds in holds; guarded
	// by holds.mu.
	held map[writeHoldKey]struct{}
	// lastQueued is the last concrete attribute a chunk accepted, the one
	// hold that moves on to the next chunk (matter.js
	// previousProcessedAttributePath, InteractionServer.ts:463, :541-542).
	lastQueued *writeHoldKey
}

// NewWriteTransaction starts a write interaction that holds the attributes
// of its chunks in holds and is answered BUSY on an attribute another
// interaction holds there.
func NewWriteTransaction(holds *WriteHolds) *WriteTransaction {
	return &WriteTransaction{holds: holds}
}

// writeHoldKey names one concrete attribute (matter.js
// InteractionServer.ts:86-88 writePathKey) and, for an attribute whose
// write is fabric-scoped, the accessing fabric: each fabric writes its own
// entries of such an attribute, so one fabric's chunked write of it leaves
// another fabric's write free (matter.js's key carries no fabric,
// BD-chip-ChunkedWritesBounded).
type writeHoldKey struct {
	fabric    datatype.FabricIndex
	endpoint  datatype.EndpointNumber
	cluster   datatype.ClusterID
	attribute datatype.AttributeID
}

// holdKey is the key of the attribute for an interaction of fabricIndex:
// the fabric is part of it only when the attribute's write is fabric-scoped
// (schema.VersionProfile.IsFabricScopedWrite).
func holdKey(version *schema.VersionProfile, fabricIndex datatype.FabricIndex, endpoint datatype.EndpointNumber, cluster datatype.ClusterID, attribute datatype.AttributeID) writeHoldKey {
	k := writeHoldKey{endpoint: endpoint, cluster: cluster, attribute: attribute}
	if version.IsFabricScopedWrite(cluster, attribute) {
		k.fabric = fabricIndex
	}
	return k
}

// WriteHolds is the table of attributes a chunked write holds, shared by
// every write interaction of a node: matter.js InteractionServer's
// #writingExchanges (packages/node/src/node/server/InteractionServer.ts:180,
// :211-214 #isHeldByOther). The zero value is ready to use.
type WriteHolds struct {
	mu   sync.Mutex
	held map[writeHoldKey]*WriteTransaction
}

// Held reports whether a write interaction holds the attribute for an
// interaction of fabricIndex: a chunked write of it is in progress — for
// an attribute whose write is fabric-scoped, one of that fabric's.
func (h *WriteHolds) Held(version *schema.VersionProfile, fabricIndex datatype.FabricIndex, endpoint datatype.EndpointNumber, cluster datatype.ClusterID, attribute datatype.AttributeID) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	_, ok := h.held[holdKey(version, fabricIndex, endpoint, cluster, attribute)]
	return ok
}

// heldByOther reports whether another interaction holds the attribute for
// an interaction of fabricIndex (InteractionServer.ts:211-214).
func (tx *WriteTransaction) heldByOther(version *schema.VersionProfile, fabricIndex datatype.FabricIndex, endpoint datatype.EndpointNumber, cluster datatype.ClusterID, attribute datatype.AttributeID) bool {
	if tx.holds == nil {
		return false
	}
	tx.holds.mu.Lock()
	defer tx.holds.mu.Unlock()
	holder, ok := tx.holds.held[holdKey(version, fabricIndex, endpoint, cluster, attribute)]
	return ok && holder != tx
}

// busyBefore reports whether the write element p is answered BUSY before
// anything else is checked, the writability and the ACL included:
//   - a concrete attribute another interaction's chunked write holds
//     (matter.js packages/node/src/node/server/InteractionServer.ts:510-513
//     at 2fc8945be, #isHeldByOther → Status.Busy);
//   - a list ADD (null list index) that does not follow a write path of
//     the same attribute in this interaction — across its chunks —
//     whatever that write's outcome, as chip answers it; a lone ADD to a
//     read-only list is BUSY too, and a BUSY path leaves the marker where
//     it was (:516-536, the marker previousProcessedAttributePath
//     :461-463, not moved by a BUSY path, :534).
func (tx *WriteTransaction) busyBefore(version *schema.VersionProfile, p ConcreteAttributePath, fabricIndex datatype.FabricIndex) bool {
	if p.HasEndpoint && p.HasCluster && p.HasAttribute && tx.heldByOther(version, fabricIndex, p.Endpoint, p.Cluster, p.Attribute) {
		return true
	}
	return p.ListAppend && !tx.followsLastQueued(version, p, fabricIndex)
}

// accept records a concrete attribute as the interaction's last accepted
// one — matter.js's previousProcessedAttributePath
// (InteractionServer.ts:539-542 at 2fc8945be, a concrete path only). The
// hold is taken apart from it, by [WriteTransaction.hold] once the write's
// access is granted.
func (tx *WriteTransaction) accept(version *schema.VersionProfile, p ConcreteAttributePath, fabricIndex datatype.FabricIndex) {
	if !p.HasEndpoint {
		return
	}
	k := holdKey(version, fabricIndex, p.Endpoint, p.Cluster, p.Attribute)
	tx.lastQueued = &k
}

// followsLastQueued reports whether p names the attribute the
// interaction accepted last, the condition of a list ADD
// (InteractionServer.ts:518-522 at 2fc8945be); a path without an endpoint
// never does.
func (tx *WriteTransaction) followsLastQueued(version *schema.VersionProfile, p ConcreteAttributePath, fabricIndex datatype.FabricIndex) bool {
	return tx.lastQueued != nil && p.HasEndpoint &&
		*tx.lastQueued == holdKey(version, fabricIndex, p.Endpoint, p.Cluster, p.Attribute)
}

// hold takes a concrete attribute for this interaction when the write is
// chunked or already holds an attribute — taken before the write is
// applied, so no other exchange writes it meanwhile
// (InteractionServer.ts:541-548). It reports false, and takes nothing,
// when another interaction holds the attribute — also for a write that
// would take no hold itself: the check and the take are one step under
// the table's lock. A path without an endpoint is never held.
func (tx *WriteTransaction) hold(version *schema.VersionProfile, p ConcreteAttributePath, fabricIndex datatype.FabricIndex, more bool) bool {
	if tx.holds == nil || !p.HasEndpoint {
		return true
	}
	tx.holds.mu.Lock()
	defer tx.holds.mu.Unlock()
	// Another interaction's hold is checked first, for a write that takes
	// none as well: one that took the hold since busyBefore makes the path
	// BUSY however this write is chunked.
	k := holdKey(version, fabricIndex, p.Endpoint, p.Cluster, p.Attribute)
	if holder, ok := tx.holds.held[k]; ok && holder != tx {
		return false
	}
	if !more && len(tx.held) == 0 {
		return true
	}
	if tx.holds.held == nil {
		tx.holds.held = make(map[writeHoldKey]*WriteTransaction)
	}
	if tx.held == nil {
		tx.held = make(map[writeHoldKey]struct{})
	}
	tx.held[k] = struct{}{}
	tx.holds.held[k] = tx
	return true
}

// releaseHolds releases every attribute this interaction holds but keep
// (InteractionServer.ts:465-473 releaseHeldPaths): after a chunk's writes
// with keep its last written attribute, and with no keep when the
// interaction ends.
func (tx *WriteTransaction) releaseHolds(keep *writeHoldKey) {
	if tx.holds == nil {
		return
	}
	tx.holds.mu.Lock()
	defer tx.holds.mu.Unlock()
	for k := range tx.held {
		if keep != nil && k == *keep {
			continue
		}
		if tx.holds.held[k] == tx {
			delete(tx.holds.held, k)
		}
		delete(tx.held, k)
	}
}

// Release ends the interaction's holds: the transport calls it for a
// chunked write it abandons before the final chunk.
func (tx *WriteTransaction) Release() { tx.releaseHolds(nil) }

type writeTransactionKey struct{}

// ModuleRequestKey marks writeTransactionKey as a module-owned context key
// (internal/hostcall.RequestKey): a host call's entry masks it.
func (writeTransactionKey) ModuleRequestKey() {}

// WithWriteTransaction attaches tx to ctx for [HandleWrite].
func WithWriteTransaction(ctx context.Context, tx *WriteTransaction) context.Context {
	return context.WithValue(ctx, writeTransactionKey{}, tx)
}

func writeTransactionFromContext(ctx context.Context) *WriteTransaction {
	if tx, ok := ctx.Value(writeTransactionKey{}).(*WriteTransaction); ok && tx != nil {
		return tx
	}
	return &WriteTransaction{}
}
