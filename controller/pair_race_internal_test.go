// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package controller

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
)

// TestAttemptContext: an attempt's context, and one derived from it, has ended
// when the caller's cancel returns, ends with the race as well, and carries the
// values of both.
func TestAttemptContext(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		type key string
		for range 100 {
			pair, cancelPair := context.WithCancelCause(context.WithValue(t.Context(), key("pair"), 1))
			race, cancelRace := context.WithCancel(context.WithValue(context.WithoutCancel(pair), key("race"), 2))
			ctx, stop := attemptContext(race, pair)
			derived, cancel := context.WithCancel(context.WithValue(ctx, key("own"), 3))
			if derived.Value(key("pair")) != 1 || derived.Value(key("race")) != 2 {
				t.Fatal("a value of the pairing or of the race is missing")
			}
			cause := errors.New("the caller's")
			cancelPair(cause)
			if derived.Err() == nil || !errors.Is(context.Cause(derived), cause) {
				t.Fatalf("right after the caller's cancel: %v, cause %v", derived.Err(), context.Cause(derived))
			}
			cancel()
			stop()
			cancelRace()
		}
		race, cancelRace := context.WithCancel(t.Context())
		ctx, stop := attemptContext(race, t.Context())
		defer stop()
		cancelRace()
		synctest.Wait()
		if ctx.Err() == nil {
			t.Error("the end of the race does not end the attempt")
		}
	})
}
