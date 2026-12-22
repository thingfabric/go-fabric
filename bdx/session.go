// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bdx

import (
	"context"
	"errors"
	"fmt"
	"slices"
)

// DriverMode is who drives a transfer: the sender pushes blocks, or the
// receiver queries them.
//
// Mirrors matter.js flow/Flow.ts:177-180 (Flow.DriverMode).
type DriverMode uint8

// The driver modes.
const (
	SenderDrive DriverMode = iota
	ReceiverDrive
)

func (d DriverMode) String() string {
	if d == SenderDrive {
		return "senderDrive"
	}
	return "receiverDrive"
}

// blockCounterOverhead is the 4-byte block counter that precedes a block's
// data (bdx-session-initiator.ts:20-27, :160).
const blockCounterOverhead = 4

// maxSafeInteger is JavaScript's Number.MAX_SAFE_INTEGER, the ceiling
// matter.js holds a length or offset to (BdxMessenger.ts:357-369,
// asSafeNumber, at effbe2151).
const maxSafeInteger = 1<<53 - 1

// ReceiveOptions configures [Receive].
type ReceiveOptions struct {
	// TransferFileDesignator names the file in the ReceiveInit — the
	// designator the peer offered (matter.js `transferFileDesignator`).
	TransferFileDesignator FileDesignator
	// Sink receives the bytes.
	Sink Sink
	// PreferredDriverModes are the modes offered, in order of preference;
	// empty means matter.js's default [SenderDrive, ReceiverDrive]
	// (BdxSessionConfiguration.ts:113-120).
	PreferredDriverModes []DriverMode
	// MaxBlockSize, when set, lowers the offered block size below what the
	// exchange carries (BdxSessionConfiguration.Config.maxBlockSize).
	MaxBlockSize uint16
	// MaxTransferSize is the most bytes the transfer may carry; zero is
	// [DefaultMaxTransferSize]. A definite length above it is refused with
	// [StatusLengthTooLarge] when the ReceiveAccept arrives, and a transfer
	// without one ends with that status before a byte past it reaches the
	// sink. Mirrors matter.js
	// packages/protocol/src/bdx/BdxSessionConfiguration.ts:96-101 (at effbe2151)
	// (maxTransferSize, default :110-120).
	MaxTransferSize uint64
	// Progress, when set, is told the bytes transferred and the transfer's
	// size (nil while unknown): once when the transfer is negotiated, after
	// every block but the last, and once more when the last block arrived
	// (flow/Flow.ts:122-148, progressInfo). ctx is Receive's without its
	// cancellation.
	Progress func(ctx context.Context, transferred uint64, total *uint64)
}

// Result is what a transfer moved.
type Result struct {
	// Transferred is the number of bytes moved — also when the transfer
	// failed: how far it came (BdxSession.transferredBytes).
	Transferred uint64
	// Length is the definite length the peer announced, nil when it
	// announced none.
	Length *uint64
	// Mode and BlockSize are what the transfer settled on.
	Mode      DriverMode
	BlockSize uint16
	// StartOffset is where in the file the transfer starts: the offset a
	// served ReceiveInit asked for or this node's SendInit stated, else 0.
	// Mirrors matter.js packages/protocol/src/bdx/bdx-session-initiator.ts:257-298
	// (collectAcceptParameters' startOffset, default 0; :40-45, :109).
	StartOffset uint64
}

