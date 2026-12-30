// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/cluster/spec"
	binfodef "thingfabric.dev/go-fabric/cluster/spec/basicinformation"
	bdbidef "thingfabric.dev/go-fabric/cluster/spec/bridgeddevicebasicinformation"
	fixedlabeldef "thingfabric.dev/go-fabric/cluster/spec/fixedlabel"
	levelcontroldef "thingfabric.dev/go-fabric/cluster/spec/levelcontrol"
	modeselectdef "thingfabric.dev/go-fabric/cluster/spec/modeselect"
	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	valvedef "thingfabric.dev/go-fabric/cluster/spec/valveconfigurationandcontrol"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/surface"
)

// --- the change-notification fan-out the devices share -------------------

// notifier is the host half of [contract.ChangeNotifier]: a device fires it
// once its own state has moved, and the bridge — which subscribed to the
// device's endpoint source at mount time (device.WithChangeNotifier hands
// the notifier to the device layer) — marks that endpoint's reportable
// attribute paths dirty, so the next subscription tick ships the new value.
//
// A device that changes state without firing it stays invisible to a
// subscribed controller until the controller reads again, which is what
// makes this the load-bearing half of a bridged device rather than a
// convenience.
type notifier struct {
	cbMu sync.Mutex
	cbs  map[uint64]func(context.Context)
	next uint64
}

// OnMatterValueChanged implements [contract.ChangeNotifier]: cb gets the
// context the device's change was made under.
func (n *notifier) OnMatterValueChanged(cb func(context.Context)) (unsubscribe func()) { //nolint:unparam // the contract's signature; the bridge keeps the closure
	if cb == nil {
		return func() {}
	}
	n.cbMu.Lock()
	if n.cbs == nil {
		n.cbs = make(map[uint64]func(context.Context))
	}
	id := n.next
	n.next++
	n.cbs[id] = cb
	n.cbMu.Unlock()
	return func() {
		n.cbMu.Lock()
		delete(n.cbs, id)
		n.cbMu.Unlock()
	}
}

// notify fans the change out. The callbacks run outside the lock, and every
// caller below releases its own device lock first: a callback re-enters the
// bridge, which reads the endpoint's attributes back out of the same device.
// ctx is the change's: the command's, the pipe's or the timer's arming.
func (n *notifier) notify(ctx context.Context) {
	n.cbMu.Lock()
	cbs := make([]func(context.Context), 0, len(n.cbs))
	for _, cb := range n.cbs {
		cbs = append(cbs, cb)
	}
	n.cbMu.Unlock()
	for _, cb := range cbs {
		cb(ctx)
	}
}

// --- device 1: an on/off light ------------------------------------------

// demoLight is a hand-built stand-in for a real device: an on/off light.
// Its OnOff state lives in the device layer's default server,
// cluster/onoff.Server, which holds the Lighting state matter.js's
// OnOffServer.ts holds — GlobalSceneControl, OnTime, OffWaitTime,
// StartUpOnOff and the two countdowns. The host changes the state with
// [onoff.Server.Set] and hears a controller's change through the device's
// OnChanged hook.
type demoLight struct {
	name string

	mu  sync.Mutex
	srv *onoffdef.Server
}

func newDemoLight(name string) *demoLight { return &demoLight{name: name} }

// device builds the light: OnOffLight (on-off-light.element.ts: Identify,
// Groups and ScenesManagement are the assembler's; OnOff with LIGHTING
// :27-30 is the device layer's default server) with GlobalSceneControl
// starting true, as the daemon has always served it.
//
// FixedLabel rides along: the harness points the certification cases
// written against the CHIP all-clusters app's endpoint 1
// (TC_FLABEL_2_1.py `--endpoint 1`) at the daemon's first bridged light,
// and that app serves FixedLabel there. Base allows the cluster on any
// endpoint, so the light declares it as it declares OnOff.
//
//nolint:contextcheck // the demo fleet builds its devices before any request: no caller's context applies
func (d *demoLight) device(ctx context.Context, opts device.Options) (*device.OnOffLight, error) {
	labels := []fixedlabeldef.LabelStruct{{Label: "room", Value: "demo"}}
	dev, err := device.NewOnOffLight(ctx, opts,
		onoffdef.Declare{Initial: onoffdef.Patch{GlobalSceneControl: new(true)}},
		fixedlabeldef.Declare{Initial: fixedlabeldef.Patch{LabelList: &labels}},
		// What the lamp looks like (BridgedDeviceBasicInformation
		// ProductAppearance, TC-BRBINFO-3.1): a satin white finish.
		bdbidef.Declare{Initial: bdbidef.Patch{ProductAppearance: satinWhite()}})
	if err != nil {
		return nil, err
	}
	srv := dev.OnOff()
	d.mu.Lock()
	d.srv = srv
	d.mu.Unlock()
	followOnOff(dev.Device, srv, func(on bool) {
		slog.Info("light.set", slog.String("device", d.name), slog.Bool("on", on))
	})
	return dev, nil
}

// server returns the light's OnOff server; nil before [demoLight.device].
func (d *demoLight) server() *onoffdef.Server {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.srv
}

// setOn is the light switched at the device, not by a controller (the demo
// actions): the state is stored and reported, as a matter.js host sets
// behavior state.
func (d *demoLight) setOn(ctx context.Context, on bool) {
	if srv := d.server(); srv != nil {
		_ = srv.Set(ctx, onoffdef.Patch{OnOff: new(on)})
	}
}

// isOn reads the light's OnOff state.
func (d *demoLight) isOn(ctx context.Context) bool {
	srv := d.server()
	return srv != nil && srv.Get(ctx).OnOff
}

// followOnOff calls changed with the new value whenever the OnOff
// attribute of srv changes — a command, a countdown that ends, a host
// Set — through the device's OnChanged hook (matter.js
// `events.onOff.onOff$Changed`). The hook runs while the server holds its
// operation lock: changed may read any server of the endpoint, but must
// not invoke or Set the OnOff server itself.
func followOnOff(dev *device.Device, srv *onoffdef.Server, changed func(on bool)) {
	dev.OnChanged(onoffdef.ClusterID, func(ctx context.Context, c contract.Change) {
		if slices.Contains(c.Attributes, onoffdef.AttrOnOff) {
			changed(srv.Get(ctx).OnOff)
		}
	})
}

// --- device 2: a temperature sensor -------------------------------------

// thermometerCelsius is the study thermometer's reading: a fixed
// TemperatureMeasurement (temperatureDeclaration), nothing on this side
// moves it.
const thermometerCelsius = 21.5

// --- device 3: an irrigation valve --------------------------------------

