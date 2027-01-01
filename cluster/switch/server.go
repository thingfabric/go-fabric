// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/node/src/behaviors/switch/SwitchServer.ts (matter.js) — pin lifts are followed function by function.

// Package switchserver is the Matter Switch cluster server (0x003B), with
// the behaviour of matter.js SwitchBaseServer
// (packages/node/src/behaviors/switch/SwitchServer.ts at 2fc8945be), the
// server that derives every Switch event from one stream of switch
// positions. The directory is cluster/switch; `switch` is a Go keyword, so
// the package is named switchserver.
//
// The cluster's identity is its generated definition
// (cluster/spec/switchcluster, ADR 0013): ids, revision, the feature bits
// LS, MS, MSR, MSL, MSM and AS ([Config].Features, matter.js
// SwitchServer.with(...)), the attribute and event lists the selection
// yields, the write statuses and the event payloads. The behaviour is
// matter.js's:
//
//   - [Server.SetRawPosition] is matter.js `rawPosition`: debounced by the
//     debounce delay when one is set, decided at once otherwise
//     (#handleRawPosition SwitchServer.ts:128-151, #handleDebouncedPosition :153-157).
//   - [Server.SetCurrentPosition] is a position the host debounced itself,
//     matter.js's write of `currentPosition` (#handleWrittenPosition
//     :177-190).
//   - Both end in the same decision ([recogniser], #decidePosition and what
//     it calls, SwitchServer.ts:230-377): the events
//     of a latching switch (SwitchLatched), of a momentary one
//     (InitialPress, ShortRelease, LongPress, LongRelease) and of its
//     multi-press sequences (MultiPressOngoing, MultiPressComplete), with
//     the long-press and multi-press timers on [clock.Clock].
//   - The decided events and CurrentPosition changes leave in the order the
//     inputs occurred.
//
// A source that knows only gestures keeps its path: the server implements
// [contract.SwitchEventEmitter], so a host that narrates InitialPress,
// ShortRelease, LongPress and LongRelease reaches the same events and moves
// CurrentPosition with them. Report a switch through positions or through
// gestures, not both — as in matter.js through one of rawPosition and
// currentPosition (SwitchServer.ts:63-64).
package switchserver

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/internal/hostcall"
	"thingfabric.dev/go-fabric/internal/observe"
	"thingfabric.dev/go-fabric/internal/versiondef"
	"thingfabric.dev/go-fabric/schema"

	"thingfabric.dev/go-fabric/clock"
	swdef "thingfabric.dev/go-fabric/cluster/spec/switchcluster"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/outbox"
)

// The defaults of matter.js's added state (SwitchServer.ts:14-15,
// :465-475).
const (
	// DefaultLongPressDelay is DEFAULT_LONG_PRESS_DELAY, Seconds(2)
	// (SwitchServer.ts:15).
	DefaultLongPressDelay = 2 * time.Second
	// DefaultMultiPressDelay is DEFAULT_MULTIPRESS_DELAY, Millis(300)
	// (SwitchServer.ts:14).
	DefaultMultiPressDelay = 300 * time.Millisecond
	// DefaultNumberOfPositions is the State default (SwitchServer.ts:474).
	DefaultNumberOfPositions uint8 = 2
	// DefaultMultiPressMax is the State default (SwitchServer.ts:475).
	DefaultMultiPressMax uint8 = 2
)

// ErrConfig reports a configuration the cluster's model refuses.
var ErrConfig = errors.New("switch: configuration outside the cluster's model")

// ErrPositionOutOfRange reports a position outside 0..NumberOfPositions-1.
// The error [Server.SetRawPosition] and [Server.SetCurrentPosition] return
// wraps it and answers CONSTRAINT_ERROR (matter.js #assertPositionInRange
// SwitchServer.ts:122-126).
var ErrPositionOutOfRange = errors.New("switch: position outside 0..NumberOfPositions-1")

// ErrEventNotServed is the error a gesture input ([Server.FireInitialPress]
// and its siblings) returns for an event the server's features do not
// serve: the event is not recorded, as the delivery drops one outside
// EventList ([Server] deliver), and the position change that goes with
// the gesture is applied all the same.
var ErrEventNotServed = errors.New("switch: event not in the server's EventList")

