// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/protocol/src/interaction/InteractionMessenger.ts (matter.js) — pin lifts are followed function by function.

package interaction

import (
	"context"
	"fmt"
	"log/slog"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/reportchunk"
	"thingfabric.dev/go-fabric/tlv"
)

// The chunking of a write into WriteRequest messages — matter.js
// InteractionClientMessenger.#chunkWriteRequest and sendWriteCommand
// (packages/protocol/src/interaction/InteractionMessenger.ts:1344-1551 at
// 2fc8945be, Matter 1.6.1 § 10.6.4.3.1, § 10.7.6.2).

// writeValue encodes an AttributeDataIB's Data: a [spec.Encodable]
// value that writes exactly one element ([spec.EncodeWritten]), and
// nothing else — any other value is [im.ErrUnencodableValue], so the
// write fails instead of sending an AttributeDataIB without its value.
func writeValue(e *tlv.Encoder, tag tlv.Tag, v im.AttributeValue) error {
	value, ok := v.Value.(spec.Encodable)
	if !ok {
		return fmt.Errorf("%w: %T", im.ErrUnencodableValue, v.Value)
	}
	return spec.EncodeWritten(e, tag, value)
}

// encodeWrite encodes req at the revision rev, its flags as how says. The chunking measures
// with the same how the chunks are sent with: the flags are decided once,
// before the write is chunked, as matter.js applies requestFlagsForSending
// before #chunkWriteRequest (InteractionMessenger.ts:1348-1349 at
// 2fc8945be), so every chunk goes without the omitted flags.
func encodeWrite(req im.WriteRequest, rev datatype.InteractionModelRevision, how im.RequestEncoding) ([]byte, error) {
	enc := tlv.NewEncoder()
	if err := req.MarshalTLVWith(enc, rev, writeValue, how); err != nil {
		return nil, err
	}
	return enc.Bytes()
}

// writeSize is the size of req's encoding with how.
func writeSize(req im.WriteRequest, how im.RequestEncoding) int {
	b, err := encodeWrite(req, reportchunk.SizingRevision, how)
	if err != nil {
		return 0
	}
	return len(b)
}

// attributeDataSize is the size of w as one AttributeDataIB of a
// WriteRequest (TlvAttributeData.encode) — a difference of two encodings
// with the same flags, so the flags' encoding does not enter it.
func attributeDataSize(w im.AttributeWrite) int {
	return writeSize(im.WriteRequest{Writes: []im.AttributeWrite{w}}, im.RequestEncoding{}) - writeSize(im.WriteRequest{}, im.RequestEncoding{})
}

// responseSize is the size of a WriteResponse of statuses.
func responseSize(statuses ...im.AttributeStatus) int {
	enc := tlv.NewEncoder()
	im.WriteResponse{Responses: statuses}.MarshalTLV(enc, reportchunk.SizingRevision)
	b, _ := enc.Bytes()
	return len(b)
}

// maxStatusSizeOf is the largest AttributeStatusIB a peer answers path
// with (InteractionMessenger.ts:116-120). The budget it makes holds for a
// concrete path only: a write to a wildcard endpoint is answered with one
// status per matched endpoint, a number the client does not know.
func maxStatusSizeOf(path im.ConcreteAttributePath) int {
	worst := im.AttributeStatus{Path: path, Status: im.StatusIB{Status: contract.StatusFailure, ClusterStatus: uint8(contract.StatusFailure), HasClusterStatus: true}}
	return responseSize(worst) - responseSize()
}

// isVersionedListAdd is an ADD (null ListIndex) with a DataVersion
// (InteractionMessenger.ts:122-124).
func isVersionedListAdd(w im.AttributeWrite) bool { return w.Path.ListAppend && w.HasDataVersion }

func sameAttribute(a, b im.ConcreteAttributePath) bool {
	return a.Endpoint == b.Endpoint && a.Cluster == b.Cluster && a.Attribute == b.Attribute
}

// chunkWrite splits req into WriteRequest messages that each fit
// maxPayload, and whose WriteResponse — every status at its largest —
// fits it too (#chunkWriteRequest, InteractionMessenger.ts:1443-1551): the
// AttributeDataIBs keep their order. A list that fills more than a message is
// taken apart ([writeChunker.write]): first a REPLACE, then its entries one
// ADD each. The REPLACE is empty except for the AccessControl lists, where it
// takes what a message holds, so that the peer is at no moment without an
// ACL. A versioned REPLACE ends its chunk. A write that fits one
// message goes as one unless it holds a versioned ADD; a timed or
// suppressed one that does not fit is [ErrRequestTooLarge], as is one
// value that fits no message.
//
// how is the encoding of the flags every chunk is sent with.
func chunkWrite(req im.WriteRequest, maxPayload int, how im.RequestEncoding) ([]im.WriteRequest, error) {
	if one, err := fitsOneWrite(req, maxPayload, how); one || err != nil {
		if err != nil {
			return nil, err
		}
		return []im.WriteRequest{req}, nil
	}
	c := newWriteChunker(req, maxPayload, how)
	for _, w := range req.Writes {
		if err := c.write(w); err != nil {
			return nil, err
		}
	}
	return c.done(), nil
}

