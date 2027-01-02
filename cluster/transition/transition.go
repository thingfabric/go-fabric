// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Package transition is the module's port of matter.js's attribute
// transition engine (packages/node/src/behavior/Transitions.ts at
// 2fc8945be): it moves one or more numeric attributes of one cluster
// instance towards a target over time, in steps, and computes the
// RemainingTime the LevelControl and ColorControl clusters report while it
// does.
//
// A cluster server owns one [Engine] and drives it from its commands; the
// engine never touches an attribute itself. It reads the current value
// through [Config.Read] and hands every value it steps to through
// [Config.Apply], so the server decides where a value goes — to a host
// device that cannot ramp by itself, to its own state, or both.
//
// What follows matter.js exactly:
//
//   - a transition whose rate is 0, not a number or infinite applies its
//     target at once, cropped to the property's bounds, and so does every
//     transition when [Config.Manage] is false (matter.js
//     manageTransitions, #begin);
//   - a gradual transition carries its value as a float and applies it
//     rounded half up, the way JavaScript's Math.round does; its first step
//     comes one [Config.StepInterval] (100 ms by default) after the start
//     and accounts for that interval (prevStepAt is the start); the timer
//     is re-armed per step and comes earlier where a transition reaches its
//     end before the next interval, so the last step lands at the end of
//     the transition time (#scheduleStep, #nextStepDelay); a remainder
//     the rate covers in under half a millisecond is taken for rounding
//     (step, reachTolerance);
//   - a cyclic property (hue) wraps round a range that includes both
//     bounds — one above Max is Min — and ends once the distance its
//     direction implies has been covered; without a target it moves until
//     stopped, from any value, its bounds included; a bounded property
//     ends at its target, or at the bound in the direction of travel when
//     it has none or the target lies beyond the bound;
//   - RemainingTime is the longest remaining transition, in tenths of a
//     second, reported by the rules of #updateRemainingTime: a command
//     reports a remaining time above one second that differs by more than
//     one second from the last reported one, or a change to 0; and 0 is
//     reported whenever no transition steps any more and something above 0
//     was reported before (#reportEndIfNoStepsLeft);
//   - a command's ends are reported when the command concludes ([Command],
//     matter.js's command-end participant of the owner's transaction): the
//     values of the properties it ended or set without a gradual
//     transition ([Config.Settled], QuietObservable.emitNow), then the
//     [Transition.OnEnd] hooks of the transitions it ended, then
//     RemainingTime; a transition that reaches its target settles and runs
//     its hook at once, [Engine.Stop] runs the hook without a report, and
//     [Engine.Close] and a failing step run no hook.
//
// Two deliberate differences, both because the engine does not observe the
// attribute (matter.js instruments `$Changed` and tells its own steps' writes
// by their context): a transition that reached its target ends after the
// step's Apply, without waiting for the state to hold the target (matter.js
// settleReachedTargets leaves it awaitingFeedback), and a value written by
// someone else is not noticed until the next step overwrites it (matter.js
// ends a transition whose target another writer sets).
//
// A third is ahead of matter.js: a step [Config.Apply] refuses ends every
// transition with Settled per name and RemainingTime 0 reported where
// something was reported; matter.js removes them without a report
// (#outstandingTick's catch, Transitions.ts:856-868, #remove :447-460 at
// 2fc8945be).
//
// Concurrency: an idle engine owns no goroutine and no timer. A running
// transition owns one [time.AfterFunc] timer, re-armed per step and
// stopped when the last transition ends, so everything runs on the clock
// [testing/synctest] controls. Engine methods are safe for concurrent
// use; the callbacks run with the engine's operation lock held and must
// not call back into Start, Stop, Finish, Cancel or a [Command] —
// [Engine.RemainingTime] and [Engine.Active] are safe from them.
package transition

import (
	"context"
	"math"
	"slices"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/observe"
	"thingfabric.dev/go-fabric/internal/opqueue"
	"thingfabric.dev/go-fabric/internal/ordered"
)

// Structure: parallel to packages/node/src/behavior/Transitions.ts (matter.js) — the order of its steps is the behaviour, held by TestOnEndRunsAtEveryEnd.

