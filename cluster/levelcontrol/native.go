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

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/hostcall"
	"thingfabric.dev/go-fabric/internal/observe"
	"thingfabric.dev/go-fabric/internal/onoffseam"
)

// Parts of this file are ported from matter.js:
//   - packages/node/src/behaviors/level-control/LevelControlServer.ts: the error text of a level that is null.

// NativeConfig carries the construction parameters of [NewNativeSource].
type NativeConfig struct {
	// Lighting matches the [lvldef.FeatureLighting] of the server the source is
	// handed to: MinLevel is then 1, otherwise 0 (matter.js
	// LevelControlServer.ts:89-91).
	Lighting bool
	// Options and OnLevel are the attribute values the source starts with
	// — the host's persisted ones. A nil OnLevel is null.
	Options uint8
	OnLevel *uint8
	// Persist, when non-nil, receives the Options and OnLevel a write
	// would leave in effect, before they take effect; an error refuses
	// the write and keeps the previous values.
	Persist func(ctx context.Context, options uint8, onLevel *uint8) error
	// Clock pays a ramp's switch-off when the ramp is due to end; nil is
	// [clock.System].
	Clock clock.Clock
}

// NativeSource is the [lvldef.LevelSource] [NewNativeSource] builds. It holds the
// two writable attributes in memory and drives a [lvldef.NativeRamp].
type NativeSource struct {
	dev      lvldef.NativeRamp
	onOff    OnOff
	minLevel uint8
	persist  func(ctx context.Context, options uint8, onLevel *uint8) error

	// wmu serialises the attribute writes, so the values handed to Persist
	// are the ones that take effect in that order.
	wmu sync.Mutex

	// mu guards off, onLevel and options.
	mu      sync.Mutex
	options uint8
	onLevel *uint8
	// off is the switch-off a "with On/Off" ramp to the minimum owes once
	// the level is there; nil when none is owed.
	off   *pendingOff
	clock clock.Clock

	// notifier is the device's own change notifier, nil when it has none;
	// subMu guards unsub, the release of the source's subscription to it
	// (nil while not subscribed).
	notifier contract.ChangeNotifier
	subMu    sync.Mutex
	unsub    func()

	// joining counts the ramps in flight that switch the device on; heldBack
	// are the device's notifications since, delivered after the switch
	// ([NativeSource.holdBack]). mu guards both.
	joining  int
	heldBack []func()
}

// pendingOff is a switch-off owed by one ramp: armed until the level
// reaches the minimum or a later command replaces the ramp.
type pendingOff struct {
	ctx context.Context // the ramp's call's, entered (hostcall.Enter) deadline pays the
	// switch-off when the ramp is due to end, for a device that does not
	// notify or report the level it reached.
	deadline clock.Timer
}

// Compile-time assertions.
var (
	_ lvldef.LevelSource      = (*NativeSource)(nil)
	_ contract.ChangeNotifier = (*NativeSource)(nil)
)

// NewNativeSource returns the [lvldef.LevelSource] of a device that ramps by
// itself ([lvldef.NativeRamp], with its optional [lvldef.NativeMover] and
// [lvldef.NativeSwitcher]). It is the seam route; a device built by the
// kit declares the ramp as levelcontroldef.Declare.Ramp instead, and the
// kit builds the source. onOff is the On/Off cluster of the same endpoint — the
// ExecuteIfOff gate reads it and the "with On/Off" commands drive it; nil
// means the endpoint has none: every command executes and none couples
// (matter.js `!this.agent.has(OnOffServer)`, #optionsAllowExecution and
// #couplesOnOff, LevelControlServer.ts:862 and :834 at 2fc8945be). Its
// SetOnOff is the level command's own switch, as [OnOff] says: matter.js
// applies no OnLevel to it (#reactToOnOffChange :279-282), so the ramp
// starts from the level the device has.
//
// The source is meant for the hand-off path ([PortConfig.Transitions] nil):
// under the engine the server runs the commands itself and calls
// MoveToLevel alone, which the source then forwards ungated as an
// immediate ramp.
func NewNativeSource(dev lvldef.NativeRamp, onOff OnOff, cfg NativeConfig) *NativeSource {
	n := &NativeSource{dev: dev, onOff: onOff, minLevel: lvldef.LevelMin, persist: cfg.Persist, options: cfg.Options, clock: clock.Or(cfg.Clock)}
	if cfg.Lighting {
		n.minLevel = lvldef.LightingLevelMin
	}
	if cfg.OnLevel != nil {
		v := *cfg.OnLevel
		n.onLevel = &v
	}
	// A device that notifies settles an owed switch-off the moment its
	// level arrives at the minimum.
	if c, ok := dev.(contract.ChangeNotifier); ok && c != nil {
		n.notifier = c
		n.subscribe()
	}
	return n
}