// fitsOneWrite reports whether req goes as one message
// (InteractionMessenger.ts:1454-1466): it fits, its statuses fit one
// WriteResponse, and it holds no versioned ADD — a timed or suppressed write
// that fits goes as one either way, one that does not is [ErrRequestTooLarge].
func fitsOneWrite(req im.WriteRequest, maxPayload int, how im.RequestEncoding) (bool, error) {
	encodedSize := writeSize(req, how)
	statusesSize := 0
	if !req.SuppressResponse {
		for _, w := range req.Writes {
			statusesSize += maxStatusSizeOf(w.Path)
		}
	}
	if encodedSize <= maxPayload && (req.SuppressResponse || statusesSize <= maxPayload-responseSize()) {
		if req.TimedRequest || req.SuppressResponse {
			return true, nil
		}
		for _, w := range req.Writes {
			if isVersionedListAdd(w) {
				return false, nil
			}
		}
		return true, nil
	}
	if req.TimedRequest || req.SuppressResponse {
		kind := "timed"
		if !req.TimedRequest {
			kind = "sent with suppressResponse"
		}
		return false, fmt.Errorf("%w: a request of %d bytes, its statuses up to %d, a message holds %d; one that is %s takes a single message",
			ErrRequestTooLarge, encodedSize, statusesSize, maxPayload, kind)
	}
	return false, nil
}

// writeChunker gathers AttributeDataIBs into chunks (the flush and add of
// #chunkWriteRequest, InteractionMessenger.ts:1471-1507).
type writeChunker struct {
	header                im.WriteRequest
	maxPayload, available int
	availableForStatuses  int
	chunks                []im.WriteRequest
	current               []im.AttributeWrite
	used, usedForStatuses int
}

func newWriteChunker(req im.WriteRequest, maxPayload int, how im.RequestEncoding) *writeChunker {
	header := req
	header.Writes, header.MoreChunkedMessages = nil, true
	return &writeChunker{header: header, maxPayload: maxPayload, available: maxPayload - writeSize(header, how), availableForStatuses: maxPayload - responseSize()}
}

func (c *writeChunker) flush() {
	if len(c.current) > 0 {
		chunk := c.header
		chunk.Writes = c.current
		c.chunks = append(c.chunks, chunk)
		c.current, c.used, c.usedForStatuses = nil, 0, 0
	}
}

// add appends w, flushing first when it does not fit the chunk, or when
// it is a versioned ADD right after its list's REPLACE.
func (c *writeChunker) add(w im.AttributeWrite) error {
	size, statusSize := attributeDataSize(w), maxStatusSizeOf(w.Path)
	afterReplace := false
	if n := len(c.current); n > 0 {
		prev := c.current[n-1].Path
		afterReplace = !prev.HasListIndex && !prev.ListAppend && sameAttribute(prev, w.Path)
	}
	if c.used+size > c.available || c.usedForStatuses+statusSize > c.availableForStatuses || (isVersionedListAdd(w) && afterReplace) {
		c.flush()
	}
	if size > c.available {
		return fmt.Errorf("%w: endpoint %d cluster 0x%04X attribute 0x%04X: the value takes %d bytes, a message holds %d",
			ErrRequestTooLarge, w.Path.Endpoint, w.Path.Cluster, w.Path.Attribute, size, c.maxPayload)
	}
	c.current = append(c.current, w)
	c.used += size
	c.usedForStatuses += statusSize
	return nil
}

// write adds w, in one piece when a message has room for it; a list that has
// none becomes a REPLACE and ADDs (InteractionMessenger.ts:1509-1544 at
// 2fc8945be).
func (c *writeChunker) write(w im.AttributeWrite) error {
	entries := c.oversizedListEntries(w)
	if entries == nil {
		return c.add(w)
	}
	if !w.Path.HasEndpoint {
		return fmt.Errorf("%w: a list for every endpoint has to fit one message, entries are added at a named endpoint only", ErrRequestTooLarge)
	}
	replaceAll := func(count int) im.AttributeWrite {
		r := w
		r.Value = im.AttributeValue{Value: spec.Node{El: tlv.Element{Type: tlv.TypeArray, IsContainer: true}, Children: entries[:count]}}
		return r
	}
	count := 0
	if !ListChunked(w.Path.Cluster, w.Path.Attribute) {
		for count < len(entries) && attributeDataSize(replaceAll(count+1)) <= c.available {
			count++
		}
	}
	if err := c.add(replaceAll(count)); err != nil {
		return err
	}
	for _, e := range entries[count:] {
		a := w
		a.Path.HasListIndex, a.Path.ListAppend = true, true
		a.Value = im.AttributeValue{Value: e}
		if err := c.add(a); err != nil {
			return err
		}
	}
	return nil
}

