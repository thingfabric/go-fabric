// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Package transition is the module's port of matter.js's attribute
// transition engine (packages/node/src/behavior/Transitions.ts at
// effbe2151): it moves one or more numeric attributes of one cluster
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
//     the transition time (#scheduleStep, #nextStepDelay); less than half a
//     millisecond of change left counts as the target (step,
//     reachTolerance);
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
// effbe2151).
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
	"math"
	"slices"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/clock"
)

// DefaultStepInterval is the time between two steps of a gradual
// transition: matter.js Transitions.DEFAULT_STEP_INTERVAL, the
// LevelControl / ColorControl transitionStepInterval default.
const DefaultStepInterval = 100 * time.Millisecond

// ExternalTimeUnit is the unit RemainingTime is reported in, a tenth of a
// second: matter.js Transitions.DEFAULT_EXTERNAL_TIME_UNIT.
const ExternalTimeUnit = 100 * time.Millisecond

// reportFloor is the remaining time, in tenths, a command must exceed to
// be reported, and the change it must exceed (matter.js
// #updateRemainingTime and start: under one second it SHALL NOT be
// reported, Application Cluster §1.6.6.3).
const reportFloor = 10

// Property bounds one transitionable attribute (matter.js
// Transitions.PropertyConfiguration).
type Property struct {
	// Min and Max bound the value. Every property the Matter clusters
	// transition has both.
	Min, Max float64
	// Cyclic wraps the value from Max to Min and back (hue).
	Cyclic bool
}

// Change is one value [Config.Apply] receives: the property and its new,
// rounded value.
type Change struct {
	Name  string
	Value float64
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
	// Properties names the transitionable properties.
	Properties map[string]Property
	// Read returns a property's current value; ok=false means it is
	// unknown (a null attribute).
	Read func(name string) (value float64, ok bool)
	// Apply writes the values of one step, or of an immediate transition.
	// A step's error ends every transition of the engine, each settled and
	// RemainingTime 0 reported where something was (see the package doc).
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
	Settled func(name string)
	// Clock paces the steps; nil is [clock.System].
	Clock clock.Clock
}

// Transition is one transition request (matter.js
// Transitions.Transition).
type Transition struct {
	// Name is the property.
	Name string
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
	// from the current value (decision 164). Optional; a property whose
	// value is unknown keeps Target, and NoTarget ignores it.
	TargetFrom func(current float64) float64
	// NoTarget leaves Target unset: a bounded property then moves to the
	// bound in the direction of Rate, a cyclic one moves until stopped.
	NoTarget bool
	// CyclicDistance overrides the distance a cyclic transition covers
	// from current to target (matter.js calculateCyclicDistance). Nil uses
	// [DirectionalDistance] in the direction of Rate.
	CyclicDistance func(current, target float64) float64
	// OnStep runs before every step's value is applied, with that value
	// (matter.js onStep). For a cyclic property the value lies in
	// [Min, Max+1). Optional.
	OnStep func(value float64)
	// OnEnd runs once the transition ends (matter.js onEnd): after its
	// value is settled when it reaches the target, when the command that
	// cancels or replaces it concludes, and before [Engine.Stop] returns.
	// A gradual replacement with an OnEnd of its own continues the
	// movement, so only the replacement's runs. [Engine.Close] and a
	// failing step end a transition without it. Use it to report state
	// that moves with the transition, such as a coupled attribute of
	// another cluster. Optional.
	OnEnd func()
}

// state is one running transition (matter.js Transitions.PropertyState).
type state struct {
	t           Transition
	current     float64
	changePerMs float64
	prevStepAt  time.Time
	distance    float64
	hasDistance bool
	// seq is the engine's mark when the transition started ([Mark]).
	seq uint64
}

// Engine runs the transitions of one cluster instance.
type Engine struct {
	cfg Config

	// op serialises the operations, callbacks included.
	op sync.Mutex

	// mu guards everything below; it is never held across a callback.
	mu            sync.Mutex
	order         []string // running properties, in start order
	states        map[string]*state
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
	return &Engine{cfg: cfg, states: map[string]*state{}}
}

// Active reports whether name is transitioning (matter.js stateOf).
func (e *Engine) Active(name string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	_, ok := e.states[name]
	return ok
}