// DefaultStepInterval is the time between two steps of a gradual
// transition: matter.js Transitions.DEFAULT_STEP_INTERVAL, the
// LevelControl / ColorControl transitionStepInterval default.
const DefaultStepInterval = 100 * time.Millisecond

// ExternalTimeUnit is the unit RemainingTime is reported in, a tenth of a
// second: matter.js Transitions.DEFAULT_EXTERNAL_TIME_UNIT.
const ExternalTimeUnit = 100 * time.Millisecond

// reportFloor is the remaining time, in tenths, a command must exceed to
// be reported, and the change it must exceed (matter.js
// #updateRemainingTime and start: a change of less than a second is not
// told, Application Cluster §1.6.6.3).
const reportFloor = 10

// Property is one transitionable attribute and its bounds (matter.js
// Transitions.PropertyConfiguration).
type Property struct {
	Attribute datatype.AttributeID
	// Min and Max bound the value. Every property the Matter clusters
	// transition has both.
	Min, Max float64
	// Cyclic wraps the value from Max to Min and back (hue).
	Cyclic bool
}

// Change is one value [Config.Apply] receives: the attribute and its new,
// rounded value.
type Change struct {
	Attribute datatype.AttributeID
	Value     float64
}

// Config is an engine's configuration (matter.js
// Transitions.Configuration).
type Config struct {
	// Manage makes transitions gradual. Without it every transition
	// applies its target at once (matter.js manageTransitions).
	Manage bool
	// StepInterval is the time between steps; zero is
	// [DefaultStepInterval].
	StepInterval time.Duration
	// Properties are the transitionable attributes, each once. A cancel of
	// everything settles them in this order.
	Properties []Property
	// Read returns an attribute's current value; ok=false means it is
	// unknown (null).
	Read func(attr datatype.AttributeID) (value float64, ok bool)
	// Apply writes the values of one step, or of an immediate transition.
	// A step's error ends every transition of the engine, each settled and
	// RemainingTime 0 reported where something was (see the package doc);
	// so does a panic of any callback during a step.
	// It runs with the engine's operation lock held (one step at a time):
	// it must not start or stop a transition of the same engine.
	Apply func(changes []Change) error
	// RemainingTimeChanged reports that RemainingTime is to be reported
	// (matter.js remainingTimeEvent). Nil disables RemainingTime
	// reporting.
	RemainingTimeChanged func()
	// Settled reports that a property's value is to be reported now: its
	// transition reached the target, or a command ended it or set the
	// property without a gradual transition (matter.js #emitQuieterNow,
	// QuietObservable.emitNow). Optional.
	Settled func(attr datatype.AttributeID)
	// Clock paces the steps; nil is [clock.System].
	Clock clock.Clock
}

