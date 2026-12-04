// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package cluster

import (
	"slices"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/contract"
)

// AttributeChanges is the listener set behind
// [contract.AttributeChangeNotifier] and [contract.AttributeReportNotifier]
// for a cluster server that keeps its own attribute state. Embed it (by
// value, never copied after first use) and call [AttributeChanges.Notify]
// with the attributes that moved; the zero value is ready to use.
//
// A change goes to two listener sets: the change listeners
// (OnAttributeChange, the host's view — matter.js's `$Changed` observers)
// and the report listeners (OnAttributeReport, the wire's — matter.js's
// OnlineEvent.online). [AttributeChanges.NotifyFrom] tells both; a server
// with a quieter ("Q") attribute tells the change listeners of its every
// change with [AttributeChanges.ChangedFrom] and the report listeners
// when its [Quieter] emits, with [AttributeChanges.ReportFrom].
//
// A server whose one host set notifies more than once — a plain attribute
// and a quieter one, or a stored and a derived one — runs the set's
// notifications inside [AttributeChanges.Commit], so the set reaches the
// listeners as one [contract.Change] and the bridge advances the
// cluster's DataVersion once for it.
type AttributeChanges struct {
	// mu guards next, listeners, reporters and window.
	mu        sync.Mutex
	next      int
	listeners map[int]func(contract.Change)
	reporters map[int]func(contract.Change)
	// window is the open commit window, nil when none is open.
	window *commitWindow
}

// commitWindow is an open [AttributeChanges.Commit]: its nesting depth and
// what the notifications inside it collected, one group per origin in the
// order the origins first came.
type commitWindow struct {
	depth  int
	groups []commitGroup
}

// commitGroup is what a commit window collected of one origin: the ids
// for the change listeners and those for the report listeners.
type commitGroup struct {
	origin            contract.Origin
	changed, reported []uint32
}

// Commit runs fn inside a commit window and returns its error: the
// notifications made while it is open — [AttributeChanges.NotifyFrom],
// [AttributeChanges.ChangedFrom], [AttributeChanges.ReportFrom] — are
// collected rather than told, and when fn returns (or panics) the window
// closes and tells them as one commit, whatever fn returned (a change fn
// stored before it failed stays stored):
// the change listeners one [contract.Change] of every id collected for
// them, ascending and each once, then the report listeners one of theirs.
// Notifications of another origin form a commit of their own, told after
// the first origin's changes in the same order. A Commit inside an open
// window joins it; the outermost one tells. An empty window tells nobody.
//
// The window is the server's, not the goroutine's: a notification another
// goroutine makes while it is open joins the commit
// (notes/parity/by_design.md), as a Set made meanwhile joins a
// controller write's commit in specserver.
func (c *AttributeChanges) Commit(fn func() error) error {
	c.mu.Lock()
	if c.window == nil {
		c.window = &commitWindow{}
	}
	c.window.depth++
	c.mu.Unlock()
	defer c.closeWindow()
	return fn()
}

// closeWindow leaves the open commit window and, when it was the
// outermost, tells what it collected: every group's change listeners,
// then every group's report listeners.
func (c *AttributeChanges) closeWindow() {
	c.mu.Lock()
	w := c.window
	w.depth--
	if w.depth > 0 {
		c.mu.Unlock()
		return
	}
	c.window = nil
	c.mu.Unlock()
	for _, g := range w.groups {
		c.dispatch(g.origin, slices.Compact(slices.Sorted(slices.Values(g.changed))), true, false)
	}
	for _, g := range w.groups {
		c.dispatch(g.origin, slices.Compact(slices.Sorted(slices.Values(g.reported))), false, true)
	}
}

// OnAttributeChange implements [contract.AttributeChangeNotifier]: cb
// sees every change at once.
func (c *AttributeChanges) OnAttributeChange(cb func(change contract.Change)) (unsubscribe func()) {
	return c.add(false, cb)
}