// immediate reports whether a rate applies its target at once (matter.js
// `!changePerS || !Number.isFinite(changePerS)`).
func immediate(rate float64) bool {
	return rate == 0 || math.IsNaN(rate) || math.IsInf(rate, 0)
}

// Command is the scope of one command: what its operations end is
// reported when it concludes. It mirrors matter.js's command-end
// participant (Transitions.ts #commandEndOf :178-207 at effbe2151), which
// one transaction holds for all the starts and cancels of a command and
// which reports at the transaction's conclusion: the values of the
// properties the command ended or set without a gradual transition, then
// the end hooks of the transitions it ended, then RemainingTime
// (#reportCommandEnd :215-221). A command that runs one operation can use
// [Engine.Start], [Engine.StartAll], [Engine.Cancel] or [Engine.CancelAll],
// each its own command. A Command is used by one goroutine and concluded
// once.
type Command struct {
	e   *Engine
	end commandEnd
}

// commandEnd is what a command's conclusion reports (matter.js
// CommandEndParticipant).
type commandEnd struct {
	reportsEnd bool
	ended      []string // in the order they ended, each once
	ends       []func()
}

func (c *commandEnd) add(name string) {
	if !slices.Contains(c.ended, name) {
		c.ended = append(c.ended, name)
	}
}

// Command opens the scope of one command.
func (e *Engine) Command() *Command { return &Command{e: e} }

// Start starts the transitions of the command as [Engine.StartAll] does,
// leaving the report of what they end to [Command.Conclude].
func (c *Command) Start(ts ...Transition) error {
	c.e.op.Lock()
	defer c.e.op.Unlock()
	return c.e.startAllLocked(&c.end, ts)
}

// Cancel ends the transitions of names at the command's request, short of
// their targets (matter.js Transitions.cancel(owner, names)). The
// conclusion reports the named properties' values, the ended transitions'
// hooks, then RemainingTime — 0 once nothing steps. No names ends nothing
// but still reports a remaining time that changed, as matter.js's cancel
// with an empty list does.
func (c *Command) Cancel(names ...string) {
	c.e.op.Lock()
	defer c.e.op.Unlock()
	c.e.cancelLocked(&c.end, names)
}

// CancelAll is [Command.Cancel] of every configured property and every
// running transition (matter.js cancel(owner) without names).
func (c *Command) CancelAll() {
	c.e.op.Lock()
	defer c.e.op.Unlock()
	c.e.cancelLocked(&c.end, c.e.allNames())
}

// Conclude reports what the command ended (matter.js's participant
// conclusion, which runs whether the transaction commits or not).
func (c *Command) Conclude() {
	c.e.op.Lock()
	defer c.e.op.Unlock()
	c.e.concludeLocked(&c.end)
	c.end = commandEnd{}
}

// Start begins a transition of t.Name, replacing any it has, as a command
// of its own (matter.js Transitions.start). An immediate transition is
// applied before Start returns, and Apply's error is returned.
func (e *Engine) Start(t Transition) error { return e.StartAll(t) }

// StartAll starts the transitions of one command as one: each as [Start]
// does, the targets of the immediate ones applied in a single Apply, then
// the command concludes. matter.js starts a command's transitions inside
// the command's transaction (MoveToColor starts currentX then currentY,
// ColorControlServer.ts:858-859 at effbe2151), so an immediate
// transition's values reach the state in one commit and a hook on the
// committed state sees both at once; a step of a gradual transition
// applies every property's value together anyway (Transitions.ts step
// :671-748). Apply's error is returned; the conclusion reports also then,
// as matter.js's does where the transaction throws.
func (e *Engine) StartAll(ts ...Transition) error {
	e.op.Lock()
	defer e.op.Unlock()
	var end commandEnd
	err := e.startAllLocked(&end, ts)
	e.concludeLocked(&end)
	return err
}

// startAllLocked starts ts within the command end and applies the
// immediate targets. The caller holds op.
func (e *Engine) startAllLocked(end *commandEnd, ts []Transition) error {
	var changes []Change
	for _, t := range ts {
		if c, ok := e.startLocked(end, t); ok {
			changes = append(changes, c)
		}
	}
	if len(changes) == 0 {
		return nil
	}
	return e.cfg.Apply(changes)
}