// demoValve is a hand-built stand-in for a garden irrigation valve: a
// motorised head that is either open or closed, plus the timer that ends a
// timed opening.
//
// What the model does and does not claim:
//
//   - The head travels for [valveTravel]. Open and Close set TargetState
//     and report CurrentState Transitioning; when the head arrives,
//     CurrentState reads the new position and TargetState goes back to
//     null: the valve is where it was sent
//     (TC-VALCC-3.1 waits for exactly that pair of reports).
//   - The timer is real. A timed opening stores its deadline and arms a
//     timer for it; when it fires the valve closes itself and notifies, so
//     a subscriber learns of the self-close from a report, as from a valve
//     with its own clock (TC-VALCC-4.5 compares its subscription with a
//     read once the opening has ended).
//   - With the "Ahead of matter.js" row valveRow enabled
//     (--extensions BD-chip-Valve-RulesInServer) the head also has a level:
//     Level and TimeSync, DefaultOpenLevel and a LevelStep of
//     valveLevelStep. An Open travels to the level the server resolved, a
//     Close to 0; CurrentLevel reads the level on arrival and TargetLevel
//     goes back to null (TC-VALCC-3.2, 3.3).
type demoValve struct {
	name string
	notifier

	mu    sync.Mutex
	state valvedef.ValveStateEnum
	// openFor is the duration of the current opening; nil means the valve is
	// closed, or open until something closes it.
	openFor *uint32
	// closesAt is the deadline of a timed opening; the zero time means there
	// is none.
	closesAt    time.Time
	defaultOpen *uint32
	// closer fires at closesAt; replaced by every Open, stopped by Close.
	closer latestTimer
	// target is the position the head is travelling to; nil when it is not
	// moving. arrive fires when it gets there; a stale arrival of an
	// earlier travel does nothing (latestTimer).
	target *valvedef.ValveStateEnum
	arrive latestTimer
	// level is the head's level in percent, levelTarget the level it
	// travels to (nil once there); defaultLevel is DefaultOpenLevel.
	level        uint8
	levelTarget  *uint8
	defaultLevel uint8
}

// valveRow is the "Ahead of matter.js" register row of the valve's Level
// and TimeSync features (cluster/valve.Ahead).
const valveRow = "BD-chip-Valve-RulesInServer"

// valveLevelStep is the valve's LevelStep: a level is 100 or a multiple of
// it.
const valveLevelStep uint8 = 10

// valveTravel is how long the head takes to open or close.
const valveTravel = 200 * time.Millisecond

// travelLocked starts the head towards to. Caller holds v.mu.
func (v *demoValve) travelLocked(ctx context.Context, to valvedef.ValveStateEnum) {
	if v.target == nil && v.state == to && (v.levelTarget == nil || *v.levelTarget == v.level) {
		// Already there: the head does not move, and nothing reads
		// Transitioning (TC-VALCC-3.1 closes a closed valve first).
		v.levelTarget = nil
		return
	}
	v.target = &to
	v.state = valvedef.ValveStateTransitioning
	armed := context.WithoutCancel(ctx) // the arrival runs after the command returned
	v.arrive.armLocked(valveTravel, func(gen uint64) { v.arrived(armed, gen) })
}

// arrived completes the head's travel armed as gen; an earlier travel's
// arrival that fired before the re-arm stopped it does nothing.
func (v *demoValve) arrived(ctx context.Context, gen uint64) {
	v.mu.Lock()
	if !v.arrive.takeLocked(gen) || v.target == nil {
		v.mu.Unlock()
		return
	}
	v.state = *v.target
	v.target = nil
	if v.levelTarget != nil {
		v.level = *v.levelTarget
		v.levelTarget = nil
	}
	v.mu.Unlock()
	v.notify(ctx)
}

// openingLocked reports whether the valve is open or travelling to open:
// an opening's durations hold from the Open command on (TC-VALCC-4.1 reads
// OpenDuration right after it). Caller holds v.mu.
func (v *demoValve) openingLocked() bool {
	return v.state == valvedef.ValveStateOpen || (v.target != nil && *v.target == valvedef.ValveStateOpen)
}

// stopTravelLocked abandons a travel in progress. Caller holds v.mu.
func (v *demoValve) stopTravelLocked() {
	v.arrive.stopLocked()
	v.target = nil
	v.levelTarget = nil
}

// Compile-time assertions: the device is the endpoint source, the host port
// of the ValveConfigurationAndControl server with its level, and its own
// change notifier.
var (
	_ contract.ChangeNotifier         = (*demoValve)(nil)
	_ valvedef.StateSource            = (*demoValve)(nil)
	_ valvedef.LevelSource            = (*demoValve)(nil)
	_ valvedef.DefaultOpenLevelSource = (*demoValve)(nil)
)

// newDemoValve returns a closed valve whose default opening lasts
// defaultOpenSeconds — the duration an Open command carrying no OpenDuration
// field applies.
func newDemoValve(name string, defaultOpenSeconds uint32) *demoValve {
	seconds := defaultOpenSeconds
	return &demoValve{name: name, state: valvedef.ValveStateClosed, defaultOpen: &seconds, defaultLevel: 100}
}

// declaration declares the valve's cluster: the device is the kit's
// server's port — every attribute the cluster answers is read back out of
// it, and both commands land on it. With level, the Level and TimeSync
// features, DefaultOpenLevel and LevelStep.
func (v *demoValve) declaration(level bool) device.Declaration {
	decl := valvedef.Declare{StateSource: v}
	if level {
		step, def := valveLevelStep, v.defaultLevel
		decl.Features = valvedef.FeatureLevel | valvedef.FeatureTimeSync
		decl.Initial = valvedef.Patch{LevelStep: &step, DefaultOpenLevel: &def}
	}
	return decl
}

// CurrentLevel implements [valvedef.LevelSource].
func (v *demoValve) CurrentLevel(_ context.Context) (uint8, bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.expireLocked(time.Now())
	return v.level, true
}

// TargetLevel implements [valvedef.LevelSource]: the level the head
// travels to, null once it has arrived.
func (v *demoValve) TargetLevel(_ context.Context) (uint8, bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.levelTarget == nil {
		return 0, false
	}
	return *v.levelTarget, true
}

// DefaultOpenLevel implements [valvedef.DefaultOpenLevelSource].
func (v *demoValve) DefaultOpenLevel(_ context.Context) uint8 {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.defaultLevel
}

// SetDefaultOpenLevel implements [valvedef.DefaultOpenLevelSource].
func (v *demoValve) SetDefaultOpenLevel(_ context.Context, percent uint8) error {
	v.mu.Lock()
	v.defaultLevel = percent
	v.mu.Unlock()
	slog.Info("valve.default_open_level", slog.String("device", v.name), slog.Int("percent", int(percent)))
	return nil
}

// expireLocked applies a lapsed opening deadline. Caller holds v.mu.
func (v *demoValve) expireLocked(now time.Time) {
	if v.state != valvedef.ValveStateOpen || v.closesAt.IsZero() || now.Before(v.closesAt) {
		return
	}
	v.state = valvedef.ValveStateClosed
	v.openFor = nil
	v.closesAt = time.Time{}
	v.level, v.levelTarget = 0, nil
}

// CurrentState implements [valvedef.StateSource]. Transitioning while the head
// travels.
func (v *demoValve) CurrentState(_ context.Context) (valvedef.ValveStateEnum, bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.expireLocked(time.Now())
	return v.state, true
}