// Config carries the construction parameters. The zero value of a delay
// or a count is matter.js's default.
type Config struct {
	// Version is the profile of the Matter version the server is built at;
	// required.
	Version *schema.VersionProfile
	// Features is the FeatureMap selection; the definition's conformance
	// is checked.
	Features swdef.Feature
	// Endpoint is the endpoint the events are addressed to; 0 leaves it to
	// the bridge, which sets it at assembly ([Server.SetEndpoint]).
	Endpoint datatype.EndpointNumber
	// NumberOfPositions is the attribute; 0 is 2 (SwitchServer.ts:474).
	NumberOfPositions uint8
	// MultiPressMax is the attribute (MSM only); 0 is 2
	// (SwitchServer.ts:475).
	MultiPressMax uint8
	// CurrentPosition is the position the switch starts in; rawPosition
	// starts there too (initialize SwitchServer.ts:81-82).
	CurrentPosition uint8
	// MomentaryNeutralPosition is the position a momentary switch rests in
	// (SwitchServer.ts:471, default 0).
	MomentaryNeutralPosition uint8
	// DebounceDelay debounces [Server.SetRawPosition]; 0 decides a raw
	// position at once (debounceDelay, optional, SwitchServer.ts:462).
	DebounceDelay time.Duration
	// LongPressDelay is the hold that makes a press long (MSL); 0 is
	// [DefaultLongPressDelay] (SwitchServer.ts:465).
	LongPressDelay time.Duration
	// MultiPressDelay is the release that ends a multi-press sequence (MSM);
	// 0 is [DefaultMultiPressDelay] (SwitchServer.ts:468).
	MultiPressDelay time.Duration
	// Clock runs the debounce, long-press and multi-press timers; nil is
	// [clock.System].
	Clock clock.Clock
}

// Server is the Switch server. It implements [contract.ClusterServer]
// through the generated [specserver.Server] it embeds (reads, the read-only
// write answers, the lists, the data version and the change
// notification), [contract.EventReceiver], [contract.SwitchEventEmitter]
// and [contract.SwitchPositionSink].
//
// Locking. Every input — a position, a gesture, a timer — is decided and
// applied under one mutex at the moment it occurs. Its events and position
// changes leave through one outbox, in the order of the inputs and with no
// lock held, so an event emitter or a change listener may read the server
// and report the next input (notes/parity/by_design.md
// BD-Matter-Switch-LockAsMutexAndOutbox).
type Server struct {
	*specserver.Server

	clock clock.Clock
	// latching is LS, longPress MSL; the other features are the recogniser's.
	latching, longPress bool

	// mu guards the state below it, up to observe. See Locking above.
	mu sync.Mutex

	endpoint datatype.EndpointNumber

	// State (SwitchServer.ts:454-476). NumberOfPositions and MultiPressMax
	// are the store's ([Server.positions], [Server.pressMax]).
	currentPosition uint8
	rawPosition     uint8
	debounceDelay   time.Duration
	longPressDelay  time.Duration
	multiPressDelay time.Duration
	neutralPosition uint8

	debounceTimer   timerSlot
	longPressTimer  timerSlot
	multiPressTimer timerSlot

	// presses decides the events of a momentary switch.
	presses recogniser
	outbox  outbox.Queue
	// observe is the parity tests' seam: told about every change of
	// currentPosition and rawPosition, in delivery order.
	observe func(kind changeKind, oldValue, newValue uint8)

	// reported is CurrentPosition as the server reports it: the position
	// [Server.deliver] wrote last, which a read answers through the
	// server's [specserver.Source] ([positionSource]) and no store path
	// changes ([Server.aroundStore]). currentPosition runs ahead of it by
	// the writes still in the outbox.
	reported atomic.Uint32
}

// positionSource is the Switch server's [specserver.Source]: it answers
// CurrentPosition with the position the server reported last, so the
// press logic, not the store, holds it (issue #768).
type positionSource struct{ s *Server }

func (p positionSource) MatterAttribute(_ context.Context, attrID datatype.AttributeID) (any, bool) {
	return p.value(attrID)
}

// value is the position reported last for CurrentPosition; false for
// every other attribute.
func (p positionSource) value(attrID datatype.AttributeID) (any, bool) {
	if attrID != swdef.AttrCurrentPosition {
		return nil, false
	}
	return uint8(p.s.reported.Load()), true //nolint:gosec // a uint8 stored by deliver
}