// OnAttributeReport implements [contract.AttributeReportNotifier]: cb
// sees the changes that go on the wire — a quieter attribute's by its
// throttle.
func (c *AttributeChanges) OnAttributeReport(cb func(change contract.Change)) (unsubscribe func()) {
	return c.add(true, cb)
}

// add registers cb as a report listener when report, as a change
// listener otherwise, and returns its idempotent unsubscribe.
func (c *AttributeChanges) add(report bool, cb func(contract.Change)) (unsubscribe func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.listeners == nil {
		c.listeners = map[int]func(contract.Change){}
		c.reporters = map[int]func(contract.Change){}
	}
	id := c.next
	c.next++
	if report {
		c.reporters[id] = cb
	} else {
		c.listeners[id] = cb
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			c.mu.Lock()
			delete(c.listeners, id)
			delete(c.reporters, id)
			c.mu.Unlock()
		})
	}
}

// Notify tells every listener that attrIDs changed, without saying where
// the change came from ([contract.OriginUnknown]); [AttributeChanges.NotifyFrom]
// says it.
func (c *AttributeChanges) Notify(attrIDs ...uint32) {
	c.NotifyFrom(contract.OriginUnknown, attrIDs...)
}

// NotifyFrom tells every listener — change and report listeners alike —
// that attrIDs changed and where the change came from
// ([contract.Change]); each listener gets its own copy of the ids. It
// calls them outside its lock, in registration order; an empty list
// notifies nobody.
func (c *AttributeChanges) NotifyFrom(origin contract.Origin, attrIDs ...uint32) {
	c.notify(origin, attrIDs, true, true)
}

// ChangedFrom tells the change listeners alone that attrIDs changed: a
// quieter attribute's change, which the host sees at once while its
// report waits for the throttle ([AttributeChanges.ReportFrom]).
func (c *AttributeChanges) ChangedFrom(origin contract.Origin, attrIDs ...uint32) {
	c.notify(origin, attrIDs, true, false)
}

// ReportFrom tells the report listeners alone that attrIDs changed: the
// emit of a quieter attribute's throttle, whose changes the change
// listeners saw already ([AttributeChanges.ChangedFrom]).
func (c *AttributeChanges) ReportFrom(origin contract.Origin, attrIDs ...uint32) {
	c.notify(origin, attrIDs, false, true)
}

// notify calls the change listeners when changes and the report listeners
// when reports, outside the lock, in registration order — or, while a
// commit window is open ([AttributeChanges.Commit]), adds attrIDs to what
// it tells when it closes.
func (c *AttributeChanges) notify(origin contract.Origin, attrIDs []uint32, changes, reports bool) {
	if len(attrIDs) == 0 {
		return
	}
	c.mu.Lock()
	if w := c.window; w != nil {
		i := slices.IndexFunc(w.groups, func(g commitGroup) bool { return g.origin == origin })
		if i < 0 {
			w.groups = append(w.groups, commitGroup{origin: origin})
			i = len(w.groups) - 1
		}
		if changes {
			w.groups[i].changed = append(w.groups[i].changed, attrIDs...)
		}
		if reports {
			w.groups[i].reported = append(w.groups[i].reported, attrIDs...)
		}
		c.mu.Unlock()
		return
	}
	c.mu.Unlock()
	c.dispatch(origin, attrIDs, changes, reports)
}

