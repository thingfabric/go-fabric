// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package loglimit

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
)

// Inside an interval one line per event keeps its level, each event on its
// own, and the others are written at Debug; the next interval's line carries
// the count of those. A nil Limiter holds nothing back.
func TestLimiterCountsWhatItHolds(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	var l Limiter
	ctx := context.Background()
	l.Log(ctx, logger, slog.LevelWarn, 0, "a")
	l.Log(ctx, logger, slog.LevelInfo, 0, "b")
	for range 5 {
		l.Log(ctx, logger, slog.LevelWarn, Interval-1, "a")
	}
	l.Log(ctx, logger, slog.LevelWarn, Interval, "a", slog.Int("count", 7))
	for want, n := range map[string]int{
		"level=WARN msg=a\n":  1,
		"level=INFO msg=b\n":  1,
		"level=DEBUG msg=a\n": 5,
		"level=WARN msg=a count=7 suppressed_since_last=5\n": 1,
	} {
		if got := strings.Count(buf.String(), want); got != n {
			t.Errorf("%d lines %q, want %d:\n%s", got, want, n, buf.String())
		}
	}

	buf.Reset()
	var none *Limiter
	none.Log(ctx, logger, slog.LevelWarn, 0, "a")
	none.Log(ctx, logger, slog.LevelWarn, 0, "a")
	if got := strings.Count(buf.String(), "level=WARN msg=a\n"); got != 2 {
		t.Errorf("a nil Limiter let %d of 2 lines through", got)
	}
}