// Value is the value the server answers for attrID: CurrentPosition the
// position it reported last — its Source, as MatterRead and StateOf answer
// it — and every other attribute the stored one
// ([specserver.Server.Value]). The press logic holds CurrentPosition, not
// the store, so the promoted Value would answer the position of New.
func (s *Server) Value(attrID datatype.AttributeID) (any, bool) {
	if v, ok := (positionSource{s}).value(attrID); ok {
		return v, true
	}
	return s.Server.Value(attrID)
}

// changeKind names an entry of the outbox.
type changeKind uint8

const (
	changeEvent changeKind = iota
	changeCurrentPosition
	changeRawPosition
)

// delivery is one entry of the outbox: an event, or a change of
// currentPosition or rawPosition.
type delivery struct {
	ctx      context.Context // the deciding input's: the emit and the report run under it
	kind     changeKind
	event    datatype.EventID
	payload  any
	oldValue uint8
	newValue uint8
}

// timerSlot is one of the three timers; gen tells a stale run (one that
// began before it was stopped) to do nothing, as matter.js's Timer.stop
// prevents the callback.
type timerSlot struct {
	t   clock.Timer
	gen uint64
}

func (t *timerSlot) stop() {
	if t.t != nil {
		t.t.Stop()
		t.t = nil
	}
	t.gen++
}

// Compile-time assertions.
var (
	_ contract.ClusterServer      = (*Server)(nil)
	_ contract.Lifecycle          = (*Server)(nil)
	_ contract.EventReceiver      = (*Server)(nil)
	_ contract.SwitchEventEmitter = (*Server)(nil)
	_ contract.SwitchPositionSink = (*Server)(nil)
)

// New builds a Switch server. The feature selection is held to the
// definition's conformance, NumberOfPositions and MultiPressMax to their
// "min 2", CurrentPosition and MomentaryNeutralPosition to the positions.
// Mirrors matter.js SwitchServer.ts:80-96 (initialize): rawPosition and
// the decided position start at CurrentPosition.
func New(cfg Config) (*Server, error) {
	if err := versiondef.Check(cfg.Version, "switchserver.Config"); err != nil {
		return nil, err
	}
	n := cfg.NumberOfPositions
	if n == 0 {
		n = DefaultNumberOfPositions
	}
	initial := map[datatype.AttributeID]any{
		swdef.AttrNumberOfPositions: n,
		swdef.AttrCurrentPosition:   cfg.CurrentPosition,
	}
	msm := cfg.Features&swdef.FeatureMomentarySwitchMultiPress != 0
	mpm := cfg.MultiPressMax
	if mpm == 0 {
		mpm = DefaultMultiPressMax
	}
	if msm {
		initial[swdef.AttrMultiPressMax] = mpm
	}
	s := &Server{
		clock:           clock.Or(cfg.Clock),
		latching:        cfg.Features&swdef.FeatureLatchingSwitch != 0,
		longPress:       cfg.Features&swdef.FeatureMomentarySwitchLongPress != 0,
		endpoint:        cfg.Endpoint,
		currentPosition: cfg.CurrentPosition,
		rawPosition:     cfg.CurrentPosition,
		debounceDelay:   cfg.DebounceDelay,
		longPressDelay:  cmp.Or(cfg.LongPressDelay, DefaultLongPressDelay),
		multiPressDelay: cmp.Or(cfg.MultiPressDelay, DefaultMultiPressDelay),
		neutralPosition: cfg.MomentaryNeutralPosition,
		presses:         recogniser{multiPress: msm, action: cfg.Features&swdef.FeatureActionSwitch != 0},
	}
	s.reported.Store(uint32(cfg.CurrentPosition))
	srv, err := specserver.New(swdef.Definition(cfg.Version), specserver.Selection{Features: uint32(cfg.Features)},
		specserver.Config{Initial: initial, Source: positionSource{s}, AroundStore: s.aroundStore})
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrConfig, err)
	}
	if cfg.CurrentPosition >= n || cfg.MomentaryNeutralPosition >= n {
		return nil, fmt.Errorf("%w: CurrentPosition %d, MomentaryNeutralPosition %d with %d positions",
			ErrConfig, cfg.CurrentPosition, cfg.MomentaryNeutralPosition, n)
	}
	s.Server = srv
	if cfg.Endpoint != 0 {
		// An endpoint the host states is the one the events go to, as
		// the bridge's SetEndpoint would state it.
		s.Server.SetEndpoint(cfg.Endpoint)
	}
	return s, nil
}