// Receive runs one inbound transfer this node initiates: ReceiveInit,
// the peer's ReceiveAccept, then the blocks — queried one by one when this
// node drives, acknowledged one by one when the peer does — until
// BlockEof, which is answered with BlockAckEof once the sink committed.
//
// A BDX [Error] sends the peer a failure StatusReport with its code and is
// returned with the bytes transferred filled in; any other error is
// returned as it is. Either way the sink is closed with the error, the
// returned Result counts the bytes the sink took, and the exchange is left
// open for the caller to close. A messenger cancelled before Receive
// starts ([Messenger.Cancel]) ends it with the StatusReport of the reason,
// without a ReceiveInit.
//
// Mirrors matter.js BdxClient.asReceiver → BdxSession.processTransfer
// (BdxSession.ts:154-216 at effbe2151) with bdxSessionInitiator's
// initiator/receiver branch (bdx-session-initiator.ts:48-52,
// buildInitMessage :119-184, assertAcceptMatchesProposal :232-251,
// collectAcceptParameters :257-298) and the two inbound flows,
// DrivingReceivingFlow (receiver drive) and FollowingSendingFlow (sender
// drive).
func Receive(ctx context.Context, m *Messenger, opts ReceiveOptions) (Result, error) {
	if opts.Sink == nil {
		return Result{}, errors.New("bdx: receive needs a sink")
	}
	modes := opts.PreferredDriverModes
	if len(modes) == 0 {
		modes = []DriverMode{SenderDrive, ReceiverDrive}
	}

	f := &inboundFlow{m: m, sink: opts.Sink, hooks: newFlowHooks(ctx, opts.Progress, nil, nil), counter: -1, maxTransferSize: maxTransferSize(opts.MaxTransferSize)}
	if err := m.cancelled(); err != nil {
		return Result{}, f.fail(ctx, err)
	}
	res, err := f.run(ctx, modes, opts)
	if err != nil {
		res.Transferred = f.transferred
		return res, f.fail(ctx, err)
	}
	return res, nil
}

// maxTransferSize is a configured transfer limit, zero being the default.
func maxTransferSize(v uint64) uint64 {
	if v == 0 {
		return DefaultMaxTransferSize
	}
	return v
}

// assertAcceptMatchesProposal refuses an *Accept that chooses a mode the
// Init did not propose (TransferMethodNotSupported) or raises its max block
// size (BadMessageContent); the decoder already holds the *Accept to exactly
// one mode. Mirrors matter.js
// packages/protocol/src/bdx/bdx-session-initiator.ts:232-251 (at effbe2151).
func assertAcceptMatchesProposal(accepted TransferControl, acceptedBlockSize uint16, proposal Init) error {
	proposed := proposal.TransferControl
	if (accepted.SenderDrive && !proposed.SenderDrive) || (accepted.ReceiverDrive && !proposed.ReceiverDrive) ||
		(accepted.AsynchronousTransfer && !proposed.AsynchronousTransfer) {
		return newError(StatusTransferMethodNotSupported, "Accepted transfer mode was not proposed in the Init message")
	}
	if acceptedBlockSize > proposal.MaxBlockSize {
		return newError(StatusBadMessageContent, "Accepted max block size %d exceeds the proposed %d", acceptedBlockSize, proposal.MaxBlockSize)
	}
	return nil
}

// checkTransferSize is collectAcceptParameters' bound on a receiver's
// definite length (maxTransferSize, bdx-session-initiator.ts:276-287, at
// effbe2151).
func checkTransferSize(length *uint64, limit uint64) error {
	if length != nil && *length > limit {
		return newError(StatusLengthTooLarge, "Transfer length %dbytes exceeds the maximum transfer size of %dbytes", *length, limit)
	}
	return nil
}

// inboundFlow is the state of one inbound transfer (flow/Flow.ts,
// flow/InboundFlow.ts).
type inboundFlow struct {
	m     *Messenger
	sink  Sink
	hooks flowHooks

	counter     int64 // last block counter used; -1 before the first (Flow.ts:18)
	transferred uint64
	dataLength  *uint64
	bytesLeft   *int64
	// blockSize is the negotiated max block size, which bounds every
	// received Block and BlockEof; maxTransferSize bounds a transfer
	// without a definite length (Flow.ts TransferOptions, at effbe2151).
	blockSize       int
	maxTransferSize uint64
}

// fail is BdxSession.processTransfer's catch for an inbound flow
// (BdxSession.ts:190-205 at effbe2151): a BDX [Error] is reported to the
// peer, best effort, unless the session is closed (ctx ended: "A closed
// session has no peer left to tell"), and records how far the transfer
// came; the sink is closed with the error either way.
func (f *inboundFlow) fail(ctx context.Context, err error) error {
	var be *Error
	if errors.As(err, &be) {
		if ctx.Err() == nil {
			_ = f.m.SendError(ctx, be.Code)
		}
	}
	err = annotate(err, be, f.transferred, f.dataLength)
	if f.hooks.cancelled != nil {
		f.hooks.cancelled(f.hooks.ctx) //nolint:contextcheck // the transfer operation's ctx without its cancellation, not the step's
	}
	_ = f.sink.Close(err)
	return err
}

