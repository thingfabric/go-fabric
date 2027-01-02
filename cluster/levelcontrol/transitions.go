// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/node/src/behaviors/level-control/LevelControlServer.ts (matter.js) — pin lifts are followed function by function.

package levelcontrol

import (
	"context"
	"fmt"
	"math"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/cluster/spec"
	lvldef "thingfabric.dev/go-fabric/cluster/spec/levelcontrol"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/changetx"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/cluster"
	"thingfabric.dev/go-fabric/cluster/transition"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/hostcall"
	"thingfabric.dev/go-fabric/internal/observe"
	"thingfabric.dev/go-fabric/internal/onoffseam"
)

// Transitions turns on the module's transition engine for a LevelControl
// server whose device cannot ramp by itself (matter.js
// LevelControlServer with managedTransitionTimeHandling). The server then
// runs MoveToLevel, Move, Step and Stop, with and without On/Off, the way
// matter.js LevelControlServer does, and drives the host through
// [LevelSource.MoveToLevel] with TransitionTime 0 and ExecuteIfOff forced
// for every level it applies — at once, or step by step every
// StepInterval.
//
// The coupling, the steps and the reactions in this file are ported from
// matter.js packages/node/src/behaviors/level-control/LevelControlServer.ts.
type Transitions struct {
	// OnOff is the endpoint's On/Off cluster. The server reads it for the
	// ExecuteIfOff gate and drives it for the "with On/Off" commands, with or
	// without the OO feature, as matter.js's dependency follows the presence
	// of the On/Off cluster (#couplesOnOff and #optionsAllowExecution,
	// LevelControlServer.ts:833-835, :861-863 at 2fc8945be). Nil means the
	// endpoint has none: every command executes and none couples (matter.js
	// `!this.agent.has(OnOffServer)`). With OO, and when it also reports its
	// changes ([contract.AttributeChangeNotifier]), the server reacts to them
	// ([Server.followOnOff]).
	OnOff OnOff
	// ColorTemperature is the ColorControl cluster on the same endpoint,
	// which follows the level while the CoupleColorTempToLevel option is
	// in effect (Lighting only). Nil means there is none.
	ColorTemperature ColorTemperatureCoupling
	// StepInterval is the time between two steps; zero is
	// [transition.DefaultStepInterval] (matter.js transitionStepInterval).
	StepInterval time.Duration
	// Clock paces the steps and the CurrentLevel quieter; nil is
	// [clock.System].
	Clock clock.Clock
}

// OnOff is the On/Off state of the endpoint a LevelControl server under
// the engine couples to.
type OnOff interface {
	// OnOff reports whether the device is on.
	OnOff() bool
	// SetOnOff switches the device as the On/Off cluster's On or Off
	// command does (matter.js OnOffServer.on() / off(),
	// LevelControlServer.ts:715, :756 at 2fc8945be). The server calls it
	// for the "with On/Off" commands only: on, once, before a transition
	// towards a level above the minimum, off once one ends at the minimum.
	// The change it causes is the level command's: the server applies no
	// OnLevel to it and does not stop the transition for it.
	//
	// The level command holds its turn during the call ([LevelFollower]).
	SetOnOff(ctx context.Context, on bool) error
}

// LevelFollower is the optional capability of an [OnOff] or a
// [ColorTemperatureCoupling] that tells what a level operation changed in it after
// the level. FollowLevel is called before the operation, and done, once, when the
// operation let go of its turn: the cluster tells its listeners from there what
// changed meanwhile, so that such a listener may command the LevelControl server.
// A cluster without it, such as a host's own [OnOff], that tells its listeners from
// inside the operation leaves them no such command, and tells a switch-off at the
// minimum before the level that caused it.
//
// CallLevelPort runs a host's port the operation calls, a [lvldef.LevelSource], an
// [OnOff] or a [ColorTemperatureCoupling], with the context the port is to have. The
// operation may stand in it for as long as the host likes, and what changes in the
// cluster meanwhile by another act, a report of the device or a peer's write, is
// told without waiting for done.
type LevelFollower interface {
	FollowLevel() (done func())
	CallLevelPort(ctx context.Context, call func(ctx context.Context) error) error
}

// ColorTemperatureCoupling is the ColorControl cluster a LevelControl
// server under the engine moves along with the level
// (light.ColorControlServer implements it).
//
// Both methods are called while the level command, or the step, holds its turn.
// A [LevelFollower] tells its listeners what the two methods changed after the
// level.
type ColorTemperatureCoupling interface {
	// SyncColorTemperatureWithLevel moves the colour temperature to the
	// value level maps to (matter.js
	// ColorControlServer.syncColorTemperatureWithLevel).
	SyncColorTemperatureWithLevel(ctx context.Context, level uint8) error
	// ReportColorTemperatureNow reports the colour temperature's held
	// value at once, at the end of the level's transition the colour
	// temperature moves with (matter.js ColorControl
	// transitions.reportNow("colorTemperatureMireds"), Transitions.ts
	// reportNow :232-236 at 2fc8945be). It must not call back into the
	// LevelControl server.
	ReportColorTemperatureNow()
}

// coupling is what one transition couples to (matter.js
// LevelControlServer CouplingParticipant).
type coupling struct {
	// turnsOff: a "with On/Off" command whose transition ends at the
	// minimum switches the device off once the level is there.
	turnsOff bool
	// colorTemperature: the colour temperature follows the level.
	colorTemperature bool
}