// startLocked is one transition of a command. Mirrors matter.js
// packages/node/src/behavior/Transitions.ts:start (:150-172 at
// effbe2151): the running transition of the name ends; where no gradual
// transition follows and one was replaced or something above 0 was
// reported, the command's conclusion reports the name's value and
// RemainingTime; the replaced transition's OnEnd runs at the conclusion
// unless a gradual replacement brings its own. It returns the change of
// an immediate transition for the caller to apply. The caller holds op.
func (e *Engine) startLocked(end *commandEnd, t Transition) (Change, bool) {
	e.mu.Lock()
	replaced := e.states[t.Name]
	e.mark++
	e.mu.Unlock()
	e.removeLocked(t.Name)
	c, ok := e.beginLocked(t)

	e.mu.Lock()
	_, gradual := e.states[t.Name]
	published := e.prevPublished
	e.mu.Unlock()
	reportsEnd := !gradual && (replaced != nil || published > 0)
	var replacedEnd func()
	if replaced != nil && (!gradual || t.OnEnd == nil) {
		replacedEnd = replaced.t.OnEnd
	}
	if reportsEnd || replacedEnd != nil {
		end.reportsEnd = end.reportsEnd || reportsEnd
		end.add(t.Name)
		if replacedEnd != nil {
			end.ends = append(end.ends, replacedEnd)
		}
	}
	return c, ok
}

// beginLocked is matter.js #begin (Transitions.ts:256-337 at effbe2151)
// after start's equal-value check. The caller holds op.
func (e *Engine) beginLocked(t Transition) (Change, bool) {
	current, known := e.cfg.Read(t.Name)
	if t.TargetFrom != nil && known && !t.NoTarget {
		t.Target = t.TargetFrom(current)
	}
	if t.RateFrom != nil && known {
		t.Rate = t.RateFrom(current)
	}
	if known && !t.NoTarget && current == t.Target {
		return Change{}, false
	}
	prop := e.cfg.Properties[t.Name]
	if !e.cfg.Manage || immediate(t.Rate) {
		if t.NoTarget {
			return Change{}, false
		}
		target := min(max(t.Target, prop.Min), prop.Max)
		if known && jsRound(target) == current {
			return Change{}, false
		}
		return Change{Name: t.Name, Value: jsRound(target)}, true
	}
	if !known {
		// matter.js steps a value that is not a number into a step error,
		// which ends the transition at its first step (Transitions.ts:667-669
		// at effbe2151). By then the command has reported its RemainingTime
		// (Transitions.ts:331-337), and 0 is never reported (#stepError →
		// #remove, :875-878). Here nothing starts, so nothing is reported:
		// an engine that is idle throughout says so, rather than a
		// RemainingTime for a transition that cannot step. Only a property
		// a server lets reach the engine unknown gets here; LevelControl
		// refuses an unknown CurrentLevel before (#assertCurrentLevelKnown).
		return Change{}, false
	}

	st := &state{t: t, current: current, changePerMs: t.Rate / 1000}
	if prop.Cyclic {
		if !t.NoTarget {
			distance := t.CyclicDistance
			if distance == nil {
				distance = func(c, tg float64) float64 { return DirectionalDistance(c, tg, t.Rate, prop.Min, prop.Max) }
			}
			st.distance, st.hasDistance = math.Abs(distance(current, t.Target)), true
			if st.distance == 0 {
				return Change{}, false
			}
		}
	} else if (t.Rate < 0 && current == prop.Min) || (t.Rate > 0 && current == prop.Max) {
		// A bounded property at its bound in the direction of travel does
		// not move (`!cyclic &&`, Transitions.ts:292-296 at effbe2151); a
		// cyclic one without a target turns from any value.
		return Change{}, false
	}

	now := e.cfg.Clock.Now()
	st.prevStepAt = now
	e.mu.Lock()
	st.seq = e.mark
	e.states[t.Name] = st
	e.order = append(e.order, t.Name)
	// transitionGradually: restarting a timer that is due sooner would
	// delay the steps of the transitions already running.
	delay := e.nextStepDelayLocked(now)
	if e.timer == nil || e.nextStepAt.After(now.Add(delay)) {
		e.armLocked(now, delay)
	}
	e.mu.Unlock()

	if e.cfg.RemainingTimeChanged == nil {
		return Change{}, false
	}
	remaining := e.RemainingTime()
	if remaining < reportFloor {
		// Under one second, RemainingTime SHALL NOT be reported
		// (Application Cluster §1.6.6.3).
		return Change{}, false
	}
	e.updateRemainingTime(remaining, true)
	return Change{}, false
}

