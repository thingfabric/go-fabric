// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/protocol/src/bdx/flow/OutboundFlow.ts (matter.js) — pin lifts are followed function by function.

package bdx

import (
	"context"
	"errors"
	"io"
	"sync"
)

// capBlockSizeToTransport caps a negotiated block size to what one message
// of the exchange carries, the payload less the 4-byte block counter.
// Mirrors matter.js bdx-session-initiator.ts:20-27 (capBlockSizeToTransport).
func capBlockSizeToTransport(m *Messenger, maxBlockSize int) int {
	if transport := m.MaxPayloadSize() - blockCounterOverhead; maxBlockSize > transport {
		return transport
	}
	return maxBlockSize
}

// outboundFlow is one outbound transfer: data read from this node and sent
// to the peer — matter.js flow/OutboundFlow.ts, with its two concrete flows
// as the two step functions: DrivenSendingFlow (this node drives:
// [outboundFlow.drivenNext]) and FollowingReceivingFlow (the receiver
// drives: [outboundFlow.followingNext]).
type outboundFlow struct {
	flow
	// data is the stream the blocks are read from, already positioned at
	// the start offset and cut to the data length when one is known
	// (OutboundFlow.initTransfer, OutboundFlow.ts:30-65).
	data io.Reader
	// blobCloser closes the blob a served transfer reads, nil when the
	// blob has no Close or the flow sends a caller's reader ([Serve]).
	blobCloser io.Closer

	// endMu serialises the flow's end, which two goroutines may reach: the
	// flow's own (the final progress, the read of the final ack, a
	// failure) and the receive goroutine, where a [ReceiveNotifier]
	// reports the final BlockAckEof at its arrival. It guards the two
	// fields below and is held while the end's hooks run, so finished and
	// cancelled are exclusive and each runs at most once.
	endMu sync.Mutex
	// finalEmitted is set once the final progress went out (Flow.ts:136).
	finalEmitted bool
	// end is how the flow ended: endRunning until finished or cancelled.
	end flowEnd
}

// flowEnd is how a flow ended.
type flowEnd uint8

const (
	endRunning flowEnd = iota
	endFinished
	endCancelled
)

// readDataChunk reads the next block of the stream and does the basic
// checks. Mirrors OutboundFlow.readDataChunk (OutboundFlow.ts:70-113): the
// stream yields full blocks (BytesStreamReader.read(blockSize)); a short
// one must be the last, the end of the stream is an empty last block, and
// a negotiated length is met exactly — LengthTooShort / LengthTooLarge
// otherwise — and ends the transfer when it is used up.
func (f *outboundFlow) readDataChunk() (data []byte, done bool, err error) {
	buf := make([]byte, f.blockSize)
	n, err := io.ReadFull(f.data, buf)
	switch {
	case err == nil:
		// A full block; matter.js does not look past it (OutboundFlow.ts:82 only
		// checks a short one).
	case errors.Is(err, io.EOF):
		// OutboundFlow.ts:73-81: no value and done — an empty last block.
		done = true
	case errors.Is(err, io.ErrUnexpectedEOF):
		// OutboundFlow.ts:82-91: less than a block, and the stream ended after it.
		done = true
	default:
		return nil, false, err
	}
	data = buf[:n]
	if f.definite {
		f.left -= int64(n)
		if f.left < 0 {
			return nil, false, newError(StatusLengthTooLarge, "Data length exceeded, expected %dbytes, but got %dbytes more", *f.total, -f.left)
		}
		if done && f.left > 0 {
			return nil, false, newError(StatusLengthTooShort, "Data length too short, expected %dbytes, but got %dbytes less", *f.total, f.left)
		}
		done = done || f.left == 0
	}
	return data, done, nil
}