// oversizedListEntries are the entries of w when it writes a whole list and
// exceeds what a message holds; nil for anything else (listEntriesOf,
// InteractionMessenger.ts:137-161).
func (c *writeChunker) oversizedListEntries(w im.AttributeWrite) []spec.Node {
	if w.Path.HasListIndex || w.Path.ListAppend || attributeDataSize(w) <= c.available {
		return nil
	}
	v, ok := w.Value.Value.(spec.Encodable)
	if !ok {
		return nil
	}
	elements, isList, err := spec.ListElements(v)
	if err != nil || !isList {
		return nil
	}
	if elements == nil {
		elements = []spec.Node{}
	}
	return elements
}

// done flushes and marks the last chunk.
func (c *writeChunker) done() []im.WriteRequest {
	c.flush()
	c.chunks[len(c.chunks)-1].MoreChunkedMessages = false
	return c.chunks
}

// versionedReplace is the status a versioned REPLACE of a list was
// answered with.
type versionedReplace struct {
	path   im.ConcreteAttributePath
	status im.StatusIB
}

// splitReplacedAdds splits a chunk's writes by the versioned REPLACEs
// answered in earlier chunks: a versioned ADD of a list whose REPLACE
// succeeded is sent without its DataVersion — the REPLACE moved the
// version on —, one whose REPLACE failed is not sent and is answered with
// the REPLACE's status, without Received: its DataVersion may still be the
// peer's, and the entry would join the list the REPLACE was to remove.
// Mirrors matter.js sendWriteCommand
// (packages/protocol/src/interaction/InteractionMessenger.ts:1344-1407 at
// 2fc8945be).
func splitReplacedAdds(writes []im.AttributeWrite, replaces []versionedReplace) (send []im.AttributeWrite, notSent WriteStatuses) {
	send = make([]im.AttributeWrite, 0, len(writes))
	for _, w := range writes {
		var replace *versionedReplace
		if isVersionedListAdd(w) {
			for i := range replaces {
				if sameAttribute(replaces[i].path, w.Path) {
					replace = &replaces[i]
					break
				}
			}
		}
		switch {
		case replace == nil:
			send = append(send, w)
		case replace.status.Status == contract.StatusSuccess:
			w.DataVersion, w.HasDataVersion = 0, false
			send = append(send, w)
		default:
			s := WriteStatus{Path: w.Path, Status: replace.status.Status}
			if replace.status.HasClusterStatus {
				cs := replace.status.ClusterStatus
				s.ClusterStatus = &cs
			}
			notSent = append(notSent, s)
		}
	}
	return send, notSent
}

// noteReplaces records the status of each versioned REPLACE a chunk sent
// (sendWriteCommand, InteractionMessenger.ts:1344-1407 at 2fc8945be). No
// other write of the same attribute stands behind such a REPLACE in a chunk,
// so the last status with its path is the REPLACE's; without one it counts
// as FAILURE.
func noteReplaces(replaces []versionedReplace, sent []im.AttributeWrite, statuses []im.AttributeStatus) []versionedReplace {
	for _, w := range sent {
		if w.Path.HasListIndex || w.Path.ListAppend || !w.HasDataVersion {
			continue
		}
		for i, r := range replaces {
			if sameAttribute(r.path, w.Path) {
				replaces = append(replaces[:i], replaces[i+1:]...)
				break
			}
		}
		status := im.StatusIB{Status: contract.StatusFailure}
		for i := len(statuses) - 1; i >= 0; i-- {
			if sameAttribute(statuses[i].Path, w.Path) {
				status = statuses[i].Status
				break
			}
		}
		replaces = append(replaces, versionedReplace{path: w.Path, status: status})
	}
	return replaces
}

// endWrite closes a chunked write whose last chunk has nothing left to
// write: an empty WriteRequest with MoreChunkedMessages false, on which the
// peer gives up its hold on the attributes. What comes back changes no
// status, so an error is logged and dropped. Mirrors matter.js #endWrite
// (InteractionMessenger.ts:1415-1428 at 2fc8945be).
func endWrite(ctx context.Context, m *messenger, chunk im.WriteRequest, how im.RequestEncoding, log *slog.Logger) {
	chunk.Writes = nil
	payload, err := encodeWrite(chunk, m.x.InteractionModelRevision(), how)
	if err == nil {
		if err = m.send(ctx, im.OpcodeWriteRequest, payload, 0); err == nil {
			_, err = m.next(ctx, im.OpcodeWriteResponse, 0)
		}
	}
	if err != nil {
		log.DebugContext(ctx, "matter.controller.interaction.write_end_ignored", slog.Any("err", err))
	}
}
