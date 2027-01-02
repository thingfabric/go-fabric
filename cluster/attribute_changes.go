// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package cluster

import (
	"context"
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
// for a cluster server that keeps its own attribute state, and the queue its
// changes are told from. Embed it (by value, never copied after first use) and
// store the attributes in its holds; the zero value is ready to use:
//
//	st := s.changes.Lock(&s.mu) // the lock that orders the stores
//	defer st.Unlock()           // releases s.mu, then tells
//	old := s.mode
//	s.mode = mode
//	st.NotifyValues(ctx, origin, []contract.AttributeValue{{ID: attrMode, New: mode, Old: old, HasOld: true}})
//
// The values are the change's ([contract.Change].Values), so a server
// captures them in the hold that stores them, in the form its MatterRead
// answers, and never reads its state again to fill one in: another
// change may have been stored by then. What it cannot capture so it names as
// unstated, and the listener knows that it does not know: a value computed on
// read, or one a host port holds. A new value written to a host port is
// stated without the old one (HasOld false), in a hold of the lock that
// serialises those writes. Ids alone need no hold
// ([AttributeChanges.NotifyUnstated]): whoever reads after the store reads the
// newer value, whatever the order.
//
// Every listener is told the changes of one lock in the order they were stored,
// one at a time. The goroutine that stored one has it told when its hold ends; one
// that finds another goroutine telling leaves it to that one and returns. So a
// change made from inside a listener is told after the listeners of the running
// change. A listener that takes longer than a second holds up itself alone: the
// others, the wire's among them, are told without it, and it hears what it missed
// when it returns, in order, with the newest changes made one once a thousand wait.
// Every listener runs on a goroutine of its own. Nothing in a server waits for a change to be told:
// a listener may set the server that tells it, or one that tells it in turn. The
// one that waits is the dispatcher, for the response of a peer's request
// ([AttributeChanges.SettleChanges]).
//
// A change goes to two listener sets: the change listeners
// (OnAttributeChange, the host's view — matter.js's `$Changed` observers)
// and the report listeners (OnAttributeReport, the wire's — matter.js's
// OnlineEvent.online). [Storing.NotifyValues] tells both; a server
// with a quieter ("Q") attribute tells the change listeners of its every
// change with [Storing.ChangedValues] and the report listeners
// when its [Quieter] emits, with [AttributeChanges.ReportFrom]. The report
// listeners get the attribute ids alone, whichever way they are told: a
// report that waited is no longer the change's value, and the wire reads the
// state it sends.
//
// A server whose one host set takes more than one hold — a plain attribute
// and one of a held state, or setters that call a host port between — collects
// the set in a call-scoped collector its SetAttributes makes and
// hands to its setters (internal/changetx), which tells it as one
// [contract.Change] when the set closes it; the bridge then
// advances the cluster's DataVersion once for the set. What another goroutine
// stores into the set is told in its place, between two changes of the set.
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
	seam
}

// seam is unexported, so that what embeds an AttributeChanges shows its methods
// alone.
type seam = changetx.Changes

// Storing is one hold of the lock that orders a server's stores
// ([AttributeChanges.Lock], [AttributeChanges.Locked]): the changes stored in it
// are queued through it, at the place of the store, and told after it. It belongs
// to the goroutine that took it, and every use after its Unlock panics.
//
//	NotifyValues(ctx, origin, values, unstated...)
//
// queues one change for every listener: of the attributes in values, with the
// value each was changed from and to in the form MatterRead answers, and of the
// attributes unstated names, whose values the server cannot state. values is the
// callee's from there on; a change of nothing is none.
//
//	ChangedValues(ctx, origin, values, unstated...)
//
// is NotifyValues for the listeners of OnAttributeChange alone, and
//
//	ReportFrom(ctx, origin, attrIDs...)
//
// queues a report for the listeners of OnAttributeReport alone: together they tell
// a quieter attribute, whose report waits for its throttle.
//
//	Then(call)
//
// queues call behind what the hold queued so far: an event of the change, or a
// follower. It runs after the hold, maybe on another goroutine, and a panic of it
// is logged.
//
//	Unlock()
//
// ends the hold and tells what is queued, unless another goroutine is telling or
// the changes are paused ([AttributeChanges.PauseChanges]). It releases the lock
// Lock took; one given to Locked stays its holder's. The caller holds no lock then
// that a listener's read of the server takes.
type Storing = changetx.Storing

// Lock takes l, the lock that orders the stores the caller is about to make, and
// returns the hold. Attributes stored under different locks have no order between
// them; a store names the lock of its attribute.
func (c *AttributeChanges) Lock(l sync.Locker) *Storing { return changetx.Lock(&c.seam, l) }