// Transition is one transition request (matter.js
// Transitions.Transition).
type Transition struct {
	// Attribute is the property that moves.
	Attribute datatype.AttributeID
	// Rate is the change per second, signed. 0, NaN and ±Inf apply the
	// target at once.
	Rate float64
	// RateFrom computes Rate from the property's current value, read
	// inside [Engine.Start] under the engine's lock, and replaces Rate
	// when set. matter.js reads the current value and starts the
	// transition in one synchronous handler (moveToColorTemperatureLogic,
	// moveToSaturationLogic, LevelControl moveToLevelLogic), so a running
	// step can never land between the two; a Go caller that reads the
	// value itself and then calls Start races the step goroutine, and a
	// step landing in between yields a rate from the old value and a
	// RemainingTime from the new one (one tenth of a second short).
	// Optional; a property whose value is unknown keeps Rate.
	RateFrom func(current float64) float64
	// Target is the value the transition ends at. ±Inf is allowed and
	// means the bound in that direction (LevelControl Move).
	Target float64
	// TargetFrom computes Target from the property's current value, read
	// inside [Engine.Start] under the engine's lock, and replaces Target
	// when set — the twin of RateFrom for a command whose target is a step
	// from the current value. Optional; a property whose value is unknown
	// keeps Target, and NoTarget ignores it.
	TargetFrom func(current float64) float64
	// NoTarget leaves Target unset: a bounded property then moves to the
	// bound in the direction of Rate, a cyclic one moves until stopped.
	NoTarget bool
	// CyclicDistance overrides the distance a cyclic transition covers
	// from current to target (matter.js calculateCyclicDistance). Nil uses
	// [DirectionalDistance] in the direction of Rate.
	CyclicDistance func(current, target float64) float64
	// Take, when set, is handed the target of a transition that applies it at
	// once, in place of [Config.Apply], also where the property has that value
	// already. The transition the property has ends only once Take returned nil:
	// it does not step meanwhile, and after an error, which [Engine.Start]
	// returns, or a panic it goes on. The start counts in [Engine.Mark] all the
	// same. A transition with Take is the caller's to start alone: an error
	// leaves those started before it running, and those after it unstarted.
	// Optional; it runs as Apply does.
	Take func(value float64) error
	// OnStep runs before every step's value is applied, with that value
	// (matter.js onStep). For a cyclic property the value lies in
	// [Min, Max+1). Optional.
	OnStep func(value float64)
	// OnEnd is called once when the transition has ended, with its last value
	// applied, for a server that has something else to report then. A
	// transition that a gradual one with an OnEnd of its own replaces does
	// not end in this sense, and [Engine.Close] and a failing step call
	// nothing. After a command it is called at the command's conclusion;
	// [Engine.Stop] returns after it (matter.js onEnd). Optional.
	OnEnd func()
}

// Engine runs the transitions of one cluster instance.
type Engine struct {
	cfg Config

	// op serialises the operations, callbacks included.
	op opqueue.Queue

	// mu guards everything below for a reader that does not hold op, a
	// callback's among them. A write holds op and mu, so the holder of op
	// reads without mu. mu is never held across a callback.
	mu            sync.Mutex
	running       ordered.Map[datatype.AttributeID, *movement]
	timer         clock.Timer
	gen           uint64 // identifies the armed timer
	nextStepAt    time.Time
	prevPublished int
	// mark counts the starts and closes ([Engine.Mark]).
	mark uint64
}

// New returns an idle engine.
func New(cfg Config) *Engine {
	if cfg.StepInterval <= 0 {
		cfg.StepInterval = DefaultStepInterval
	}
	cfg.Clock = clock.Or(cfg.Clock)
	return &Engine{cfg: cfg}
}

// Active reports whether attr is transitioning (matter.js stateOf).
func (e *Engine) Active(attr datatype.AttributeID) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.running.Has(attr)
}

// Command is the scope of one command: what its operations end is
// reported when it concludes. It mirrors matter.js's command-end
// participant (Transitions.ts #commandEndOf :178-207 at 2fc8945be), which
// one transaction holds for all the starts and cancels of a command and
// which reports at the transaction's conclusion: the values of the
// properties the command ended or set without a gradual transition, then
// the end hooks of the transitions it ended, then RemainingTime
// (#reportCommandEnd :215-221). A command that runs one operation can use
// [Engine.Start], [Engine.Cancel] or [Engine.CancelAll], each its own
// command. A Command is used by one goroutine and concluded
// once.
type Command struct {
	e   *Engine
	end commandEnd
}

// commandEnd is what a command's conclusion reports (matter.js
// CommandEndParticipant).
type commandEnd struct {
	reportsEnd bool
	ended      []datatype.AttributeID // in the order they ended, each once
	ends       []func()
}

func (c *commandEnd) add(attr datatype.AttributeID) {
	if !slices.Contains(c.ended, attr) {
		c.ended = append(c.ended, attr)
	}
}

// Command opens the scope of one command.
func (e *Engine) Command() *Command { return &Command{e: e} }

// Start starts the transitions of the command as [Engine.Start] does,
// leaving the report of what they end to [Command.Conclude].
func (c *Command) Start(ts ...Transition) error { return c.StartWith(c.e.cfg.Apply, ts...) }

// StartWith is [Command.Start] with apply in place of [Config.Apply] for the targets
// that are applied at once ([Engine.StartWith]).
func (c *Command) StartWith(apply func(changes []Change) error, ts ...Transition) error {
	c.e.op.Lock()
	defer c.e.op.Unlock()
	return c.e.start(&c.end, apply, ts)
}