// drivenNext is one step of DrivenSendingFlow.transferNextChunk
// (flow/DrivenSendingFlow.ts:15-42): the next Block — the last as BlockEof
// — and, the transfer being synchronous, the peer's BlockAck for it.
func (f *outboundFlow) drivenNext(ctx context.Context) (bool, error) {
	counter := f.nextCounter()
	if done, err := f.sendChunk(ctx, counter); done || err != nil {
		return done, err
	}
	ack, err := f.m.ReadBlockAck(ctx)
	if err != nil {
		return false, err
	}
	return false, validateCounter(ack.BlockCounter, counter)
}

// followingNext is one step of FollowingReceivingFlow.transferNextChunk
// (flow/FollowingReceivingFlow.ts:21-55): the receiver's BlockQuery or
// BlockQueryWithSkip (a BlockAck before it consumed), the skip honoured,
// then the Block it asked for — the last as BlockEof.
func (f *outboundFlow) followingNext(ctx context.Context) (bool, error) {
	t, v, err := f.m.ReadBlockQuery(ctx)
	if err != nil {
		return false, err
	}
	var skip uint64
	if t == MessageBlockQueryWithSkip {
		q, _ := v.(BlockQueryWithSkip)
		if q.BytesToSkip > maxSafeInteger {
			// BdxMessenger.asSafeNumber with TransferFailedUnknownError
			// (FollowingReceivingFlow.ts:27-31).
			return false, newError(StatusTransferFailedUnknownError, "BytesToSkip %d exceeds maximum safe integer value", q.BytesToSkip)
		}
		skip = q.BytesToSkip
	}
	counter := counterOf(v)
	if err := validateCounter(counter, f.nextCounter()); err != nil {
		return false, err
	}
	if skip > 0 {
		// FollowingReceivingFlow.ts:37-41: the stream skips what it can;
		// the requested amount counts as transferred.
		if _, err := io.CopyN(io.Discard, f.data, int64(skip)); err != nil && !errors.Is(err, io.EOF) { //nolint:gosec // bounded by maxSafeInteger
			return false, err
		}
		f.transferred += skip
	}
	return f.sendChunk(ctx, counter)
}

// sendChunk sends the next block of the stream under counter, the last as
// BlockEof.
func (f *outboundFlow) sendChunk(ctx context.Context, counter uint32) (done bool, err error) {
	data, done, err := f.readDataChunk()
	if err != nil {
		return false, err
	}
	send := f.m.SendBlock
	if done {
		send = f.sendBlockEOF
	}
	if err := send(ctx, Block{BlockCounter: counter, Data: data}); err != nil {
		return false, err
	}
	f.transferred += uint64(len(data))
	return done, nil
}

// sendBlockEOF sends the last block, watching for its BlockAckEof first:
// the receiver piggybacks the block's MRP acknowledgement on it, so it
// arrives while the send still waits. When it arrived with the final
// counter the transfer is finished, and a send that returns an error
// after that — its wait ended by the context in the same instant — is
// complete all the same.
func (f *outboundFlow) sendBlockEOF(ctx context.Context, b Block) error {
	f.watchBlockAckEOF(b.BlockCounter, f.transferred+uint64(len(b.Data)))
	err := f.m.SendBlockEOF(ctx, b)
	if err != nil && f.finished() {
		return nil
	}
	return err
}

// watchBlockAckEOF installs the exchange's [ReceiveNotifier], when it has
// one, for the final BlockAckEof: one for counter, the last block's,
// finishes the transfer with total bytes at its arrival, on the receive
// goroutine — the BDX state step on receive of chip's TransferFacilitator
// (src/protocols/bdx/TransferFacilitator.cpp:61 at 043d5633, where
// HandleMessageReceived runs in OnMessageReceived) and the end matter.js's
// processTransfer reaches once finalizeTransfer read that ack
// (flow/Flow.ts:140-142, flow/OutboundFlow.ts:115-118 at effbe2151). The
// transition needs no I/O, so it is complete before the receive path
// decodes the peer's next datagram: an OTA requestor's ApplyUpdateRequest,
// sent after its BlockAckEof, finds the update waiting for its apply. Any
// other message, and one with another counter, is left to the read, which
// refuses a wrong counter as it always has.
func (f *outboundFlow) watchBlockAckEOF(counter uint32, total uint64) {
	rn, ok := f.m.Exchange().(ReceiveNotifier)
	if !ok {
		return
	}
	rn.OnReceive(func(msg Message) {
		if msg.ProtocolID != ProtocolID || MessageType(msg.Opcode) != MessageBlockAckEOF {
			return
		}
		ack, err := DecodeCounterOnly(msg.Payload)
		if err != nil || ack.BlockCounter != counter {
			return
		}
		f.finish(total)
	})
}

