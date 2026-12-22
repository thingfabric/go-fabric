// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package reportchunk

import (
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/tlv"
	"thingfabric.dev/go-fabric/transport/udp"
)

// UDPHardCap is the largest Interaction Model payload one UDP message
// carries: [udp.MaxDatagramSize], which the listener refuses to pass, less
// 200 bytes for the message header (~16 B), the protocol header (~8 B), the
// AES-CCM tag (16 B) and headroom.
const UDPHardCap = udp.MaxDatagramSize - 200

// SplitInvoke splits resp into the messages it goes out in: one when it fits
// budget, else as many as needed, every one but the last with
// MoreChunkedMessages. It is the one rule of both servers of invokes, the
// bridge's and the client role's (client/interaction).
//
// The split is between responses, never inside one: a message ends before
// the response that would pass budget, and a response alone in its message
// goes out whatever its size. Mirrors matter.js
// packages/node/src/node/server/InteractionServer.ts:1121-1204 at effbe2151
// (the split at :1140, the lone response at :1163-1165).
//
// Only a response above hardCap, which no message carries, is replaced by a
// RESOURCE_EXHAUSTED status for its path, after its command ran. matter.js has
// no such answer: it sends the message with a warning over UDP and throws
// MessageTooLargeError over TCP
// (packages/protocol/src/protocol/MessageChannel.ts:106-114 at effbe2151);
// here the UDP listener refuses it, and the peer would get no answer at all
// (BD-Matter-Invoke-OversizedResponseResourceExhausted). resp's responses are
// resolved ([ResolveInvoke]) and write writes them ([CommandWriter]); an
// error is one of the encoding.
func SplitInvoke(resp im.InvokeResponse, budget, hardCap int, write im.CommandFieldsWriter) ([]im.InvokeResponse, error) {
	message := func(more bool, entries ...im.InvokeResponseEntry) im.InvokeResponse {
		return im.InvokeResponse{SuppressResponse: resp.SuppressResponse, Responses: entries, MoreChunkedMessages: more}
	}
	size := func(r im.InvokeResponse) (int, error) {
		enc := tlv.NewEncoder()
		r.MarshalTLV(enc, write)
		b, err := enc.Bytes()
		return len(b), err
	}
	whole := message(false, resp.Responses...)
	n, err := size(whole)
	if err != nil {
		return nil, err
	}
	if n <= budget || len(resp.Responses) <= 1 {
		if n > hardCap && len(resp.Responses) == 1 {
			whole = message(false, exhausted(resp.Responses[0]))
		}
		return []im.InvokeResponse{whole}, nil
	}
	var (
		chunks []im.InvokeResponse
		cur    []im.InvokeResponseEntry
	)
	for _, ent := range resp.Responses {
		n, err := size(message(true, append(cur[:len(cur):len(cur)], ent)...))
		if err != nil {
			return nil, err
		}
		if n > budget && len(cur) > 0 {
			chunks, cur = append(chunks, message(true, cur...)), nil
			if n, err = size(message(true, ent)); err != nil {
				return nil, err
			}
		}
		if n > hardCap {
			ent = exhausted(ent)
		}
		cur = append(cur, ent)
	}
	return append(chunks, message(false, cur...)), nil
}

// exhausted is RESOURCE_EXHAUSTED for the path of a response no message
// carries.
func exhausted(ent im.InvokeResponseEntry) im.InvokeResponseEntry {
	return im.InvokeResponseEntry{
		Path: ent.Path, CommandRef: ent.CommandRef, HasCommandRef: ent.HasCommandRef,
		IsStatus: true, Status: im.StatusIB{Status: contract.StatusResourceExhausted},
	}
}