// subscribe subscribes the source to the device's notifier unless it is
// subscribed: at construction, and again for a ramp after
// [NativeSource.quiesce] released it.
func (n *NativeSource) subscribe() {
	if n.notifier == nil {
		return
	}
	n.subMu.Lock()
	defer n.subMu.Unlock()
	if n.unsub == nil {
		n.unsub = n.notifier.OnMatterValueChanged(n.settleOff)
	}
}

// quiesce is the source's part of the server's MatterClose
// ([contract.Lifecycle]): an owed switch-off is dropped with its
// deadline, and the subscription to the device's notifier is released,
// so neither outlives the server and a rebuilt source does not add to
// the device's subscriptions. A later ramp subscribes again.
func (n *NativeSource) quiesce() {
	n.cancelOff()
	n.subMu.Lock()
	unsub := n.unsub
	n.unsub = nil
	n.subMu.Unlock()
	if unsub != nil {
		unsub()
	}
}

// CurrentLevel implements [lvldef.LevelSource]: the device's level, read
// under ctx, the reading operation's.
func (n *NativeSource) CurrentLevel(ctx context.Context) (uint8, bool) { return n.dev.Level(ctx) }

// optionsDriven is Options as the server drives it.
func (n *NativeSource) optionsDriven() uint8 {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.options
}

// OnLevel implements [lvldef.LevelSource].
func (n *NativeSource) OnLevel(context.Context) (uint8, bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.onLevel == nil {
		return 0, false
	}
	return *n.onLevel, true
}

// setOptionsDriven is SetOptions as the server drives it: the server has checked the bitmap
// against the FeatureMap; Persist sees it before it takes effect.
func (n *NativeSource) setOptionsDriven(ctx context.Context, options uint8) error {
	n.wmu.Lock()
	defer n.wmu.Unlock()
	n.mu.Lock()
	onLevel := n.onLevel
	n.mu.Unlock()
	if err := n.save(ctx, options, onLevel); err != nil {
		return err
	}
	n.mu.Lock()
	n.options = options
	n.mu.Unlock()
	return nil
}

// SetOnLevel implements [lvldef.LevelSource]; nil is null.
func (n *NativeSource) SetOnLevel(ctx context.Context, level *uint8) error {
	var v *uint8
	if level != nil {
		c := *level
		v = &c
	}
	n.wmu.Lock()
	defer n.wmu.Unlock()
	n.mu.Lock()
	options := n.options
	n.mu.Unlock()
	if err := n.save(ctx, options, v); err != nil {
		return err
	}
	n.mu.Lock()
	n.onLevel = v
	n.mu.Unlock()
	return nil
}

// save hands the values to Persist, when the host set one.
func (n *NativeSource) save(ctx context.Context, options uint8, onLevel *uint8) error {
	if n.persist == nil {
		return nil
	}
	if err := n.persist(ctx, options, onLevel); err != nil {
		return fmt.Errorf("levelcontrol: persist: %w", err)
	}
	return nil
}

// OnMatterValueChanged implements [contract.ChangeNotifier] by forwarding
// the device's own notifier, when it has one; otherwise it is a no-op.
func (n *NativeSource) OnMatterValueChanged(cb func(ctx context.Context)) (unsubscribe func()) {
	if c, ok := n.dev.(contract.ChangeNotifier); ok && c != nil {
		return c.OnMatterValueChanged(func(ctx context.Context) {
			if !n.holdBack(ctx, cb) {
				cb(ctx)
			}
		})
	}
	return func() {}
}