// TargetState implements [valvedef.StateSource]: the position the head is
// travelling to, null once it has arrived.
func (v *demoValve) TargetState(_ context.Context) (valvedef.ValveStateEnum, bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.target == nil {
		return valvedef.ValveStateClosed, false
	}
	return *v.target, true
}

// OpenDuration implements [valvedef.StateSource]. Null while the valve is
// closed, and null for an indefinite opening — the spec's own meaning for
// the attribute rather than an unknown value.
func (v *demoValve) OpenDuration(_ context.Context) (uint32, bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.expireLocked(time.Now())
	if !v.openingLocked() || v.openFor == nil {
		return 0, false
	}
	return *v.openFor, true
}

// RemainingDuration implements [valvedef.StateSource]. Null unless a timed
// opening is running.
func (v *demoValve) RemainingDuration(_ context.Context) (uint32, bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	now := time.Now()
	v.expireLocked(now)
	if !v.openingLocked() || v.closesAt.IsZero() {
		return 0, false
	}
	return secondsUntil(v.closesAt.Sub(now)), true
}

// DefaultOpenDuration implements [valvedef.StateSource].
func (v *demoValve) DefaultOpenDuration(_ context.Context) (uint32, bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.defaultOpen == nil {
		return 0, false
	}
	return *v.defaultOpen, true
}

// SetDefaultOpenDuration implements [valvedef.StateSource]. Nothing is fanned
// out: DefaultOpenDuration is not a reportable attribute, and the cluster
// server bumps the DataVersion for the write itself.
func (v *demoValve) SetDefaultOpenDuration(_ context.Context, seconds *uint32) error {
	v.mu.Lock()
	v.defaultOpen = copyUint32(seconds)
	v.mu.Unlock()
	slog.Info("valve.default_open_duration", slog.String("device", v.name),
		slog.Any("seconds", seconds))
	return nil
}

// Open implements [valvedef.StateSource]. An absent OpenDuration field means
// "use DefaultOpenDuration"; a present null means "stay open until something
// closes me", which is why the two are kept apart rather than folded.
func (v *demoValve) Open(ctx context.Context, req valvedef.OpenRequest) error {
	v.mu.Lock()
	duration := v.defaultOpen
	if d := req.OpenDuration; d != nil {
		duration = nil
		if !d.Null {
			duration = &d.Value
		}
	}
	if req.TargetLevel != nil {
		// The level the server resolved (Level feature only).
		v.levelTarget = new(*req.TargetLevel)
	}
	v.travelLocked(ctx, valvedef.ValveStateOpen)
	v.openFor = copyUint32(duration)
	v.closer.stopLocked()
	if duration != nil {
		d := time.Duration(*duration) * time.Second
		v.closesAt = time.Now().Add(d)
		armed := context.WithoutCancel(ctx) // the close runs after the command returned
		v.closer.armLocked(d, func(gen uint64) { v.timedClose(armed, gen) })
	} else {
		v.closesAt = time.Time{}
	}
	v.mu.Unlock()
	slog.Info("valve.open", slog.String("device", v.name), slog.Any("seconds", duration))
	v.notify(ctx)
	return nil
}

// timedClose is the valve's own timer ending a timed opening armed as
// gen; a stale one does nothing.
func (v *demoValve) timedClose(ctx context.Context, gen uint64) {
	v.mu.Lock()
	if !v.closer.takeLocked(gen) {
		v.mu.Unlock()
		return
	}
	v.expireLocked(time.Now())
	v.mu.Unlock()
	slog.Info("valve.timed_close", slog.String("device", v.name))
	v.notify(ctx)
}

// Close implements [valvedef.StateSource].
func (v *demoValve) Close(ctx context.Context) error {
	v.mu.Lock()
	v.closer.stopLocked()
	if v.levelTarget != nil || v.level != 0 {
		v.levelTarget = new(uint8(0))
	}
	v.travelLocked(ctx, valvedef.ValveStateClosed)
	v.openFor = nil
	v.closesAt = time.Time{}
	v.mu.Unlock()
	slog.Info("valve.close", slog.String("device", v.name))
	v.notify(ctx)
	return nil
}

// reportFromDevice applies a position the valve reported by itself — the
// manual lever on the head, or its own local timer — as opposed to one a
// Matter command asked for. A real host drives this from its southbound
// event stream; this example has no southbound bus, so its callers are
// the app pipe's SetValveState command (control.go) and the fleet's own
// test, where it stands for a change that starts at the device rather than
// at a controller.
func (v *demoValve) reportFromDevice(ctx context.Context, state valvedef.ValveStateEnum) {
	v.mu.Lock()
	v.stopTravelLocked()
	v.state = state
	if state != valvedef.ValveStateOpen {
		v.openFor = nil
		v.closesAt = time.Time{}
	}
	v.mu.Unlock()
	slog.Info("valve.reported", slog.String("device", v.name), slog.Int("state", int(state)))
	v.notify(ctx)
}

// secondsUntil renders a remaining duration as whole seconds, rounding up so
// a valve that is still open never reports zero seconds left.
func secondsUntil(d time.Duration) uint32 {
	if d <= 0 {
		return 0
	}
	// The attribute is a uint32 count of seconds, so the ceiling is that
	// type's maximum expressed as a duration.
	const ceiling = time.Duration(^uint32(0))
	seconds := (d + time.Second - 1) / time.Second
	if seconds > ceiling {
		return ^uint32(0)
	}
	return uint32(seconds) //nolint:gosec // clamped against the uint32 maximum on the line above
}

// copyUint32 copies a nullable value so a device never aliases a pointer its
// caller still owns.
func copyUint32(v *uint32) *uint32 {
	if v == nil {
		return nil
	}
	out := *v
	return &out
}

// --- device 4: a mode selector ------------------------------------------

// demoSelector is a hand-built stand-in for a coffee machine's brew-strength
// knob: a characteristic with three labelled positions and nothing in
// between them, which is the case ModeSelect exists for.
//
// The knob's position is the whole of the device state. The mode list is
// fixed for the lifetime of the device, which is what the cluster's quality
// F on Description, StandardNamespace and SupportedModes asks for.
type demoSelector struct {
	name        string
	description string
	notifier

	// modes is immutable after construction, so it needs no lock.
	modes []modeselectdef.ModeOptionStruct

	mu      sync.Mutex
	current uint8
}

// Compile-time assertions.
var (
	_ contract.ChangeNotifier  = (*demoSelector)(nil)
	_ modeselectdef.ModeSource = (*demoSelector)(nil)
)

// Brew-strength positions of [demoSelector]. The values are this host's own
// — ModeSelect leaves the numbering to the device — and they are what a
// ChangeToMode command carries.
const (
	brewMild   uint8 = 0
	brewNormal uint8 = 1
	brewStrong uint8 = 2
)

