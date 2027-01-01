// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package otbr

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/clock"
)

// An enable the border router did not answer is sent again after
// enableRetryFirst, then after twice the time before, enableRetryMost at the
// longest.
const (
	enableRetryFirst = time.Second
	enableRetryMost  = time.Minute
)

// owedEnable is the enable of the Thread interface a [BorderRouter] still owes:
// an activation disabled the interface, failed, and the border router did not
// answer the enable either. It is sent again until the border router answers,
// since nobody else knows that the interface is off by this node's doing.
type owedEnable struct {
	c     *Client
	clock clock.Clock
	log   *slog.Logger

	// sending is held while the enable is sent again and while an activation
	// starts or ends: an enable that arrives while an activation has the
	// interface down would have the border router refuse its dataset. Taken
	// before mu.
	sending sync.Mutex

	// mu guards the fields below.
	mu sync.Mutex
	// activations is how many run now.
	activations int
	owed        bool
	closed      bool
	retry       clock.Timer
	wait        time.Duration
}

// begin notes an activation that starts; the function it returns notes its
// end. What is owed is not sent in between: the activation enables the
// interface itself, or owes it anew.
func (o *owedEnable) begin() (end func()) {
	add := func(n int) {
		o.sending.Lock()
		defer o.sending.Unlock()
		o.mu.Lock()
		defer o.mu.Unlock()
		o.activations += n
	}
	add(1)
	return func() { add(-1) }
}

// settle notes that the interface is as it should be.
func (o *owedEnable) settle() {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.settleLocked()
}

func (o *owedEnable) settleLocked() {
	o.owed, o.wait = false, 0
	if o.retry != nil {
		o.retry.Stop()
		o.retry = nil
	}
}

// send enables the interface and owes it when the border router does not
// answer. A refusal is an answer: it is returned and not repeated.
func (o *owedEnable) send(ctx context.Context) error {
	err := o.c.setState(ctx, true)
	o.mu.Lock()
	defer o.mu.Unlock()
	if err == nil || refused(err) {
		o.settleLocked()
	} else {
		if !o.owed && !o.closed {
			o.log.WarnContext(ctx, "thread.otbr.enable_owed", slog.Any("err", err))
		}
		o.owed = true
		o.armLocked()
	}
	if err != nil {
		return fmt.Errorf("otbr: re-enable the Thread interface: %w", err)
	}
	return nil
}

// armLocked sets the next attempt; the caller holds mu.
func (o *owedEnable) armLocked() {
	if o.closed || o.retry != nil {
		return
	}
	o.wait = min(max(2*o.wait, enableRetryFirst), enableRetryMost)
	o.retry = o.clock.AfterFunc(o.wait, o.again)
}

// again is an attempt's turn.
func (o *owedEnable) again() {
	o.sending.Lock()
	defer o.sending.Unlock()
	o.mu.Lock()
	o.retry = nil
	if !o.owed || o.closed {
		o.mu.Unlock()
		return
	}
	if o.activations > 0 {
		o.armLocked()
		o.mu.Unlock()
		return
	}
	o.mu.Unlock()
	ctx := context.Background() // each request is bounded by the client
	err := o.send(ctx)
	switch {
	case err == nil:
		o.log.InfoContext(ctx, "thread.otbr.enabled")
	case refused(err):
		o.log.WarnContext(ctx, "thread.otbr.enable_refused", slog.Any("err", err))
	default:
		o.log.DebugContext(ctx, "thread.otbr.enable_failed", slog.Any("err", err))
	}
}

// now sends what is owed at once: nil when nothing is.
func (o *owedEnable) now(ctx context.Context) error {
	o.sending.Lock()
	defer o.sending.Unlock()
	o.mu.Lock()
	owed := o.owed && o.activations == 0
	o.mu.Unlock()
	if !owed {
		return nil
	}
	return o.send(ctx)
}

// close ends the attempts.
func (o *owedEnable) close() {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.closed = true
	o.settleLocked()
}

// reenable is the step back of an activation that disabled the Thread
// interface and then failed: the interface is enabled again, on the client's
// own bound, also when the activation's context has ended, so the border router
// is not left off the network it was on, which RevertActiveDataset would not
// restore while a dataset is configured. Unanswered, it is owed
// ([owedEnable]). The error is the activation's, joined with the re-enable's.
func (b *BorderRouter) reenable(ctx context.Context, disabled bool, err error) error {
	if !disabled {
		return err
	}
	return errors.Join(err, b.enable.send(context.WithoutCancel(ctx)))
}

// Close ends the attempts to enable the Thread interface again after an
// activation that failed half way. It sends nothing; the host calls it when it
// is done with the border router.
func (b *BorderRouter) Close() error {
	b.enable.close()
	return nil
}
