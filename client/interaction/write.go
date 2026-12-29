// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package interaction

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/tracing"
	"thingfabric.dev/go-fabric/schema"
	"thingfabric.dev/go-fabric/tlv"
)

// ListChunked reports whether a list value of the attribute is chunked by
// default: every attribute but AccessControl ACL and Extension
// (Write.ts:33-36, isAclOrExtensionPath).
func ListChunked(cluster datatype.ClusterID, attribute datatype.AttributeID) bool {
	return im.ListChunkedByDefault(cluster, attribute)
}

// WriteRequest is one attribute to write — a Write.Attribute of matter.js
// (Write.ts:224-231) with numeric ids.
type WriteRequest struct {
	// Path names the attribute: the endpoint may be a wildcard, the cluster
	// and attribute must be set.
	Path im.ConcreteAttributePath
	// Value is the value to write: a generated type's value, or a node tree
	// through [Raw]. It is sent without the FabricIndex of any entry, which
	// the peer sets ([spec.EncodeWritten]).
	Value spec.Encodable
	// DataVersion, when set, makes the write conditional; it needs a
	// concrete endpoint (Write.ts:80-85, :148-151).
	DataVersion *datatype.DataVersion
}

// Raw writes a node tree as a value. One that was read from a peer that ended a
// string with an IS1 is refused: the rest of the string is gone
// ([spec.EncodeWritten]).
func Raw(n spec.Node) spec.Encodable { return n }

// WriteOptions configures [Interaction.Write] — matter.js Write.Options
// (Write.ts:208-219).
type WriteOptions struct {
	// Timed sends a TimedRequest first (ClientInteraction.ts:439-441). An
	// attribute [schema.VersionProfile.IsTimedWrite] names is written timed without it
	// (Write.ts:202).
	Timed bool
	// TimedTimeout is the TimedRequest's timeout; 0 is
	// [DefaultTimedRequestTimeout]. A timeout marks the write timed
	// (Write.ts:214-215, :90); a negative one makes a timed write fail with
	// [ErrMalformedRequest].
	TimedTimeout time.Duration
	// SuppressResponse asks the peer for no WriteResponse.
	SuppressResponse bool
	// OmitFalseFlags leaves a false TimedRequest out of every WriteRequest
	// chunk (a false SuppressResponse is never written), whatever the
	// revisions; without it a false flag is left out only when this node
	// and the peer are both at Interaction Model revision 14 or later
	// ([im.RequestFlagsForSending]). MoreChunkedMessages stays on the wire.
	// Mirrors matter.js RequestFlagsOptions.omitFalseFlags
	// (packages/protocol/src/action/client/RequestFlagsOptions.ts:10-22 at
	// 2fc8945be) on Write.Options (Write.ts:208).
	OmitFalseFlags bool
	// DisableListChunking writes a list value as one AttributeDataIB; by
	// default a list is written as REPLACE-ALL with the empty list and one
	// append per element (chunkLists = true, Write.ts:74, :169-191).
	DisableListChunking bool
	// ClientRequest names the write exchange's network profile and margin.
	ClientRequest
}

// WriteStatus is the status of one written path — matter.js
// WriteResult.AttributeStatus (action/response/WriteResult.ts:35-38 at
// 2fc8945be), the path with its ListIndex.
type WriteStatus struct {
	Path          im.ConcreteAttributePath
	Status        contract.Status
	ClusterStatus *uint8
	// Received is set when the peer answered the status. It is clear for
	// an ADD of a versioned list write that was not sent because the
	// list's REPLACE failed: the ADD carries the REPLACE's status, as a
	// peer that rejected it would answer. Mirrors matter.js
	// WriteCommandStatus.received (InteractionMessenger.ts:100-103 at
	// 2fc8945be).
	Received bool
}

// WriteStatuses is a write's result.
type WriteStatuses []WriteStatus

