// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package cluster

import (
	"context"
	"slices"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/changetx"
	"thingfabric.dev/go-fabric/internal/hostcall"
	"thingfabric.dev/go-fabric/internal/observe"
)

// AttributeChanges is the listener set behind
// [contract.AttributeChangeNotifier] and [contract.AttributeReportNotifier]
// for a cluster server that keeps its own attribute state. Embed it (by
// value, never copied after first use) and call
// [AttributeChanges.NotifyValues] with the attributes that moved and their
// values; the zero value is ready to use.
//
// The values are the change's ([contract.Change].Values), so a server
// captures them where it stores them: in one hold of its lock it takes the
// value it is about to replace, stores the new one and builds the
// [contract.AttributeValue] from the two; it tells them after the lock is
// released. It never reads its state again to fill one in, because another
// change may have been stored by then. What it cannot capture so it names as
// unstated, and the listener knows that it does not know: a value computed on
// read, or one a host port holds. A new value written to a host port is
// stated without the old one (HasOld false).
//
// A change goes to two listener sets: the change listeners
// (OnAttributeChange, the host's view — matter.js's `$Changed` observers)
// and the report listeners (OnAttributeReport, the wire's — matter.js's
// OnlineEvent.online). [AttributeChanges.NotifyValues] tells both; a server
// with a quieter ("Q") attribute tells the change listeners of its every
// change with [AttributeChanges.ChangedValues] and the report listeners
// when its [Quieter] emits, with [AttributeChanges.ReportFrom]. The report
// listeners get the attribute ids alone, whichever way they are told: a
// report that waited is no longer the change's value, and the wire reads the
// state it sends.
//
// A server whose one host set notifies more than once — a plain attribute
// and a quieter one, or a stored and a derived one — collects the set's
// notifications in a call-scoped collector its SetAttributes makes and
// hands to its setters (internal/changetx), which tells them here once,
// as one [contract.Change], when the set closes it; the bridge then
// advances the cluster's DataVersion once for the set. Every other
// notification is told at once.
//
// Every notification carries the context of the change, which each
// listener takes first ([contract.AttributeChangeNotifier] says which
// context that is for a request's, a host's and a timer's change). It is
// the one seam every change of such a server passes to the host and the
// bridge, so the cancellation and the deadline of that context are
// stripped here, once, before any listener runs ([context.WithoutCancel]):
// a listener's work outlives nothing of a request's but its values, and a
// cancelled request never keeps a committed change from its listeners.
type AttributeChanges struct {
	// listeners are both sets in one registration order; a listener passes
	// over the notices that are not for its set.
	listeners observe.ContextListeners[changeNotice]
}

// changeNotice is one notification: the change and the sets it is for.
type changeNotice struct {
	change           contract.Change
	changes, reports bool
}

// OnAttributeChange implements [contract.AttributeChangeNotifier]: cb
// sees every change at once.
func (c *AttributeChanges) OnAttributeChange(cb func(ctx context.Context, change contract.Change)) (unsubscribe func()) {
	if cb == nil {
		return func() {}
	}
	return c.listeners.Add(func(ctx context.Context, n changeNotice) {
		if n.changes {
			cb(ctx, contract.Change{Attributes: slices.Clone(n.change.Attributes), Origin: n.change.Origin, Values: slices.Clone(n.change.Values)})
		}
	})
}

// OnAttributeReport implements [contract.AttributeReportNotifier]: cb
// sees the changes that go on the wire — a quieter attribute's by its
// throttle —, without values.
func (c *AttributeChanges) OnAttributeReport(cb func(ctx context.Context, change contract.Change)) (unsubscribe func()) {
	if cb == nil {
		return func() {}
	}
	return c.listeners.Add(func(ctx context.Context, n changeNotice) {
		if n.reports {
			cb(ctx, contract.Change{Attributes: slices.Clone(n.change.Attributes), Origin: n.change.Origin})
		}
	})
}

// NotifyValues tells every listener — change and report listeners alike —
// of one change from origin: of the attributes in values, with the values they
// were changed from and to, and of the attributes unstated names, whose values
// the server does not know ([AttributeChanges] says when). They are one
// [contract.Change], in the order of the ids; the order given does not matter,
// and an attribute given twice was changed twice, from the first old value to
// the last new one. A change of nothing notifies nobody. values is the
// callee's from here on.
//
// The listeners run outside the lock of this set, in registration order, each
// with its own copy of the lists. ctx is the change's: each listener takes it
// without its cancellation and deadline, a nil ctx as [context.Background].
func (c *AttributeChanges) NotifyValues(ctx context.Context, origin contract.Origin, values []contract.AttributeValue, unstated ...datatype.AttributeID) {
	c.notify(ctx, changetx.Change(origin, values, unstated), true, true)
}

// ChangedValues is [AttributeChanges.NotifyValues] for the change listeners
// alone: a quieter attribute's change, which the host sees at once while its
// report waits for the throttle ([AttributeChanges.ReportFrom]).
func (c *AttributeChanges) ChangedValues(ctx context.Context, origin contract.Origin, values []contract.AttributeValue, unstated ...datatype.AttributeID) {
	c.notify(ctx, changetx.Change(origin, values, unstated), true, false)
}