// initEngine sets up the engine; manage makes its transitions gradual
// (matter.js managedTransitionTimeHandling — [PortConfig.Transitions] always
// manages, [New] as its configuration says). matter.js
// LevelControlServer #initializeTransitions: CurrentLevel between MinLevel
// and MaxLevel, RemainingTime reported by hand.
//
// follows (the OO feature) makes the server react to the On/Off cluster's
// changes ([Server.followOnOff]), as matter.js sets the reaction up only
// with OO (LevelControlServer.ts:144-146 at 2fc8945be).
func (s *Server) initEngine(cfg Transitions, manage, follows bool) {
	s.onOff, s.ct, s.manages, s.clock = cfg.OnOff, cfg.ColorTemperature, manage, clock.Or(cfg.Clock)
	defer func() {
		if n, ok := s.onOff.(contract.AttributeChangeNotifier); ok && n != nil && follows {
			s.followOnOff(n)
		}
	}()
	// The host's clock, not the engine's: a report the quieter defers runs with
	// no operation of the engine and tells itself.
	s.quiet = &cluster.Quieter{Report: func(ctx context.Context) {
		s.changes.ReportFrom(ctx, contract.Origin(s.levelOrigin.Load()), lvldef.AttrCurrentLevel) //nolint:gosec // only an Origin is stored
	}, Clock: cfg.Clock}
	s.engine = transition.New(transition.Config{
		Manage:       manage,
		StepInterval: cfg.StepInterval,
		Clock:        tellingClock{s.clock, s.operation},
		Properties: []transition.Property{
			{Attribute: lvldef.AttrCurrentLevel, Min: float64(s.minLevel()), Max: float64(lvldef.LevelMax)},
		},
		Read:  s.readLevel,
		Apply: s.applyLevel,
		// Each change of RemainingTime is reported once; the bridge
		// advances the cluster's DataVersion for the report (bridge
		// quieterChanged), as matter.js
		// packages/node/src/behavior/internal/ServerBehaviorBacking.ts:261-264
		// at 2fc8945be (the quiet observer runs advanceVersionFor before it
		// broadcasts), Datasource.ts:845-854 (advanceVersionFor advances
		// for a dynamic property) and
		// packages/node/src/behaviors/level-control/LevelControlServer.ts:932-948
		// (remainingTime is served from Val.properties, a dynamic property,
		// when the attribute is supported).
		RemainingTimeChanged: func() {
			if s.lighting {
				ctx := s.stepContext()
				// A call, so that the report of the level queued before it, a call
				// as well, goes out first.
				s.queue(func(st *cluster.Storing) {
					st.Then(func() { s.changes.NotifyUnstated(ctx, contract.OriginCommand, lvldef.AttrRemainingTime) })
				})
			}
		},
		// Behind the change it reports, which waits in the queue.
		Settled: func(datatype.AttributeID) { s.queue(func(st *cluster.Storing) { st.Then(s.quiet.EmitNow) }) },
	})
	if s.src != nil {
		s.level, s.levelKnown = s.src.CurrentLevel(context.Background()) // no request: construction
	}
}

// queue lets add queue what an operation of the engine tells. It delivers
// nothing: the listeners run once the operation let go of the engine and the
// command of [Server.cmd] ([Server.operation]), which a command of theirs takes.
func (s *Server) queue(add func(st *cluster.Storing)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	add(s.changes.Locked(&s.mu))
}

// tellQueued tells what is queued, unless an operation runs or another goroutine
// is telling.
func (s *Server) tellQueued() { s.changes.Lock(&s.mu).Unlock() }

// operation begins an operation of the engine, or one handed to the port. The
// returned function, called once the engine and [Server.cmd] are free, tells what
// changed since here and in the clusters that move with the level: the level, the
// On/Off cluster, the colour temperature. onFirst puts the On/Off cluster ahead
// of the level.
//
// A command that switches the device on writes OnOff before the level, one that
// ends at the minimum and the colour temperature follow it in the commit of the
// level, and matter.js tells the clusters of a transaction in the order of their
// first writes (packages/node/src/behaviors/level-control/LevelControlServer.ts:617-619,
// :722-765 #coupleOnCommit, packages/node/src/behavior/state/managed/Datasource.ts:1554-1558
// #startWrite at 2fc8945be).
func (s *Server) operation() (tell func(onFirst bool)) {
	level, onOff, colour := s.changes.PauseChanges(), followLevel(s.coupledOnOff()), followLevel(s.ct)
	return func(onFirst bool) {
		if onFirst {
			onOff()
			level()
		} else {
			level()
			onOff()
		}
		colour()
	}
}

// followLevel asks coupled, when it is a [LevelFollower], to tell nothing until
// done is called.
func followLevel(coupled any) (done func()) {
	if f, ok := coupled.(LevelFollower); ok {
		return f.FollowLevel()
	}
	return func() {}
}

// callPort calls a host's port of the operation ([Server.operation]) with none of
// the clusters it pauses waiting for it ([cluster.AttributeChanges.CallPort]).
func (s *Server) callPort(ctx context.Context, call func(ctx context.Context) error) error {
	return s.changes.CallPort(ctx, func(ctx context.Context) error {
		return callLevelPort(ctx, s.coupledOnOff(), func(ctx context.Context) error {
			return callLevelPort(ctx, s.ct, call)
		})
	})
}

// callLevelPort is call through coupled, when it is a [LevelFollower].
func callLevelPort(ctx context.Context, coupled any, call func(ctx context.Context) error) error {
	if f, ok := coupled.(LevelFollower); ok {
		return f.CallLevelPort(ctx, call)
	}
	return call(ctx)
}