// Cancel ends the transitions of attrs at the command's request, short of
// their targets (matter.js Transitions.cancel(owner, names)). The
// conclusion reports the named attributes' values, the ended transitions'
// hooks, then RemainingTime — 0 once nothing steps. No attrs ends nothing
// but still reports a remaining time that changed, as matter.js's cancel
// with an empty list does.
func (c *Command) Cancel(attrs ...datatype.AttributeID) {
	c.e.op.Lock()
	defer c.e.op.Unlock()
	c.e.cancel(&c.end, attrs)
}

// CancelAll is [Command.Cancel] of every property (matter.js
// cancel(owner) without names).
func (c *Command) CancelAll() {
	c.e.op.Lock()
	defer c.e.op.Unlock()
	c.e.cancel(&c.end, c.e.all())
}

// Conclude reports what the command ended (matter.js's participant
// conclusion, which runs whether the transaction commits or not).
func (c *Command) Conclude() {
	c.e.op.Lock()
	defer c.e.op.Unlock()
	c.e.conclude(&c.end)
	c.end = commandEnd{}
}

// Start starts the transitions of one command as one, each replacing the
// one its attribute has (matter.js Transitions.start). The targets of the
// immediate ones are applied in a single Apply before Start returns, then
// the command concludes. matter.js starts a command's transitions inside
// the command's transaction (MoveToColor starts currentX then currentY,
// ColorControlServer.ts:858-859 at 2fc8945be), so an immediate
// transition's values reach the state in one commit and a hook on the
// committed state sees both at once; a step of a gradual transition
// applies every property's value together anyway (Transitions.ts step
// :671-748). Apply's error is returned; the conclusion reports also then,
// as matter.js's does where the transaction throws.
func (e *Engine) Start(ts ...Transition) error { return e.StartWith(e.cfg.Apply, ts...) }

// StartWith is [Engine.Start] with apply in place of [Config.Apply] for the targets
// that are applied at once, all of them in one call: what the command itself writes can
// run under the command's context. The steps go to [Config.Apply].
func (e *Engine) StartWith(apply func(changes []Change) error, ts ...Transition) error {
	e.op.Lock()
	defer e.op.Unlock()
	var end commandEnd
	err := e.start(&end, apply, ts)
	e.conclude(&end)
	return err
}

// start starts ts within the command end and hands the immediate targets to
// apply. The caller holds op.
//
// The transition an attribute has ends first, one with Take excepted. Where no gradual one follows
// and one was replaced, or something above 0 was reported, the command's
// conclusion reports the attribute's value and RemainingTime; the replaced
// transition's OnEnd runs there too unless a gradual replacement brings its
// own (matter.js Transitions.ts:start, :150-172 at 2fc8945be).
func (e *Engine) start(end *commandEnd, apply func([]Change) error, ts []Transition) error {
	var changes []Change
	for _, t := range ts {
		e.mu.Lock()
		e.mark++
		e.mu.Unlock()
		m, target := e.resolve(t)
		if target != nil && t.Take != nil {
			if err := t.Take(*target); err != nil {
				return err
			}
			target = nil
		}
		replaced := e.remove(t.Attribute)
		if m != nil {
			e.run(m)
		}
		if target != nil {
			changes = append(changes, Change{Attribute: t.Attribute, Value: *target})
		}
		if m == nil && (replaced != nil || e.prevPublished > 0) {
			end.reportsEnd = true
			end.add(t.Attribute)
		}
		if replaced != nil && replaced.onEnd != nil && (m == nil || t.OnEnd == nil) {
			end.add(t.Attribute)
			end.ends = append(end.ends, replaced.onEnd)
		}
	}
	if len(changes) == 0 {
		return nil
	}
	return apply(changes)
}

