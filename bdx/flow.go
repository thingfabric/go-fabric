// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bdx

import (
	"context"
	"errors"
)

// flowHooks are a flow's observables (flow/Flow.ts:21-23): progressInfo,
// progressFinished and progressCancelled.
//
// ctx is the transfer's context without its cancellation, the one every
// hook gets: an observer is told what happened, while the transfer's own
// ctx keeps governing the transfer.
type flowHooks struct {
	ctx context.Context //nolint:containedctx // the transfer's values for its observers
	// progress is told the bytes transferred and the transfer's size (nil
	// while unknown) once the transfer is negotiated, after every chunk but
	// the last, and once more after the last (Flow.ts:126, :134, :136).
	progress func(ctx context.Context, transferred uint64, total *uint64)
	// finished is told the bytes transferred once the transfer is
	// finalized (Flow.ts:141-142).
	finished func(ctx context.Context, total uint64)
	// cancelled runs when the transfer fails (Flow.ts:144-147).
	cancelled func(ctx context.Context)
}

// newFlowHooks are the hooks of a transfer run under ctx.
func newFlowHooks(ctx context.Context, progress func(context.Context, uint64, *uint64), finished func(context.Context, uint64), cancelled func(context.Context)) flowHooks {
	return flowHooks{ctx: context.WithoutCancel(ctx), progress: progress, finished: finished, cancelled: cancelled}
}

// flow is what the two directions of a transfer share (flow/Flow.ts): the
// block counter, how far the transfer came, the length it has to meet and
// the loop over its blocks.
type flow struct {
	m     *Messenger
	hooks flowHooks
	// next numbers the blocks: 0 is the first, and 0 follows 2^32-1
	// (Flow.ts:98-101).
	next uint32
	// blockSize is the negotiated max block size.
	blockSize   int
	transferred uint64
	// total is the transfer's size as its observers are told it, nil while
	// unknown.
	total *uint64
	// definite says that total was negotiated and has to be met exactly;
	// left is what of it is still to come.
	definite bool
	left     int64
}

// setLength records a negotiated length, at most maxSafeInteger.
func (f *flow) setLength(l uint64) {
	f.total, f.definite, f.left = &l, true, int64(l) //nolint:gosec // bounded by the callers
}

func (f *flow) nextCounter() uint32 {
	c := f.next
	f.next++
	return c
}

// lastCounter is the counter of the last block, once there was one.
func (f *flow) lastCounter() uint32 { return f.next - 1 }

// validateCounter is Flow.validateCounter (Flow.ts:104-112).
func validateCounter(got, want uint32) error {
	if got != want {
		return newError(StatusBadBlockCounter, "Received Block with unexpected block counter: %d, expected: %d", got, want)
	}
	return nil
}

func (f *flow) emit() {
	if f.hooks.progress != nil {
		f.hooks.progress(f.hooks.ctx, f.transferred, f.total)
	}
}

// run moves the blocks, one a step, until a step reports the last
// (Flow.ts:125-135); the progress before the first and between two is
// emitted, the one after the last is the caller's.
func (f *flow) run(ctx context.Context, step func(context.Context) (done bool, err error)) error {
	f.emit()
	for {
		done, err := step(ctx)
		if done || err != nil {
			return err
		}
		f.emit()
	}
}

// report is BdxSession.processTransfer's catch (BdxSession.ts:190-205 at
// effbe2151): a BDX [Error] is reported to the peer, best effort, unless
// the session is closed — ctx ended, no peer is left to tell — and records
// how far the transfer came.
func (f *flow) report(ctx context.Context, err error) error {
	var be *Error
	if errors.As(err, &be) && ctx.Err() == nil {
		_ = f.m.SendError(ctx, be.Code)
	}
	return annotate(err, be, f.transferred, f.total)
}