// Err is nil when every path succeeded, the failing path's *StatusError
// when one failed, and the failing paths' errors joined when several did.
// Mirrors matter.js WriteResult.assertSuccess (WriteResult.ts:40-60).
func (w WriteStatuses) Err() error {
	var errs []error
	for i := range w {
		if w[i].Status == contract.StatusSuccess {
			continue
		}
		p := w[i].Path
		errs = append(errs, &StatusError{Status: w[i].Status, ClusterStatus: w[i].ClusterStatus, Path: &p, Received: w[i].Received})
	}
	switch len(errs) {
	case 0:
		return nil
	case 1:
		return errs[0]
	}
	return errors.Join(errs...)
}

// ErrMalformedRequest is a request matter.js refuses to formulate —
// MalformedRequestError (action/request/MalformedRequestError.ts) — and a
// timed request with a negative TimedTimeout, which this module refuses
// the same way.
var ErrMalformedRequest = errors.New("interaction: malformed request")

// Write writes attributes on a fresh exchange. Mirrors matter.js
// ClientInteraction.write (ClientInteraction.ts:435-501) with Write()
// (action/request/Write.ts:58-205) and
// InteractionClientMessenger.sendWriteCommand
// (interaction/InteractionMessenger.ts:1344-1407) at 2fc8945be:
//
//   - a DataVersion needs a concrete endpoint, and a write needs at least
//     one attribute (Write.ts:80-85, :125-127);
//   - a list value becomes the empty list (REPLACE-ALL) and one append per
//     element with a null ListIndex, unless chunking is off or the path is
//     AccessControl ACL or Extension (Write.ts:169-191);
//   - a timed write first sends a TimedRequest on the same exchange and
//     waits for its Success (ClientInteraction.ts:439-441; the timeout
//     defaults to 10 s, ClientInteraction.ts:194);
//   - the write goes in WriteRequest messages that each fit the session's
//     payload and whose WriteResponse — every status at its largest —
//     fits it too, each answered by its WriteResponse, the statuses
//     concatenated (sendWriteCommand, InteractionMessenger.ts:1344-1407,
//     #chunkWriteRequest, InteractionMessenger.ts:1443-1551; [chunkWrite]). A
//     timed or suppressed write has to go in one message; it is an
//     ErrRequestTooLarge when it does not, as is a value too large for any,
//     and nothing is sent then;
//   - with SuppressResponse the send expects an acknowledgement only; a
//     message in its place is tolerated unless it is a StatusResponse
//     with an error (InteractionMessenger.ts:1567-1591 at 2fc8945be, the "Matter-SDK
//     bug" of InteractionMessenger.ts:1586), and the result is nil (ClientInteraction.ts:452-454);
//   - a versioned list write sends its ADDs without DataVersion once its
//     REPLACE answered SUCCESS, and not at all when it answered anything
//     else: each such ADD gets the REPLACE's status, without
//     [WriteStatus.Received]; a chunk left with only such ADDs is not
//     sent, but for the last, which goes without AttributeDataIBs to end
//     the write and whose answer is ignored (sendWriteCommand,
//     InteractionMessenger.ts:1344-1428 at 2fc8945be; [splitReplacedAdds]);
//   - otherwise the WriteResponse's statuses are the result, an empty one
//     an empty result (ClientInteraction.ts:455-457).
//
// With a tracer the write is a matter.im.write client span; its paths are
// the caller's writes.
func (c *Interaction) Write(ctx context.Context, writes []WriteRequest, opts WriteOptions) (_ WriteStatuses, err error) {
	ctx, sp := c.trace().Start(ctx, contract.SpanIMWrite, contract.SpanClient)
	defer func() { endClient(sp, err) }()
	req, err := formulateWrite(PeerVersion(c.Session()), writes, opts)
	traceWrite(sp, writes, req, err)
	if err != nil {
		return nil, err
	}
	m, ctx, err := c.begin(ctx, opts.exchangeOptions())
	if err != nil {
		return nil, err
	}
	defer m.close()
	traceExchange(sp, m.x)
	// The chunks fit the payload of the session the exchange goes on — a
	// TCP session takes larger messages — chosen by the exchange, not the
	// provider's newest session. Mirrors matter.js
	// InteractionMessenger.ts:1444 (`const { maxPayloadSize } =
	// this.exchange`). The flags are decided once, before the write is
	// chunked: the chunk sizes and every chunk's bytes use the same
	// encoding (matter.js InteractionMessenger.ts:1348-1349 at 2fc8945be).
	how := m.requestEncoding(opts.OmitFalseFlags)
	chunks, err := chunkWrite(req, m.x.Session().MaxPayloadSize(), how)
	if err != nil {
		return nil, err
	}
	if req.TimedRequest {
		timeout := opts.TimedTimeout
		if timeout == 0 {
			timeout = DefaultTimedRequestTimeout
		}
		if err := m.timed(ctx, timeout); err != nil {
			return nil, err
		}
	}
	c.log.DebugContext(ctx, "matter.controller.interaction.write", slog.Int("attributes", len(req.Writes)), slog.Bool("timed", req.TimedRequest), slog.Int("chunks", len(chunks)))
	if req.SuppressResponse {
		payload, err := encodeWrite(chunks[0], m.x.InteractionModelRevision(), how)
		if err != nil {
			return nil, err
		}
		err = m.x.Send(ctx, im.OpcodeWriteRequest, payload, exchange.SendOptions{ExpectAckOnly: true})
		var unexpected *exchange.UnexpectedMessageError
		if errors.As(err, &unexpected) {
			return nil, statusOf(unexpected.Message)
		}
		return nil, err
	}
	return c.writeChunks(ctx, m, chunks, how)
}