// resolve decides what t does from the attribute's current value: move
// gradually (m), apply its target at once (target), or, with neither,
// nothing. The caller holds op.
func (e *Engine) resolve(t Transition) (m *movement, target *float64) {
	current, known := e.cfg.Read(t.Attribute)
	if t.TargetFrom != nil && known && !t.NoTarget {
		t.Target = t.TargetFrom(current)
	}
	if t.RateFrom != nil && known {
		t.Rate = t.RateFrom(current)
	}
	if known && !t.NoTarget && current == t.Target {
		if t.Take != nil {
			return nil, &current
		}
		return nil, nil
	}
	prop := e.property(t.Attribute)
	if !e.cfg.Manage || immediate(t.Rate/1000) {
		if t.NoTarget {
			return nil, nil
		}
		value := jsRound(min(max(t.Target, prop.Min), prop.Max))
		if known && value == current && t.Take == nil {
			return nil, nil
		}
		return nil, &value
	}
	if !known {
		// matter.js steps a value that is not a number into a step error,
		// which ends the transition at its first step (Transitions.ts:667-669
		// at 2fc8945be). By then the command has reported its RemainingTime
		// (Transitions.ts:331-337), and 0 is never reported (#stepError →
		// #remove, :875-878). Here nothing starts, so nothing is reported:
		// an engine that is idle throughout says so, rather than a
		// RemainingTime for a transition that cannot step. Only a property
		// a server lets reach the engine unknown gets here; LevelControl
		// refuses an unknown CurrentLevel before (#assertCurrentLevelKnown).
		return nil, nil
	}
	return newMovement(t, prop, current, e.cfg.Clock.Now()), nil
}

// run lets m step and reports the RemainingTime a command may report. The
// caller holds op.
func (e *Engine) run(m *movement) {
	e.mu.Lock()
	m.seq = e.mark
	e.running.Set(m.attr, m)
	// Only when this movement's step is due before the timer.
	delay := e.nextStepDelay(m.steppedAt)
	if e.timer == nil || e.nextStepAt.After(m.steppedAt.Add(delay)) {
		e.armLocked(m.steppedAt, delay)
	}
	e.mu.Unlock()

	// A remaining time under one second is not reported (Application
	// Cluster §1.6.6.3).
	if remaining := e.RemainingTime(); remaining >= reportFloor {
		e.updateRemainingTime(remaining, true)
	}
}

// property is the configuration of attr; without one its bounds are 0.
func (e *Engine) property(attr datatype.AttributeID) Property {
	if i := slices.IndexFunc(e.cfg.Properties, func(p Property) bool { return p.Attribute == attr }); i >= 0 {
		return e.cfg.Properties[i]
	}
	return Property{Attribute: attr}
}

// Stop ends the transition of attr without a report and runs its OnEnd before
// it returns (matter.js Transitions.stop(name), Transitions.ts:435-442 at
// 2fc8945be).
func (e *Engine) Stop(attr datatype.AttributeID) {
	e.op.Lock()
	defer e.op.Unlock()
	if m := e.remove(attr); m != nil && m.onEnd != nil {
		m.onEnd()
	}
}

// Close ends every transition without a report and without running a
// hook (matter.js Transitions.close, #remove()); a server runs it when it
// leaves the topology, so no timer outlives it. The engine stays usable.
//
// A running operation may wait for the host, in a callback. Close waits for it
// until ctx ends at most and then returns ctx's error; the transitions end
// when that operation returns, before any later one begins.
func (e *Engine) Close(ctx context.Context) error {
	return e.op.Close(ctx, func() {
		e.mu.Lock()
		defer e.mu.Unlock()
		e.mark++ // a cancel at an earlier mark ends nothing ([Engine.CancelAllAt])
		e.running.Clear()
		e.disarmLocked()
	})
}

// ReportNow settles attr now unless it has a transition of its own, which
// settles at its own end (matter.js Transitions.reportNow,
// Transitions.ts:232-236 at 2fc8945be): for a property that moves with a
// transition of another cluster, whose end is that movement's end.
func (e *Engine) ReportNow(attr datatype.AttributeID) {
	e.op.Lock()
	defer e.op.Unlock()
	e.settle(attr)
}

// settle reports attr's value unless it is transitioning. The caller holds
// op.
func (e *Engine) settle(attr datatype.AttributeID) {
	if e.cfg.Settled != nil && !e.running.Has(attr) {
		e.cfg.Settled(attr)
	}
}