// aroundStore is the server's reaction to every store
// ([specserver.Config.AroundStore]): a store of CurrentPosition through
// the embedded server — Set, SetAttributesFrom, SetAttributesKept, a
// [specserver.Tx] — is refused ([specserver.ErrNotHeld]), as the position
// is the press logic's ([Server.SetCurrentPosition], the typed Set through
// [Server.SetAttributes]) and a store would pass its events by. A
// controller's write of the read-only attribute never reaches a store.
func (s *Server) aroundStore(_ context.Context, call specserver.StoreCall, store func(keep func(stored specserver.Siblings)) error) error {
	if _, ok := call.Values[swdef.AttrCurrentPosition]; ok && call.Path != specserver.StoreWrite {
		return fmt.Errorf("%w: switch: CurrentPosition is the press logic's; set it with SetCurrentPosition or SetAttributes", specserver.ErrNotHeld)
	}
	return store(nil)
}

// positions is NumberOfPositions as the store holds it.
//
// It runs under s.mu, and so takes the embedded server's lock under it
// (mu → server lock). No path under the server's lock takes s.mu: the
// Source reads the atomic reported, the AroundStore hook takes no s.mu,
// and deliver runs without it.
func (s *Server) positions() uint8 {
	v, _ := s.Value(swdef.AttrNumberOfPositions)
	n, _ := v.(uint8)
	return n
}

// pressMax is MultiPressMax as the store holds it (served with MSM).
func (s *Server) pressMax() uint8 {
	v, _ := s.Value(swdef.AttrMultiPressMax)
	n, _ := v.(uint8)
	return n
}

// MatterDescribe implements [contract.ClusterServer]. A server built from a
// host's source is kept across materialisations ([contract.ClusterDescription]'s
// KeepInstance): the position, the press under way and its timers are state of
// its own, and a reassembly of the device set beside it ends no press.
func (s *Server) MatterDescribe() contract.ClusterDescription {
	d := s.Server.MatterDescribe()
	d.KeepInstance = true
	return d
}

// SetEndpoint sets the endpoint the events are addressed to; the bridge
// calls it at assembly.
func (s *Server) SetEndpoint(ep datatype.EndpointNumber) {
	s.mu.Lock()
	s.endpoint = ep
	s.mu.Unlock()
	s.Server.SetEndpoint(ep) // the store emits on it (EmitEvent, the typed Record<Event>)
}

// Endpoint returns the endpoint the events are addressed to.
func (s *Server) Endpoint() datatype.EndpointNumber {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.endpoint
}

// CurrentPosition returns the CurrentPosition attribute as last written.
func (s *Server) CurrentPosition() uint8 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.currentPosition
}

// RawPosition returns matter.js's rawPosition: the last raw position
// reported, debounced or not.
func (s *Server) RawPosition() uint8 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.rawPosition
}

// SetClock sets the clock of the timers armed from now on, [Config].Clock
// for a server someone else built: the assembler hands the node's clock to
// the server a measurement materialises. nil is [clock.System].
func (s *Server) SetClock(c clock.Clock) {
	s.mu.Lock()
	s.clock = clock.Or(c)
	s.mu.Unlock()
}

// SetDebounceDelay sets the debounce delay of [Server.SetRawPosition]; 0
// decides a raw position at once (matter.js state.debounceDelay,
// SwitchServer.ts:462).
func (s *Server) SetDebounceDelay(d time.Duration) {
	s.mu.Lock()
	s.debounceDelay = d
	s.mu.Unlock()
}

// SetLongPressDelay sets the hold that makes a press long; 0 is
// [DefaultLongPressDelay] (state.longPressDelay, SwitchServer.ts:465). A
// timer already running keeps its delay.
func (s *Server) SetLongPressDelay(d time.Duration) {
	s.mu.Lock()
	s.longPressDelay = cmp.Or(d, DefaultLongPressDelay)
	s.mu.Unlock()
}