// DirectionalDistance is matter.js Transitions.calculateCyclicDistance
// (Transitions.ts:125-134 at effbe2151): the distance from current to
// target moving in the direction of rate on a wheel whose range includes
// both bounds.
func DirectionalDistance(current, target, rate, minValue, maxValue float64) float64 {
	change := current - target
	if rate > 0 {
		change = target - current
	}
	return addWithOverflow(change, 0, 0, maxValue-minValue)
}

// HueDirection is ColorControl's DirectionEnum, the way a hue command
// travels round the colour wheel.
type HueDirection uint8

// DirectionEnum values (color-control.element.ts).
const (
	HueShortest HueDirection = 0
	HueLongest  HueDirection = 1
	HueUp       HueDirection = 2
	HueDown     HueDirection = 3
)

// HueDistance is matter.js ColorControlServer #getHueDistanceByDirection
// (ColorControlServer.ts:1720-1746 at effbe2151): the signed distance from
// current to target in direction on a wheel of the hues 0..maxHue (254, or
// 65535 for the enhanced hue), both included, so its span is maxHue+1. An
// equal hue is no distance. The sign is the direction of travel, so
// distance / TransitionTime is the rate. An unknown direction, which
// matter.js treats as an implementation error, is no distance at all.
func HueDistance(current, target float64, direction HueDirection, maxHue float64) float64 {
	span := maxHue + 1
	distance := addWithOverflow(target-current, 0, 0, maxHue)
	if distance == 0 {
		return 0
	}
	switch direction {
	case HueUp:
		return distance
	case HueDown:
		return -(span - distance)
	case HueShortest:
		if distance > span/2 {
			return -(span - distance)
		}
		return distance
	case HueLongest:
		if distance > span/2 {
			return distance
		}
		return -(span - distance)
	}
	return 0
}

// Stop ends the transition of name without a report and runs its OnEnd
// before it returns (matter.js Transitions.stop(name), :435-442 at
// effbe2151).
func (e *Engine) Stop(name string) {
	e.op.Lock()
	defer e.op.Unlock()
	e.mu.Lock()
	st := e.states[name]
	e.mu.Unlock()
	e.removeLocked(name)
	if st != nil && st.t.OnEnd != nil {
		st.t.OnEnd()
	}
}

// Close ends every transition without a report and without running a
// hook (matter.js Transitions.close, #remove()); a server runs it when it
// leaves the topology, so no timer outlives it. The engine stays usable.
func (e *Engine) Close() {
	e.op.Lock()
	defer e.op.Unlock()
	e.mu.Lock()
	e.mark++ // a cancel at an earlier mark ends nothing ([Engine.CancelAllAt])
	e.order, e.states = nil, map[string]*state{}
	e.disarmLocked()
	e.mu.Unlock()
}

// ReportNow settles name now unless it has a transition of its own, which
// settles at its own end (matter.js Transitions.reportNow, :232-236 at
// effbe2151): for a property that moves with a transition of another
// cluster, whose end is that movement's end.
func (e *Engine) ReportNow(name string) {
	e.op.Lock()
	defer e.op.Unlock()
	if !e.Active(name) && e.cfg.Settled != nil {
		e.cfg.Settled(name)
	}
}

// removeLocked is matter.js #remove(name): the transition of name ends
// without a hook; the timer stops when nothing steps. The caller holds op.
func (e *Engine) removeLocked(name string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if _, ok := e.states[name]; !ok {
		return
	}
	delete(e.states, name)
	if i := slices.Index(e.order, name); i >= 0 {
		e.order = slices.Delete(e.order, i, i+1)
	}
	if len(e.states) == 0 {
		e.disarmLocked()
	}
}

// Finish ends the transition of name as completed (matter.js
// Transitions.finish(name)).
func (e *Engine) Finish(name string) {
	e.op.Lock()
	defer e.op.Unlock()
	e.finishLocked([]string{name})
}