// holdBack keeps a notification the device makes while a ramp that switches
// it on is being handed over, and reports whether it did: OnOff changes once
// the device took the ramp, and is told before the level, as where the switch
// comes first.
func (n *NativeSource) holdBack(ctx context.Context, cb func(ctx context.Context)) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.joining == 0 {
		return false
	}
	if ctx != nil {
		ctx = context.WithoutCancel(ctx)
	}
	n.heldBack = append(n.heldBack, func() { cb(ctx) })
	return true
}

// deliver ends one [NativeSource.holdBack]; the last one tells what was held.
func (n *NativeSource) deliver() {
	n.mu.Lock()
	n.joining--
	var held []func()
	if n.joining == 0 {
		held, n.heldBack = n.heldBack, nil
	}
	n.mu.Unlock()
	for _, tell := range held {
		tell()
	}
}

// moveToLevelDriven is MoveToLevel as the server drives it: gated by ExecuteIfOff, the level
// cropped to MinLevel..MaxLevel, over TransitionTime. Mirrors matter.js
// LevelControlServer.ts:293-308 moveToLevel (gate :299-302, crop :304) and
// moveToLevelLogic :389-406 at 2fc8945be — the rate (level - current) / TransitionTime
// * 10 covers any distance in TransitionTime tenths, which is the duration
// handed to the device; a null TransitionTime is at once, for the server
// fills in OnOffTransitionTime before it hands the command over.
func (n *NativeSource) moveToLevelDriven(ctx context.Context, req lvldef.MoveToLevelRequest) error {
	if !n.allowsExecution(n.effective(uint8(req.OptionsMask), uint8(req.OptionsOverride))) {
		return nil
	}
	d := TransitionDuration(pointerOf(req.TransitionTime))
	return n.ramp(ctx, CropLevel(req.Level, n.minLevel), func(uint8) time.Duration { return d }, false)
}

// moveToLevelWithOnOffDriven is MoveToLevelWithOnOff as the server drives it: as MoveToLevel without
// the gate, coupled to On/Off. Mirrors matter.js
// LevelControlServer.ts:315-330 moveToLevelWithOnOff at 2fc8945be.
func (n *NativeSource) moveToLevelWithOnOffDriven(ctx context.Context, req lvldef.MoveToLevelRequest) error {
	d := TransitionDuration(pointerOf(req.TransitionTime))
	return n.ramp(ctx, CropLevel(req.Level, n.minLevel), func(uint8) time.Duration { return d }, true)
}

// moveDriven is Move as the server drives it: gated by ExecuteIfOff, towards MaxLevel or
// MinLevel at Rate per second. Mirrors matter.js LevelControlServer.ts
// :416-427 move (gate :420-423) and moveLogic :456-473 at 2fc8945be.
func (n *NativeSource) moveDriven(ctx context.Context, req lvldef.MoveRequest) error {
	if !n.allowsExecution(n.effective(uint8(req.OptionsMask), uint8(req.OptionsOverride))) {
		return nil
	}
	return n.move(ctx, req, false)
}

// moveWithOnOffDriven is MoveWithOnOff as the server drives it: as Move without the gate,
// coupled to On/Off. Mirrors matter.js LevelControlServer.ts:437-443
// moveWithOnOff at 2fc8945be.
func (n *NativeSource) moveWithOnOffDriven(ctx context.Context, req lvldef.MoveRequest) error {
	return n.move(ctx, req, true)
}

// move is matter.js moveLogic: the target is the bound in the direction of
// MoveMode (matter.js ±Infinity, cropped by the transition's min/max,
// LevelControlServer.ts:190-200), reached at Rate per second from the
// level the coupling left (the rate applies after couple,
// LevelControlServer.ts:617-625). A null Rate is at once: the server fills in
// DefaultMoveRate before it hands the command over. A zero Rate and an unknown CurrentLevel were refused by the
// server before Options (#assertRateValue, #assertCurrentLevelKnown,
// LevelControlServer.ts:335-344, :363-370 at 2fc8945be).
func (n *NativeSource) move(ctx context.Context, req lvldef.MoveRequest, withOnOff bool) error {
	if m, ok := n.dev.(lvldef.NativeMover); ok {
		n.cancelOff()
		return m.MoveLevel(ctx, req, withOnOff)
	}
	target := lvldef.LevelMax
	if req.MoveMode == lvldef.MoveModeDown {
		target = n.minLevel
	}
	if req.Rate.Null {
		return n.ramp(ctx, target, func(uint8) time.Duration { return 0 }, withOnOff)
	}
	rate := req.Rate.Value
	return n.ramp(ctx, target, func(current uint8) time.Duration {
		return TransitionDuration(ptr(MoveTransition(distance(current, target), rate)))
	}, withOnOff)
}

