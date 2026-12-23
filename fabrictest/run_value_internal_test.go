// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package fabrictest

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"
)

// TestRunValueOfAnAbandonedFn (review #155): when Run gives up on fn,
// runValue returns the zero value with Run's error and shares nothing
// with the fn that runs on — under -race, an fn that produces its result
// after Run returned is no data race; and a finished fn's result arrives.
func TestRunValueOfAnAbandonedFn(t *testing.T) {
	t.Parallel()
	site := NewSite(t, Options{Logger: slog.New(slog.DiscardHandler), Wait: 50 * time.Millisecond})
	left := make(chan struct{})
	v, err := runValue(context.Background(), site, func(ctx context.Context) ([]int, error) {
		defer close(left)
		<-ctx.Done()
		return []int{1, 2, 3}, ctx.Err() // produced after Run gave up
	})
	if !errors.Is(err, ErrWaited) || v != nil {
		t.Fatalf("runValue = %v, %v; want nil, ErrWaited", v, err)
	}
	<-left
	got, err := runValue(context.Background(), site, func(context.Context) (string, error) { return "done", nil })
	if err != nil || got != "done" {
		t.Fatalf("runValue = %q, %v; want done, nil", got, err)
	}
}
