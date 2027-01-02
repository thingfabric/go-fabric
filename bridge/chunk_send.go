// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridge

import (
	"errors"
	"fmt"
	"log/slog"
	"time"

	"thingfabric.dev/go-fabric/datatype"

	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// chunkLeg is how one interaction's chunks go out and how the wait for
// the peer's StatusResponse to each is bounded: what the read reply, the
// priming report of a SubscribeRequest, an ongoing report, a
// re-established subscription's priming report and a chunked
// InvokeResponse differ in, each stated once. [Bridge.sendChunk] is the
// one arm → send → wait they share; matter.js sends every chunk through
// sendDataReportMessage, which waits for the peer's Success before the
// next is sent
// (packages/protocol/src/interaction/InteractionMessenger.ts:813-858 at
// 2fc8945be).
type chunkLeg struct {
	// op names the leg in the log ("read", "subscribe", "invoke", …).
	op  string
	src peerRoute
	// exchange is the one the chunks go out on and the answers come on.
	exchange mrp.ExchangeKey
	// opcode is the chunks' message type on a session of another stack
	// ([Bridge.sendForeignChunk]); send knows it on one of the bridge.
	opcode uint8
	// send puts chunk i's encoded body on the wire with the
	// acknowledgement the bridge owes on the exchange piggybacked, and
	// returns the MRP counter it was tracked under (0: untracked).
	send func(i int, body []byte) (counter datatype.MessageCounter, err error)
	// timeout bounds the wait; zero is the exchange's chunk bound
	// ([Bridge.chunkStatusResponseTimeout]).
	timeout time.Duration
	// done and abort end the wait with [errChunkWaitAborted] when either
	// closes (nil: never): done is the handler's context, abort the
	// subscription's or the engine's stop.
	done, abort <-chan struct{}
	// beforeWait runs after a chunk that is waited for went out and
	// before the wait: a request's handler hands its session's turn on,
	// as the answer arrives on that session.
	beforeWait func()
	// sent, when set, runs after each chunk that went out on a session of another
	// stack; send notes it itself on one of the bridge.
	sent func()
}

// chunkWait is what [Bridge.sendChunk] does about the answer to a chunk.
type chunkWait uint8

const (
	// chunkNoWait sends the chunk and arms nothing: a read's last chunk,
	// which suppresses the answer, and an ongoing report's last chunk,
	// whose answer the report's own bookkeeping consumes.
	chunkNoWait chunkWait = iota
	// chunkWaitHere waits for the answer before sendChunk returns.
	chunkWaitHere
	// chunkWaitCaller arms the wait before the send and hands it to the
	// caller, who awaits it.
	chunkWaitCaller
)

// chunkSent is what [Bridge.sendChunk] reports of a chunk.
type chunkSent struct {
	// sent is true once the chunk went out: an error with it is the
	// wait's, without it the send's.
	sent bool
	// counter is the MRP counter the chunk was tracked under (0:
	// untracked).
	counter datatype.MessageCounter
	// armed is the wait handed to the caller (chunkWaitCaller).
	armed <-chan statusAnswer
}

// sendChunk sends chunk i, encoded as body, on leg's exchange. A wait is
// armed before the send — the answer can arrive before the send returns —
// and disarmed when the send fails. With chunkWaitHere it waits for the
// answer: a status other than Success, a missing answer, done, abort or
// the session's close end it with an error ([Bridge.awaitChunkAnswer]).
// With chunkWaitCaller it returns the armed wait. On a session of another
// stack the exchange does the arming ([Bridge.sendForeignChunk]).
func (b *Bridge) sendChunk(leg chunkLeg, i int, body []byte, chunk im.ReportData, wait chunkWait) (chunkSent, error) {
	if r := foreignOf(leg.src); r != nil {
		out, err := b.sendForeignChunk(r, leg, i, body, wait)
		if out.sent && leg.sent != nil {
			leg.sent()
		}
		return out, err
	}
	var waitCh <-chan statusAnswer
	if wait != chunkNoWait {
		waitCh = b.armStatusResponseWait(leg.exchange)
	}
	counter, err := leg.send(i, body)
	if err != nil {
		if waitCh != nil {
			b.disarmStatusResponseWait(leg.exchange)
		}
		return chunkSent{}, err
	}
	out := chunkSent{sent: true, counter: counter}
	if wait != chunkWaitHere {
		out.armed = waitCh
		return out, nil
	}
	if leg.beforeWait != nil {
		leg.beforeWait()
	}
	timeout := leg.timeout
	if timeout <= 0 {
		timeout = b.chunkStatusResponseTimeout(leg.src, leg.exchange.SessionID)
	}
	return out, b.awaitChunkAnswer(leg, timeout, waitCh, i, !chunk.MoreChunkedMessages)
}

// errChunkUnsent marks an error of [Bridge.streamChunks] whose chunk did not go
// out: the send failed, not the wait for its answer.
var errChunkUnsent = errors.New("bridge: chunk not sent")

// streamChunks sends what is left of a report on leg, first and then what
// chunker generates, and returns how many chunks went out and were answered. A
// chunk is generated only once the peer's StatusResponse answered the one
// before (Matter §10.2.3), as matter.js's sendDataReport does
// (packages/protocol/src/interaction/InteractionMessenger.ts:484-811 at
// 2fc8945be, each chunk through sendDataReportMessage, :813-859).
//
// Every chunk is waited for but the one that suppresses the answer, a plain
// read's last ([im.HandleReadRequest]): the peer acknowledges that one by MRP
// alone (InteractionMessenger.ts:838-859, expectAckOnly), and its delivery is
// the retransmission's.
//
// The last chunk of a priming report is waited for like the others:
// connectedhomeip sends its SubscribeResponse only after the StatusResponse to
// the final chunk (src/app/ReadHandler.cpp:241-271), and in this project's
// pairing runs Apple's MTRDevice reached the established state only once this
// module did the same (no log of them is in the repository); the public
// Matter.framework enters it when the subscription is established
// (src/darwin/Framework/CHIP/MTRDevice_Concrete.mm:3402-3414 at 043d5633).
//
// An error status or no answer ends the stream: the peer is not consuming the
// report ([Bridge.awaitChunkAnswer]).
func (b *Bridge) streamChunks(leg chunkLeg, first im.ReportData, chunker *reportChunker) (sent int, err error) {
	for chunk, more := first, true; more; sent++ {
		body, err := EncodeReportData(b.imRevision(), chunk)
		if err != nil {
			debugReplyError(b.logger, "encode_"+leg.op+"_chunk", leg.src, err)
			return sent, err
		}
		wait := chunkWaitHere
		if chunk.SuppressResponse {
			wait = chunkNoWait
		}
		b.logger.Debug("matter.tx."+leg.op+".chunk",
			slog.String("src", srcString(leg.src)),
			slog.Int("exchange_id", int(leg.exchange.ExchangeID)),
			slog.Int("chunk", sent),
			slog.Int("bytes", len(body)),
			slog.Bool("more", chunk.MoreChunkedMessages))
		if res, err := b.sendChunk(leg, sent, body, chunk, wait); err != nil {
			if !res.sent {
				err = fmt.Errorf("%w: %w", errChunkUnsent, err)
			}
			return sent, err
		}
		if chunk, more, err = chunker.Next(); err != nil {
			debugReplyError(b.logger, "chunk_"+leg.op, leg.src, err)
			return sent + 1, err
		}
	}
	return sent, nil
}