// SetMultiPressDelay sets the release that ends a multi-press sequence; 0 is
// [DefaultMultiPressDelay] (state.multiPressDelay, SwitchServer.ts:468).
func (s *Server) SetMultiPressDelay(d time.Duration) {
	s.mu.Lock()
	s.multiPressDelay = cmp.Or(d, DefaultMultiPressDelay)
	s.mu.Unlock()
}

// SetMatterEventEmitter implements [contract.EventReceiver].
func (s *Server) SetMatterEventEmitter(emitter contract.EventEmitter) {
	s.Server.SetMatterEventEmitter(emitter)
}

// assertPositionInRange mirrors matter.js SwitchServer.ts:122-126; the
// caller holds s.mu.
func (s *Server) assertPositionInRange(position uint8) error {
	if position >= s.positions() {
		return spec.Errorf(contract.StatusConstraintError, "%w", fmt.Errorf("%w: position %d invalid", ErrPositionOutOfRange, position))
	}
	return nil
}

// SetRawPosition reports the switch's raw position, matter.js
// `state.rawPosition`: debounced by the debounce delay when one is set
// (SwitchServer.ts:128-151, the rawPosition$Changed reactor :90). A
// position outside the range is refused with CONSTRAINT_ERROR
// (#assertPositionInRange, the rawPosition$Changing reactor :85); an
// unchanged one changes nothing, as an unchanged state value fires no
// $Changed event in matter.js.
//
// ctx is the host's: entered (internal/hostcall.Enter), the events and
// the change's observers — a debounced position's after its timer
// included — see it, and the call is not abortable.
func (s *Server) SetRawPosition(ctx context.Context, position uint8) error {
	ctx = hostcall.Enter(ctx)
	s.mu.Lock()
	if err := s.assertPositionInRange(position); err != nil {
		s.mu.Unlock()
		return err
	}
	s.setRawPositionLocked(ctx, position)
	s.mu.Unlock()
	s.outbox.Deliver(false)
	return nil
}

// setRawPositionLocked stores a raw position and reacts to its change,
// decided under ctx; the caller holds s.mu.
func (s *Server) setRawPositionLocked(ctx context.Context, position uint8) {
	if position == s.rawPosition {
		return
	}
	old := s.rawPosition
	s.rawPosition = position
	s.push(delivery{ctx: ctx, kind: changeRawPosition, oldValue: old, newValue: position})
	s.handleRawPosition(ctx, position)
}

// SetCurrentPosition reports a position the host debounced itself,
// matter.js's write of `state.currentPosition` (#handleWrittenPosition
// SwitchServer.ts:177-190, the currentPosition$Changed reactor :91). A
// position outside the range is refused with CONSTRAINT_ERROR (:86); an
// unchanged one changes nothing. ctx is the host's, entered as
// [Server.SetRawPosition] enters it.
func (s *Server) SetCurrentPosition(ctx context.Context, position uint8) error {
	ctx = hostcall.Enter(ctx)
	s.mu.Lock()
	if err := s.assertPositionInRange(position); err != nil {
		s.mu.Unlock()
		return err
	}
	s.moveTo(ctx, position)
	s.mu.Unlock()
	s.outbox.Deliver(false)
	return nil
}

// moveTo makes position the current one: the events the move decides, then
// the change of currentPosition, all under ctx; nothing when it is the
// current one. The caller holds s.mu.
func (s *Server) moveTo(ctx context.Context, position uint8) {
	previous := s.currentPosition
	if position == previous {
		return
	}
	s.currentPosition = position
	s.tellMove(ctx, previous, position)
	s.push(delivery{ctx: ctx, kind: changeCurrentPosition, oldValue: previous, newValue: position})
}

// handleRawPosition debounces a raw position when a debounce delay is set
// and moves to it at once otherwise. The current position needs neither: a
// switch that bounced back to it, or a reset, only stops the timer.
// Mirrors matter.js SwitchServer.ts:128-151.
func (s *Server) handleRawPosition(ctx context.Context, position uint8) {
	s.debounceTimer.stop()
	switch {
	case position == s.currentPosition:
	case s.debounceDelay > 0:
		s.startTimer(ctx, &s.debounceTimer, s.debounceDelay, func(ctx context.Context) { s.moveTo(ctx, position) })
	default:
		s.moveTo(ctx, position)
	}
}