// dispatch calls the change listeners when changes and the report
// listeners when reports, outside the lock, in registration order.
func (c *AttributeChanges) dispatch(origin contract.Origin, attrIDs []uint32, changes, reports bool) {
	if len(attrIDs) == 0 {
		return
	}
	c.mu.Lock()
	ids := make([]int, 0, len(c.listeners)+len(c.reporters))
	if changes {
		for id := range c.listeners {
			ids = append(ids, id)
		}
	}
	if reports {
		for id := range c.reporters {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	cbs := make([]func(contract.Change), 0, len(ids))
	for _, id := range ids {
		if cb, ok := c.listeners[id]; ok && changes {
			cbs = append(cbs, cb)
		} else if cb, ok := c.reporters[id]; ok && reports {
			cbs = append(cbs, cb)
		}
	}
	c.mu.Unlock()
	for _, cb := range cbs {
		cb(contract.Change{Attributes: slices.Clone(attrIDs), Origin: origin})
	}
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
// (packages/node/src/behavior/internal/ServerBehaviorBacking.ts:163-168,
// :242, :253-261 at db021da0). The throttle holds back the report, not the
// change: matter.js
// advances the cluster's DataVersion at the commit that changed the value,
// a quieter property's as any other's
// (packages/node/src/behavior/state/managed/Datasource.ts:1446-1457,
// #noteIfChanged :1476-1493), and the quiet emit adds an advance for a
// dynamic property alone (advanceVersionFor, Datasource.ts:679-688) — so
// the version is advanced at the change, by the throttle's user, and not
// by Report. The throttle stands in front of the wire only: the host's
// listeners see every change at once ([AttributeChanges.ChangedFrom]), as
// every observer of a QuietEvent itself does (Events.ts:269-296 at
// db91886c, the QuietObservable is only its `online` view); Report is the
// wire's ([AttributeChanges.ReportFrom]).
//
// A last report later than the clock's now — the clock changed beneath
// the throttle, as a device's does when it is added to a node and its
// servers move from the system clock to the node's — counts as long past:
// the change is reported at once rather than after the distance between
// the two clocks.
type Quieter struct {
	// Report is called, outside the throttle's lock, when a report goes
	// out.
	Report func()
	// Clock is the throttle's time source; nil is [clock.System].
	Clock clock.Clock
	// Interval is the minimum time between two reports; zero is
	// [QuietMinimumInterval]. matter.js sets it per event through
	// QuietObservable's minimumEmitInterval — ten seconds for PowerSource's
	// BatPercentRemaining, BatTimeRemaining and BatTimeToFullCharge
	// (packages/node/src/behaviors/power-source/PowerSourceServer.ts:25-34
	// at db91886c). Set before the first change.
	Interval time.Duration

	// mu guards gen, lastEmit, pending and timer.
	mu       sync.Mutex
	lastEmit time.Time
	pending  bool
	timer    func() bool // stops the armed deferred report
	gen      uint64      // identifies the armed timer; a stale one is ignored
}

// Changed reports one change of the attribute from wasNull to isNull (the
// nullness of the old and new value); the caller has already stored the
// new value and calls this only for an actual change.
func (q *Quieter) Changed(wasNull, isNull bool) {
	q.mu.Lock()
	now := q.now()
	immediate := wasNull || isNull
	interval := q.interval()
	if immediate || q.lastEmit.IsZero() || q.lastEmit.Add(interval).Before(now) || now.Before(q.lastEmit) {
		q.emitLocked(now)
		q.mu.Unlock()
		q.Report()
		return
	}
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
// waiting out the interval (Transitions.ts finish / cancel).
func (q *Quieter) EmitNow() {
	q.mu.Lock()
	if !q.pending {
		q.mu.Unlock()
		return
	}
	q.emitLocked(q.now())
	q.mu.Unlock()
	q.Report()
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
	q.emitLocked(q.now())
	q.mu.Unlock()
	q.Report()
}

// Stop disarms a deferred report and drops the change it held back,
// without reporting it: the throttle's part of a server's
// [contract.ClusterQuiescer]. The throttle stays usable; the next change
// reports as the rules above say.
func (q *Quieter) Stop() {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.gen++
	q.pending = false
	if q.timer != nil {
		q.timer()
		q.timer = nil
	}
}

func (q *Quieter) emitLocked(now time.Time) {
	q.lastEmit = now
	q.pending = false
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
