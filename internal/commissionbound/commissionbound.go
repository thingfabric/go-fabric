// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package commissionbound is the bound on a commissioning that
// controller.PairOptions.CommissionTimeout and
// client.CommissionOptions.CommissionTimeout set (go-fabric#554, #675):
// one implementation for both. The bound ends the commissioning as a
// caller's cancellation does, so the commissioner gives it up, waits at
// most 2 s for the fail-safe's expiry and stops canceling once
// CommissioningComplete was sent (the commit cut-off,
// controller/commissioner flow.go); this package only names the bound's
// end in the error.
//
// [Uncancelable] bounds the requests past that cut-off, which no cancel of the
// caller's reaches, only the end of the lifetime [WithLifetime] names.
package commissionbound

import (
	"context"
	"errors"
	"fmt"
	"time"

	"thingfabric.dev/go-fabric/clock"
)

// Context is ctx bounded by d on clk, or ctx itself when d is not
// positive; ended says of an error of the commissioning run under it
// whether the bound ended it — an error that is then
// context.DeadlineExceeded, naming option: the code below reads the end
// from contexts derived from the bounded one, whose Err is
// context.Canceled with the deadline only as their cause. The bound alone
// ended it when ctx had not ended, so a caller's own deadline or
// cancellation keeps its error as it is.
func Context(ctx context.Context, clk clock.Clock, d time.Duration, option string) (bounded context.Context, cancel context.CancelFunc, ended func(error) error) {
	bounded, cancel, ended, _ = WithRemaining(ctx, clk, d, option)
	return bounded, cancel, ended
}

// WithRemaining is [Context] that also says how much of the bound is
// left: zero when d sets none, else at least a nanosecond, so a caller
// handing the rest to a further bound never turns it into none.
func WithRemaining(ctx context.Context, clk clock.Clock, d time.Duration, option string) (bounded context.Context, cancel context.CancelFunc, ended func(error) error, remaining func() time.Duration) {
	if d <= 0 {
		return ctx, func() {}, func(err error) error { return err }, func() time.Duration { return 0 }
	}
	deadline := clk.Now().Add(d)
	remaining = func() time.Duration { return max(deadline.Sub(clk.Now()), time.Nanosecond) }
	bounded, cancel = clock.WithTimeout(ctx, clk, d)
	return bounded, cancel, func(err error) error {
		if err == nil || ctx.Err() != nil || errors.Is(err, context.DeadlineExceeded) || !errors.Is(context.Cause(bounded), context.DeadlineExceeded) {
			return err
		}
		return fmt.Errorf("%w (%s): %w", context.DeadlineExceeded, option, err)
	}, remaining
}
