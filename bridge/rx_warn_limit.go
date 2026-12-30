// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"
	"log/slog"

	"thingfabric.dev/go-fabric/clock"
)

// logPerDatagram writes event at level once per [loglimit.Interval] and at
// Debug in between: for the lines the receive path writes once per datagram
// of a sender that has not authenticated — a header that does not parse, a
// Sigma1 that fails, a PASE message with no window open or during the
// lockout — as [sessionMissBurst] does for the session-id misses.
func (b *Bridge) logPerDatagram(ctx context.Context, level slog.Level, event string, attrs ...slog.Attr) {
	b.rxLogs.Log(ctx, b.logger, level, clock.MonotonicOf(b.clk()), event, attrs...)
}
