// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package subscription

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/internal/inflight"
	"thingfabric.dev/go-fabric/internal/restticker"
	"thingfabric.dev/go-fabric/internal/valueenc"
)

// run is the engine's tick loop. Iterates the live subscription set at
// ticks of Config.TickInterval, those at which nothing can be due left out,
// emitting:
//
//   - a report of the changed attributes, and of the events owed with
//     them, when MinIntervalFloor has elapsed — asked for by an attribute
//     change or by an event an urgent path of the subscriber covers,
//   - a report of what is owed, or an empty keep-alive, when the send
//     interval has elapsed.
//
// Closed subscriptions are skipped. The [ReportSender] is invoked
// outside the manager's lock so it can safely block on the wire.
//
// Shared engine ticker vs. matter.js per-subscription timer (by-design):
// matter.js (`packages/node/src/node/server/ServerSubscription.ts:200-202`
// at effbe2151) gives each ServerSubscription its own
// `Time.getTimer(…, sendInterval, …)`.
// chip (`src/app/ReadHandler.cpp`) uses per-ReadHandler state inside the IM
// engine — one state machine per subscription. go-fabric uses a single shared
// ticker (a 250 ms grid by default) that iterates all subscriptions. The ticker granularity
// means a subscription's report can fire up to 250 ms early compared to a strict
// per-timer model. This is unobservable by any Matter commissioner (Apple Home,
// chip-tool) because the early-fire falls well within the spec-allowed window and
// the MinIntervalFloor gate already protects against over-reporting. The shared
// ticker is the idiomatic Go approach: per-subscription goroutines would create
// O(N_subscriptions) timers and goroutines for a problem that is trivially
// solved by a single shared poller. Documented in
// `notes/parity/by_design.md` §"Systematic Parity Run #02".
//
// The context a sender receives ends when the engine does — with ctx or
// with [Manager.Stop] — so a report that waits on its peer can end its
// wait instead of holding Stop for the length of it (review II,
// W2-conc-06).
//
// The ticker rests (internal/restticker) until the first subscription has
// something due, and without a subscription until one is admitted
// ([Manager.admitLocked]): a node whose subscriptions owe nothing does not wake
// four times a second. A change, an event and a deferral wake it.
func (m *Manager) run(ctx context.Context) {
	defer m.wg.Done()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	ticker := restticker.New(m.cfg.Clock, m.cfg.TickInterval)
	defer ticker.Stop()
	m.ticker.Store(ticker)

	for {
		seen := ticker.Wakes()
		due, ok := m.nextDue(m.cfg.Clock.Now())
		ticker.Rest(seen, due, ok)
		select {
		case <-ctx.Done():
			return
		case <-m.stopCh:
			return
		case now := <-ticker.C():
			m.inflight.Enter(inflight.SubscriptionPending)
			m.tick(ctx, now)
			m.inflight.Leave(inflight.SubscriptionPending)
		}
	}
}

// nextDue is how long from now the engine has nothing to send; false without
// a subscription.
func (m *Manager) nextDue(now time.Time) (due time.Duration, ok bool) {
	for _, sub := range m.snapshot() {
		if d := sub.dueIn(now); !ok || d < due {
			due, ok = d, true
		}
	}
	return due, ok
}

// wake brings the engine's next tick within the tick interval: what a
// subscription owes changed. The change is recorded before.
func (m *Manager) wake() {
	if t := m.ticker.Load(); t != nil {
		t.Wake()
	}
}

// tick walks every subscription once and starts, for each that has
// something due, its report on a goroutine of its own, returning the
// group of the reports it started. A subscription whose previous report
// is still on the wire is skipped — its changes stay queued for the next
// tick — so one peer that is slow to answer a chunk holds up only its own
// subscription, never the others: matter.js gives every
// ServerSubscription its own update promise
// (packages/node/src/node/server/ServerSubscription.ts #triggerSendUpdate
// / #currentUpdatePromise), and chip's ReportingEngine serves each
// ReadHandler on its own exchange. Before this, the reporter ran inline
// and a single chunk handshake waiting out its timeout stalled every
// other subscription's reports for that long (the CHIP harness lost its
// FabricSceneInfo reports to TC-S-2.6 that way).
func (m *Manager) tick(ctx context.Context, now time.Time) *sync.WaitGroup {
	started := &sync.WaitGroup{}
	send := m.reportSender()
	if send == nil {
		// Nothing is drained without a way to send it: what the
		// subscriptions owe stays with them for the sender set next
		// (review II, R2-P6-api-0508).
		if m.Active() > 0 {
			m.logNoSenderOnce("ongoing")
		}
		return started
	}
	for _, sub := range m.snapshot() {
		if sub.IsClosed() || sub.isPriming() {
			continue
		}
		if !sub.reporting.CompareAndSwap(false, true) {
			continue
		}
		work := m.dueReport(ctx, sub, now, send)
		if work == nil {
			sub.endReport()
			continue
		}
		m.wg.Add(1)
		started.Add(1)
		m.inflight.Enter(inflight.SubscriptionPending)
		go func() {
			defer m.wg.Done()
			defer started.Done()
			defer m.inflight.Leave(inflight.SubscriptionPending)
			defer sub.endReport()
			defer m.recoverReport(sub)
			work()
		}()
	}
	return started
}