// FinishAll ends every transition as completed (matter.js
// Transitions.finish()).
func (e *Engine) FinishAll() {
	e.op.Lock()
	defer e.op.Unlock()
	e.finishLocked(e.names())
}

// finishLocked is matter.js finish (:497-519 at effbe2151): per name its
// removal, Settled and OnEnd; then RemainingTime 0 once nothing steps. The
// caller holds op.
func (e *Engine) finishLocked(names []string) {
	for _, name := range names {
		e.mu.Lock()
		st, ok := e.states[name]
		e.mu.Unlock()
		if !ok {
			continue
		}
		e.removeLocked(name)
		if e.cfg.Settled != nil {
			e.cfg.Settled(name)
		}
		if st.t.OnEnd != nil {
			st.t.OnEnd()
		}
	}
	e.reportEndIfNoStepsLeft()
}

// Cancel ends the transitions of names at the request of a command of its
// own, short of their targets (matter.js Transitions.cancel(owner,
// names)); see [Command.Cancel].
func (e *Engine) Cancel(names ...string) {
	e.op.Lock()
	defer e.op.Unlock()
	var end commandEnd
	e.cancelLocked(&end, names)
	e.concludeLocked(&end)
}

// CancelAll ends every transition at the request of a command of its own
// (matter.js Transitions.cancel(owner)); see [Command.CancelAll].
func (e *Engine) CancelAll() {
	e.op.Lock()
	defer e.op.Unlock()
	var end commandEnd
	e.cancelLocked(&end, e.allNames())
	e.concludeLocked(&end)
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
	e.mu.Lock()
	current := e.mark == uint64(m)
	var names []string
	if !current {
		for _, name := range e.order {
			if e.states[name].seq <= uint64(m) {
				names = append(names, name)
			}
		}
	}
	e.mu.Unlock()
	if current {
		names = e.allNames()
	} else if len(names) == 0 {
		return
	}
	if prepare != nil {
		prepare()
	}
	var end commandEnd
	e.cancelLocked(&end, names)
	e.concludeLocked(&end)
}

// cancelLocked is matter.js cancel (:543-575 at effbe2151) within a
// command end. matter.js also sets a static remaining time to 0 and, where
// transitions are not managed, takes the readable remaining time as the
// baseline; this engine has no static remaining time (RemainingTime is 0
// without Manage). The caller holds op.
func (e *Engine) cancelLocked(end *commandEnd, names []string) {
	end.reportsEnd = true
	for _, name := range names {
		end.add(name)
		e.mu.Lock()
		st := e.states[name]
		e.mu.Unlock()
		if st == nil {
			continue
		}
		e.removeLocked(name)
		if st.t.OnEnd != nil {
			end.ends = append(end.ends, st.t.OnEnd)
		}
	}
}

// concludeLocked is the command-end participant's conclusion
// (Transitions.ts:190-204 at effbe2151): Settled for every ended property
// without a transition, the end hooks, then #reportCommandEnd. The caller
// holds op.
func (e *Engine) concludeLocked(end *commandEnd) {
	if end.reportsEnd {
		for _, name := range end.ended {
			if !e.Active(name) && e.cfg.Settled != nil {
				e.cfg.Settled(name)
			}
		}
	}
	for _, f := range end.ends {
		f()
	}
	if !end.reportsEnd {
		return
	}
	if !e.idle() {
		e.updateRemainingTime(e.RemainingTime(), true)
		return
	}
	e.reportEndIfNoStepsLeft()
}

// reportEndIfNoStepsLeft is matter.js #reportEndIfNoStepsLeft (:487-492 at
// effbe2151): once nothing steps, RemainingTime 0, which
// updateRemainingTime skips where 0 was the last reported value.
func (e *Engine) reportEndIfNoStepsLeft() {
	if e.idle() {
		e.updateRemainingTime(0, false)
	}
}