// coupledOnOff is what a level command switches on and off: the engine's cluster, or a
// [NativeSource]'s on the hand-off path; nil for none.
func (s *Server) coupledOnOff() OnOff {
	if n, ok := s.src.(nativeDriven); ok {
		return n.onOff
	}
	return s.onOff
}

// command takes the turn of a command the engine runs, waiting until ctx ends at
// most. done gives it back and then tells what the command changed.
func (s *Server) command(ctx context.Context) (done func(), err error) {
	if err := s.cmd.LockContext(ctx); err != nil {
		return nil, fmt.Errorf("levelcontrol: waiting for the running command: %w", err)
	}
	tell, on := s.operation(), s.switchesOn()
	return func() {
		onFirst := on()
		s.cmd.Unlock()
		tell(onFirst)
	}, nil
}

// switchesOn returns a function that reports whether the coupled On/Off cluster
// went on since here.
func (s *Server) switchesOn() func() bool {
	onOff := s.coupledOnOff()
	if onOff == nil || onOff.OnOff() {
		return func() bool { return false }
	}
	return onOff.OnOff
}

// handOff runs a command of the hand-off path: call hands it to the port, and the
// change of the level it made is the command's, as is one the host's notifier
// reports while it runs.
func (s *Server) handOff(ctx context.Context, call func(ctx context.Context) error) error {
	tell, on := s.operation(), s.switchesOn()
	defer func() { tell(on()) }()
	if err := s.asCommand(func() error { return s.callPort(ctx, call) }); err != nil {
		return err
	}
	s.noteLevel(ctx, nil, contract.OriginCommand, nil)
	return nil
}

// asCommand runs call, which hands a command to the port: a change the host's notifier
// reports meanwhile is the command's ([Server.forwarding]).
func (s *Server) asCommand(call func() error) error {
	s.forwarding.Add(1)
	defer s.forwarding.Add(-1)
	return call()
}

// tellingClock is the engine's clock: a step is an operation, which tells what it
// changed once it has let go of the engine.
type tellingClock struct {
	clock.Clock
	operation func() (tell func(onFirst bool))
}

// AfterFunc implements [clock.Clock].
func (c tellingClock) AfterFunc(d time.Duration, f func()) clock.Timer {
	return c.Clock.AfterFunc(d, func() {
		defer c.operation()(false)
		f()
	})
}

// remainingTime is RemainingTime: the engine's, 0 on the hand-off path.
func (s *Server) remainingTime() uint16 {
	if s.engine == nil {
		return 0
	}
	return uint16(min(s.engine.RemainingTime(), math.MaxUint16)) //nolint:gosec // bounded by MaxUint16
}

// readLevel is the engine's view of CurrentLevel.
func (s *Server) readLevel(datatype.AttributeID) (float64, bool) {
	if s.src == nil {
		return 0, false
	}
	level, known := s.src.CurrentLevel(s.stepContext())
	return float64(level), known
}