// newDemoSelector returns a selector parked on [brewNormal].
func newDemoSelector(name string) *demoSelector {
	return &demoSelector{
		name:        name,
		description: "Brew strength",
		modes: []modeselectdef.ModeOptionStruct{
			// SemanticTags is conformance M, so every option carries the
			// field; leaving it empty is how an option says it has no tag a
			// client could act on without reading the label. No standard
			// namespace covers brew strength, so there is nothing honest to
			// put in it here.
			{Label: "Mild", Mode: brewMild},
			{Label: "Normal", Mode: brewNormal},
			{Label: "Strong", Mode: brewStrong},
		},
		current: brewNormal,
	}
}

// declaration declares the selector's cluster, the device as the kit's
// server's port.
func (s *demoSelector) declaration() device.Declaration {
	return modeselectdef.Declare{ModeSource: s}
}

// ModeDescription implements [modeselectdef.ModeSource].
func (s *demoSelector) ModeDescription(_ context.Context) string { return s.description }

// ModeNamespace implements [modeselectdef.ModeSource]. No standard namespace
// describes brew strength, so StandardNamespace reads null.
func (s *demoSelector) ModeNamespace(_ context.Context) (uint8, bool) { return 0, false }

// SupportedModes implements [modeselectdef.ModeSource]. The server deep-copies
// what it is given, so handing out the fixed slice cannot leak host state.
func (s *demoSelector) SupportedModes(_ context.Context) []modeselectdef.ModeOptionStruct {
	return s.modes
}

// CurrentMode implements [modeselectdef.ModeSource].
func (s *demoSelector) CurrentMode(_ context.Context) uint8 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.current
}

// ChangeToMode implements [modeselectdef.ModeSource]. The server has already
// refused any mode outside SupportedModes, so what arrives here turns the
// knob.
func (s *demoSelector) ChangeToMode(ctx context.Context, newMode uint8) error {
	s.mu.Lock()
	s.current = newMode
	s.mu.Unlock()
	slog.Info("selector.set", slog.String("device", s.name), slog.Int("mode", int(newMode)))
	s.notify(ctx)
	return nil
}

// reportFromDevice applies a position someone turned the knob to by hand.
// Like [demoValve.reportFromDevice] it stands in for the southbound event a
// real host would forward; the app pipe's SetSelectorMode command
// (control.go) and the fleet's test are its callers. An unknown
// mode is refused rather than stored: the device cannot be in a position its
// own mode list does not have.
func (s *demoSelector) reportFromDevice(ctx context.Context, mode uint8) error {
	if !s.supports(mode) {
		return fmt.Errorf("selector %s: mode %d is not one of its positions", s.name, mode)
	}
	s.mu.Lock()
	s.current = mode
	s.mu.Unlock()
	slog.Info("selector.reported", slog.String("device", s.name), slog.Int("mode", int(mode)))
	s.notify(ctx)
	return nil
}

// supports reports whether mode is one of the knob's positions.
func (s *demoSelector) supports(mode uint8) bool {
	for _, opt := range s.modes {
		if opt.Mode == mode {
			return true
		}
	}
	return false
}

// --- devices 5 and 6: a powered speaker and a ceiling light ---------------

// dimmer is a hand-built stand-in for anything with a level on a continuous
// scale plus the on/off state its LevelControl is coupled to. The fleet has
// two: a powered speaker (its volume) and a colour-temperature ceiling light
// (its brightness, see fleet_lighting.go), which differ in the device type
// they advertise and in the Lighting feature, not in how the level moves.
// Both clusters are mounted on the one endpoint, which is what makes the
// coupling real rather than declared — the "with On/Off" commands drive an
// OnOff cluster a controller can read back. The OnOff cluster is the
// device layer's default server (cluster/onoff.Server); the dimmer follows
// it through the device's OnChanged hook and sets it when a "with On/Off"
// level command switches the device ([dimmer.publishOnOff]).
//
// What the model does and does not claim:
//
//   - The device itself has no travel time. The speaker takes its commands
//     on the hand-off path, as a device that ramps natively would: a Move
//     arrives at the end of its direction and a Step lands on its target
//     inside the command, TransitionTime and Rate are validated by the
//     cluster and then not honoured, and Stop reports success over a
//     speaker already at rest. The ceiling light lets the module's
//     transition engine ramp it instead (fleet_lighting.go): its
//     LevelControl server runs the commands and sets each step through
//     [dimmer.MoveToLevel].
//   - A plain (non-On/Off) command issued while the speaker is off runs only
//     when the effective Options bitmap sets ExecuteIfOff. A gated-out
//     command changes nothing and reports success, which is what the spec
//     asks of it.
type dimmer struct {
	name string
	// kind prefixes this device's log messages ("speaker.level",
	// "ceiling.level"), so a reader of the daemon log can tell which device
	// was driven.
	kind string
	// minLevel is the lowest level the device reaches: 0 for the speaker,
	// 1 for the light, whose LevelControl carries the Lighting feature
	// (matter.js LevelControlServer.ts:89-91 minLevel, 1 with LT).
	minLevel uint8
	// lighting selects the ceiling-light surface; see servers.
	lighting *lightingSurface
	notifier

	mu      sync.Mutex
	on      bool
	level   uint8
	options uint8
	// onLevel is the level the speaker returns to when its OnOff cluster
	// turns it on; nil is the spec's "OnLevel has no effect".
	onLevel *uint8
	// onOff is the device's OnOff server; nil before [dimmer.device].
	onOff *onoffdef.Server
}

// Compile-time assertions.
var (
	_ contract.ChangeNotifier     = (*dimmer)(nil)
	_ levelcontroldef.LevelSource = (*dimmer)(nil)
)

// newDemoSpeaker returns a speaker that is off, at the given volume.
func newDemoSpeaker(name string, level uint8) *dimmer {
	return &dimmer{name: name, kind: "speaker", minLevel: levelMin, level: level}
}

// The levels of a dimmer without the Lighting feature: MinLevel 0
// (matter.js LevelControlServer.ts:89-90 `this.features.lighting ? 1 :
// 0`) and the MoveToLevel Level constraint "max 254".
const (
	levelMin uint8 = 0
	levelMax uint8 = 254
)

// effectiveOptions is the Options bitmap a command runs under: the
// attribute with the command's OptionsOverride bits where its OptionsMask
// is set, ExecuteIfOff the one bit the speaker serves (matter.js
// LevelControlServer.ts:861-863 #optionsAllowExecution at 2fc8945be).
func effectiveOptions(attribute, mask, override uint8) uint8 {
	return ((attribute &^ mask) | (override & mask)) & uint8(levelcontroldef.OptionsExecuteIfOff)
}

// declarations declare the dimmer's clusters besides OnOff, which is the
// device layer's default: the speaker's LevelControl on the dimmer as its
// LevelSource; the ceiling light adds the Lighting surface
// (fleet_lighting.go).
func (s *dimmer) declarations() []device.Declaration {
	if s.lighting != nil {
		return s.lightingDeclarations()
	}
	return []device.Declaration{levelcontroldef.Declare{LevelSource: s}}
}