func (f *inboundFlow) run(ctx context.Context, modes []DriverMode, opts ReceiveOptions) (Result, error) {
	// buildInitMessage, receiver branch (bdx-session-initiator.ts:160-183).
	// At most a 16-bit block size: a TCP exchange may carry more than the
	// field holds (bdx-session-initiator.ts:160 at effbe2151, matter.js
	// #4793).
	maxBlockSize := min(f.m.MaxPayloadSize()-blockCounterOverhead, 0xFFFF)
	if opts.MaxBlockSize != 0 && maxBlockSize > int(opts.MaxBlockSize) {
		maxBlockSize = int(opts.MaxBlockSize)
	}
	if maxBlockSize < 1 || maxBlockSize > 0xFFFF {
		return Result{}, fmt.Errorf("bdx: block size %d outside 1..65535", maxBlockSize)
	}
	init := Init{
		TransferControl: TransferControl{
			Version:       Version,
			SenderDrive:   slices.Contains(modes, SenderDrive),
			ReceiverDrive: slices.Contains(modes, ReceiverDrive),
		},
		MaxBlockSize:   uint16(maxBlockSize), //nolint:gosec // bounded above
		FileDesignator: opts.TransferFileDesignator,
	}
	accept, err := f.m.SendReceiveInit(ctx, init)
	if err != nil {
		return Result{}, err
	}

	// assertAcceptMatchesProposal, then collectAcceptParameters
	// (bdx-session-initiator.ts:51-52, :257-298 at effbe2151). The accepted
	// block size is not capped to the transport any more: it may not
	// exceed the proposed one, which the transport carries.
	if err := assertAcceptMatchesProposal(accept.TransferControl, accept.MaxBlockSize, init); err != nil {
		return Result{}, err
	}
	blockSize := int(accept.MaxBlockSize)
	if accept.Length != nil {
		if *accept.Length > maxSafeInteger {
			return Result{}, newError(StatusLengthTooLarge, "Accept message length field %d exceeds maximum safe integer value", *accept.Length)
		}
		if err := checkTransferSize(accept.Length, f.maxTransferSize); err != nil {
			return Result{}, err
		}
		f.setDataLength(*accept.Length)
	}
	f.blockSize = blockSize
	mode := ReceiverDrive
	if accept.TransferControl.SenderDrive {
		mode = SenderDrive
	}
	// As the receiver this node drives exactly when the sender does not.
	isDriver := !accept.TransferControl.SenderDrive
	res := Result{Length: f.dataLength, Mode: mode, BlockSize: uint16(blockSize)} //nolint:gosec // bounded by the accept's uint16
	if err := f.process(ctx, isDriver); err != nil {
		return res, err
	}
	res.Transferred = f.transferred
	return res, nil
}

// setDataLength records a definite length the transfer must meet.
func (f *inboundFlow) setDataLength(l uint64) {
	f.dataLength = &l
	left := int64(l) //nolint:gosec // bounded by maxSafeInteger by the callers
	f.bytesLeft = &left
}

// process is Flow.processTransfer (flow/Flow.ts:122-148) for an inbound
// flow: the blocks, queried when this node drives (DrivingReceivingFlow),
// acknowledged when the peer does (FollowingSendingFlow), then
// InboundFlow.finalizeTransfer (InboundFlow.ts:65-70): the write
// completes, then BlockAckEof.
func (f *inboundFlow) process(ctx context.Context, isDriver bool) error {
	f.emit()
	for {
		var done bool
		var err error
		if isDriver {
			done, err = f.drivingNext(ctx)
		} else {
			done, err = f.followingNext(ctx)
		}
		if err != nil {
			return err
		}
		if done {
			break
		}
		f.emit()
	}
	f.emit()
	if err := f.sink.Close(nil); err != nil {
		return err
	}
	if err := f.m.SendBlockAckEOF(ctx, uint32(f.counter)); err != nil { //nolint:gosec // a block counter is 32-bit
		return err
	}
	if f.hooks.finished != nil {
		f.hooks.finished(f.hooks.ctx, f.transferred) //nolint:contextcheck // the transfer operation's ctx without its cancellation, not the step's
	}
	return nil
}