// remove ends the transition of attr without a report or a hook and
// returns it, nil when none ran; the timer stops with the last one. The
// caller holds op.
func (e *Engine) remove(attr datatype.AttributeID) *movement {
	e.mu.Lock()
	defer e.mu.Unlock()
	m, ok := e.running.Delete(attr)
	if ok && e.running.Len() == 0 {
		e.disarmLocked()
	}
	return m
}

// Finish ends the transitions of attrs as completed (matter.js
// Transitions.finish(name)).
func (e *Engine) Finish(attrs ...datatype.AttributeID) {
	e.op.Lock()
	defer e.op.Unlock()
	e.finish(attrs)
}

// FinishAll ends every transition as completed (matter.js
// Transitions.finish()).
func (e *Engine) FinishAll() {
	e.op.Lock()
	defer e.op.Unlock()
	e.finish(slices.Collect(e.running.Keys()))
}

// finish ends each running transition of attrs with its report and its hook,
// one after the other, then reports RemainingTime 0 once nothing steps
// (matter.js finish, Transitions.ts:497-519 at 2fc8945be). The caller holds
// op.
func (e *Engine) finish(attrs []datatype.AttributeID) {
	for _, attr := range attrs {
		m := e.remove(attr)
		if m == nil {
			continue
		}
		e.settle(attr)
		if m.onEnd != nil {
			m.onEnd()
		}
	}
	e.reportEndIfNoStepsLeft()
}

// Cancel ends the transitions of attrs at the request of a command of its
// own, short of their targets (matter.js Transitions.cancel(owner,
// names)); see [Command.Cancel].
func (e *Engine) Cancel(attrs ...datatype.AttributeID) {
	e.op.Lock()
	defer e.op.Unlock()
	e.cancelAsCommand(attrs)
}

// CancelAll ends every transition at the request of a command of its own
// (matter.js Transitions.cancel(owner)); see [Command.CancelAll].
func (e *Engine) CancelAll() {
	e.op.Lock()
	defer e.op.Unlock()
	e.cancelAsCommand(e.all())
}

// cancelAsCommand is a command that cancels attrs and nothing else. The
// caller holds op.
func (e *Engine) cancelAsCommand(attrs []datatype.AttributeID) {
	var end commandEnd
	e.cancel(&end, attrs)
	e.conclude(&end)
}

// Mark is a point in an engine's sequence of operations: every start of a
// transition, immediate or gradual, and every [Engine.Close] moves it on.
// It names what was running when it was taken, for a cancel that runs
// later ([Engine.CancelAllAt]).
type Mark uint64

// Mark returns the engine's mark now. It does not wait for a running
// operation, so a caller inside one — a callback, or a goroutine that a
// callback waits on — may take it.
func (e *Engine) Mark() Mark {
	e.mu.Lock()
	defer e.mu.Unlock()
	return Mark(e.mark)
}

// CancelAllAt is [Engine.CancelAll] of what ran at m, for a request that
// was made at m and is carried out later. Where nothing started and the
// engine did not close since m it is CancelAll; otherwise it ends, as one
// command, only the transitions that were running at m and still run —
// none of a command that started since, which the request did not see
// — and where there are none it does nothing and reports nothing. So a
// cancel delayed past a later command, or past Close, never ends that
// command's transition and never reports after Close.
//
// prepare, when not nil, runs under the engine's operation before the
// cancel ends or reports anything, and only when it does: a server sets
// there the context its callbacks report under, which no other command
// can replace before the cancel reports.
func (e *Engine) CancelAllAt(m Mark, prepare func()) {
	e.op.Lock()
	defer e.op.Unlock()
	e.cancelAllAtLocked(m, prepare)
}

// TryCancelAllAt is [Engine.CancelAllAt] when no other operation holds the
// engine; it reports false, doing nothing, when one does. It never waits
// for the engine, so a caller that holds a lock an operation's callback
// may wait for (another cluster's queue, whose change it is telling)
// cannot deadlock against it; on false the caller runs CancelAllAt on a
// goroutine of its own.
func (e *Engine) TryCancelAllAt(m Mark, prepare func()) bool {
	if !e.op.TryLock() {
		return false
	}
	defer e.op.Unlock()
	e.cancelAllAtLocked(m, prepare)
	return true
}