// stepDriven is Step as the server drives it: gated by ExecuteIfOff, StepSize from the
// current level, over TransitionTime. Mirrors matter.js
// LevelControlServer.ts:484-501 step (gate :494-497) and stepLogic
// :544-559 at 2fc8945be.
func (n *NativeSource) stepDriven(ctx context.Context, req lvldef.StepRequest) error {
	if !n.allowsExecution(n.effective(uint8(req.OptionsMask), uint8(req.OptionsOverride))) {
		return nil
	}
	return n.step(ctx, req, false)
}

// stepWithOnOffDriven is StepWithOnOff as the server drives it: as Step without the gate,
// coupled to On/Off. Mirrors matter.js LevelControlServer.ts:510-529
// stepWithOnOff at 2fc8945be.
func (n *NativeSource) stepWithOnOffDriven(ctx context.Context, req lvldef.StepRequest) error {
	return n.step(ctx, req, true)
}

// step is matter.js stepLogic (LevelControlServer.ts:544-559 at
// 2fc8945be): the target
// current ± StepSize, cropped to MinLevel..MaxLevel by the transition's
// bounds, at the rate StepSize / TransitionTime * 10 — so a step the crop
// shortens arrives sooner, and one the coupling moved the level for
// covers the distance it has left. A null TransitionTime and a zero one
// (whose rate is infinite) are at once (Transitions.ts #begin :260 at
// 2fc8945be); a zero StepSize and an unknown CurrentLevel were refused by
// the server before Options (#assertStepSize, #assertCurrentLevelKnown,
// LevelControlServer.ts:350-370).
func (n *NativeSource) step(ctx context.Context, req lvldef.StepRequest, withOnOff bool) error {
	current, err := n.currentLevel(ctx)
	if err != nil {
		return err
	}
	target := StepLevel(current, uint8(req.StepMode), req.StepSize, n.minLevel)
	tt := pointerOf(req.TransitionTime)
	return n.ramp(ctx, target, func(from uint8) time.Duration {
		if tt == nil || *tt == 0 || req.StepSize == 0 {
			return 0
		}
		tenths := jsRound(float64(distance(from, target)) * float64(*tt) / float64(req.StepSize))
		return TransitionDuration(ptr(uint16(min(tenths, maxTransitionTenths))))
	}, withOnOff)
}

// stopDriven is Stop as the server drives it: gated by ExecuteIfOff, the ramp halts
// where it is. Mirrors matter.js LevelControlServer.ts:561-569 stop (gate
// :562-565) and stopLogic :585-599 at 2fc8945be, which cancels the
// transition.
func (n *NativeSource) stopDriven(ctx context.Context, req lvldef.StopRequest) error {
	if !n.allowsExecution(n.effective(uint8(req.OptionsMask), uint8(req.OptionsOverride))) {
		return nil
	}
	return n.stop(ctx)
}

// stopWithOnOffDriven is [NativeSource.stopDriven] without the gate. Mirrors
// matter.js stopWithOnOff (LevelControlServer.ts:571-580 at 2fc8945be).
func (n *NativeSource) stopWithOnOffDriven(ctx context.Context, _ lvldef.StopRequest) error {
	return n.stop(ctx)
}

func (n *NativeSource) stop(ctx context.Context) error {
	n.cancelOff()
	if err := n.dev.Stop(ctx); err != nil {
		return fmt.Errorf("levelcontrol: stop: %w", err)
	}
	return nil
}

// effective is [EffectiveOptions] over the stored Options attribute
// (matter.js LevelControlServer.ts:846-859 #calculateEffectiveOptions at
// 2fc8945be).
func (n *NativeSource) effective(mask, override uint8) uint8 {
	return EffectiveOptions(n.optionsDriven(), mask, override)
}

