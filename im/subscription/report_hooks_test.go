// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package subscription

import (
	"context"
	"log/slog"
	"sync"

	"thingfabric.dev/go-fabric/im"
)

// AttrsHook takes the attribute paths of a report without events and the
// keep-alive ([ReportHooks]).
type AttrsHook func(ctx context.Context, sub *Subscription, paths []im.ConcreteAttributePath)

// EventsHook takes the events of a report that carries them; the
// attribute paths due beside them are owed again and follow in a report
// of their own ([ReportHooks]).
type EventsHook func(ctx context.Context, sub *Subscription, events []im.EventReport)

// EventsWithPathsHook takes the events of a report that carries them with
// the attribute paths due beside them, and says what it did with them
// ([ReportHooks]).
type EventsWithPathsHook func(ctx context.Context, sub *Subscription, events []im.EventReport, paths []im.ConcreteAttributePath) ReportOutcome

// FlushHook takes a flush ([ReportHooks]).
type FlushHook func(ctx context.Context, sub *Subscription, events []im.EventReport, paths []im.ConcreteAttributePath)

// ReportHooks route a manager's reports to the hook of their kind, the
// shape a test observes them in: a [ReportSender] the test sets once per
// manager ([HooksOf]). A report no hook takes is not sent
// ([NothingForSubscriber]); a flush without a hook is taken and dropped.
type ReportHooks struct {
	mu              sync.Mutex
	attrs           AttrsHook
	events          EventsHook
	eventsWithPaths EventsWithPathsHook
	flush           FlushHook
}

// hooked maps a manager to its [ReportHooks].
var hooked sync.Map // *Manager → *ReportHooks

// HooksOf returns m's [ReportHooks], made on first use, and makes them m's
// [ReportSender].
func HooksOf(m *Manager) *ReportHooks {
	v, _ := hooked.LoadOrStore(m, &ReportHooks{})
	h := v.(*ReportHooks)
	m.SetReportSender(h.send)
	return h
}

// NewHookedManager builds a manager whose attribute reports and
// keep-alives go to attrs.
func NewHookedManager(cfg Config, attrs AttrsHook, logger *slog.Logger) *Manager {
	m := NewManager(cfg, logger)
	HooksOf(m).SetAttrs(attrs)
	return m
}

// SetAttrs sets the [AttrsHook].
func (h *ReportHooks) SetAttrs(fn AttrsHook) { h.mu.Lock(); h.attrs = fn; h.mu.Unlock() }

// SetEvents sets the [EventsHook].
func (h *ReportHooks) SetEvents(fn EventsHook) { h.mu.Lock(); h.events = fn; h.mu.Unlock() }

// SetEventsWithPaths sets the [EventsWithPathsHook], which wins over an
// [EventsHook].
func (h *ReportHooks) SetEventsWithPaths(fn EventsWithPathsHook) {
	h.mu.Lock()
	h.eventsWithPaths = fn
	h.mu.Unlock()
}

// SetFlush sets the [FlushHook].
func (h *ReportHooks) SetFlush(fn FlushHook) { h.mu.Lock(); h.flush = fn; h.mu.Unlock() }

// send is the hooks' [ReportSender].
func (h *ReportHooks) send(ctx context.Context, sub *Subscription, r Report) ReportOutcome {
	h.mu.Lock()
	attrs, events, withPaths, flush := h.attrs, h.events, h.eventsWithPaths, h.flush
	h.mu.Unlock()
	switch {
	case r.Flush:
		if flush != nil {
			flush(ctx, sub, r.Events, r.Paths)
		}
		return Sent
	case len(r.Events) > 0 && withPaths != nil:
		return withPaths(ctx, sub, r.Events, r.Paths)
	case len(r.Events) > 0 && events != nil:
		events(ctx, sub, r.Events)
		for _, p := range r.Paths {
			sub.markDirty(p)
		}
		return Sent
	case attrs == nil || (len(r.Paths) == 0 && !r.KeepAlive):
		return NothingForSubscriber
	}
	attrs(ctx, sub, r.Paths)
	return Sent
}

// OweAgain marks paths due again on sub, as a report that leaves the
// attribute paths due beside its events untaken: they follow in a report
// of their own.
func OweAgain(sub *Subscription, paths []im.ConcreteAttributePath) {
	for _, p := range paths {
		sub.markDirty(p)
	}
}
