// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"
	"log/slog"
	"sync"

	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/im/subscription"
)

// reportHooks are the observers a test puts in place of the bridge's
// [subscription.ReportSender]: attrs takes the attribute paths of a report
// without events and the keep-alive, events a report that carries events
// with the attribute paths due beside them, flush a flush. A report no
// hook takes is not sent ([subscription.NothingForSubscriber]).
type reportHooks struct {
	mu     sync.Mutex
	attrs  func(ctx context.Context, sub *subscription.Subscription, paths []im.ConcreteAttributePath)
	events func(ctx context.Context, sub *subscription.Subscription, events []im.EventReport, paths []im.ConcreteAttributePath)
	flush  func(ctx context.Context, sub *subscription.Subscription, events []im.EventReport, paths []im.ConcreteAttributePath)
}

// spiedManagers maps a manager to its [reportHooks].
var spiedManagers sync.Map // *subscription.Manager → *reportHooks

// hooksOf returns m's hooks, made on first use.
func hooksOf(m *subscription.Manager) *reportHooks {
	h, _ := spiedManagers.LoadOrStore(m, &reportHooks{})
	return h.(*reportHooks)
}

// send is the hooks' [subscription.ReportSender].
func (h *reportHooks) send(ctx context.Context, sub *subscription.Subscription, r subscription.Report) subscription.ReportOutcome {
	h.mu.Lock()
	attrs, events, flush := h.attrs, h.events, h.flush
	h.mu.Unlock()
	switch {
	case r.Flush:
		if flush != nil {
			flush(ctx, sub, r.Events, r.Paths)
		}
		return subscription.Sent
	case len(r.Events) > 0 && events != nil:
		events(ctx, sub, r.Events, r.Paths)
		return subscription.Sent
	case attrs == nil || (len(r.Paths) == 0 && !r.KeepAlive):
		return subscription.NothingForSubscriber
	}
	attrs(ctx, sub, r.Paths)
	return subscription.Sent
}

// newSpiedManager builds a manager whose attribute reports and keep-alives
// go to attrs ([reportHooks]) once [attachSpied] attached it.
func newSpiedManager(cfg subscription.Config, attrs func(context.Context, *subscription.Subscription, []im.ConcreteAttributePath), logger *slog.Logger) *subscription.Manager {
	m := subscription.NewManager(cfg, logger)
	h := hooksOf(m)
	h.mu.Lock()
	h.attrs = attrs
	h.mu.Unlock()
	m.SetReportSender(h.send)
	return m
}

// spyEvents routes the reports of m that carry events to fn.
func spyEvents(m *subscription.Manager, fn func(ctx context.Context, sub *subscription.Subscription, events []im.EventReport, paths []im.ConcreteAttributePath)) {
	h := hooksOf(m)
	h.mu.Lock()
	h.events = fn
	h.mu.Unlock()
	m.SetReportSender(h.send)
}

// spyFlush routes the flushes of m to fn.
func spyFlush(m *subscription.Manager, fn func(ctx context.Context, sub *subscription.Subscription, events []im.EventReport, paths []im.ConcreteAttributePath)) {
	h := hooksOf(m)
	h.mu.Lock()
	h.flush = fn
	h.mu.Unlock()
	m.SetReportSender(h.send)
}

// attachSpied attaches m to b and, when m has [reportHooks], puts them back
// in place of the sender the attach installed.
func attachSpied(b *Bridge, m *subscription.Manager) {
	b.AttachSubscriptionManager(m)
	if m == nil {
		return
	}
	if h, ok := spiedManagers.Load(m); ok {
		m.SetReportSender(h.(*reportHooks).send)
	}
}