// allowsExecution is matter.js LevelControlServer.ts:861-863
// #optionsAllowExecution at 2fc8945be: ExecuteIfOff in effect, no On/Off cluster, or
// the device on.
func (n *NativeSource) allowsExecution(options uint8) bool {
	return options&OptionExecuteIfOff != 0 || n.onOff == nil || n.onOff.OnOff()
}

// currentLevel is matter.js's currentLevel getter (LevelControlServer.ts
// :104-112): a null level cannot be operated on.
func (n *NativeSource) currentLevel(ctx context.Context) (uint8, error) {
	level, known := n.dev.Level(ctx)
	if !known {
		return 0, spec.Errorf(contract.StatusFailure, "levelcontrol: CurrentLevel is null")
	}
	return level, nil
}

// ramp drives the device to target, the end of matter.js's
// LevelControlServer.transition (LevelControlServer.ts:611-645 at 2fc8945be)
// on a device that ramps by itself. duration is asked with the level the ramp
// starts from; a device that is there already is not ramped, unless the call
// has to switch it.
//
// A "with On/Off" command on an endpoint with an On/Off cluster also switches
// the device: on, when it is off and target lies above the minimum (couple,
// LevelControlServer.ts:661-693; #turnOnForLevel, LevelControlServer.ts:703-716);
// off, when it is on and target does not, once the ramp has arrived
// (#coupleOnCommit, LevelControlServer.ts:722-757). matter.js changes both
// clusters' state in one transaction, and the switch is the level command's
// own: no OnLevel applies to it (#reactToOnOffChange,
// LevelControlServer.ts:279-282). Here the device gets both as the one call of
// [lvldef.NativeRamp].Ramp ([onoffseam.Joiner]): it is asked in the place of
// the On/Off cluster's sink, so a refusal leaves both clusters as they are. An
// On/Off port that cannot join is switched through its SetOnOff, on before the
// ramp and off after it, and the ramp is then a plain one, as on an endpoint
// without the cluster.
//
// The arrival is where matter.js's last step commits the minimum
// (LevelControlServer.ts:633-635). The device's ramp has no steps this side
// sees, so the switch-off is owed from the ramp on and settled when the level
// is at the minimum: at once, on the device's change notification, or when the
// ramp is due to end. A later command that replaces the ramp cancels it, as a
// new transition stops the running one (Transitions.ts:153-154 at 2fc8945be).
func (n *NativeSource) ramp(ctx context.Context, target uint8, duration func(current uint8) time.Duration, withOnOff bool) error {
	n.cancelOff()
	coupled := withOnOff && n.onOff != nil
	toOff := coupled && target <= n.minLevel
	if sw, ok := n.dev.(lvldef.NativeSwitcher); ok && coupled {
		if done, err := n.switchNatively(ctx, sw, target, duration, toOff); done {
			return err
		}
	}
	// joins: On/Off goes with the ramp, which nothing else then switches. Only
	// that is what the device is told as withOnOff.
	joiner, joins := n.onOff.(onoffseam.Joiner)
	if coupled && !toOff && !n.onOff.OnOff() {
		if joins {
			return n.rampOn(ctx, joiner, target, duration)
		}
		if err := n.onOff.SetOnOff(ctx, true); err != nil {
			return fmt.Errorf("levelcontrol: switch on: %w", err)
		}
	}
	current, known := n.dev.Level(ctx)
	var d time.Duration
	there := known && current == target
	if !there {
		d = duration(current)
	}
	if !there || (joins && toOff && n.onOff.OnOff()) {
		if err := n.drive(ctx, target, d, coupled && joins); err != nil {
			return err
		}
	}
	if !toOff {
		return nil
	}
	return n.offAfter(ctx, d)
}

// drive hands the device a ramp.
func (n *NativeSource) drive(ctx context.Context, target uint8, d time.Duration, withOnOff bool) error {
	if err := n.dev.Ramp(ctx, target, d, withOnOff); err != nil {
		return fmt.Errorf("levelcontrol: ramp to %d: %w", target, err)
	}
	return nil
}