// Locked is the hold of a lock the caller holds already: the queue in front of a
// host port, whose writes it orders. Under the race detector it panics when l is
// free.
func (c *AttributeChanges) Locked(l sync.Locker) *Storing { return changetx.Locked(&c.seam, l) }

// PauseChanges keeps the server's changes from being told until resume is called, once:
// for a server that queues its commands, whose turn a listener's command would
// wait for. The turn's holder pauses, and resumes when it let go of it:
//
//	s.cmd.Lock()
//	resume := s.changes.PauseChanges()
//	defer func() { s.cmd.Unlock(); resume() }()
//
// What is stored in between is then told by resume, in the order of the stores, to
// listeners that may command the server. A telling that runs already goes on.
// Pauses may nest and overlap; the last one to end tells. A host port called in
// between goes through [AttributeChanges.CallPort].
func (c *AttributeChanges) PauseChanges() (resume func()) { return changetx.Pause(&c.seam) }

// CallPort calls a host's port while the server's changes are paused
// ([AttributeChanges.PauseChanges]). A port may take its time, and what the device
// reports or a peer writes meanwhile does not wait for it: a change stored while
// call runs, under any context but the one call was handed, is told at once, and
// what is queued ahead of it before it, on a goroutine that holds none of the
// server's locks. A change the port makes with the context it was handed is a part of the
// command and told by resume, and without a change of another act the whole command
// is: a command whose answer must not precede its changes needs no other goroutine
// then. A change another act stored in the pause before call began cannot be told
// from the command's own: it waits for the next change of another act, for a request
// that settles ([AttributeChanges.SettleChanges]), or for the port's end. So do the
// changes of a command that has ended when the next one calls its port before they
// were told; a peer's command settles and does not meet this.
//
// A port that sets the server from inside the call with a context of its own
// cannot be told from another act, so its change is told while the port runs, at
// the same time as the command goes on. A port that waits for the change it made
// with the context it was handed waits for good. A listener told meanwhile that
// commands the server waits for the port, and the changes behind it wait for that
// listener. Outside a pause CallPort only calls.
//
// The result is call's. What holds a pause of a second server around the same port
// calls through the CallPort of both.
func (c *AttributeChanges) CallPort(ctx context.Context, call func(ctx context.Context) error) error {
	return changetx.CallPort(ctx, &c.seam, call)
}

// OnAttributeChange implements [contract.AttributeChangeNotifier]: cb
// sees every change at once.
func (c *AttributeChanges) OnAttributeChange(cb func(ctx context.Context, change contract.Change)) (unsubscribe func()) {
	return changetx.Listen(&c.seam, changetx.ChangeView, cb)
}

// OnAttributeReport implements [contract.AttributeReportNotifier]: cb
// sees the changes that go on the wire — a quieter attribute's by its
// throttle —, without values.
func (c *AttributeChanges) OnAttributeReport(cb func(ctx context.Context, change contract.Change)) (unsubscribe func()) {
	return changetx.Listen(&c.seam, changetx.ReportView, cb)
}

// SettleChanges returns when every change made before the call was told, with
// what telling it added, or when ctx ended. It does not wait for a port that runs
// ([AttributeChanges.CallPort]): what is queued is then told beside it. It is for the
// dispatcher, which holds back the response of a peer's request until what the
// request changed was told: a caller inside a listener would wait for itself, and one
// that holds a lock a listener takes for good.
func (c *AttributeChanges) SettleChanges(ctx context.Context) { changetx.Settle(ctx, &c.seam) }

// NotifyUnstated tells every listener that attrIDs changed, whose values the
// server does not know, in the order of the calls and of the holds. It needs no
// hold, because the listener that wants a value reads it.
func (c *AttributeChanges) NotifyUnstated(ctx context.Context, origin contract.Origin, attrIDs ...datatype.AttributeID) {
	changetx.Tell(ctx, &c.seam, origin, changetx.BothViews, attrIDs)
}

// ChangedUnstated is [AttributeChanges.NotifyUnstated] for the change listeners
// alone.
func (c *AttributeChanges) ChangedUnstated(ctx context.Context, origin contract.Origin, attrIDs ...datatype.AttributeID) {
	changetx.Tell(ctx, &c.seam, origin, changetx.ChangeView, attrIDs)
}

// ReportFrom tells the report listeners alone that attrIDs changed: the
// emit of a quieter attribute's throttle, whose changes the change
// listeners saw already ([Storing.ChangedValues]).
func (c *AttributeChanges) ReportFrom(ctx context.Context, origin contract.Origin, attrIDs ...datatype.AttributeID) {
	changetx.Tell(ctx, &c.seam, origin, changetx.ReportView, attrIDs)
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
// listeners see every change at once ([Storing.ChangedValues]), as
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
	return clock.Or(q.Clock).AfterFunc(d, observe.Contained(nil, "matter.cluster.panic", "quiet_report", f)).Stop
}