// device builds the dimmer's device: a Speaker, a ColorTemperatureLight or
// an ExtendedColorLight (fleet_lighting.go). The light's OnOff starts with
// GlobalSceneControl true, as the daemon has always served it.
//
// Speaker (speaker.element.ts:12) requires OnOff and LevelControl, both
// conformance M and neither carrying a feature requirement (:18-19): it is
// the device type the speaker's LevelControl server, without the Lighting
// feature, fits. DimmableLight would be the more obvious host and is the
// wrong one: it requires the LT (Lighting) feature on both OnOff and
// LevelControl (dimmable-light.element.ts:19-33), a surface the speaker's
// server does not serve.
func (s *dimmer) device(ctx context.Context, opts device.Options) (*device.Device, error) {
	with := append(s.declarations(), device.WithChangeNotifier(s))
	if s.lighting != nil {
		with = append(with, onoffdef.Declare{Initial: onoffdef.Patch{GlobalSceneControl: new(true)}})
	}
	var d *device.Device
	switch {
	case s.lighting != nil && s.lighting.extended:
		l, err := device.NewExtendedColorLight(ctx, opts, with...)
		if err != nil {
			return nil, err
		}
		d = l.Device
	case s.lighting != nil:
		l, err := device.NewColorTemperatureLight(ctx, opts, with...)
		if err != nil {
			return nil, err
		}
		d = l.Device
	default:
		sp, err := device.NewSpeaker(ctx, opts, with...)
		if err != nil {
			return nil, err
		}
		d = sp.Device
	}
	srv, err := device.ServerOf[onoffdef.Server](d)
	if err != nil {
		return nil, fmt.Errorf("%s: no default OnOff server: %w", s.name, err)
	}
	s.mu.Lock()
	s.onOff = srv
	s.mu.Unlock()
	followOnOff(d, srv, func(on bool) {
		if s.isOn() == on {
			return // the dimmer switched itself (publishOnOff)
		}
		s.setOn(ctx, on)
		slog.Info(s.kind+".set", slog.String("device", s.name), slog.Bool("on", on))
	})
	return d, nil
}

// publishOnOff stores an on/off change the dimmer made itself — a "with
// On/Off" level command — in its OnOff server, which reports it.
func (s *dimmer) publishOnOff(ctx context.Context, on bool) {
	s.mu.Lock()
	srv := s.onOff
	s.mu.Unlock()
	if srv != nil && srv.Get(ctx).OnOff != on {
		_ = srv.Set(ctx, onoffdef.Patch{OnOff: new(on)})
	}
}

// isOn reads the dimmer's on/off state.
func (s *dimmer) isOn() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.on
}

// setOn switches the dimmer. Turning the speaker on restores OnLevel
// when one is configured — the coupling the LevelControl attribute
// describes, applied where the two clusters actually meet.
func (s *dimmer) setOn(ctx context.Context, on bool) {
	s.mu.Lock()
	s.on = on
	if on && s.onLevel != nil {
		s.level = *s.onLevel
	}
	s.mu.Unlock()
	s.notify(ctx)
}

// CurrentLevel implements [levelcontroldef.LevelSource]. The level is always
// known: this device answers for itself rather than caching a reading taken
// somewhere else.
func (s *dimmer) CurrentLevel(_ context.Context) (uint8, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.level, true
}

// Options implements [levelcontroldef.LevelSource].
func (s *dimmer) Options(_ context.Context) levelcontroldef.OptionsBitmap {
	s.mu.Lock()
	defer s.mu.Unlock()
	return levelcontroldef.OptionsBitmap(s.options)
}

// OnLevel implements [levelcontroldef.LevelSource].
func (s *dimmer) OnLevel(_ context.Context) (uint8, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.onLevel == nil {
		return 0, false
	}
	return *s.onLevel, true
}

// SetOptions implements [levelcontroldef.LevelSource]. The server has already
// refused a bitmap carrying a bit the advertised FeatureMap does not cover.
func (s *dimmer) SetOptions(_ context.Context, options levelcontroldef.OptionsBitmap) error {
	s.mu.Lock()
	s.options = uint8(options)
	s.mu.Unlock()
	slog.Info(s.kind+".options", slog.String("device", s.name), slog.Int("options", int(options)))
	return nil
}

// SetOnLevel implements [levelcontroldef.LevelSource]. A nil level is the
// spec's null: the on-level has no effect.
func (s *dimmer) SetOnLevel(_ context.Context, level *uint8) error {
	s.mu.Lock()
	if level == nil {
		s.onLevel = nil
	} else {
		v := *level
		s.onLevel = &v
	}
	s.mu.Unlock()
	slog.Info(s.kind+".on_level", slog.String("device", s.name), slog.Any("level", level))
	return nil
}

// MoveToLevel implements [levelcontroldef.LevelSource].
func (s *dimmer) MoveToLevel(ctx context.Context, req levelcontroldef.MoveToLevelRequest) error {
	if !s.executes(ctx, uint8(req.OptionsMask), uint8(req.OptionsOverride)) {
		return nil
	}
	s.applyLevel(ctx, req.Level, false)
	return nil
}

// Move implements [levelcontroldef.LevelSource]. With no travel time the move
// arrives at the end of its direction inside the command.
func (s *dimmer) Move(ctx context.Context, req levelcontroldef.MoveRequest) error {
	if !s.executes(ctx, uint8(req.OptionsMask), uint8(req.OptionsOverride)) {
		return nil
	}
	s.applyLevel(ctx, s.moveTarget(uint8(req.MoveMode)), false)
	return nil
}

// Step implements [levelcontroldef.LevelSource].
func (s *dimmer) Step(ctx context.Context, req levelcontroldef.StepRequest) error {
	if !s.executes(ctx, uint8(req.OptionsMask), uint8(req.OptionsOverride)) {
		return nil
	}
	s.applyLevel(ctx, s.steppedLevel(req), false)
	return nil
}

// Stop implements [levelcontroldef.LevelSource]. See the type doc: this model
// never has a move in flight to halt.
func (s *dimmer) Stop(context.Context, levelcontroldef.StopRequest) error { return nil }

// MoveToLevelWithOnOff implements [levelcontroldef.LevelSource].
func (s *dimmer) MoveToLevelWithOnOff(ctx context.Context, req levelcontroldef.MoveToLevelWithOnOffRequest) error {
	s.applyLevel(ctx, req.Level, true)
	return nil
}

// MoveWithOnOff implements [levelcontroldef.LevelSource].
func (s *dimmer) MoveWithOnOff(ctx context.Context, req levelcontroldef.MoveWithOnOffRequest) error {
	s.applyLevel(ctx, s.moveTarget(uint8(req.MoveMode)), true)
	return nil
}

// StepWithOnOff implements [levelcontroldef.LevelSource].
func (s *dimmer) StepWithOnOff(ctx context.Context, req levelcontroldef.StepWithOnOffRequest) error {
	s.applyLevel(ctx, s.steppedLevel(levelcontroldef.StepRequest(req)), true)
	return nil
}

