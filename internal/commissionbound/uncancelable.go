// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package commissionbound

import (
	"context"
	"errors"
	"time"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/clock"
)

// UncancelableWait is how long one request that the caller's cancel does not
// reach waits for the device: CommissioningComplete and what follows it, the
// end of the fail-safe, and the requests of a certificate update. The exchange
// paces its retransmissions by the intervals the device states, any uint32 of
// milliseconds, so without a bound of the request's own the first
// retransmission of one that is not acknowledged could be weeks away.
//
// The number is this module's judgement: it holds the whole retransmission
// schedule of a device that states an active interval of some 20 seconds, and
// no more than the fail-safe a device commonly allows in all (900 seconds) is
// worth waiting for.
const UncancelableWait = 5 * time.Minute

// errOverdue is the cause of a context UncancelableWait ended.
var errOverdue = errors.New("commissionbound: the device did not answer in time")

// lifetimeKey carries the lifetime of [WithLifetime].
type lifetimeKey struct{}

// ModuleRequestKey marks lifetimeKey for hostcall.Enter.
func (lifetimeKey) ModuleRequestKey() {}

// WithLifetime is ctx for a commissioning that life, the lifetime of what runs
// it, ends at any time: a registry that closes does not wait for a silent device.
// life is not a cancel of the caller's, which [Uncancelable] keeps away. A nil life changes nothing.
func WithLifetime(ctx, life context.Context) context.Context {
	if life == nil {
		return ctx
	}
	return context.WithValue(ctx, lifetimeKey{}, life)
}

// TakeLifetime is ctx without the lifetime it carries, and that lifetime, nil for none. A
// flow that hands its context to the host takes it off first: what the host does with the
// context, on another controller for one, does not end with this one.
func TakeLifetime(ctx context.Context) (without, life context.Context) {
	life, ok := ctx.Value(lifetimeKey{}).(context.Context)
	if !ok {
		return ctx, nil
	}
	return context.WithValue(ctx, lifetimeKey{}, nil), life
}

// Uncancelable runs call under ctx without its cancel, for at most
// UncancelableWait on clk and no longer than the lifetime ctx carries
// ([WithLifetime]), whose end is the call's context canceled. A device that is silent for that long is one that
// stopped responding: the error is the exchange's for a message never
// acknowledged, and is judged as that one is (deviceStoppedResponding in controller/commissioner).
func Uncancelable[T any](ctx context.Context, clk clock.Clock, call func(context.Context) (T, error)) (T, error) {
	bounded, cancel := clock.WithTimeoutCause(context.WithoutCancel(ctx), clk, UncancelableWait, errOverdue)
	defer cancel()
	if life, ok := ctx.Value(lifetimeKey{}).(context.Context); ok {
		defer context.AfterFunc(life, cancel)() //nolint:contextcheck // the lifetime, beside the caller's context
	}
	v, err := call(bounded)
	// A context derived from one on a clock of a host's own ends as canceled.
	ended := errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled)
	if ended && errors.Is(context.Cause(bounded), errOverdue) {
		err = &exchange.PeerUnresponsiveError{Waited: UncancelableWait}
	}
	return v, err
}