// Notify tells every listener that attrIDs changed, without saying where
// the change came from ([contract.OriginUnknown]); [AttributeChanges.NotifyFrom]
// says it. ctx is the change's.
func (c *AttributeChanges) Notify(ctx context.Context, attrIDs ...datatype.AttributeID) {
	c.NotifyFrom(ctx, contract.OriginUnknown, attrIDs...)
}

// NotifyFrom tells every listener — change and report listeners alike —
// that attrIDs changed and where the change came from
// ([contract.Change]), and no value; a server that has them calls
// [AttributeChanges.NotifyValues]. Each listener gets its own copy of the ids. It
// calls them outside its lock, in registration order; an empty list
// notifies nobody. ctx is the change's: each listener takes it without
// its cancellation and deadline, a nil ctx as [context.Background].
func (c *AttributeChanges) NotifyFrom(ctx context.Context, origin contract.Origin, attrIDs ...datatype.AttributeID) {
	c.notify(ctx, contract.Change{Attributes: attrIDs, Origin: origin}, true, true)
}

// ChangedFrom tells the change listeners alone that attrIDs changed, and no
// value; a server that has them calls [AttributeChanges.ChangedValues].
func (c *AttributeChanges) ChangedFrom(ctx context.Context, origin contract.Origin, attrIDs ...datatype.AttributeID) {
	c.notify(ctx, contract.Change{Attributes: attrIDs, Origin: origin}, true, false)
}

// ReportFrom tells the report listeners alone that attrIDs changed: the
// emit of a quieter attribute's throttle, whose changes the change
// listeners saw already ([AttributeChanges.ChangedValues]).
func (c *AttributeChanges) ReportFrom(ctx context.Context, origin contract.Origin, attrIDs ...datatype.AttributeID) {
	c.notify(ctx, contract.Change{Attributes: attrIDs, Origin: origin}, false, true)
}

// notify tells the change listeners when changes and the report listeners
// when reports. A listener that panics is logged and the others still run
// (internal/observe, which strips the context's cancellation too): the line
// goes to the logger of the bridge that serves the server, which listens
// like every other, and to slog.Default() for a server nothing serves.
// matter.js's $Changed observers are contained and logged as well
// (packages/node/src/behavior/internal/ClusterDerivation.ts:271-275, OnlineEvent
// at packages/node/src/behavior/Events.ts:161-163, 2fc8945be).
func (c *AttributeChanges) notify(ctx context.Context, change contract.Change, changes, reports bool) {
	if len(change.Attributes) == 0 {
		return
	}
	c.listeners.Emit(ctx, nil, "cluster.attribute_changes.listener_panic", "attribute_changed",
		changeNotice{change: change, changes: changes, reports: reports})
}

// QuietMinimumInterval is the minimum time between two reports of a
// quieter ("Q") attribute: matter.js QuietObservable.defaults
// minimumEmitInterval, Seconds.one
// (packages/general/src/util/Observable.ts).
const QuietMinimumInterval = time.Second

// Quieter throttles the change reports of one quieter ("Q") attribute the
// way matter.js reports it: a server-side QuietEvent
// (packages/node/src/behavior/Events.ts) whose QuietObservable
// (packages/general/src/util/Observable.ts) emits
//
//   - at once when the value changes from null, or to null from a
//     non-null value (QuietEvent's shouldEmit returns "now");
//   - otherwise at once when the last report is older than its interval
//     ([Quieter.Interval], [QuietMinimumInterval] by default), and else
//     once, with the latest value, when that interval has passed since the
//     last report.
//
// A change the throttle holds back is still the attribute's value — a
// read sees it — and is not reported until the deferred report goes out:
// matter.js broadcasts a quieter property only on its quiet emit
// (packages/node/src/behavior/internal/ServerBehaviorBacking.ts:167-172,
// :245, :256-264 at 2fc8945be). The throttle holds back the report, not the
// change: matter.js
// advances the cluster's DataVersion at the commit that changed the value,
// a quieter property's as any other's
// (packages/node/src/behavior/state/managed/Datasource.ts:1672-1673,
// #noteIfChanged :1692-1711), and the quiet emit adds an advance for a
// dynamic property alone (advanceVersionFor, Datasource.ts:845-854) — so
// the version is advanced at the change, by the throttle's user, and not
// by Report. The throttle stands in front of the wire only: the host's
// listeners see every change at once ([AttributeChanges.ChangedValues]), as
// every observer of a QuietEvent itself does (Events.ts:269-296 at
// 2fc8945be, the QuietObservable is only its `online` view); Report is the
// wire's ([AttributeChanges.ReportFrom]).
//
// A last report later than the clock's now — the clock changed beneath
// the throttle, as a device's does when it is added to a node and its
// servers move from the system clock to the node's — counts as long past:
// the change is reported at once rather than after the distance between
// the two clocks.
type Quieter struct {
	// Report is called, outside the throttle's lock, when a report goes
	// out, with the context of the latest change it reports: the one the
	// last [Quieter.Changed] before the report was given, its cancellation
	// stripped. A report that goes out at once has that change's context
	// whole, as the change's listeners do. A deferred one — by the timer or
	// [Quieter.EmitNow] — goes out after the request that changed the value
	// may have ended: it has the change's context entered
	// (internal/hostcall.Enter), the host's values kept and the module's
	// request values masked, so the throttle keeps nothing of a finished
	// request (its commit, its transaction, its subject) alive. The
	// change's origin is the reporter's to pass on
	// ([AttributeChanges.ReportFrom]), not the context's.
	Report func(ctx context.Context)
	// Clock is the throttle's time source; nil is [clock.System].
	Clock clock.Clock
	// Interval is the minimum time between two reports; zero is
	// [QuietMinimumInterval]. matter.js sets it per event through
	// QuietObservable's minimumEmitInterval — ten seconds for PowerSource's
	// BatPercentRemaining, BatTimeRemaining and BatTimeToFullCharge
	// (packages/node/src/behaviors/power-source/PowerSourceServer.ts:25-34
	// at 2fc8945be). Set before the first change.
	Interval time.Duration

	// mu guards ctx, gen, lastEmit, pending and timer.
	mu       sync.Mutex
	ctx      context.Context // the latest held-back change's, entered
	lastEmit time.Time
	pending  bool
	timer    func() bool // stops the armed deferred report
	gen      uint64      // identifies the armed timer; a stale one is ignored
}