// StopWithOnOff implements [levelcontroldef.LevelSource].
func (s *dimmer) StopWithOnOff(context.Context, levelcontroldef.StopWithOnOffRequest) error {
	return nil
}

// reportFromDevice applies a volume the speaker moved to by itself — its own
// front-panel dial. Like the same method on the other two devices it stands
// in for a southbound event, and the fleet's test is its caller.
func (s *dimmer) reportFromDevice(ctx context.Context, level uint8) {
	s.mu.Lock()
	s.level = level
	s.mu.Unlock()
	slog.Info(s.kind+".reported", slog.String("device", s.name), slog.Int("level", int(level)))
	s.notify(ctx)
}

// executes applies the ExecuteIfOff gate the plain commands carry. It lives
// here rather than in the cluster server because the gate reads the OnOff
// attribute of another cluster on the endpoint, which a single-cluster
// server cannot see (matter.js LevelControlServer.ts:861-863
// at 2fc8945be, #optionsAllowExecution). The bitmap arithmetic is the cluster's, so it
// is the cluster's ([effectiveOptions]).
func (s *dimmer) executes(ctx context.Context, mask, override uint8) bool {
	if s.isOn() {
		return true
	}
	return effectiveOptions(uint8(s.Options(ctx)), mask, override)&uint8(levelcontroldef.OptionsExecuteIfOff) != 0
}

// applyLevel moves the speaker to level. withOnOff drives the on/off state
// along with it: the minimum level turns the speaker off, anything above it
// turns it on.
func (s *dimmer) applyLevel(ctx context.Context, level uint8, withOnOff bool) {
	level = max(level, s.minLevel)
	s.mu.Lock()
	s.level = level
	if withOnOff {
		s.on = level > s.minLevel
	}
	on := s.on
	s.mu.Unlock()
	attrs := []any{slog.String("device", s.name), slog.Int("level", int(level)), slog.Bool("on", on)}
	if s.lighting != nil {
		// The transition engine sets every step of a ramp through here.
		slog.Debug(s.kind+".level", attrs...)
	} else {
		slog.Info(s.kind+".level", attrs...)
	}
	s.notify(ctx)
	if withOnOff {
		s.publishOnOff(ctx, on)
	}
}

// steppedLevel resolves a Step command against the current level, clamped to
// the cluster's own bounds.
func (s *dimmer) steppedLevel(req levelcontroldef.StepRequest) uint8 {
	s.mu.Lock()
	current := s.level
	s.mu.Unlock()
	if uint8(req.StepMode) == uint8(levelcontroldef.StepModeUp) {
		if uint16(current)+uint16(req.StepSize) > uint16(levelMax) {
			return levelMax
		}
		return current + req.StepSize
	}
	if req.StepSize > current-s.minLevel {
		return s.minLevel
	}
	return current - req.StepSize
}

// moveTarget is where a Move ends on a device with no travel time.
func (s *dimmer) moveTarget(moveMode uint8) uint8 {
	if moveMode == uint8(levelcontroldef.MoveModeUp) {
		return levelMax
	}
	return s.minLevel
}

// --- the fleet ----------------------------------------------------------

// fleet is the hard-coded device list this daemon bridges: the host's own
// device models, which [fleet.endpoints] turns into the node's bridged
// endpoints.
type fleet struct {
	// surface are the daemon's surface policies (surface.go), the node's
	// and every device's; nil is the zero value.
	surface surface.Policies

	light    *demoLight
	valve    *demoValve
	selector *demoSelector
	speaker  *dimmer

	// One example device per surface the chip-tool suite drives
	// (internal/chiptool). Each lives in the fleet_*.go file named after
	// its kind.
	ceiling    *dimmer
	fan        *demoFan
	smoke      *demoSmokeAlarm
	pump       *demoPump
	flow       *demoReading
	washer     *demoWasher
	vacuum     *demoVacuum
	thermostat *demoThermostat
	blind      *demoBlind
	lock       *demoLock
	humidity   *demoReading
	occupancy  *demoBinary
	contact    *demoContactSensor
	button     *demoButton
	purifier   *demoAirPurifier
	garage     *demoGarage
	colorLight *dimmer
	fridge     *demoFridge
	airQuality *demoAirQualitySensor
	heater     *demoWaterHeater
	meter      *demoMeter
	dishwasher *demoDishwasher
	oven       *demoOven
	microwave  *demoMicrowave
	dryer      *demoDryer
	evse       *demoEvse
	vacuumArea *vacuumArea
	panel      *demoPanel
	soil       *demoSoilSensor
	// The certification wave's devices (fleet_cert.go).
	lightLevel *demoReading
	barometer  *demoReading
	cooktop    *demoCooktop
	nim        *demoNetworkManager
	// ambient is the hall motion sensor's AmbientContextSensing
	// (fleet_acs.go); nil until endpoints builds it.
	ambient *demoAmbient
	// actions is the Aggregator's Actions host (fleet_node.go).
	actions *demoActions
	// endpointOf resolves a StableKey to its live endpoint id
	// (attachNodeProviders); nil until the node runs.
	endpointOf func(key device.StringKey) (datatype.EndpointNumber, bool)
	// The energy-market devices (fleet_energy_market.go).
	energyTariff    *demoEnergyTariff
	electricalMeter *demoElectricalMeter
	// esa is the state-forecast ESA (fleet_esa.go).
	esa *demoEsa
	// powerSources are the battery parts, whose EndpointList names their
	// own endpoint once the node has numbered them (numberPowerSources).
	powerSources []*device.PowerSource
	// wifi is the root's simulated Wi-Fi link (wifi.go), served with --wifi.
	wifi *demoWiFi
	// otaImages is the OTA provider's test image and consent
	// (ota_provider.go), served with --ota-provider; nil without.
	otaImages *testImages
	// media is the video player and content app pair (media.go), served
	// with --media; nil without.
	media *demoMedia
	// otbr is the ThreadBorderRouter endpoint (otbr.go), served with
	// --otbr; nil without.
	otbr *demoBorderRouter
	// lightSwitch is the On/Off Light Switch of --light-switch
	// (light_switch.go); nil without.
	lightSwitch *demoLightSwitch
	// icd is the ICD cadence and test event triggers of --icd-lit
	// (icd.go); nil without.
	icd *demoICD
	// bridgeSim is the simulated bridge of --bridge-sim (bridge_sim.go);
	// nil without.
	bridgeSim *demoBridgeSim
	// tlsKeys is the root TLS clusters' key store of --tls-sim (tls.go);
	// nil without.
	tlsKeys *tlsKeys
	// camera is the camera and chime of --camera-sim (camera.go); nil
	// without.
	camera *demoCamera
	// rootBattery tells that the root serves a PowerSource (--camera-sim,
	// fleet_cert.go), which PowerSourceConfiguration lists.
	rootBattery bool
	// jointFabric is the administrator of --jointfabric-sim
	// (jointfabric.go); nil without.
	jointFabric *demoJointFabric
	// fabricSync is the fabric-synchronizing administrator of
	// --fabric-sync-sim (fabric_sync.go); nil without.
	fabricSync *demoFabricSync

	// configChange raises the ConfigurationVersion of every bridged device
	// (the app pipe's SimulateConfigurationVersionChange); wired by main.
	configChange func() error
	// openWindow opens the node's own commissioning window (the app pipe's
	// UserIntentCommissioningStart, the user action --custom-flow 1 waits
	// for); wired by assemble.
	openWindow func(context.Context) error
}

