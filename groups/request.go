// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Copyright 2022-2023 Project CHIP Authors, Apache-2.0.

package groups

import (
	"context"
	"fmt"
	"log/slog"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiondef"
	"thingfabric.dev/go-fabric/schema"
	"thingfabric.dev/go-fabric/tlv"
)

// What a [Sender] can carry of the Interaction Model: Invoke and Write,
// without an endpoint and without an answer. The rest needs one node to
// answer, and matter.js ClientGroupInteraction refuses it
// (packages/node/src/node/client/ClientGroupInteraction.ts at 2fc8945be).

// RequestOptions configures [Sender.Invoke] and [Sender.Write].
type RequestOptions struct {
	// Timed asks for a timed request, which a group refuses
	// ([ErrInvalidGroupOperation]; ClientGroupInteraction.ts:48-50,
	// ClientGroupInteraction.ts:74-76).
	Timed bool
	// DisableListChunking writes a list value as one AttributeDataIB; by
	// default a group write lists a list value REPLACE-ALL with the empty
	// list and one append per element, as a unicast write does (matter.js
	// Write.ts chunkLists = true, :74, :169-191 at 2fc8945be).
	DisableListChunking bool
	// OmitFalseFlags leaves the false TimedRequest out of the request (the
	// SuppressResponse a group request carries is true and stays). Without
	// it a group request keeps both flags: the members' revisions are
	// unknown ([im.RequestFlagsForSending] with group set). Mirrors matter.js
	// RequestFlagsOptions.omitFalseFlags
	// (packages/protocol/src/action/client/RequestFlagsOptions.ts:10-22 at
	// 2fc8945be), which a group request carries through ClientInteraction
	// (ClientGroupInteraction.ts:79) to the same rule
	// (InteractionMessenger.ts:1647-1651).
	OmitFalseFlags bool
}

// Invoke sends the command req names to the group: req is a generated
// <Command>Request or a [spec.CustomRequest] and names the cluster and the
// command; the path carries no endpoint, a group path has none. A timed
// invoke is refused ([ErrInvalidGroupOperation]), as is a nil req. The
// InvokeRequest carries SuppressResponse: invoking on a group yields no
// response by definition. Fields a unicast invoke refuses are refused
// ([spec.CheckRequest]).
// Mirrors ClientGroupInteraction.invoke (ClientGroupInteraction.ts:70-81)
// and the InvokeRequest encoding of im.MarshalInvokeRequestTLV.
func (s *Sender) Invoke(ctx context.Context, req spec.RequestPayload, opts RequestOptions) error {
	if req == nil {
		return fmt.Errorf("%w: an invoke needs a request", ErrInvalidGroupOperation)
	}
	if opts.Timed {
		return fmt.Errorf("%w: a group invoke cannot be timed", ErrInvalidGroupOperation)
	}
	if err := spec.CheckRequest(req); err != nil {
		return fmt.Errorf("groups: %w", err)
	}
	cluster, command := req.RequestCommand()
	path := im.WildcardCommandPath{Cluster: cluster, Command: command}
	enc := tlv.NewEncoder()
	rev := s.m.interactionModelRevision()
	im.MarshalInvokeRequestTLVWith(enc, rev, im.InvokeRequest{SuppressResponse: true, Invokes: []im.CommandInvocation{{Path: path}}},
		func(e *tlv.Encoder, tag tlv.Tag, _ any) { req.EncodeTLV(e, tag) }, groupRequestEncoding(rev, opts))
	payload, err := enc.Bytes()
	if err != nil {
		return fmt.Errorf("groups: encode InvokeRequest: %w", err)
	}
	return s.send(ctx, payload, im.InteractionModelProtocolID, im.OpcodeInvokeRequest, func(x datatype.ExchangeID) { s.logInvoke(ctx, path, x) })
}

// groupRequestEncoding is the encoding of a group request's flags: the
// sender's rule for a group request, the peer's revision unknown.
func groupRequestEncoding(rev datatype.InteractionModelRevision, opts RequestOptions) im.RequestEncoding {
	return im.RequestFlagsForSending(rev, opts.OmitFalseFlags, true, 0)
}

// logInvoke logs a group invoke as it leaves, naming the group and the
// multicast address it goes to. Mirrors matter.js packages/protocol/src/
// action/client/ClientInteraction.ts:514-527 at 2fc8945be, which logs every
// invoke at info, and peerAddressDiagnostic (:105-114), which adds the group
// and the destination for a group session; the path has no endpoint
// (matter.js prints "*.onOff.on") and suppressResponse is set.
func (s *Sender) logInvoke(ctx context.Context, path im.WildcardCommandPath, exchangeID datatype.ExchangeID) {
	cluster := clusterName(path.Cluster)
	s.logSent(ctx, "matter.groups.invoke", exchangeID, slog.String("cluster", cluster), slog.String("command", fmt.Sprintf("0x%02x", path.Command)))
}