// rampOn switches the device on with the ramp to target, which it gets even
// when its level is there already: the call is what switches it.
func (n *NativeSource) rampOn(ctx context.Context, joiner onoffseam.Joiner, target uint8, duration func(current uint8) time.Duration) error {
	current, _ := n.dev.Level(ctx)
	d := duration(current)
	n.mu.Lock()
	n.joining++
	n.mu.Unlock()
	defer n.deliver()
	return joiner.SwitchJoined(onoffseam.WithAuthor(ctx, n), true, func(ctx context.Context) error {
		return n.drive(ctx, target, d, true)
	})
}

// switchNatively is ramp for a device that takes On/Off and level together
// ([lvldef.NativeSwitcher]); done is false for a command that does not
// switch it.
func (n *NativeSource) switchNatively(ctx context.Context, sw lvldef.NativeSwitcher, target uint8, duration func(current uint8) time.Duration, toOff bool) (done bool, err error) {
	current, known := n.dev.Level(ctx)
	d := duration(current)
	if !known {
		d = 0
	}
	switch {
	case toOff && (n.onOff.OnOff() || !known || current != target):
		if err := sw.SwitchOff(ctx, d); err != nil {
			return true, fmt.Errorf("levelcontrol: switch off: %w", err)
		}
		return true, nil
	case !toOff && !n.onOff.OnOff():
		if err := sw.SwitchOn(ctx, target, d); err != nil {
			return true, fmt.Errorf("levelcontrol: switch on at %d: %w", target, err)
		}
		return true, nil
	}
	return false, nil
}

// offAfter owes the switch-off of a ramp to the minimum that takes d.
func (n *NativeSource) offAfter(ctx context.Context, d time.Duration) error {
	if d == 0 {
		// At once, the target is the level: matter.js writes it into state
		// on the immediate path (Transitions.ts:274; transitionImmediately,
		// Transitions.ts:377-380 at 2fc8945be) and switches off in the same
		// transaction's preCommit once currentLevel is the minimum
		// (#turnOffAtMinLevel, LevelControlServer.ts:744-757; preCommit,
		// LevelControlServer.ts:820 at 2fc8945be), so OnOff is false when the
		// command returns. The device's later report still corrects the level;
		// it is not waited for.
		return n.switchOff(ctx)
	}
	n.subscribe()
	p := &pendingOff{ctx: hostcall.Enter(ctx)}
	n.mu.Lock()
	n.off = p
	if d > 0 {
		// When the ramp is due to end the target is the level, reported or
		// not: matter.js's transition steps to targetValue and couples off
		// on that commit (Transitions.ts, LevelControlServer.ts:744-757 at
		// 2fc8945be).
		p.deadline = n.clock.AfterFunc(d, observe.Contained(nil, "matter.levelcontrol.panic", "switch_off", func() { _ = n.pay(p) }))
	}
	n.mu.Unlock()
	return n.settle(ctx, p)
}

// switchOff switches the On/Off cluster off, if it is still on. A device that
// joins the two went off with its ramp and is not called again.
func (n *NativeSource) switchOff(ctx context.Context) error {
	if !n.onOff.OnOff() {
		return nil
	}
	var err error
	if j, ok := n.onOff.(onoffseam.Joiner); ok {
		err = j.SwitchJoined(onoffseam.WithAuthor(ctx, n), false, nil)
	} else {
		err = n.onOff.SetOnOff(ctx, false)
	}
	if err != nil {
		return fmt.Errorf("levelcontrol: switch off: %w", err)
	}
	return nil
}

// settleOff settles an owed switch-off, if the level is at the minimum.
// It runs on the device's notification and at a ramp's deadline, where an
// error has no caller to reach. ctx is the notification's, its
// cancellation stripped: a host's ended ctx does not turn the level read
// into "unknown" and leave the switch-off owed.
//
//nolint:contextcheck // a nil ctx is the background one; any other is inherited, its cancellation stripped
func (n *NativeSource) settleOff(ctx context.Context) {
	if ctx == nil {
		ctx = context.Background()
	}
	ctx = context.WithoutCancel(ctx)
	n.mu.Lock()
	p := n.off
	n.mu.Unlock()
	if p != nil {
		_ = n.settle(ctx, p)
	}
}