// emitFinal is the final progress (Flow.ts:136), once: finish emits it
// when the BlockAckEof arrives first.
func (f *outboundFlow) emitFinal() {
	f.endMu.Lock()
	defer f.endMu.Unlock()
	if f.finalEmitted || f.end != endRunning {
		return
	}
	f.finalEmitted = true
	f.emit()
}

// finish ends the flow as finished with total bytes (Flow.ts:141-142):
// the final progress if it has not gone out, then progressFinished. It
// does nothing once the flow ended.
func (f *outboundFlow) finish(total uint64) {
	f.endMu.Lock()
	defer f.endMu.Unlock()
	if f.end != endRunning {
		return
	}
	f.end = endFinished
	if !f.finalEmitted {
		f.finalEmitted = true
		if f.hooks.progress != nil {
			f.hooks.progress(f.hooks.ctx, total, f.total)
		}
	}
	if f.hooks.finished != nil {
		f.hooks.finished(f.hooks.ctx, total)
	}
}

// finished reports whether the flow ended as finished.
func (f *outboundFlow) finished() bool {
	f.endMu.Lock()
	defer f.endMu.Unlock()
	return f.end == endFinished
}

// cancel ends the flow as cancelled (Flow.ts:138-139, :144-147). It does
// nothing once the flow ended: a transfer finished at its BlockAckEof's
// arrival is never reported cancelled after.
func (f *outboundFlow) cancel() {
	f.endMu.Lock()
	defer f.endMu.Unlock()
	if f.end != endRunning {
		return
	}
	f.end = endCancelled
	if f.hooks.cancelled != nil {
		f.hooks.cancelled(f.hooks.ctx)
	}
}

// process is Flow.processTransfer (flow/Flow.ts:122-148) for an outbound
// flow, finalized as OutboundFlow.finalizeTransfer (OutboundFlow.ts:115-119):
// the peer's BlockAckEof, for the last block's counter. On an exchange
// with a [ReceiveNotifier] the ack finishes the transfer at its arrival
// (watchBlockAckEOF), and process only takes the queued ack off the
// exchange. A context that ends while the flow still waits — a scope
// disabled under it included — fails the flow, which reports cancelled
// (Flow.ts:138-139), never finished.
func (f *outboundFlow) process(ctx context.Context, isDriver bool) error {
	step := f.followingNext
	if isDriver {
		step = f.drivenNext
	}
	if err := f.run(ctx, step); err != nil {
		return err
	}
	f.emitFinal()
	if f.finished() {
		// The BlockAckEof arrived and finished the transfer; its counter
		// was checked there. Take it off the exchange — it is queued, and
		// a context ended since leaves it to the exchange's close.
		_, _ = f.m.ReadBlockAckEOF(ctx)
		return nil
	}
	ack, err := f.m.ReadBlockAckEOF(ctx)
	if err != nil {
		if f.finished() {
			// It arrived while the read waited and the context ended in
			// the same instant.
			return nil
		}
		return err
	}
	if err := validateCounter(ack.BlockCounter, f.lastCounter()); err != nil {
		return err
	}
	f.finish(f.transferred)
	return nil
}

// fail reports err ([flow.report]) and ends the flow as cancelled.
func (f *outboundFlow) fail(ctx context.Context, err error) error {
	err = f.report(ctx, err)
	f.cancel()
	return err
}

// closeBlob closes the served blob once, when the transfer has ended.
func (f *outboundFlow) closeBlob() {
	if c := f.blobCloser; c != nil {
		f.blobCloser = nil
		_ = c.Close()
	}
}