// logWrite logs a group write as it leaves, as [Sender.logInvoke] logs an
// invoke. Mirrors matter.js packages/protocol/src/action/client/
// ClientInteraction.ts:443-449 at 2fc8945be (peerAddressDiagnostic), which logs every write at info.
// The value is left out: it may be a secret.
func (s *Sender) logWrite(ctx context.Context, path im.ConcreteAttributePath, exchangeID datatype.ExchangeID) {
	cluster := clusterName(path.Cluster)
	s.logSent(ctx, "matter.groups.write", exchangeID, slog.String("cluster", cluster), slog.String("attribute", fmt.Sprintf("0x%04x", path.Attribute)))
}

// clusterName is the cluster's name in the log, its id for one no served
// version has.
func clusterName(id datatype.ClusterID) string {
	name, ok := versiondef.Any(func(p *schema.VersionProfile) (string, bool) { return p.ClusterName(id) })
	if !ok {
		return fmt.Sprintf("0x%x", id)
	}
	return name
}

// logSent is the line of a group request: the group, where the message goes,
// and the fabric, the group session and the exchange it goes on.
func (s *Sender) logSent(ctx context.Context, event string, exchangeID datatype.ExchangeID, path ...slog.Attr) {
	s.m.logger.LogAttrs(ctx, slog.LevelInfo, event, append([]slog.Attr{
		slog.Int("group_id", int(s.groupID)), slog.String("address", s.address.String()), slog.Int("port", groupPort),
		slog.Int("fabric_index", int(s.fabricIndex)), slog.Uint64("fabric_id", uint64(s.fabricID)),
		slog.Int("session_id", int(s.sessionID)), slog.Int("exchange_id", int(exchangeID)), slog.Bool("suppress_response", true),
	}, path...)...)
}

// Write writes one attribute on the group. The path names the cluster and
// the attribute and no endpoint, or the write is refused, as is a timed
// write ([ErrInvalidGroupOperation]). The WriteRequest carries
// SuppressResponse: writing to a group yields no response. A list value is
// list-chunked in the one message — REPLACE-ALL with the empty list, then
// one append per element — unless the attribute is AccessControl's ACL or
// Extension or opts.DisableListChunking is set: ClientGroupInteraction.write
// hands the request to ClientInteraction.write
// (ClientGroupInteraction.ts:44-68 at 2fc8945be), whose Write() builder
// chunks a list as a unicast write does (Write.ts:169-191). The encoding is
// im.WriteRequest.MarshalTLV's.
func (s *Sender) Write(ctx context.Context, path im.ConcreteAttributePath, value spec.Encodable, opts RequestOptions) error {
	if opts.Timed {
		return fmt.Errorf("%w: a group write cannot be timed", ErrInvalidGroupOperation)
	}
	if path.HasEndpoint || !path.HasCluster || !path.HasAttribute {
		return fmt.Errorf("%w: the path of a group write names cluster and attribute and no endpoint", ErrInvalidGroupOperation)
	}
	if value == nil {
		return fmt.Errorf("%w: a write needs a value", ErrInvalidGroupOperation)
	}
	writes := []im.AttributeWrite{{Path: path, Value: im.AttributeValue{Value: value}}}
	if !opts.DisableListChunking && im.ListChunkedByDefault(path.Cluster, path.Attribute) {
		elements, isList, err := spec.ListElements(value)
		if err != nil {
			return fmt.Errorf("groups: encode WriteRequest: %w", err)
		}
		if isList {
			writes = []im.AttributeWrite{{Path: path, Value: im.AttributeValue{Value: spec.Node{El: tlv.Element{Type: tlv.TypeArray, IsContainer: true}}}}}
			for _, e := range elements {
				p := path
				p.HasListIndex, p.ListAppend = true, true
				writes = append(writes, im.AttributeWrite{Path: p, Value: im.AttributeValue{Value: e}})
			}
		}
	}
	enc := tlv.NewEncoder()
	rev := s.m.interactionModelRevision()
	if err := (im.WriteRequest{SuppressResponse: true, Writes: writes}).MarshalTLVWith(enc, rev,
		func(e *tlv.Encoder, tag tlv.Tag, v im.AttributeValue) error {
			value, ok := v.Value.(spec.Encodable)
			if !ok {
				return fmt.Errorf("%w: %T", im.ErrUnencodableValue, v.Value)
			}
			return spec.EncodeWritten(e, tag, value)
		}, groupRequestEncoding(rev, opts)); err != nil {
		return fmt.Errorf("groups: encode WriteRequest: %w", err)
	}
	payload, err := enc.Bytes()
	if err != nil {
		return fmt.Errorf("groups: encode WriteRequest: %w", err)
	}
	return s.send(ctx, payload, im.InteractionModelProtocolID, im.OpcodeWriteRequest, func(x datatype.ExchangeID) { s.logWrite(ctx, path, x) })
}