// settle is matter.js #coupleOnCommit's On/Off half, #turnOffAtMinLevel
// (LevelControlServer.ts:744-757 at 2fc8945be): once the level is at the minimum, the
// switch-off p owes is paid — off, if the device is still on.
func (n *NativeSource) settle(ctx context.Context, p *pendingOff) error {
	// At or below the minimum: matter.js compares for equality
	// (#turnOffAtMinLevel, LevelControlServer.ts:745 at 2fc8945be) on a
	// currentLevel it cropped itself (cropValueRange(), :261-264); this is the
	// device's own report, and a dimmer whose only knob is its level reports 0
	// for "off", below a Lighting server's MinLevel of 1.
	if level, known := n.dev.Level(ctx); !known || level > n.minLevel {
		return nil
	}
	return n.pay(p)
}

// pay pays the switch-off p owes, once: off, if the device is still on.
func (n *NativeSource) pay(p *pendingOff) error {
	n.mu.Lock()
	owed := n.off == p
	if owed {
		n.off = nil
		if p.deadline != nil {
			p.deadline.Stop()
		}
	}
	n.mu.Unlock()
	if !owed {
		return nil
	}
	return n.switchOff(p.ctx)
}

// cancelOff drops the switch-off an earlier ramp owed.
func (n *NativeSource) cancelOff() {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.off != nil && n.off.deadline != nil {
		n.off.deadline.Stop()
	}
	n.off = nil
}

// maxTransitionTenths caps a derived duration at the largest non-null
// TransitionTime (a nullable uint16 reserves 0xFFFF for null).
const maxTransitionTenths = 0xFFFE

// StepLevel is the level a Step command aims at: current + size for
// StepModeUp, current - size for any other mode (matter.js `stepMode ===
// StepMode.Up ? 1 : -1`),
// cropped to minLevel..[LevelMax]. Mirrors matter.js LevelControlServer.ts
// :551 and :558 stepLogic (`this.currentLevel + stepSize * direction`)
// with the transition's bounds minLevel..maxLevel (:190-200, applied by
// Transitions.ts:265-270 and :886-898 at 2fc8945be). minLevel is
// [LightingLevelMin] under the Lighting feature and [LevelMin] otherwise (:89-92).
func StepLevel(current, mode, size, minLevel uint8) uint8 {
	v := int(current) - int(size)
	if mode == uint8(lvldef.StepModeUp) {
		v = int(current) + int(size)
	}
	return uint8(min(max(v, int(minLevel)), int(lvldef.LevelMax))) //nolint:gosec // cropped to 0..254
}

// CropLevel crops level to minLevel..[LevelMax]. Mirrors matter.js
// LevelControlServer.ts:304 and :321 `cropValueRange(level, this.minLevel,
// this.maxLevel)` (packages/general/src/util/Number.ts:54-56).
func CropLevel(level, minLevel uint8) uint8 { return min(max(level, minLevel), lvldef.LevelMax) }

// TransitionDuration turns a TransitionTime in tenths of a second into a
// duration; a null or zero one is at once. Mirrors matter.js
// LevelControlServer.ts:395-402 moveToLevelLogic (a falsy transition time
// sets no rate, which Transitions.ts:260 applies at once) and the tenths
// of transitionTimeOf (LevelControlServer.ts:994-996), at 2fc8945be.
func TransitionDuration(tenths *uint16) time.Duration {
	if tenths == nil {
		return 0
	}
	return time.Duration(*tenths) * 100 * time.Millisecond
}

// MoveTransition is the TransitionTime, in tenths of a second, a move at
// rate units per second takes over distance: Math.round(distance * 10 /
// rate), capped at 0xFFFE; a zero rate is at once (0). Mirrors matter.js
// Transitions.ts:628 (`distanceLeft / changePerMs`) in tenths
// (:911-913 #externalTimeOf, Math.round), and :260 for the zero rate, at 2fc8945be.
func MoveTransition(distance, rate uint8) uint16 {
	if rate == 0 {
		return 0
	}
	tenths := jsRound(float64(distance) * 10 / float64(rate))
	return uint16(min(tenths, maxTransitionTenths))
}

// jsRound is JavaScript's Math.round: half rounds up.
func jsRound(v float64) float64 { return math.Floor(v + 0.5) }

// distance is |a - b|.
func distance(a, b uint8) uint8 {
	if a > b {
		return a - b
	}
	return b - a
}

func ptr[T any](v T) *T { return &v }
