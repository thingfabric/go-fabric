// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package interaction

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/tlv"
)

// ReadRequest is a read — matter.js ClientRead
// (packages/protocol/src/action/client/ClientRead.ts:10-16 at 2fc8945be):
// a Read as Read() formulates it (action/request/Read.ts:28-91), with
// numeric paths, the ClientRequest and includeKnownVersions.
type ReadRequest struct {
	// Attributes are the attribute paths, wildcards allowed.
	Attributes []im.ConcreteAttributePath
	// Events are the event paths, wildcards allowed.
	Events []im.ConcreteEventPath
	// EventFilters are the minimum event numbers; matter.js sets eventMin
	// only (Read.ts:171-176).
	EventFilters []im.EventMinimumNumber
	// DataVersionFilters skip clusters whose data the client holds; dropped
	// or trimmed when the request would not fit one message
	// (InteractionMessenger.ts:1203-1256).
	DataVersionFilters []im.DataVersionFilter
	// NoFabricFilter reads fabric-scoped lists unfiltered; a read is
	// fabric-filtered by default (fabricFilter = true, Read.ts:40).
	NoFabricFilter bool
	// IncludeKnownVersions skips the injection of the data versions the
	// client knows, so the peer also sends the clusters it would have
	// left out (ClientRead.ts:11-15). Only a read through a node honours
	// it — matter.js ClientNodeInteraction.read
	// (packages/node/src/node/client/ClientNodeInteraction.ts:92-94),
	// here controller/client's Node.Read. [Interaction.Read] keeps no
	// versions and sends DataVersionFilters as given, as matter.js's
	// ClientInteraction.read does not read the field
	// (ClientInteraction.ts:332).
	IncludeKnownVersions bool
	// ClientRequest names the read exchange's network profile and margin.
	ClientRequest
}

// ErrRequestTooLarge is a request that does not fit one message even
// without its DataVersionFilters — matter.js's MatterFlowError of
// InteractionMessenger.ts:1215-1219.
var ErrRequestTooLarge = errors.New("interaction: request does not fit one message")

// Read reads attributes and events on a fresh exchange and returns the
// report, its chunks merged. Mirrors matter.js ClientInteraction.read
// (ClientInteraction.ts:332-368) at 2fc8945be: more paths than the
// provider's readPathsSupported is only logged (:333-338); the request is
// encoded to fit one message (InteractionMessenger.ts:1194-1256); the
// reports are read as readDataReports does (:1038-1075) and each chunk
// goes through InputChunk (action/client/InputChunk.ts) — a list continued
// in the next chunk is reassembled, a malformed entry skipped. Errors of
// the exchange layer pass through unchanged.
//
// With a tracer the read is a matter.im.read client span.
func (c *Interaction) Read(ctx context.Context, r ReadRequest) (rep *Report, err error) {
	ctx, sp := c.trace().Start(ctx, contract.SpanIMRead, contract.SpanClient)
	defer func() { endClient(sp, err) }()
	if sp.Recording() {
		sp.SetAttributes(
			slog.Int(contract.TracePaths, len(r.Attributes)+len(r.Events)),
			slog.Bool(contract.TraceFabricFiltered, !r.NoFabricFilter),
		)
		if len(r.Attributes) == 1 && len(r.Events) == 0 {
			traceAttributePath(sp, r.Attributes[0])
		}
	}
	if n, supported := len(r.Attributes)+len(r.Events), cmp.Or(c.provider.Limits().ReadPaths, DefaultReadPathsSupported); n > supported {
		c.log.InfoContext(ctx, "matter.controller.interaction.read_paths", slog.Int("paths", n), slog.Int("supported", supported))
	}
	m, ctx, err := c.begin(ctx, r.exchangeOptions())
	if err != nil {
		return nil, err
	}
	defer m.close()
	traceExchange(sp, m.x)
	// Fitted to the exchange's session, after the exchange chose it
	// (InteractionMessenger.ts:1205-1223).
	req, err := encodeFitting(readRequest(im.ReadRequest{
		AttributeRequests: r.Attributes, EventRequests: r.Events, EventFilters: r.EventFilters,
		FabricFiltered: !r.NoFabricFilter, DataVersionFilters: r.DataVersionFilters,
	}), m.x.InteractionModelRevision(), m.x.Session().MaxPayloadSize())
	if err != nil {
		return nil, err
	}
	if err := m.send(ctx, im.OpcodeReadRequest, req, 0); err != nil {
		return nil, err
	}
	a := newAssembler(c.log)
	a.report.Session = m.x.Session()
	if err := readDataReports(ctx, c.log, m, nil, nil, func(rd *im.ReportData) error {
		a.add(rd)
		return nil
	}); err != nil {
		return nil, err
	}
	traceReport(sp, a.report, a.chunks)
	return a.report, nil
}