// newFleet is the fleet under the daemon's surface policies p: every device
// carries them, or the node refuses it (node.ErrPolicyMismatch).
func newFleet(p surface.Policies) *fleet {
	vacuum := newDemoVacuum("Robot Vacuum")
	light := newDemoLight("Desk Lamp")
	return &fleet{
		surface:    p,
		wifi:       newDemoWiFi(),
		light:      light,
		valve:      newDemoValve("Garden Tap", 600),
		selector:   newDemoSelector("Coffee Machine"),
		speaker:    newDemoSpeaker("Kitchen Speaker", 120),
		ceiling:    newDemoCeilingLight("Ceiling Light"),
		fan:        newDemoFan("Ceiling Fan"),
		smoke:      newDemoSmokeAlarm("Hallway Smoke Alarm"),
		pump:       newDemoPump("Heating Pump"),
		flow:       newDemoReading("Water Meter", 0.8),
		washer:     newDemoWasher("Washing Machine"),
		vacuum:     vacuum,
		thermostat: newDemoThermostat("Living Room Thermostat"),
		blind:      newDemoBlind("Bedroom Blind"),
		lock:       newDemoLock("Front Door"),
		humidity:   newDemoReading("Bathroom Humidity", 48),
		occupancy:  newDemoBinary("Hall Motion", false),
		contact:    newDemoContactSensor("Window Contact"),
		button:     newDemoButton("Wall Button"),
		purifier:   newDemoAirPurifier("Air Purifier"),
		garage:     newDemoGarage("Garage Door"),
		colorLight: newDemoColorLight("Color Bulb"),
		fridge:     newDemoFridge("Kitchen Fridge"),
		airQuality: newDemoAirQualitySensor("Air Quality Sensor"),
		heater:     newDemoWaterHeater("Water Heater"),
		meter:      newDemoMeter("Electricity Meter"),
		dishwasher: newDemoDishwasher("Dishwasher"),
		oven:       newDemoOven("Oven"),
		microwave:  newDemoMicrowave("Microwave"),
		dryer:      newDemoDryer("Tumble Dryer"),
		evse:       newDemoEvse(p.Version, "EV Charger"),
		vacuumArea: newVacuumArea(vacuum),
		panel:      newDemoPanel("Patio Door Panel"),
		soil:       newDemoSoilSensor("Garden Soil"),
		lightLevel: newDemoReading("Patio Light Sensor", 500),
		barometer:  newDemoReading("Barometer", 101.3),
		cooktop:    newDemoCooktop("Cooktop"),
		nim:        newDemoNetworkManager("Network Manager"),
		actions:    newDemoActions(light),

		energyTariff:    newDemoEnergyTariff("Energy Tariff"),
		electricalMeter: newDemoElectricalMeter("Grid Meter"),
		esa:             newDemoEsa("Charger ESA"),
	}
}

// bridged are the Options of a top-level bridged device: its StableKey —
// the load-bearing field, which decides the endpoint number the device gets
// back after a restart and so must render byte-for-byte identically across
// releases.
func bridged(p surface.Policies, key, name string) device.Options {
	return device.Options{
		StableKey: device.StringKey("demo:" + key + ":1"),
		Name:      name,
		Surface:   p,
	}
}

// part are the Options of a part: its own StableKey and the conditions it
// states.
func part(p surface.Policies, key string, conditions ...string) device.Options {
	return device.Options{StableKey: device.StringKey(key), Conditions: conditions, Surface: p}
}

// bridged and part are the daemon's [bridged] and [part] Options under its
// surface policies (surface.go): every device the node takes carries the
// node's policies, or Add refuses it (node.ErrPolicyMismatch).
func (f *fleet) bridged(key, name string) device.Options {
	return bridged(f.surface, key, name)
}

func (f *fleet) part(key string, conditions ...string) device.Options {
	return part(f.surface, key, conditions...)
}

// partOf are the Options of a part of the device built with parent: its
// own StableKey and conditions under the parent's surface policies.
func partOf(parent device.Options, key string, conditions ...string) device.Options {
	return part(parent.Surface, key, conditions...)
}

// smokeDevice is the smoke alarm with its battery: SmokeCoAlarm requires a
// PowerSource device-type component, a part of its own carrying the
// battery, as matter.js composes it (examples/device-smoke-co-alarm,
// parts: [PowerSourceEndpoint]).
func (f *fleet) smokeDevice(ctx context.Context) (*device.SmokeCoAlarm, error) {
	smoke, err := device.NewSmokeCoAlarm(ctx, f.bridged("smoke", f.smoke.name), f.smoke.declaration())
	if err != nil {
		return nil, err
	}
	battery, err := device.NewPowerSource(ctx, f.part("demo:smoke:battery"), batteryDeclaration(f.smoke.battery))
	if err != nil {
		return nil, err
	}
	if err := smoke.AddPart(battery.Device); err != nil {
		return nil, err
	}
	f.smoke.bind(smoke)
	f.powerSources = append(f.powerSources, battery)
	return smoke, nil
}

// vacuumDevice is the robot with its ServiceArea on the same endpoint
// (fleet_servicearea.go).
func (f *fleet) vacuumDevice(ctx context.Context) (*device.RoboticVacuumCleaner, error) {
	d, err := device.NewRoboticVacuumCleaner(ctx, f.bridged("vacuum", f.vacuum.name),
		append(f.vacuum.declarations(), f.vacuumArea.declaration())...)
	if err != nil {
		return nil, err
	}
	f.vacuum.bind(d)
	f.vacuumArea.bind(d)
	return d, nil
}

// numberPowerSources sets each PowerSource part's EndpointList to its own
// endpoint, once the node has numbered the parts.
func (f *fleet) numberPowerSources(ctx context.Context) error {
	sources := f.powerSources
	if f.evse.power != nil {
		sources = append(sources, f.evse.power)
	}
	errs := make([]error, 0, len(sources))
	for _, ps := range sources {
		errs = append(errs, powerSourceEndpointList(ctx, ps))
	}
	errs = append(errs, f.bridgeSim.numberPowerSource(ctx))
	return errors.Join(errs...)
}