// event puts one event in the outbox. One the feature selection does not
// emit is dropped when it is delivered.
func (s *Server) event(ctx context.Context, id datatype.EventID, payload any) {
	s.push(delivery{ctx: ctx, kind: changeEvent, event: id, payload: payload})
}

// tellMove tells what the move from previous to position means: the
// latch's event for each move of a latching switch, else the press logic's. The
// caller holds s.mu.
func (s *Server) tellMove(ctx context.Context, previous, position uint8) {
	if s.latching {
		s.event(ctx, swdef.EventSwitchLatched, swdef.SwitchLatchedEvent{NewPosition: position})
		return
	}
	switch s.neutralPosition {
	case position:
		s.apply(ctx, s.presses.release(previous))
	case previous:
		s.apply(ctx, s.presses.press(position, int(s.pressMax())))
	default:
		s.apply(ctx, s.presses.move(position))
	}
}

// apply carries out v under ctx; the caller holds s.mu.
func (s *Server) apply(ctx context.Context, v verdict) {
	for _, e := range v.events {
		s.event(ctx, e.id, e.data)
	}
	if s.longPress {
		s.setTimer(ctx, &s.longPressTimer, v.hold, s.longPressDelay, s.presses.held)
	}
	s.setTimer(ctx, &s.multiPressTimer, v.gap, s.multiPressDelay, s.presses.paused)
}

// setTimer does to slot what to says; when it ends, the press logic takes ended.
func (s *Server) setTimer(ctx context.Context, slot *timerSlot, to timerVerdict, d time.Duration, ended func() verdict) {
	switch to {
	case timerStays:
	case timerStops:
		slot.stop()
	case timerStarts:
		s.startTimer(ctx, slot, d, func(ctx context.Context) { s.apply(ctx, ended()) })
	}
}

// ResetState ends the cycle under way, for a test that wants a fresh one:
// the timers stop, a raw position still being debounced is forgotten, and
// the current position is where the next input starts. What was decided
// before the call is still delivered. Mirrors matter.js
// SwitchServer.ts:98-119, but for the lock it waits for and the results
// it clears (BD-Matter-Switch-LockAsMutexAndOutbox). ctx is the host's, entered
// as [Server.SetRawPosition] enters it.
func (s *Server) ResetState(ctx context.Context) {
	ctx = hostcall.Enter(ctx)
	s.mu.Lock()
	s.debounceTimer.stop()
	s.multiPressTimer.stop()
	s.longPressTimer.stop()
	s.presses.reset()
	s.setRawPositionLocked(ctx, s.currentPosition)
	s.mu.Unlock()
	s.outbox.Deliver(false)
}

// MatterClose implements [contract.Lifecycle]: the bridge calls it
// when the server leaves the topology or stops, and it stops the debounce,
// long-press and multi-press timers, so none fires an event or a position
// write after the bridge let the server go. The server stays usable; the
// next input arms them again. Mirrors matter.js
// packages/node/src/behaviors/switch/SwitchServer.ts:379-384 at 2fc8945be
// ([Symbol.asyncDispose] stops the three timers and nothing else).
func (s *Server) MatterClose(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.debounceTimer.stop()
	s.longPressTimer.stop()
	s.multiPressTimer.stop()
	return nil
}

// MatterStart implements [contract.Lifecycle]: Server arms nothing ahead;
// the work MatterClose ends starts with the command or report that needs it.
func (*Server) MatterStart(context.Context) error { return nil }

// startTimer arms slot to run fn under s.mu after d, unless it is stopped
// or re-armed first; the caller holds s.mu. fn decides under ctx — the
// context of the input that armed the timer — entered (hostcall.Enter):
// its host values, none of its request's.
func (s *Server) startTimer(ctx context.Context, slot *timerSlot, d time.Duration, fn func(ctx context.Context)) {
	slot.stop()
	gen, armed := slot.gen, hostcall.Enter(ctx)
	slot.t = s.clock.AfterFunc(d, observe.Contained(nil, "matter.switch.panic", "timer", func() {
		s.mu.Lock()
		if slot.gen != gen {
			s.mu.Unlock()
			return
		}
		slot.t = nil
		fn(armed)
		s.mu.Unlock()
		s.outbox.Deliver(false)
	}))
}