// updateRemainingTime is matter.js #updateRemainingTime (:348-370 at
// effbe2151).
func (e *Engine) updateRemainingTime(next int, fromCommand bool) {
	if e.cfg.RemainingTimeChanged == nil {
		return
	}
	e.mu.Lock()
	prev := e.prevPublished
	if prev == 0 && next <= reportFloor {
		e.mu.Unlock()
		return
	}
	if fromCommand && next != 0 && abs(prev-next) <= reportFloor {
		e.mu.Unlock()
		return
	}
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
	for _, st := range e.states {
		distance, ok := e.distanceLeftLocked(st)
		if !ok {
			continue
		}
		longest = max(longest, math.Abs(distance/st.changePerMs))
	}
	return int(jsRound(longest / float64(ExternalTimeUnit/time.Millisecond)))
}

// distanceLeftLocked is matter.js #determineDistanceLeft.
func (e *Engine) distanceLeftLocked(st *state) (float64, bool) {
	if st.hasDistance {
		return st.distance, true
	}
	target, ok := e.target(st)
	if !ok {
		return 0, false
	}
	return math.Abs(st.current - target), true
}

// target is matter.js #determineTargetValue: a bounded property without a
// target, or with one beyond its bound in the direction of travel, ends at
// that bound.
func (e *Engine) target(st *state) (float64, bool) {
	prop := e.cfg.Properties[st.t.Name]
	target, ok := st.t.Target, !st.t.NoTarget
	if prop.Cyclic {
		return target, ok
	}
	switch {
	case st.changePerMs < 0 && (!ok || target < prop.Min):
		return prop.Min, true
	case st.changePerMs > 0 && (!ok || target > prop.Max):
		return prop.Max, true
	}
	return target, ok
}