// readingRequest is a ReadRequest or a SubscribeRequest, whose
// DataVersionFilters #encodeReadingRequest may shorten.
type readingRequest interface {
	encode(rev datatype.InteractionModelRevision, filters []im.DataVersionFilter) ([]byte, error)
	filters() []im.DataVersionFilter
}

type readRequest im.ReadRequest

func (r readRequest) encode(rev datatype.InteractionModelRevision, filters []im.DataVersionFilter) ([]byte, error) {
	req := im.ReadRequest(r)
	req.DataVersionFilters = filters
	enc := tlv.NewEncoder()
	req.MarshalTLV(enc, rev)
	return enc.Bytes()
}

func (r readRequest) filters() []im.DataVersionFilter { return r.DataVersionFilters }

// encodeReadingRequest encodes a ReadRequest to fit one UDP message.
func encodeReadingRequest(rev datatype.InteractionModelRevision, r im.ReadRequest) ([]byte, error) {
	return encodeFitting(readRequest(r), rev, exchange.MaxPayloadSize)
}

// emptyArraySize is what matter.js's `dataVersionFilters: []` adds to the
// request it measures (InteractionMessenger.ts:1211-1214): the array's
// control byte, context tag and end of container.
const emptyArraySize = 3

// encodeFitting is #encodeReadingRequest and #shortenDataVersionFilters
// (InteractionMessenger.ts:1203-1256): the request as it is when it fits
// maxPayload — the exchange's session's, this.exchange.maxPayloadSize
// (:1205-1223), larger on TCP; otherwise without filters, an error when
// even that does not fit; otherwise with as many filters, in order, as
// fit the space left, the first that does not fit ending the list.
func encodeFitting(r readingRequest, rev datatype.InteractionModelRevision, maxPayload int) ([]byte, error) {
	b, _, err := encodeFittingAll(r, rev, maxPayload)
	return b, err
}

// encodeFittingAll is [encodeFitting] that also tells whether the request
// carries all its DataVersionFilters, none dropped — the
// allDataVersionFiltersSent of #encodeReadingRequest
// (InteractionMessenger.ts:1199-1229 at 2fc8945be).
func encodeFittingAll(r readingRequest, rev datatype.InteractionModelRevision, maxPayload int) (b []byte, allSent bool, err error) {
	b, err = r.encode(rev, r.filters())
	if err != nil || len(b) <= maxPayload {
		return b, true, err
	}
	without, err := r.encode(rev, nil)
	if err != nil {
		return nil, false, err
	}
	base := len(without) + emptyArraySize
	if base > maxPayload {
		return nil, false, fmt.Errorf("%w: %d bytes without DataVersionFilters", ErrRequestTooLarge, len(without))
	}
	available := maxPayload - base
	var kept []im.DataVersionFilter
	for _, f := range r.filters() {
		size := im.DataVersionFilterSize(f)
		if size > available {
			break
		}
		kept = append(kept, f)
		available -= size
	}
	b, err = r.encode(rev, kept)
	return b, len(kept) == len(r.filters()), err
}