// recoverReport is the backstop of a report's goroutine, the tick's and
// the flush's ([Manager.flush]): a panic while the report is built or
// sent — host code runs there, a host value's EncodeTLV and the
// attribute reads behind it — is logged at ERROR with
// the subscription id and the panic value's type (a runtime error's
// bounded message; any other value is withheld), the stack at DEBUG, and
// the report is dropped. The subscription stays open and reports again on its next
// change or send interval; the deferred bookkeeping of the goroutine
// (endReport, the inflight count, the wait groups)
// runs after it as on a normal return. Without it, the panic ended the
// process (review II, phase 8 decision 694).
//
// Mirrors matter.js packages/node/src/node/server/ServerSubscription.ts
// :530-532 at effbe2151: #triggerSendUpdate ends #sendUpdate's promise in
// `.catch(error => logger.warn("Sending subscription update failed:",
// error))` — whatever an update throws ends there and the subscription is
// not closed. Its #flush sends through the same call (:777) and awaits
// that caught promise (:778-780), so the flush is under the same rule.
// The module's own: the report is dropped at once, and the level is ERROR
// with the stack at DEBUG. matter.js requeues an ongoing update whose send threw for
// its first two failures (:584-585) and drops it from the third (:606);
// only on a closed subscription, which its flush is, does it give the
// update up at once (:564-567). A panic is a host coding fault that a
// requeue would run into again on the next tick.
func (m *Manager) recoverReport(sub *Subscription) {
	r := recover()
	if r == nil {
		return
	}
	pe := valueenc.NewPanicError(r)
	m.logger.Error("im.subscription.report_panic",
		slog.Uint64("subscription_id", uint64(sub.ID)),
		slog.Int("fabric_index", int(sub.FabricIndex)),
		slog.String("panic", pe.Type+": "+pe.Message))
	m.logger.Debug("im.subscription.report_panic",
		slog.Uint64("subscription_id", uint64(sub.ID)),
		slog.Int("fabric_index", int(sub.FabricIndex)),
		slog.String("stack", string(pe.Stack)))
}

// dueReport drains what sub has due at now and returns the report to send
// for it through send, or nil when nothing is due.
//
// One pass, one report: the attribute changes and the events that are due
// together leave in one ReportData, as matter.js ServerSubscription.ts
// :543-560 at effbe2151 (#sendUpdate takes both and calls
// #sendUpdateMessage once). When to send is [Subscription.drainDue]'s.
// The keep-alive, when the send interval has elapsed, rides in the same
// [Report]. The send interval is the matter.js-style cadence of
// [Subscription.sendIntervalLocked], not MaxIntervalCeiling: Apple Home's
// MTRDevice and chip-tool's ReadClient both drop a subscription on a
// timer that fires well before the ceiling.
//
// A sender that found nothing left to send for this subscriber says so
// ([NothingForSubscriber]). The keep-alive that was due in the same pass
// then goes out alone — the send interval's report is owed whether or not
// the data it would have carried was for this subscriber's eyes — and a
// pass without one is no report: it does not move the time of the last
// report (review II, R2-P0-rv-A03). The bridge's sender sends such a pass
// empty and counts it (owner decision 169).
func (m *Manager) dueReport(ctx context.Context, sub *Subscription, now time.Time, send ReportSender) func() {
	work, due := sub.drainDue(now, m.eventSourceOf(), false)
	if !due {
		return nil
	}
	return func() {
		for {
			sendDue(ctx, sub, work, send)
			// A report that failed on a session the subscription left
			// meanwhile is resent at once on the new one (matter.js
			// ServerSubscription.ts:569-577, :612-624 at effbe2151).
			if work, due = sub.takeLeftSessionResend(work, m.cfg.Clock.Now(), m.eventSourceOf()); !due {
				return
			}
		}
	}
}

// sendDue sends the report of one pass, work, through send.
func sendDue(ctx context.Context, sub *Subscription, work dueWork, send ReportSender) {
	report := Report{Paths: work.paths, Events: work.events, KeepAlive: work.keepAlive, Links: work.links}
	if send(ctx, sub, report) != NothingForSubscriber {
		return
	}
	if work.keepAlive && (len(work.paths) > 0 || len(work.events) > 0) {
		if send(ctx, sub, Report{KeepAlive: true}) != NothingForSubscriber {
			return
		}
	}
	sub.revokeReport(work)
}