// push appends one delivery to the outbox; the caller holds s.mu.
func (s *Server) push(d delivery) { s.outbox.Add(func() { s.deliver(d) }) }

// deliver tells one entry of the outbox, with no lock held.
func (s *Server) deliver(d delivery) {
	switch d.kind {
	case changeEvent:
		// An event outside EventList is dropped (SwitchServer.ts:225).
		_ = s.EmitEvent(d.ctx, d.event, d.payload)
		return
	case changeCurrentPosition:
		// Validated on input; CurrentPosition is served and reportable,
		// so the report cannot fail. The Source answers the new value.
		s.reported.Store(uint32(d.newValue))
		_ = s.MarkChanged(d.ctx, swdef.AttrCurrentPosition)
	case changeRawPosition:
	}
	s.mu.Lock()
	told := s.observe
	s.mu.Unlock()
	if told != nil {
		told(d.kind, d.oldValue, d.newValue)
	}
}

// The gesture input: a source that narrates the Matter gestures itself
// reaches the same events, and the gestures move CurrentPosition — to the
// pressed position on InitialPress, back to the neutral position on a
// release — as matter.js's currentPosition moves during a press. The
// decision machine is not involved: the host decided the gesture.

// FireInitialPress implements [contract.SwitchEventEmitter]: InitialPress,
// then CurrentPosition moves to newPosition (when it is a position). ctx
// is the host's, entered as [Server.SetRawPosition] enters it.
func (s *Server) FireInitialPress(ctx context.Context, newPosition uint8) error {
	return s.gesture(ctx, swdef.EventInitialPress, swdef.InitialPressEvent{NewPosition: newPosition}, newPosition, true)
}

// FireShortRelease implements [contract.SwitchEventEmitter]: ShortRelease
// (MSR), then CurrentPosition returns to the neutral position. ctx is the
// host's, entered as [Server.SetRawPosition] enters it.
func (s *Server) FireShortRelease(ctx context.Context, previousPosition uint8) error {
	return s.gesture(ctx, swdef.EventShortRelease, swdef.ShortReleaseEvent{PreviousPosition: previousPosition}, s.neutral(), true)
}

// FireLongPress implements [contract.SwitchEventEmitter]: LongPress (MSL);
// CurrentPosition stays. ctx is the host's, entered as
// [Server.SetRawPosition] enters it.
func (s *Server) FireLongPress(ctx context.Context, newPosition uint8) error {
	return s.gesture(ctx, swdef.EventLongPress, swdef.LongPressEvent{NewPosition: newPosition}, 0, false)
}

// FireLongRelease implements [contract.SwitchEventEmitter]: LongRelease
// (MSL), then CurrentPosition returns to the neutral position. ctx is the
// host's, entered as [Server.SetRawPosition] enters it.
func (s *Server) FireLongRelease(ctx context.Context, previousPosition uint8) error {
	return s.gesture(ctx, swdef.EventLongRelease, swdef.LongReleaseEvent{PreviousPosition: previousPosition}, s.neutral(), true)
}

func (s *Server) neutral() uint8 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.neutralPosition
}

// gesture emits one narrated event and, with move, writes position to
// CurrentPosition; rawPosition follows it, so a later position input is decided
// from there. An event the server does not serve is not queued and answers
// [ErrEventNotServed]. Both are delivered under ctx, entered.
func (s *Server) gesture(ctx context.Context, event datatype.EventID, payload any, position uint8, move bool) error {
	ctx = hostcall.Enter(ctx)
	var err error
	served := slices.Contains(s.MatterDescribe().Events, event)
	if !served {
		err = fmt.Errorf("%w: event 0x%02X", ErrEventNotServed, uint32(event))
	}
	s.mu.Lock()
	if served {
		s.event(ctx, event, payload)
	}
	if move && position < s.positions() && position != s.currentPosition {
		old := s.currentPosition
		s.currentPosition, s.rawPosition = position, position
		s.push(delivery{ctx: ctx, kind: changeCurrentPosition, oldValue: old, newValue: position})
	}
	s.mu.Unlock()
	s.outbox.Deliver(false)
	return err
}

// The host methods the typed server's Host returns.
var _ swdef.Host = (*Server)(nil)
