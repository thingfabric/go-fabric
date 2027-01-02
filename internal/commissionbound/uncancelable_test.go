// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package commissionbound

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/clock/clocktest"
)

// TestUncancelable: the caller's cancel does not reach the call, the bound
// does, and an error of the call's own passes.
func TestUncancelable(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	own := errors.New("the call's own")
	if v, err := Uncancelable(ctx, clocktest.New(time.Unix(0, 0)), func(ctx context.Context) (int, error) { return 7, errors.Join(ctx.Err(), own) }); v != 7 || !errors.Is(err, own) || errors.Is(err, context.Canceled) {
		t.Errorf("%d, %v; want 7 and the call's own error", v, err)
	}
	synctest.Test(t, func(t *testing.T) { // the lifetime ends the call, the caller's cancel does not
		life, end := context.WithCancel(t.Context())
		ctx, cancel := context.WithCancel(WithLifetime(t.Context(), life))
		done := make(chan error, 1)
		go func() {
			_, err := Uncancelable(ctx, clocktest.New(time.Unix(0, 0)), func(ctx context.Context) (struct{}, error) { <-ctx.Done(); return struct{}{}, ctx.Err() })
			done <- err
		}()
		cancel()
		synctest.Wait()
		select {
		case err := <-done:
			t.Fatalf("%v after the caller's cancel", err)
		default:
		}
		if without, taken := TakeLifetime(ctx); taken != life || WithLifetime(without, nil) != without {
			t.Error("the lifetime is not the one ctx was given")
		} else if _, again := TakeLifetime(without); again != nil {
			t.Error("the context without the lifetime carries it")
		}
		end()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Errorf("%v after the lifetime; want canceled", err)
		}
	})
	synctest.Test(t, func(t *testing.T) {
		clk := clocktest.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
		done := make(chan error, 1)
		go func() {
			_, err := Uncancelable(t.Context(), clk, func(ctx context.Context) (struct{}, error) { <-ctx.Done(); return struct{}{}, ctx.Err() })
			done <- err
		}()
		synctest.Wait()
		clk.Advance(UncancelableWait - time.Nanosecond)
		synctest.Wait()
		select {
		case err := <-done:
			t.Fatalf("%v before the bound", err)
		default:
		}
		clk.Advance(time.Nanosecond)
		var unresponsive *exchange.PeerUnresponsiveError
		if err := <-done; !errors.As(err, &unresponsive) {
			t.Errorf("%v; want a PeerUnresponsiveError", err)
		}
	})
}
