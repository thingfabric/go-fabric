// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"
	"slices"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/sessionturn"
)

// TestAChunkAnotherFollowsKeepsItsTurn: a chunk of a write that another follows
// cannot give its session's turn up, because the next one goes on from what it
// leaves; the last one, and a write of one message, can.
func TestAChunkAnotherFollowsKeepsItsTurn(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b, srv, nw := onTimeBridge(t)
		var left []bool
		srv.onWrite = func(ctx context.Context) { left = append(left, sessionturn.Leave(ctx)) }
		p := newIMPeer(t, b, nw)
		for i, more := range []bool{true, true, false} {
			p.send(0x4301, im.OpcodeWriteRequest, writeRequestBytes(t, im.WriteRequest{MoreChunkedMessages: more, Writes: []im.AttributeWrite{
				{Path: onTimePath(), Value: im.AttributeValue{Value: uint16(i)}},
			}}))
			if proto, _, ok := p.next(2 * time.Second); !ok || proto.Opcode != im.OpcodeWriteResponse {
				t.Fatalf("chunk %d answered opcode 0x%02X (ok=%v)", i, proto.Opcode, ok)
			}
		}
		p.send(0x4302, im.OpcodeWriteRequest, writeRequestBytes(t, im.WriteRequest{Writes: []im.AttributeWrite{
			{Path: onTimePath(), Value: im.AttributeValue{Value: uint16(9)}},
		}}))
		if _, _, ok := p.next(2 * time.Second); !ok {
			t.Fatal("the write of one message was not answered")
		}
		if want := []bool{false, false, true, true}; !slices.Equal(left, want) {
			t.Errorf("gave the turn up: %v, want %v", left, want)
		}
	})
}