func (f *inboundFlow) emit() {
	if f.hooks.progress != nil {
		f.hooks.progress(f.hooks.ctx, f.transferred, f.dataLength)
	}
}

// nextCounter advances the block counter, wrapping at 2^32 (Flow.ts:98-101).
func (f *inboundFlow) nextCounter() uint32 {
	f.counter = (f.counter + 1) % 0x1_0000_0000
	return uint32(f.counter) //nolint:gosec // reduced modulo 2^32
}

// drivingNext is one step of DrivingReceivingFlow.transferNextChunk
// (flow/DrivingReceivingFlow.ts:17-42): BlockQuery, then the Block it
// asked for.
func (f *inboundFlow) drivingNext(ctx context.Context) (bool, error) {
	counter := f.nextCounter()
	if err := f.m.SendBlockQuery(ctx, counter); err != nil {
		return false, err
	}
	t, block, err := f.m.ReadBlock(ctx)
	if err != nil {
		return false, err
	}
	if block.BlockCounter != counter {
		return false, newError(StatusBadBlockCounter, "Received Block with unexpected block counter: %d, expected: %d", block.BlockCounter, counter)
	}
	return f.write(block.Data, t)
}

// followingNext is one step of FollowingSendingFlow.transferNextChunk
// (flow/FollowingSendingFlow.ts:15-37 at effbe2151): the peer's next Block, then its
// BlockAck.
func (f *inboundFlow) followingNext(ctx context.Context) (bool, error) {
	t, block, err := f.m.ReadBlock(ctx)
	if err != nil {
		return false, err
	}
	if want := f.nextCounter(); block.BlockCounter != want {
		return false, newError(StatusBadBlockCounter, "Received Block with unexpected block counter: %d, expected: %d", block.BlockCounter, want)
	}
	done, err := f.write(block.Data, t)
	if err != nil || done {
		return done, err
	}
	return false, f.m.SendBlockAck(ctx, block.BlockCounter)
}

// write is InboundFlow.writeDataChunk: it validates a received Block or
// BlockEof, then writes its data to the sink, and reports true for the
// BlockEof. Every check runs before the data reaches the sink, so none of
// an invalid block is written: a Block without data or a block longer than
// the negotiated max block size is BadMessageContent; with a definite
// length, a block longer than the bytes left, or a BlockEof that does not
// end exactly at the length, is LengthMismatch; without one, data past the
// maximum transfer size is LengthTooLarge.
//
// Mirrors matter.js packages/protocol/src/bdx/flow/InboundFlow.ts:80-131 (at effbe2151).
func (f *inboundFlow) write(data []byte, t MessageType) (bool, error) {
	n := uint64(len(data))
	if n == 0 && t == MessageBlock {
		return false, newError(StatusBadMessageContent, "Received Block without data")
	}
	if len(data) > f.blockSize {
		return false, newError(StatusBadMessageContent, "Received %s with %dbytes, more than the negotiated max block size of %dbytes", t, n, f.blockSize)
	}
	if f.bytesLeft != nil {
		left := *f.bytesLeft
		if int64(n) > left { //nolint:gosec // n is at most a block size
			return false, newError(StatusLengthMismatch, "Received %s with %dbytes, but only %dbytes of the definite length are left", t, n, left)
		}
		if t == MessageBlockEOF && int64(n) != left { //nolint:gosec // n is at most a block size
			return false, newError(StatusLengthMismatch, "Received BlockEof with %dbytes, but %dbytes of the definite length are left", n, left)
		}
	} else if f.maxTransferSize != 0 && f.transferred+n > f.maxTransferSize {
		return false, newError(StatusLengthTooLarge, "Received data exceeds the maximum transfer size of %dbytes", f.maxTransferSize)
	}
	if _, err := f.sink.Write(data); err != nil {
		return false, err
	}
	if f.bytesLeft != nil {
		*f.bytesLeft -= int64(n) //nolint:gosec // n is at most a block size
	}
	f.transferred += n
	return t == MessageBlockEOF, nil
}