// endpoints builds the fleet's bridged endpoints, in the order their
// endpoint numbers were first given out: the original five, then one
// device per surface the chip-tool suite drives, appended so the first
// five keep their numbers on a database written by an earlier release of
// this example. A part follows its device. Call it once: each device
// holds the servers it is built with.
func (f *fleet) endpoints(ctx context.Context) ([]node.Endpoint, error) { //nolint:funlen // the fleet's literal list, one device per line
	var (
		out  []node.Endpoint
		errs []error
	)
	add := func(ep node.Endpoint, err error) {
		// A constructor's nil device arrives as a typed nil (*T)(nil)
		// inside the interface, which "ep != nil" takes for a device:
		// nilEndpoint looks inside.
		if errors.Is(err, surface.ErrWithheld) && !nilEndpoint(ep) {
			// Withheld by --spec-level: the node records it at Add
			// (addAll, surface.go).
			out = append(out, ep)
			return
		}
		if err != nil {
			errs = append(errs, err)
			return
		}
		if nilEndpoint(ep) {
			errs = append(errs, errors.New("a device constructor returned no device and no error"))
			return
		}
		out = append(out, ep)
	}
	add(f.light.device(ctx, f.bridged("light", f.light.name)))
	add(device.NewTemperatureSensor(ctx, f.bridged("thermometer", "Study Thermometer"), temperatureDeclaration(thermometerCelsius)))
	valveOpts := f.bridged("valve", f.valve.name)
	add(device.NewWaterValve(ctx, valveOpts, f.valve.declaration(valveOpts.Surface.Extensions.Has(valveRow))))
	add(device.NewModeSelect(ctx, f.bridged("selector", f.selector.name), f.selector.declaration()))
	add(f.speaker.device(ctx, f.bridged("speaker", f.speaker.name)))

	add(f.ceiling.device(ctx, f.bridged("ceiling", f.ceiling.name)))
	add(f.fan.device(ctx, f.bridged("fan", f.fan.name)))
	add(f.smokeDevice(ctx))
	add(f.pump.device(ctx, f.bridged("pump", f.pump.name)))
	add(f.flow.flowSensor(ctx, f.bridged("flow", f.flow.name)))
	add(f.washer.device(ctx, f.bridged("washer", f.washer.name)))
	add(f.vacuumDevice(ctx))
	add(f.thermostat.device(ctx, f.bridged("thermostat", f.thermostat.name)))
	add(f.blind.device(ctx, f.bridged("blind", f.blind.name)))
	add(device.NewDoorLock(ctx, f.bridged("lock", f.lock.name), f.lock.declaration()))
	add(f.humidity.humiditySensor(ctx, f.bridged("humidity", f.humidity.name)))
	// The hall motion sensor also senses ambient context (fleet_acs.go).
	if ambient, err := newDemoAmbient(f.surface.Version); err != nil { //nolint:contextcheck // the server is built before any request: no caller's context applies
		errs = append(errs, err)
	} else {
		f.ambient = ambient
		add(f.occupancy.occupancySensor(ctx, f.bridged("occupancy", f.occupancy.name), ambient.declaration()))
	}
	add(f.contact.device(ctx, f.bridged("contact", f.contact.name)))
	add(f.button.device(ctx, f.bridged("button", f.button.name)))
	add(device.NewAirPurifier(ctx, f.bridged("purifier", f.purifier.name), f.purifier.declarations()...))
	add(f.garage.device(ctx, f.bridged("garage", f.garage.name)))
	add(f.colorLight.device(ctx, f.bridged("colorlight", f.colorLight.name)))
	// Refrigerator requires a TemperatureControlledCabinet part: the
	// compartment is a part of the fridge's endpoint.
	add(f.fridge.device(ctx, f.bridged("fridge", f.fridge.name)))
	add(f.airQuality.device(ctx, f.bridged("airquality", f.airQuality.name)))
	add(f.heater.device(ctx, f.bridged("waterheater", f.heater.name)))
	add(f.meter.device(ctx, f.bridged("meter", f.meter.name)))
	add(f.dishwasher.device(ctx, f.bridged("dishwasher", f.dishwasher.name)))
	// Oven requires a TemperatureControlledCabinet part with the Heater
	// condition: the cavity is a part of the oven's endpoint.
	add(f.oven.device(ctx, f.bridged("oven", f.oven.name)))
	add(f.microwave.device(ctx, f.bridged("microwave", f.microwave.name)))
	add(f.dryer.device(ctx, f.bridged("dryer", f.dryer.name)))
	// EnergyEvse requires PowerSource, DeviceEnergyManagement and
	// ElectricalSensor device types: the charger's parts (fleet_evse.go).
	add(f.evse.device(ctx, f.bridged("evse", f.evse.name)))
	add(f.panel.device(ctx, f.bridged("panel", f.panel.name)))
	add(f.soil.device(ctx, f.bridged("soil", f.soil.name)))
	add(f.energyTariff.device(ctx, f.bridged("tariff", f.energyTariff.name)))
	add(f.electricalMeter.device(ctx, f.bridged("electricalmeter", f.electricalMeter.name)))
	add(f.esa.device(ctx, f.bridged("esa", f.esa.name)))
	// The certification wave's devices (fleet_cert.go).
	add(f.lightLevel.lightSensor(ctx, f.bridged("lightsensor", f.lightLevel.name)))
	add(f.barometer.pressureSensor(ctx, f.bridged("pressure", f.barometer.name)))
	// The cooktop's zone is a part of its endpoint (fleet_kitchen.go).
	add(f.cooktop.device(ctx, f.bridged("cooktop", f.cooktop.name)))
	add(f.nim.device(ctx, f.bridged("nim", f.nim.name)))
	// The media pair (--media, TESTING ONLY) comes last, so every device
	// above keeps its number with or without it.
	if f.media != nil {
		pair, err := f.media.devices(ctx)
		if err != nil {
			errs = append(errs, err)
		}
		out = append(out, pair...)
	}
	// The border router (--otbr) comes after it, for the same reason.
	if f.otbr != nil {
		out = append(out, f.otbr.device)
	}
	// The light switch (--light-switch, TESTING ONLY) comes last.
	if f.lightSwitch != nil {
		out = append(out, f.lightSwitch.dev)
	}
	// The simulated bridge (--bridge-sim, TESTING ONLY) comes after it.
	if f.bridgeSim != nil {
		out = append(out, f.bridgeSim.endpoints()...)
	}
	// The Joint Fabric administrator (--jointfabric-sim, TESTING ONLY).
	if f.jointFabric != nil {
		eps, err := f.jointFabric.devices(ctx)
		if err != nil {
			errs = append(errs, err)
		}
		out = append(out, eps...)
	}
	// The camera and the chime (--camera-sim, TESTING ONLY) come last.
	if f.camera != nil {
		pair, err := f.camera.devices(ctx)
		if err != nil {
			errs = append(errs, err)
		}
		out = append(out, pair...)
	}
	if err := errors.Join(errs...); err != nil {
		return nil, fmt.Errorf("fleet: %w", err)
	}
	return out, nil
}

// satinWhite is the ProductAppearance the daemon serves on the root
// (BasicInformation, TC-BINFO-3.1) and on the Desk Lamp
// (BridgedDeviceBasicInformation, TC-BRBINFO-3.1): a satin white finish.
func satinWhite() *binfodef.ProductAppearanceStruct {
	return &binfodef.ProductAppearanceStruct{Finish: binfodef.ProductFinishSatin, PrimaryColor: spec.ValueOf(binfodef.ColorWhite)}
}
