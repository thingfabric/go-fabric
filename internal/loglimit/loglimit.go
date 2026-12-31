// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package loglimit bounds the log lines a role writes once per datagram or
// per connection before it knows the sender, so a sender on the link cannot
// turn its rate into the host's log rate.
package loglimit

import (
	"context"
	"log/slog"
	"sync"
	"time"
)

// Interval is how often one event reaches its own level: once per interval,
// the lines in between at Debug and counted on the next one. The number is
// this module's judgement: a line a minute shows a host that the event goes
// on, and a day of it is 1440 lines.
const Interval = time.Minute

// Limiter holds each event to one line per [Interval] at its level. The zero
// value is ready to use; a nil Limiter holds nothing back. Its keys are the
// events' constant names, so the table holds a handful of entries.
type Limiter struct {
	mu    sync.Mutex
	slots map[string]*slot
}

type slot struct {
	at         time.Duration // monotonic reading of the last line at its level
	suppressed int           // lines since it, written at Debug
}

// allow reports whether event's line at the monotonic reading at keeps its
// level, and how many lines went to Debug since the last one that did.
func (l *Limiter) allow(event string, at time.Duration) (ok bool, suppressed int) {
	if l == nil {
		return true, 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.slots == nil {
		l.slots = make(map[string]*slot)
	}
	s, held := l.slots[event]
	if !held {
		l.slots[event] = &slot{at: at}
		return true, 0
	}
	if at-s.at < Interval {
		s.suppressed++
		return false, 0
	}
	suppressed = s.suppressed
	s.at, s.suppressed = at, 0
	return true, suppressed
}

// Log writes event to logger at level once per [Interval], with the count of
// the lines in between, and at Debug otherwise. at is the monotonic reading
// of the caller's clock.
func (l *Limiter) Log(ctx context.Context, logger *slog.Logger, level slog.Level, at time.Duration, event string, attrs ...slog.Attr) {
	ok, suppressed := l.allow(event, at)
	if !ok {
		level = slog.LevelDebug
	}
	if suppressed > 0 {
		attrs = append(attrs, slog.Int("suppressed_since_last", suppressed))
	}
	logger.LogAttrs(ctx, level, event, attrs...)
}