// Changed reports one change of the attribute from wasNull to isNull (the
// nullness of the old and new value) under ctx, the change's context; the
// caller has already stored the new value and calls this only for an
// actual change. A report at once goes out under ctx without its
// cancellation; a deferred one under ctx entered ([Quieter.Report]), and a
// later change held back with it replaces it, as its value replaces the
// value. A nil ctx is [context.Background].
//
//nolint:contextcheck // a nil ctx is the background one; any other is inherited, its cancellation stripped
func (q *Quieter) Changed(ctx context.Context, wasNull, isNull bool) {
	if ctx == nil {
		ctx = context.Background()
	}
	ctx = context.WithoutCancel(ctx)
	q.mu.Lock()
	now := q.now()
	immediate := wasNull || isNull
	interval := q.interval()
	if immediate || q.lastEmit.IsZero() || q.lastEmit.Add(interval).Before(now) || now.Before(q.lastEmit) {
		q.emitLocked(now)
		q.mu.Unlock()
		q.Report(ctx)
		return
	}
	q.ctx = hostcall.Enter(ctx)
	q.pending = true
	if q.timer == nil {
		q.gen++
		gen := q.gen
		q.timer = q.afterFunc(q.lastEmit.Add(interval).Sub(now), func() { q.flush(gen) })
	}
	q.mu.Unlock()
}

// EmitNow sends a report held back by the throttle at once, and nothing
// when none is pending — matter.js QuietObservable.emitNow, which a
// transition calls when it ends so the final value is reported without
// waiting out the interval (Transitions.ts finish / cancel). The report
// goes out under the held-back change's context ([Quieter.Changed]).
func (q *Quieter) EmitNow() {
	q.mu.Lock()
	if !q.pending {
		q.mu.Unlock()
		return
	}
	ctx := q.ctx
	q.emitLocked(q.now())
	q.mu.Unlock()
	q.Report(ctx)
}

// flush sends the deferred report of timer gen, if that timer is still
// the armed one and a report is still pending.
func (q *Quieter) flush(gen uint64) {
	q.mu.Lock()
	if gen != q.gen || q.timer == nil {
		q.mu.Unlock()
		return
	}
	q.timer = nil
	if !q.pending {
		q.mu.Unlock()
		return
	}
	ctx := q.ctx
	q.emitLocked(q.now())
	q.mu.Unlock()
	q.Report(ctx)
}

// Stop disarms a deferred report and drops the change it held back,
// without reporting it: the throttle's part of a server's
// [contract.Lifecycle]. The throttle stays usable; the next change
// reports as the rules above say.
func (q *Quieter) Stop() {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.gen++
	q.pending = false
	q.ctx = nil
	if q.timer != nil {
		q.timer()
		q.timer = nil
	}
}

func (q *Quieter) emitLocked(now time.Time) {
	q.lastEmit = now
	q.pending = false
	q.ctx = nil
	if q.timer != nil {
		q.timer()
		q.timer = nil
	}
}

func (q *Quieter) now() time.Time { return clock.Or(q.Clock).Now() }

// interval is [Quieter.Interval], [QuietMinimumInterval] when unset.
func (q *Quieter) interval() time.Duration {
	if q.Interval > 0 {
		return q.Interval
	}
	return QuietMinimumInterval
}

// afterFunc arms f after d on the throttle's clock and returns its stop.
func (q *Quieter) afterFunc(d time.Duration, f func()) func() bool {
	return clock.Or(q.Clock).AfterFunc(d, f).Stop
}