// cancelAllAtLocked is [Engine.CancelAllAt]. The caller holds op.
func (e *Engine) cancelAllAtLocked(m Mark, prepare func()) {
	attrs := e.all()
	if e.mark != uint64(m) {
		attrs = nil
		for attr, running := range e.running.All() {
			if running.seq <= uint64(m) {
				attrs = append(attrs, attr)
			}
		}
		if len(attrs) == 0 {
			return
		}
	}
	if prepare != nil {
		prepare()
	}
	e.cancelAsCommand(attrs)
}

// cancel ends the transitions of attrs within a command end (matter.js
// cancel, Transitions.ts:543-575 at 2fc8945be). matter.js also sets a static
// remaining time to 0 and, where transitions are not managed, takes the
// readable remaining time as the baseline; this engine has no static
// remaining time (RemainingTime is 0 without Manage). The caller holds op.
func (e *Engine) cancel(end *commandEnd, attrs []datatype.AttributeID) {
	end.reportsEnd = true
	for _, attr := range attrs {
		end.add(attr)
		if m := e.remove(attr); m != nil && m.onEnd != nil {
			end.ends = append(end.ends, m.onEnd)
		}
	}
}

// conclude reports a command's end: the value of every ended attribute
// that is not moving again, the end hooks, then RemainingTime (matter.js
// Transitions.ts:190-221 at 2fc8945be). The caller holds op.
func (e *Engine) conclude(end *commandEnd) {
	if end.reportsEnd {
		for _, attr := range end.ended {
			e.settle(attr)
		}
	}
	for _, f := range end.ends {
		f()
	}
	switch {
	case !end.reportsEnd:
	case e.running.Len() > 0:
		e.updateRemainingTime(e.RemainingTime(), true)
	default:
		e.reportEndIfNoStepsLeft()
	}
}

// reportEndIfNoStepsLeft is matter.js #reportEndIfNoStepsLeft
// (Transitions.ts:487-492 at 2fc8945be): once nothing steps, RemainingTime 0,
// which updateRemainingTime skips where 0 was the last reported value.
func (e *Engine) reportEndIfNoStepsLeft() {
	if e.running.Len() == 0 {
		e.updateRemainingTime(0, false)
	}
}

// updateRemainingTime is matter.js #updateRemainingTime
// (Transitions.ts:348-370 at 2fc8945be).
func (e *Engine) updateRemainingTime(next int, fromCommand bool) {
	prev := e.prevPublished
	switch {
	case e.cfg.RemainingTimeChanged == nil,
		prev == 0 && next <= reportFloor,
		fromCommand && next != 0 && max(prev-next, next-prev) <= reportFloor:
		return
	}
	e.mu.Lock()
	e.prevPublished = next
	e.mu.Unlock()
	e.cfg.RemainingTimeChanged()
}

