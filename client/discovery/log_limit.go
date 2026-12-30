// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package discovery

import (
	"log/slog"
	"sync"
	"time"
)

// How many lines of one event the cache writes at the event's level: a burst
// of logBurst per logInterval, the rest at Debug. Both are this module's
// judgement: ten names with a fault of their own are named each, and a link
// that brings more costs a host at most ten lines of an event a minute.
const (
	logBurst    = 10
	logInterval = time.Minute
)

// logLimiter bounds the lines the cache writes about what packets bring, since
// any host on the link decides how many of those there are. Its keys are the
// events' constant names, so it holds a handful of entries. It has a lock of its
// own: a query is sent, and its failure logged, outside the cache's.
type logLimiter struct {
	mu     sync.Mutex
	events map[string]*loggedEvent
}

// loggedEvent is what one event wrote in the interval that began at since, a
// monotonic reading, and how many lines went to Debug in it.
type loggedEvent struct {
	since      time.Duration
	lines      int
	suppressed int
}

// allow reports whether event's line at the monotonic reading at is written at
// its level, and how many lines before it were not.
func (l *logLimiter) allow(event string, at time.Duration) (ok bool, suppressed int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.events == nil {
		l.events = make(map[string]*loggedEvent)
	}
	e := l.events[event]
	if e == nil {
		e = &loggedEvent{since: at}
		l.events[event] = e
	}
	if at-e.since >= logInterval {
		suppressed = e.suppressed
		*e = loggedEvent{since: at}
	}
	if e.lines >= logBurst {
		e.suppressed++
		return false, 0
	}
	e.lines++
	return true, suppressed
}

// logPerPacket writes a line about what a packet brought with write, a method of
// the cache's logger, and past [logBurst] in [logInterval] at Debug; the next
// line at its level has how many those were as suppressed_since_last.
func (n *Names) logPerPacket(write func(msg string, args ...any), event string, attrs ...any) {
	ok, suppressed := n.logLimit.allow(event, n.clock.Monotonic())
	if !ok {
		write = n.logger.Debug
	}
	if suppressed > 0 {
		attrs = append(attrs, slog.Int("suppressed_since_last", suppressed))
	}
	write(event, attrs...)
}