// writeChunks sends a write's chunks, each answered by its WriteResponse,
// and returns their statuses concatenated with the made-up statuses of the
// ADDs it did not send (sendWriteCommand, InteractionMessenger.ts:1344-1407
// at 2fc8945be).
func (c *Interaction) writeChunks(ctx context.Context, m *messenger, chunks []im.WriteRequest, how im.RequestEncoding) (WriteStatuses, error) {
	var out WriteStatuses
	var replaces []versionedReplace
	for _, chunk := range chunks {
		original := chunk.Writes
		var notSent WriteStatuses
		chunk.Writes, notSent = splitReplacedAdds(chunk.Writes, replaces)
		out = append(out, notSent...)
		if len(chunk.Writes) == 0 && len(notSent) > 0 {
			if chunk.MoreChunkedMessages {
				continue
			}
			endWrite(ctx, m, chunk, how, c.log)
			break
		}
		payload, err := encodeWrite(chunk, m.x.InteractionModelRevision(), how)
		if err != nil {
			return nil, err
		}
		if err := m.send(ctx, im.OpcodeWriteRequest, payload, 0); err != nil {
			return nil, err
		}
		msg, err := m.next(ctx, im.OpcodeWriteResponse, 0)
		if err != nil {
			return nil, err
		}
		resp, err := im.UnmarshalWriteResponseTLV(tlv.NewDecoder(msg.Payload))
		if err != nil {
			return nil, fmt.Errorf("%w: WriteResponse: %w", ErrUnexpectedMessage, err)
		}
		for _, r := range resp.Responses {
			s := WriteStatus{Path: r.Path, Status: r.Status.Status, Received: true}
			if r.Status.HasClusterStatus {
				cs := r.Status.ClusterStatus
				s.ClusterStatus = &cs
			}
			out = append(out, s)
		}
		replaces = noteReplaces(replaces, original, resp.Responses)
	}
	if out == nil {
		out = WriteStatuses{}
	}
	return out, nil
}

// traceWrite sets a write span's request attributes: the caller's paths,
// and once the request is formulated (err nil) its flags.
func traceWrite(sp tracing.Span, writes []WriteRequest, req im.WriteRequest, err error) {
	if !sp.Recording() {
		return
	}
	sp.SetAttributes(slog.Int(contract.TracePaths, len(writes)))
	if len(writes) == 1 {
		traceAttributePath(sp, writes[0].Path)
	}
	if err == nil {
		sp.SetAttributes(
			slog.Bool(contract.TraceTimed, req.TimedRequest),
			slog.Bool(contract.TraceSuppressResponse, req.SuppressResponse),
		)
	}
}