// applyLevel hands the engine's level to the host as an immediate
// MoveToLevel that executes whatever the On/Off state — the engine gated
// the command already — then reports the change and couples, under the
// values of the call that started the transition ([Server.stepContext]).
func (s *Server) applyLevel(changes []transition.Change) error {
	ctx := s.stepContext()
	if s.held != nil {
		for _, c := range changes {
			level := uint8(c.Value) //nolint:gosec // the engine keeps the value between MinLevel and MaxLevel
			if s.writer == nil {
				s.noteLevel(ctx, nil, contract.OriginCommand, func() { s.held.setLevel(&level) })
				continue
			}
			s.mu.Lock()
			c := s.coupling
			if level == s.minLevel() { // the switch is asked for with the level
				s.coupling.turnsOff = false
			}
			s.mu.Unlock()
			if err := s.handLevel(ctx, level, c, false); err != nil {
				return err
			}
		}
		return s.commit(ctx)
	}
	err := s.asCommand(func() error {
		for _, c := range changes {
			if err := s.callPort(ctx, func(ctx context.Context) error {
				return s.src.MoveToLevel(ctx, lvldef.MoveToLevelRequest{
					Level: uint8(c.Value), TransitionTime: spec.Nullable[uint16]{}, //nolint:gosec // the engine keeps the value between MinLevel and MaxLevel
					OptionsMask: lvldef.OptionsExecuteIfOff, OptionsOverride: lvldef.OptionsExecuteIfOff,
				})
			}); err != nil {
				return fmt.Errorf("levelcontrol: apply level %v: %w", c.Value, err)
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	s.noteLevel(ctx, nil, contract.OriginCommand, nil)
	return s.commit(ctx)
}

// handLevel has the host consent to a level of the engine and stores it then; an
// error leaves the level, and OnOff, as they were. The [lvldef.LevelWriter] is
// asked, and where turnsOn and the device is off, the On/Off cluster with it
// ([Server.switchOnWith]). At the minimum of a command that switches the device
// off (c), the switch is what the host is asked for, before the level is stored, and
// the writer is left out, on a light that is off as well: the host would be told
// "on at the minimum" ahead of "off".
//
// A level the host sets meanwhile, other than this one, stands, as a colour
// does that is set while the colour writer runs.
func (s *Server) handLevel(ctx context.Context, level uint8, c coupling, turnsOn bool) error {
	at, _ := s.held.handOver(level)
	defer s.held.drop()
	ask := func(ctx context.Context) error {
		// Again, for the switch ahead of it may have moved the level.
		var differs bool
		if at, differs = s.held.handOver(level); !differs {
			return nil
		}
		return s.writer.SetCurrentLevel(ctx, level)
	}
	var err error
	switch {
	case c.turnsOff && level == s.minLevel():
		if s.onOff.OnOff() {
			err = s.switchOnOff(ctx, false)
		}
	case turnsOn && !s.onOff.OnOff():
		// A level the device comes on at is not the command's.
		s.held.drop()
		err = s.switchOnWith(ctx, ask)
	default:
		err = s.callPort(ctx, ask)
	}
	if err != nil {
		return fmt.Errorf("levelcontrol: apply level %d: %w", level, err)
	}
	s.noteLevel(ctx, nil, contract.OriginCommand, func() { s.held.take(at, level) })
	return nil
}

// noteLevel is the one place a change of CurrentLevel is reported,
// whoever made it: a command — at once or a transition's step —, the
// host's Set, the OnOff coupling, the device's own change through the
// host's notifier, and on the hand-off path what the host's port moved.
// The change listeners see it at once, from origin, as every observer of
// matter.js's currentLevel$Changed does (#noteIfChanged queues it for a
// state write that changed the value, Datasource.ts:1702-1708, and
// postCommit emits it, :1510-1525, at 2fc8945be; Events.ts:269-296
// QuietEvent is an
// OnlineEvent whose own observers are not throttled). Under the engine
// the wire report follows the quieter rules of the "Q" quality (matter.js
// QuietEvent's QuietObservable, ServerBehaviorBacking.ts:258-266): at
// once from or to null and otherwise at most once a second, the end of a
// transition flushing the last value — a report the quieter defers
// carries the origin of the last change before it. On the hand-off path
// the host's own notifier is the wire's ([Server.OnMatterValueChanged]).
// The server keeps no DataVersion: the dispatcher reports the endpoint's,
// which the bridge advances for the changes reported here.
//
// store, when it is not nil, stores the level of a held server; the change then
// states the level it replaced and the new one. Over a host's port it states the
// level the port answered and no old one: the port may have moved unseen.
//
// tx is the host set the change is a part of (internal/changetx), nil
// outside one: inside one the change is told when the set closes tx, and
// the throttle runs after it. Outside one the caller tells it
// ([Server.tellQueued]) or ends the operation that does.
//
// ctx is the change's context: the source is read and the change told
// under it.
func (s *Server) noteLevel(ctx context.Context, tx *changetx.Tx, origin contract.Origin, store func()) {
	// The store, the read and the compare are one step, so an older reading
	// is never kept after a newer one: the host's notifier, the engine's
	// step and a command observe concurrently.
	s.observe.Lock()
	defer s.observe.Unlock()
	if store != nil {
		store()
	}
	level, known := s.src.CurrentLevel(ctx)
	s.mu.Lock()
	old, wasKnown := s.level, s.levelKnown
	s.level, s.levelKnown = level, known
	s.mu.Unlock()
	if known == wasKnown && (!known || level == old) {
		return
	}
	change := contract.AttributeValue{ID: lvldef.AttrCurrentLevel, HasOld: s.held != nil}
	change.New, _ = nullableLevel(level, known)
	if change.HasOld {
		change.Old, _ = nullableLevel(old, wasKnown)
	}
	hold := s.changes.Locked
	if tx != nil {
		hold = tx.Locked
	}
	st := hold(&s.observe)
	st.ChangedValues(ctx, origin, []contract.AttributeValue{change})
	if s.quiet != nil {
		st.Then(func() {
			s.levelOrigin.Store(uint32(origin))
			s.quiet.Changed(ctx, !wasKnown, !known)
		})
	}
}

// observeLevel is [Server.noteLevel] of a level the port has, told at once unless
// an operation runs: the operation then tells it at its end, or while a port of it
// runs somebody else does ([Server.callPort]).
func (s *Server) observeLevel(ctx context.Context, origin contract.Origin) {
	s.noteLevel(ctx, nil, origin, nil)
	s.tellQueued()
}

// sourceOrigin is the origin of a change the host's notifier reports: a
// command's while one is handed to the port — forwarded on the hand-off
// path, or a level the engine applies —, the host's own otherwise: the
// device moved.
func (s *Server) sourceOrigin() contract.Origin {
	if s.forwarding.Load() > 0 {
		return contract.OriginCommand
	}
	return contract.OriginHostSet
}

// OnAttributeChange implements [contract.AttributeChangeNotifier]: every
// change at once — CurrentLevel whoever moved it ([Server.observeLevel]),
// Options, OnLevel and StartUpCurrentLevel, and under the engine
// RemainingTime when matter.js's #updateRemainingTime would report it.
// While a listener is registered the server follows the host's own change
// notification, so a level the device changed by itself is reported too.
// cb gets the change's context, its cancellation stripped.
func (s *Server) OnAttributeChange(cb func(ctx context.Context, change contract.Change)) (unsubscribe func()) {
	return s.listen(s.changes.OnAttributeChange(cb))
}

// SettleChanges implements [contract.ChangeSettler].
func (s *Server) SettleChanges(ctx context.Context) { s.changes.SettleChanges(ctx) }

// OnAttributeReport implements [contract.AttributeReportNotifier]: what
// goes on the wire — CurrentLevel under the engine by the quieter rules of
// its "Q" quality, every other change at once. On the hand-off path
// CurrentLevel is not reported here: the host's notifier reports it
// ([Server.OnMatterValueChanged]). cb gets the reported change's context,
// its cancellation stripped.
func (s *Server) OnAttributeReport(cb func(ctx context.Context, change contract.Change)) (unsubscribe func()) {
	return s.listen(s.changes.OnAttributeReport(cb))
}

// listen counts a listener whose unsubscribe is unsub: while there is one,
// the server follows the host's notifier ([Server.observeLevel]).
func (s *Server) listen(unsub func()) (unsubscribe func()) {
	if s.src == nil {
		return unsub
	}
	s.mu.Lock()
	s.listeners++
	s.mu.Unlock()
	s.reconcileHost()
	var once sync.Once
	return func() {
		once.Do(func() {
			unsub()
			s.mu.Lock()
			s.listeners--
			s.mu.Unlock()
			s.reconcileHost()
		})
	}
}

// The description's SelfReported implements
// [contract.ClusterDescription]: under the engine the server
// reports CurrentLevel and RemainingTime itself.
func (s *Server) describeSelfReported() []datatype.AttributeID {
	if s.engine == nil {
		return nil
	}
	if s.lighting {
		return []datatype.AttributeID{lvldef.AttrCurrentLevel, lvldef.AttrRemainingTime}
	}
	return []datatype.AttributeID{lvldef.AttrCurrentLevel}
}

// MatterClose implements [contract.Lifecycle]: a transition stops
// where it is, and a CurrentLevel report the quieter holds back is dropped
// with its timer, both without a report, so no timer of the server
// outlives it. Mirrors matter.js
// packages/node/src/behaviors/level-control/LevelControlServer.ts:888-893
// at 2fc8945be ([Symbol.asyncDispose] closes the transitions) and
// packages/general/src/util/Observable.ts:806-815, :1276-1280 (disposing
// the behavior's events disposes each QuietObservable, which stops its
// "delayed emit" timer, #stop :1309-1314). The quieter stays usable: a
// later command reports by its rules again.
//
// The server no longer listens to a host's own On/Off port.
//
// It waits for a running step or command, which may wait for the host, until
// ctx ends at most. It then returns ctx's error, and the transition stops with
// that operation's end.
func (s *Server) MatterClose(ctx context.Context) error {
	s.unfollowHostOnOff()
	// On the hand-off path the module's own NativeSource owes a switch-off
	// with a deadline of its own; it is dropped as well.
	if q, ok := s.src.(interface{ quiesce() }); ok {
		q.quiesce()
	}
	if s.engine == nil {
		return nil
	}
	err := s.engine.Close(ctx)
	// At once, whatever listener keeps the queue, and behind the changes that are
	// not told yet, which would arm it again.
	s.quiet.Stop()
	st := s.changes.Lock(&s.mu)
	st.Then(s.quiet.Stop)
	st.Unlock()
	if err != nil {
		return fmt.Errorf("levelcontrol: close behind a running operation: %w", err)
	}
	return nil
}

// MatterStart implements [contract.Lifecycle]: the server follows a host's own On/Off
// port again after a MatterClose. It arms nothing else ahead; the work MatterClose
// ends starts with the command or report that needs it.
func (s *Server) MatterStart(context.Context) error {
	s.followHostOnOff()
	return nil
}

// effectiveOptions is matter.js #calculateEffectiveOptions: per bit, a set
// OptionsMask bit takes OptionsOverride's, a clear one the Options
// attribute's; CoupleColorTempToLevel only under Lighting. ExecuteIfOff is
// taken whatever the features — the gate follows the On/Off cluster's
// presence, not the OO feature ([Server.executes]) — so an override is
// honoured on a featureless LevelControl beside an On/Off cluster (a
// Speaker). [Server.optionsMask] stays the Options attribute's
// conformance, not this. Options is read under ctx. Mirrors matter.js
// packages/node/src/behaviors/level-control/LevelControlServer.ts:846-863
// at 2fc8945be (#calculateEffectiveOptions, #optionsAllowExecution).
func (s *Server) effectiveOptions(ctx context.Context, mask, override uint8) uint8 {
	eff := ((s.src.Options(ctx) &^ mask) | (override & mask)) & (OptionExecuteIfOff | OptionCoupleColorTempToLevel)
	if !s.lighting {
		eff &^= OptionCoupleColorTempToLevel
	}
	return eff
}

// executes is matter.js #optionsAllowExecution.
func (s *Server) executes(options uint8) bool {
	return options&OptionExecuteIfOff != 0 || s.onOff == nil || s.onOff.OnOff()
}

// currentLevel is matter.js's currentLevel getter: a null CurrentLevel
// cannot be operated on (Status.Failure). The level is read under ctx.
func (s *Server) currentLevel(ctx context.Context) (uint8, error) {
	level, known := s.src.CurrentLevel(ctx)
	if !known {
		return 0, spec.Errorf(contract.StatusFailure, "levelcontrol: CurrentLevel is null")
	}
	return level, nil
}

// runMoveToLevel is matter.js moveToLevel / moveToLevelWithOnOff and
// moveToLevelLogic: the level cropped to MinLevel..MaxLevel, a rate from
// TransitionTime (none for a null or zero one; [Server.transitionTimeOr] has
// filled in OnOffTransitionTime), and the plain command gated by ExecuteIfOff.
func (s *Server) runMoveToLevel(ctx context.Context, req lvldef.MoveToLevelRequest, withOnOff bool) error {
	done, err := s.command(ctx)
	if err != nil {
		return err
	}
	defer done()
	options := s.effectiveOptions(ctx, uint8(req.OptionsMask), uint8(req.OptionsOverride))
	if !withOnOff && !s.executes(options) {
		return nil
	}
	level := float64(min(max(req.Level, s.minLevel()), lvldef.LevelMax))
	var rateFrom func(current float64) float64
	if tt := req.TransitionTime; !tt.Null && tt.Value != 0 {
		tenths := float64(tt.Value)
		rateFrom = func(current float64) float64 { return (level - current) / tenths * 10 }
	}
	return s.transitionAndInvalidate(ctx, level, 0, rateFrom, withOnOff, options)
}

// runMove is matter.js move / moveWithOnOff and moveLogic: towards the
// bound in the direction of MoveMode at Rate per second, at once for a
// null Rate ([Server.moveRateOr] has filled in DefaultMoveRate). The zero Rate
// was refused before.
func (s *Server) runMove(ctx context.Context, req lvldef.MoveRequest, withOnOff bool) error {
	done, err := s.command(ctx)
	if err != nil {
		return err
	}
	defer done()
	options := s.effectiveOptions(ctx, uint8(req.OptionsMask), uint8(req.OptionsOverride))
	if !withOnOff && !s.executes(options) {
		return nil
	}
	target, sign := math.Inf(1), 1.0
	if req.MoveMode == lvldef.MoveModeDown {
		target, sign = math.Inf(-1), -1
	}
	// A null Rate is the rate 0, which the engine applies at once.
	var rate float64
	if !req.Rate.Null {
		rate = float64(req.Rate.Value) * sign
	}
	return s.transitionAndInvalidate(ctx, target, rate, nil, withOnOff, options)
}

// runStep is matter.js step / stepWithOnOff and stepLogic: StepSize from
// the current level, over TransitionTime (at once for a null one, or a
// zero one, whose rate is infinite).
func (s *Server) runStep(ctx context.Context, req lvldef.StepRequest, withOnOff bool) error {
	done, err := s.command(ctx)
	if err != nil {
		return err
	}
	defer done()
	options := s.effectiveOptions(ctx, uint8(req.OptionsMask), uint8(req.OptionsOverride))
	if !withOnOff && !s.executes(options) {
		return nil
	}
	sign := 1.0
	if req.StepMode == lvldef.StepModeDown {
		sign = -1
	}
	current, err := s.currentLevel(ctx)
	if err != nil {
		return err
	}
	var rate float64
	if tt := req.TransitionTime; !tt.Null {
		rate = float64(req.StepSize) / float64(tt.Value) * 10 * sign
	}
	return s.transitionAndInvalidate(ctx, float64(current)+float64(req.StepSize)*sign, rate, nil, withOnOff, options)
}

// runStop is matter.js stop / stopWithOnOff and stopLogic: the transition
// ends where it is and RemainingTime reports 0. Only the plain Stop is
// gated by ExecuteIfOff. The RemainingTime the cancel reports is told
// under ctx, the command's.
func (s *Server) runStop(ctx context.Context, req lvldef.StopRequest, withOnOff bool) error {
	done, err := s.command(ctx)
	if err != nil {
		return err
	}
	defer done()
	if !withOnOff && !s.executes(s.effectiveOptions(ctx, uint8(req.OptionsMask), uint8(req.OptionsOverride))) {
		return nil
	}
	s.stepCtx.Store(&armedContext{ctx: hostcall.Enter(ctx)})
	s.engine.CancelAll()
	s.invalidateScenes()
	return nil
}

// transitionAndInvalidate is [Server.transition] for a command past its
// ExecuteIfOff gate, which then ends the current scene. matter.js
// invalidates before the logic runs (LevelControlServer.ts:306, :323,
// moveToLevelLogic :404, :425, :441, :499, :520 at 2fc8945be), inside the
// command's transaction,
// which a failing command rolls back
// (packages/protocol/src/action/server/CommandInvokeResponse.ts:515-522):
// the scene ends when the command succeeds.
func (s *Server) transitionAndInvalidate(ctx context.Context, target, rate float64, rateFrom func(current float64) float64, withOnOff bool, options uint8) error {
	if err := s.transition(ctx, target, rate, rateFrom, withOnOff, options); err != nil {
		return err
	}
	s.invalidateScenes()
	return nil
}

// transition is matter.js LevelControlServer.transition: couple first —
// a "with On/Off" command towards a level above the minimum switches the
// device on, once; the switch is the command's own, to which no OnLevel
// is applied (#reactToOnOffChange, LevelControlServer.ts:279-282 at
// 2fc8945be; [Server.couple]) — then derive the rate
// from the level that leaves, start the engine, and couple what the level
// arrived at. Every step of the transition records its coupling again
// but switches nothing ([Server.stepCouple]). rate is a
// constant rate (Move, Step; 0 applies at once); rateFrom, when set,
// derives it from the current level (MoveToLevel).
func (s *Server) transition(ctx context.Context, target, rate float64, rateFrom func(current float64) float64, withOnOff bool, options uint8) error {
	t := transition.Transition{Attribute: lvldef.AttrCurrentLevel, Rate: rate, RateFrom: rateFrom, Target: target}
	if s.couplesColorTemperature(options) {
		// The coupled colour temperature reports when the level's transition
		// ends (matter.js transition's onEnd → ColorControl
		// transitions.reportNow("colorTemperatureMireds"),
		// LevelControlServer.ts:637-642).
		t.OnEnd = s.ct.ReportColorTemperatureNow
	}
	if s.writer != nil {
		c := s.couplingOf(withOnOff, options, target)
		return s.transitionWritten(ctx, t, c, withOnOff && s.onOff != nil && !c.turnsOff)
	}
	gen := s.nextCoupling()
	if err := s.couple(ctx, gen, withOnOff, options, target); err != nil {
		return err
	}
	// A rate derived from the level (MoveToLevel, a scene recall) is not
	// derived while CurrentLevel is null: the level is then set at once.
	// Mirrors matter.js
	// packages/node/src/behaviors/level-control/LevelControlServer.ts:622-625
	// at 2fc8945be (`changePerS = currentLevel === null ? undefined :
	// changePerS(currentLevel)`); the engine keeps the rate 0 for an
	// unknown value (transition.Transition.RateFrom), which applies the
	// target at once. The rate is computed from the value the engine reads
	// under its lock, as matter.js reads and starts in one synchronous
	// handler.
	s.stepCtx.Store(&armedContext{ctx: hostcall.Enter(ctx)})
	t.OnStep = func(float64) { s.stepCouple(gen, withOnOff, options, target) }
	if err := s.engine.Start(t); err != nil {
		return err
	}
	return s.commit(ctx)
}

// transitionWritten is [Server.transition] of t for a server whose levels a writer
// may refuse. What the command couples to, c, and its switching on, turnsOn, are its
// own until its level is accepted: a transition that runs goes on, with its own
// coupling, when the host refuses the command or panics. A level applied at once is
// asked for together with the On, under the command's context; a transition over time
// switches the device on first, as it is answered before its first step.
func (s *Server) transitionWritten(ctx context.Context, t transition.Transition, c coupling, turnsOn bool) error {
	if turnsOn && !s.atOnce(ctx, t.Rate, t.RateFrom) {
		if err := s.turnOnForLevel(ctx); err != nil {
			return err
		}
		turnsOn = false
	}
	recorded, taken := false, false // recorded: under s.mu
	record := func(c coupling) {
		s.mu.Lock()
		s.coupling, recorded = c, true
		s.mu.Unlock()
	}
	t.OnStep = func(float64) { record(c) }
	var coupled error
	t.Take = func(value float64) error {
		level := uint8(value) //nolint:gosec // the engine keeps the value between MinLevel and MaxLevel
		if err := s.handLevel(ctx, level, c, turnsOn); err != nil {
			return err
		}
		taken = true
		followed := c
		followed.turnsOff = c.turnsOff && level != s.minLevel()
		record(followed)
		// The level stands from here on: a colour temperature that is refused is the
		// command's answer, not the transition's.
		coupled = s.commit(ctx)
		return nil
	}
	own, started := &armedContext{ctx: hostcall.Enter(ctx)}, false
	former := s.stepCtx.Swap(own)
	defer func() {
		if !started { // unless an Off that came meanwhile set its own
			s.stepCtx.CompareAndSwap(own, former)
		}
	}()
	if err := s.engine.Start(t); err != nil {
		return err
	}
	started = true
	if taken {
		return coupled
	}
	s.mu.Lock()
	if !recorded { // no step ran yet
		s.coupling = c
	}
	s.mu.Unlock()
	return s.commit(ctx)
}

// atOnce reports whether the engine applies the target of a transition before
// [transition.Engine.Start] returns, by the rate of the transition.
func (s *Server) atOnce(ctx context.Context, rate float64, rateFrom func(current float64) float64) bool {
	if !s.manages {
		return true
	}
	if rateFrom != nil {
		_, known := s.src.CurrentLevel(ctx)
		return !known
	}
	return rate == 0 || math.IsInf(rate, 0) || math.IsNaN(rate)
}

// nextCoupling starts a command's coupling: the generation its
// transition records its coupling under ([Server.couple]).
func (s *Server) nextCoupling() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.couplingGen++
	return s.couplingGen
}

// stepCouple records what a step couples to, as [Server.couple] does, but
// switches nothing: the command's own couple has done that before the first
// step (matter.js transition's onStep, LevelControlServer.ts:617-619,
// :661-693 at 2fc8945be).
func (s *Server) stepCouple(gen uint64, withOnOff bool, options uint8, target float64) {
	c := s.couplingOf(withOnOff, options, target)
	s.mu.Lock()
	defer s.mu.Unlock()
	if gen == s.couplingGen {
		s.coupling = c
	}
}

// couplingOf is what a level change couples to (matter.js couple,
// LevelControlServer.ts:661-694 at 2fc8945be): the On/Off cluster for a
// "with On/Off" command whenever the endpoint has one, also without the OO
// feature (#couplesOnOff :833-835), turned off where the cropped target is
// the minimum; the colour temperature under Lighting with
// CoupleColorTempToLevel.
func (s *Server) couplingOf(withOnOff bool, options uint8, target float64) coupling {
	coupleOnOff := withOnOff && s.onOff != nil
	return coupling{
		turnsOff:         coupleOnOff && min(max(target, float64(s.minLevel())), float64(lvldef.LevelMax)) <= float64(s.minLevel()),
		colorTemperature: s.couplesColorTemperature(options),
	}
}

// couplesColorTemperature is matter.js #couplesColorTemperature.
func (s *Server) couplesColorTemperature(options uint8) bool {
	return s.lighting && options&OptionCoupleColorTempToLevel != 0 && s.ct != nil
}

// couple is matter.js LevelControlServer.couple followed by
// #turnOnForLevel (transition, LevelControlServer.ts:612-619 at
// 2fc8945be): it records what the transition couples to and switches the
// device on, once, for a "with On/Off" command whose transition does not
// end at the minimum (#turnOnForLevel :703-716). The switch is the level
// command's own: OnLevel is not applied to it ([Server.followOnOff]), so
// the transition starts from CurrentLevel. gen is the command's
// [Server.nextCoupling]: a step of a transition a newer command replaced
// records nothing, so the coupling the newer command's immediate level
// commits with is its own.
func (s *Server) couple(ctx context.Context, gen uint64, withOnOff bool, options uint8, target float64) error {
	c := s.couplingOf(withOnOff, options, target)
	s.mu.Lock()
	if gen == s.couplingGen {
		s.coupling = c
	}
	s.mu.Unlock()
	if withOnOff && s.onOff != nil && !c.turnsOff {
		return s.turnOnForLevel(ctx)
	}
	return nil
}

// turnOnForLevel switches a device that is off on ahead of the transition. Moving
// towards on takes effect at once, which the CHIP tests require (matter.js
// #turnOnForLevel).
func (s *Server) turnOnForLevel(ctx context.Context) error {
	if s.onOff.OnOff() {
		return nil
	}
	if err := s.switchOnOff(ctx, true); err != nil {
		return fmt.Errorf("levelcontrol: switch on: %w", err)
	}
	s.noteLevel(ctx, nil, contract.OriginCommand, nil)
	return nil
}

// switchOnWith switches the device on and asks the host for the level as a part of
// it: a refused level leaves the On/Off cluster as it was, also where the writer
// panics or ctx ends meanwhile. The module's OnOff server asks before it stores the
// On ([onoffseam.Then]). Any other is switched off again, by its SetOnOff; where that
// fails, or has not returned after [onoffseam.TakeBackLimit], the device stays on, and
// the answer is the refusal of the level in both.
func (s *Server) switchOnWith(ctx context.Context, ask func(ctx context.Context) error) error {
	onCtx, then := onoffseam.WithThen(ctx, ask)
	if err := s.switchOnOff(onCtx, true); err != nil {
		return fmt.Errorf("levelcontrol: switch on: %w", err)
	}
	if then.Asked() {
		return nil
	}
	err := observe.Caught(func() error { return s.callPort(ctx, ask) })
	if err == nil {
		return nil
	}
	if back := onoffseam.TakeBack(ctx, s.clock, func(ctx context.Context) error { return s.switchOnOff(ctx, false) }); back != nil {
		err = onoffseam.Stays(err, back)
	}
	observe.Raise(err)
	return err
}

// switchOnOff is a level command's switch of the On/Off cluster (matter.js
// #expectOnOffChange then OnOffServer.on() / off(),
// LevelControlServer.ts:715-716, :755-756, :763-765 at 2fc8945be): the
// change it causes is the command's, which the reaction to the On/Off
// cluster skips ([Server.followOnOff]). matter.js scopes that to the
// command's transaction; here it is the change stored with s as its author
// ([onoffseam.WithAuthor]), or, over a port that names none, the change
// towards on while the call runs.
func (s *Server) switchOnOff(ctx context.Context, on bool) error {
	i := switchIndex(on)
	s.levelSwitch[i].Add(1)
	defer s.levelSwitch[i].Add(-1)
	return s.callPort(onoffseam.WithAuthor(ctx, s), func(ctx context.Context) error { return s.onOff.SetOnOff(ctx, on) })
}

// switchIndex is the index of a switch towards on in [Server.levelSwitch].
func switchIndex(on bool) int {
	if on {
		return 1
	}
	return 0
}

// commit is matter.js #coupleOnCommit: the device switches off once a
// transition that turns it off has reached the minimum, and the colour
// temperature follows the level. It reads the running transition's
// coupling ([Server.coupling]), which both callers share — a transition
// applied at once commits from its step ([Server.applyLevel]) and again
// from [Server.transition] — and consumes turnsOff at the minimum, so the
// host's SetOnOff(false) is called at most once even when it leaves OnOff
// true (a device that reports the switch by feedback). Mirrors matter.js
// #turnOffAtMinLevel, which clears coupling.turnsOff before it calls
// off() (packages/node/src/behaviors/level-control/LevelControlServer.ts:744-757
// at 2fc8945be; doc :738-741, "at most once per transaction").
func (s *Server) commit(ctx context.Context) error {
	level, known := s.src.CurrentLevel(ctx)
	if !known {
		return nil
	}
	// Once for the whole commit: while the host switches, another command may record
	// what it couples to.
	s.mu.Lock()
	c := s.coupling
	turnsOff := c.turnsOff && level == s.minLevel()
	if turnsOff {
		s.coupling.turnsOff = false
	}
	s.mu.Unlock()
	if turnsOff && s.onOff.OnOff() {
		if err := s.switchOnOff(ctx, false); err != nil {
			return fmt.Errorf("levelcontrol: switch off: %w", err)
		}
	}
	if c.colorTemperature {
		if err := s.callPort(ctx, func(ctx context.Context) error { return s.ct.SyncColorTemperatureWithLevel(ctx, level) }); err != nil {
			return fmt.Errorf("levelcontrol: couple colour temperature: %w", err)
		}
	}
	return nil
}

// armedContext is the context a transition's steps run under.
type armedContext struct{ ctx context.Context }

// stepContext is the context the engine's steps hand the host: the values
// of the call that started the transition — the host's handler context
// among them (node.Config.HandlerContext, issue 810), so a step a
// controller's command started does not reach the host context-less —
// entered (hostcall.Enter), since the steps outlive it: none of the
// request's own values. context.Background() before any transition
// started: no request has armed one.
func (s *Server) stepContext() context.Context {
	if a := s.stepCtx.Load(); a != nil {
		return a.ctx
	}
	return context.Background()
}