// nextStepDelayLocked is matter.js #nextStepDelay (:412-427 at
// effbe2151): one step interval, or less where a transition reaches its
// end before then, in whole milliseconds rounded up. The caller holds mu.
func (e *Engine) nextStepDelayLocked(now time.Time) time.Duration {
	delay := e.cfg.StepInterval
	for _, st := range e.states {
		distance, ok := e.distanceLeftLocked(st)
		if !ok {
			continue
		}
		elapsed := float64(now.Sub(st.prevStepAt)) / float64(time.Millisecond)
		untilTarget := math.Ceil(math.Abs(distance/st.changePerMs) - elapsed)
		if untilTarget > 0 {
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
	e.mu.Lock()
	if gen != e.gen || e.timer == nil {
		e.mu.Unlock()
		return // stopped, or replaced, while this fire waited
	}
	e.timer = nil
	now := e.cfg.Clock.Now()
	delay := e.nextStepDelayLocked(now)
	e.mu.Unlock()

	e.step(now)

	e.mu.Lock()
	if len(e.states) > 0 && e.timer == nil {
		e.armLocked(now, delay)
	}
	e.mu.Unlock()
}

// step advances every transition to now, applies what changed and ends
// the transitions that reached their targets (matter.js step,
// determineUpdates and settleReachedTargets, :656-853 at effbe2151). The
// caller holds op.
func (e *Engine) step(now time.Time) {
	var reached []string
	for _, name := range e.names() {
		e.mu.Lock()
		st, ok := e.states[name]
		if !ok {
			e.mu.Unlock()
			continue
		}
		next, done, valid := e.advanceLocked(st, now)
		e.mu.Unlock()
		if !valid {
			e.removeLocked(name) // #stepError
			continue
		}
		e.mu.Lock()
		st.current = next
		e.mu.Unlock()
		if done {
			reached = append(reached, name)
		}
		if st.t.OnStep != nil {
			st.t.OnStep(next)
		}
		e.mu.Lock()
		st.prevStepAt = now
		e.mu.Unlock()
	}

	var changes []Change
	for _, name := range e.names() {
		e.mu.Lock()
		st := e.states[name]
		e.mu.Unlock()
		if st == nil {
			continue
		}
		value := jsRound(st.current)
		if prop := e.cfg.Properties[name]; prop.Cyclic {
			value = addWithOverflow(value, 0, prop.Min, prop.Max)
		}
		if current, ok := e.cfg.Read(name); !ok || current != value {
			changes = append(changes, Change{Name: name, Value: value})
		}
	}
	if len(changes) > 0 {
		if err := e.cfg.Apply(changes); err != nil {
			// A refused step ends every transition. matter.js's step
			// `.catch` removes them without a report or hook
			// (Transitions.ts:856-868, #remove :447-460 at effbe2151);
			// here each settles and RemainingTime 0 is reported where
			// something was, so no subscriber keeps a RemainingTime above
			// 0 for a transition that no longer runs (R2-P6-err-1415,
			// ahead of matter.js; the rule is the one connectedhomeip
			// quotes and implements, "When it changes to 0."
			// (LevelControlCluster.cpp:688-691, :706 at 043d5633)). No hook
			// runs, as in matter.js, and no retry: the transitions stay
			// ended.
			e.abortLocked()
			return
		}
	}
	if len(reached) > 0 {
		e.finishLocked(reached)
	}
}

// abortLocked ends every transition after a refused step. The caller
// holds op.
func (e *Engine) abortLocked() {
	names := e.names()
	e.mu.Lock()
	e.order, e.states = nil, map[string]*state{}
	e.disarmLocked()
	e.mu.Unlock()
	if e.cfg.Settled != nil {
		for _, name := range names {
			e.cfg.Settled(name)
		}
	}
	e.reportEndIfNoStepsLeft()
}

// advanceLocked computes a transition's next value at now (matter.js
// step): done reports that the value reached the target, within half a
// millisecond of change (reachTolerance); valid=false is a step error. The
// caller holds mu.
func (e *Engine) advanceLocked(st *state, now time.Time) (next float64, done, valid bool) {
	prop := e.cfg.Properties[st.t.Name]
	change := st.changePerMs * float64(now.Sub(st.prevStepAt)) / float64(time.Millisecond)
	tolerance := math.Abs(st.changePerMs) / 2
	if prop.Cyclic {
		next = addWithOverflow(st.current, change, prop.Min, prop.Max)
	} else {
		next = min(max(st.current+change, prop.Min), prop.Max)
	}
	target, hasTarget := e.target(st)
	if prop.Cyclic {
		if st.hasDistance && hasTarget {
			st.distance -= math.Abs(change)
			if st.distance <= tolerance {
				next, st.distance, done = target, 0, true
			}
		}
		return next, done, true
	}
	switch {
	case st.changePerMs < 0:
		if hasTarget && next <= target+tolerance {
			next, done = target, true
		}
	case st.changePerMs > 0:
		if hasTarget && next >= target-tolerance {
			next, done = target, true
		}
	default:
		return 0, false, false // a rate of zero never starts gradually
	}
	if !hasTarget {
		return 0, false, false
	}
	return next, done, true
}

// AddWithOverflow is matter.js addValueWithOverflow
// (packages/general/src/util/Number.ts:62-65 at effbe2151): value plus add
// in the cyclic range minValue..maxValue, both included — one above
// maxValue is minValue, one below minValue is maxValue; a fractional
// result lies in [minValue, maxValue+1). What a cyclic step (ColorControl
// StepHue) aims at.
func AddWithOverflow(value, add, minValue, maxValue float64) float64 {
	return addWithOverflow(value, add, minValue, maxValue)
}

// addWithOverflow is matter.js addValueWithOverflow; math.Mod keeps the
// dividend's sign, as JavaScript's % does.
func addWithOverflow(value, add, minValue, maxValue float64) float64 {
	span := maxValue - minValue + 1
	return math.Mod(math.Mod(value+add-minValue, span)+span, span) + minValue
}

// names returns the running properties in start order.
func (e *Engine) names() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.order)
}

// allNames is every running property, in start order, then every other
// configured property, sorted by name — matter.js cancel without names
// takes the configured properties first, in declaration order
// (Object.keys(properties)), which a Go map does not carry; the order
// only decides which value a conclusion settles first.
func (e *Engine) allNames() []string {
	names := e.names()
	var rest []string
	for name := range e.cfg.Properties {
		if !slices.Contains(names, name) {
			rest = append(rest, name)
		}
	}
	slices.Sort(rest)
	return append(names, rest...)
}

// idle reports whether nothing runs.
func (e *Engine) idle() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.states) == 0
}

// jsRound rounds half up, as JavaScript's Math.round does (Go's
// math.Round rounds half away from zero).
func jsRound(v float64) float64 { return math.Floor(v + 0.5) }

func abs(v int) int {
	if v < 0 {
		return -v
	}
	return v
}