// statusOf is throwIfErrorStatusMessage (InteractionMessenger.ts:273-286)
// for the message that answered a suppressed write: a StatusResponse other
// than Success is a *StatusError, anything else nil.
func statusOf(msg *exchange.Message) error {
	if msg.ProtocolID != im.InteractionModelProtocolID || msg.Opcode != im.OpcodeStatusResponse {
		return nil
	}
	sr, err := im.UnmarshalStatusResponseTLV(tlv.NewDecoder(msg.Payload))
	if err != nil {
		return fmt.Errorf("%w: StatusResponse: %w", ErrUnexpectedMessage, err)
	}
	if sr.Status != contract.StatusSuccess {
		return &StatusError{Status: sr.Status, Received: true}
	}
	return nil
}

// isTimedWrite is [schema.VersionProfile.IsTimedWrite], a variable so a test can name a
// timed attribute: none of the snapshot at the pin carries the quality.
var isTimedWrite = (*schema.VersionProfile).IsTimedWrite

// formulateWrite is Write() (Write.ts:58-205) over numeric paths.
func formulateWrite(peer *schema.VersionProfile, writes []WriteRequest, opts WriteOptions) (im.WriteRequest, error) {
	req := im.WriteRequest{
		TimedRequest:     opts.Timed || opts.TimedTimeout > 0,
		SuppressResponse: opts.SuppressResponse,
	}
	for _, w := range writes {
		if !w.Path.HasCluster || !w.Path.HasAttribute {
			return im.WriteRequest{}, fmt.Errorf("%w: a write must name the cluster and the attribute", ErrMalformedRequest)
		}
		// An attribute with the timed access quality makes the write timed.
		// Mirrors matter.js Write.ts:202 (result.timedRequest ||=
		// attribute.schema.effectiveAccess.timed === true).
		if isTimedWrite(modelOf(peer, func(p *schema.VersionProfile) bool {
			_, ok := p.AttributeName(w.Path.Cluster, w.Path.Attribute)
			return ok
		}), w.Path.Cluster, w.Path.Attribute) {
			req.TimedRequest = true
		}
		if w.DataVersion != nil && !w.Path.HasEndpoint {
			return im.WriteRequest{}, fmt.Errorf("%w: a DataVersion needs a path that names its endpoint", ErrMalformedRequest)
		}
		if w.Value == nil {
			return im.WriteRequest{}, fmt.Errorf("%w: a write without a value", ErrMalformedRequest)
		}
		base := im.AttributeWrite{Path: w.Path}
		base.Path.HasListIndex, base.Path.ListAppend = false, false
		if w.DataVersion != nil {
			base.DataVersion, base.HasDataVersion = *w.DataVersion, true
		}
		elements, isList, err := listElements(w.Value)
		if err != nil {
			return im.WriteRequest{}, err
		}
		if !isList || opts.DisableListChunking || !ListChunked(w.Path.Cluster, w.Path.Attribute) {
			a := base
			a.Value = im.AttributeValue{Value: w.Value}
			req.Writes = append(req.Writes, a)
			continue
		}
		// REPLACE-ALL with the empty list, then one append per element
		// (ArraySchema.encodeAsChunkedArray, types/src/tlv/TlvArray.ts:163-171).
		first := base
		first.Value = im.AttributeValue{Value: spec.Node{El: tlv.Element{Type: tlv.TypeArray, IsContainer: true}}}
		req.Writes = append(req.Writes, first)
		for _, e := range elements {
			a := base
			a.Path.HasListIndex, a.Path.ListAppend = true, true
			a.Value = im.AttributeValue{Value: e}
			req.Writes = append(req.Writes, a)
		}
	}
	if len(req.Writes) == 0 {
		return im.WriteRequest{}, fmt.Errorf("%w: the write contains no attributes", ErrMalformedRequest)
	}
	return req, nil
}

// listElements is [spec.ListElements] with the request's error.
func listElements(v spec.Encodable) ([]spec.Node, bool, error) {
	elements, isList, err := spec.ListElements(v)
	if err != nil {
		return nil, false, fmt.Errorf("%w: value: %w", ErrMalformedRequest, err)
	}
	return elements, isList, nil
}