// RemainingTime is the time left in the longest running transition, in
// tenths of a second, rounded (matter.js Transitions.remainingTime). It is
// 0 when nothing runs and whenever transitions are not managed.
func (e *Engine) RemainingTime() int {
	if !e.cfg.Manage {
		return 0
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	longest := 0.0
	for m := range e.running.Values() {
		if left, ok := m.millisLeft(); ok {
			longest = max(longest, left)
		}
	}
	return int(jsRound(longest / float64(ExternalTimeUnit/time.Millisecond)))
}

// nextStepDelay is one step interval after now, or less where a transition
// reaches its end before then, in whole milliseconds rounded up (matter.js
// #nextStepDelay, Transitions.ts:412-426 at 2fc8945be). The caller holds op.
func (e *Engine) nextStepDelay(now time.Time) time.Duration {
	delay := e.cfg.StepInterval
	for m := range e.running.Values() {
		left, ok := m.millisLeft()
		if !ok {
			continue
		}
		if untilTarget := math.Ceil(left - m.millisSince(now)); untilTarget > 0 {
			delay = min(delay, time.Duration(untilTarget)*time.Millisecond)
		}
	}
	return delay
}

// armLocked is matter.js #scheduleStep: the step timer, replacing an armed
// one, fires delay after now. The caller holds mu.
func (e *Engine) armLocked(now time.Time, delay time.Duration) {
	if e.timer != nil {
		e.timer.Stop()
	}
	e.gen++
	gen := e.gen
	e.nextStepAt = now.Add(delay)
	e.timer = e.cfg.Clock.AfterFunc(delay, func() { e.tick(gen) })
}

// disarmLocked stops the step timer. The caller holds mu.
func (e *Engine) disarmLocked() {
	if e.timer != nil {
		e.timer.Stop()
		e.timer = nil
	}
	e.gen++
}

// tick is one step of every running transition (matter.js #step, which
// schedules the next step first, from the state before the step, and then
// steps).
func (e *Engine) tick(gen uint64) {
	e.op.Lock()
	defer e.op.Unlock()
	if gen != e.gen || e.timer == nil {
		return // stopped, or replaced, while this fire waited
	}
	now := e.cfg.Clock.Now()
	delay := e.nextStepDelay(now)
	e.mu.Lock()
	e.timer = nil
	e.mu.Unlock()

	// Nothing above a timer's goroutine recovers a panic of the server's
	// host. What the step had not told yet is told by the abort.
	if observe.Contain(nil, "matter.transition.panic", "step", func() { e.step(now) }) {
		observe.Contain(nil, "matter.transition.panic", "abort", e.abort)
	}

	e.mu.Lock()
	defer e.mu.Unlock()
	if e.running.Len() > 0 && e.timer == nil {
		e.armLocked(now, delay)
	}
}

// step advances every transition to now, applies what changed and ends the
// transitions that reached their targets (matter.js step, determineUpdates
// and settleReachedTargets, Transitions.ts:657-854 at 2fc8945be). The caller
// holds op.
func (e *Engine) step(now time.Time) {
	var reached []datatype.AttributeID
	for attr, m := range e.running.All() {
		e.mu.Lock()
		done := m.advance(now)
		e.mu.Unlock()
		if done {
			reached = append(reached, attr)
		}
		if m.onStep != nil {
			m.onStep(m.value)
		}
	}

	var changes []Change
	for attr, m := range e.running.All() {
		value := m.rounded()
		if current, ok := e.cfg.Read(attr); !ok || current != value {
			changes = append(changes, Change{Attribute: attr, Value: value})
		}
	}
	if len(changes) > 0 {
		if err := e.cfg.Apply(changes); err != nil {
			// A refused step ends every transition. matter.js's step
			// `.catch` removes them without a report or hook
			// (Transitions.ts:856-868, #remove :447-460 at 2fc8945be);
			// here each settles and RemainingTime 0 is reported where
			// something was, so no subscriber keeps a RemainingTime above
			// 0 for a transition that no longer runs (ahead of matter.js;
			// connectedhomeip too reports a RemainingTime that falls to 0, in
			// either reporting mode (LevelControlCluster.cpp:694-697, :706 at
			// 043d5633)). No hook runs, as in matter.js, and no retry: the
			// transitions stay ended.
			e.abort()
			return
		}
	}
	if len(reached) > 0 {
		e.finish(reached)
	}
}

// abort ends every transition after a step that was refused or panicked. The caller holds op.
func (e *Engine) abort() {
	ended := slices.Collect(e.running.Keys())
	e.mu.Lock()
	e.running.Clear()
	e.disarmLocked()
	e.mu.Unlock()
	for _, attr := range ended {
		e.settle(attr)
	}
	e.reportEndIfNoStepsLeft()
}

// all is every configured property in the order of the configuration, then
// whatever else runs (matter.js cancel without names, Transitions.ts:550-551
// at 2fc8945be). The caller holds op.
func (e *Engine) all() []datatype.AttributeID {
	attrs := make([]datatype.AttributeID, 0, len(e.cfg.Properties))
	for _, p := range e.cfg.Properties {
		attrs = append(attrs, p.Attribute)
	}
	for attr := range e.running.Keys() {
		if !slices.Contains(attrs, attr) {
			attrs = append(attrs, attr)
		}
	}
	return attrs
}
