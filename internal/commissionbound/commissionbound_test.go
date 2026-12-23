// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package commissionbound

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
)

// TestCommissionBoundNamesOnlyItsOwnEnd (go-fabric#554, Fable's read;
// moved here with #675): an
// error of a commissioning is DeadlineExceeded, naming the bound, only
// when the bound ended it; a caller's own end — a deadline whose cause
// reaches the bounded context too — keeps its error, and without the
// option nothing is named.
func TestCommissionBoundNamesOnlyItsOwnEnd(t *testing.T) {
	t.Parallel()
	clk := clocktest.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	ctx, cancel, ended := Context(context.Background(), clk, time.Minute, "Options.Bound")
	defer cancel()
	clk.Advance(time.Minute)
	<-ctx.Done()
	if err := ended(context.Canceled); !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "Options.Bound") {
		t.Fatalf("the bound's end: %v, want context.DeadlineExceeded naming Options.Bound", err)
	}

	parent, end := context.WithCancelCause(context.Background())
	_, cancel2, ended2 := Context(parent, clk, time.Minute, "Options.Bound")
	defer cancel2()
	end(context.DeadlineExceeded)                                 // the caller's deadline
	if err := ended2(context.Canceled); err != context.Canceled { //nolint:errorlint // unchanged, not wrapped
		t.Fatalf("the caller's end: %v, want its error unchanged", err)
	}

	parent3, end3 := context.WithCancelCause(context.Background())
	_, cancel3, ended3 := Context(parent3, clk, 0, "Options.Bound")
	defer cancel3()
	end3(context.DeadlineExceeded)
	if err := ended3(context.Canceled); err != context.Canceled { //nolint:errorlint // unchanged, not wrapped
		t.Fatalf("no bound: %v, want the error unchanged", err)
	}
}
