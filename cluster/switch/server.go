// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Package switchserver is the Matter Switch cluster server (0x003B): a
// port of matter.js SwitchBaseServer
// (packages/node/src/behaviors/switch/SwitchServer.ts at effbe2151), the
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
//     (#handleRawPosition :128-151, #handleDebouncedPosition :153-157).
//   - [Server.SetCurrentPosition] is a position the host debounced itself,
//     matter.js's write of `currentPosition` (#handleWrittenPosition
//     :177-190).
//   - Both end in the same decision (#decidePosition :230-326): the events
//     of a latching switch (SwitchLatched), of a momentary one
//     (InitialPress, ShortRelease, LongPress, LongRelease) and of its
//     multi-press sequences (MultiPressOngoing, MultiPressComplete), with
//     the long-press and multi-press timers on [clock.Clock].
//   - The decided events and CurrentPosition writes apply in the order the
//     inputs occurred (the result queue, #queueEvent :219-227 and
//     #applyResults :204-217).
//
// A source that knows only gestures keeps its path: the server implements
// [contract.SwitchEventEmitter], so a host that narrates InitialPress,
// ShortRelease, LongPress and LongRelease reaches the same events and
// moves CurrentPosition with them. Report a switch through positions or
// through gestures, not both — matter.js says the same of rawPosition and
// currentPosition (the class doc, :63-64).
package switchserver

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/internal/hostcall"

	"thingfabric.dev/go-fabric/clock"
	swdef "thingfabric.dev/go-fabric/cluster/spec/switchcluster"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

// The defaults of matter.js's added state (SwitchServer.ts:14-15,
// :465-475).
const (
	// DefaultLongPressDelay is DEFAULT_LONG_PRESS_DELAY, Seconds(2) (:15).
	DefaultLongPressDelay = 2 * time.Second
	// DefaultMultiPressDelay is DEFAULT_MULTIPRESS_DELAY, Millis(300) (:14).
	DefaultMultiPressDelay = 300 * time.Millisecond
	// DefaultNumberOfPositions is the State default (:474).
	DefaultNumberOfPositions uint8 = 2
	// DefaultMultiPressMax is the State default (:475).
	DefaultMultiPressMax uint8 = 2
)

// ErrConfig reports a configuration the cluster's model refuses.
var ErrConfig = errors.New("switch: configuration outside the cluster's model")

// ErrPositionOutOfRange reports a position outside 0..NumberOfPositions-1.
// The error [Server.SetRawPosition] and [Server.SetCurrentPosition] return
// wraps it and answers CONSTRAINT_ERROR (matter.js #assertPositionInRange
// :122-126).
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
	// Features is the FeatureMap selection; the definition's conformance
	// is checked.
	Features swdef.Feature
	// Endpoint is the endpoint the events are addressed to; 0 leaves it to
	// the bridge, which sets it at assembly ([Server.SetEndpoint]).
	Endpoint datatype.EndpointNumber
	// NumberOfPositions is the attribute; 0 is 2 (:474).
	NumberOfPositions uint8
	// MultiPressMax is the attribute (MSM only); 0 is 2 (:475).
	MultiPressMax uint8
	// CurrentPosition is the position the switch starts in; rawPosition
	// starts there too (initialize :81-82).
	CurrentPosition uint8
	// MomentaryNeutralPosition is the position a momentary switch rests
	// in (:471, default 0).
	MomentaryNeutralPosition uint8
	// DebounceDelay debounces [Server.SetRawPosition]; 0 decides a raw
	// position at once (debounceDelay, optional, :462).
	DebounceDelay time.Duration
	// LongPressDelay is the hold that makes a press long (MSL); 0 is
	// [DefaultLongPressDelay] (:465).
	LongPressDelay time.Duration
	// MultiPressDelay is the release that ends a multi-press sequence
	// (MSM); 0 is [DefaultMultiPressDelay] (:468).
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
// Locking. Every input — a position, a gesture, a timer — is decided
// under one mutex at the moment it occurs, as matter.js decides its input
// reactors synchronously and unlocked (initialize :88-94). The decided
// events and CurrentPosition writes leave the server in that order
// through one outbox, delivered with no lock held, so an event emitter or
// a change listener may read the server. matter.js's switch state lock —
// the transaction lock its #applyQueuedResults reactor and resetState wait
// for (:95, :104-105) — is the [Server.hold] seam: while it is held,
// queued results wait and [Server.ResetState] waits.
type Server struct {
	*specserver.Server

	clock clock.Clock
	ls    bool
	msr   bool
	msl   bool
	msm   bool
	as    bool

	// mu guards the state below it, held through observe: the switch state
	// lock (held, lockFree, applyPending), the endpoint, the positions and
	// delays, the timers, the decided results and the outbox. lockFree waits
	// on it. See Locking above.
	mu sync.Mutex
	// held is matter.js's switch state lock taken by another transaction;
	// lockFree is signalled when it is released.
	held     bool
	lockFree *sync.Cond
	// applyPending is a resultsQueued reaction that waits for the lock.
	applyPending bool

	endpoint datatype.EndpointNumber

	// State (SwitchServer.ts:454-476). NumberOfPositions and MultiPressMax
	// are the store's ([Server.positions], [Server.pressMax]).
	currentPosition uint8
	rawPosition     uint8
	debounceDelay   time.Duration
	longPressDelay  time.Duration
	multiPressDelay time.Duration
	neutralPosition uint8

	// Internal (SwitchServer.ts:401-452).
	debounceTimer   timerSlot
	longPressTimer  timerSlot
	multiPressTimer timerSlot
	results         []result
	// positionBeingWritten is the position this server writes to
	// currentPosition (-1: none).
	positionBeingWritten       int
	multiPressSequenceActive   bool
	currentNumberOfPresses     int
	multiPressReportingAborted bool
	currentPressReported       bool
	previouslyReportedPosition uint8
	previousMultiPressPosition int // -1: null
	currentLongPressPosition   int // -1: null
	currentIsLongPress         bool
	outbox                     []delivery
	draining                   bool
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
// press logic, not the store, holds it (review #91, issue #768).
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
// the store, so the promoted Value would answer the position of New
// (review C6 N5).
func (s *Server) Value(attrID datatype.AttributeID) (any, bool) {
	if v, ok := (positionSource{s}).value(attrID); ok {
		return v, true
	}
	return s.Server.Value(attrID)
}

// result is one decided consequence of an input (SwitchBaseServer.Result,
// :389-399): an event to emit, or a write of currentPosition.
type result struct {
	ctx      context.Context // the deciding input's
	event    datatype.EventID
	payload  any
	position uint8
	isWrite  bool
}

// changeKind names an attribute change in the outbox.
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
		clock:                      clock.Or(cfg.Clock),
		ls:                         cfg.Features&swdef.FeatureLatchingSwitch != 0,
		msr:                        cfg.Features&swdef.FeatureMomentarySwitchRelease != 0,
		msl:                        cfg.Features&swdef.FeatureMomentarySwitchLongPress != 0,
		msm:                        msm,
		as:                         cfg.Features&swdef.FeatureActionSwitch != 0,
		endpoint:                   cfg.Endpoint,
		currentPosition:            cfg.CurrentPosition,
		rawPosition:                cfg.CurrentPosition,
		debounceDelay:              cfg.DebounceDelay,
		longPressDelay:             cmpOr(cfg.LongPressDelay, DefaultLongPressDelay),
		multiPressDelay:            cmpOr(cfg.MultiPressDelay, DefaultMultiPressDelay),
		neutralPosition:            cfg.MomentaryNeutralPosition,
		positionBeingWritten:       -1,
		currentNumberOfPresses:     1,
		previouslyReportedPosition: cfg.CurrentPosition,
		previousMultiPressPosition: -1,
		currentLongPressPosition:   -1,
	}
	s.reported.Store(uint32(cfg.CurrentPosition))
	srv, err := specserver.New(swdef.Definition, specserver.Selection{Features: uint32(cfg.Features)},
		specserver.Config{Initial: initial, Source: positionSource{s}, AroundStore: s.aroundStore})
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrConfig, err)
	}
	if cfg.CurrentPosition >= n || cfg.MomentaryNeutralPosition >= n {
		return nil, fmt.Errorf("%w: CurrentPosition %d, MomentaryNeutralPosition %d with %d positions",
			ErrConfig, cfg.CurrentPosition, cfg.MomentaryNeutralPosition, n)
	}
	s.Server = srv
	s.lockFree = sync.NewCond(&s.mu)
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

func cmpOr(d, def time.Duration) time.Duration {
	if d == 0 {
		return def
	}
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

// SetDebounceDelay sets the debounce delay of [Server.SetRawPosition]; 0
// decides a raw position at once (matter.js state.debounceDelay, :462).
func (s *Server) SetDebounceDelay(d time.Duration) {
	s.mu.Lock()
	s.debounceDelay = d
	s.mu.Unlock()
}

// SetLongPressDelay sets the hold that makes a press long; 0 is
// [DefaultLongPressDelay] (state.longPressDelay, :465). A timer already
// running keeps its delay.
func (s *Server) SetLongPressDelay(d time.Duration) {
	s.mu.Lock()
	s.longPressDelay = cmpOr(d, DefaultLongPressDelay)
	s.mu.Unlock()
}

// SetMultiPressDelay sets the release that ends a multi-press sequence; 0
// is [DefaultMultiPressDelay] (state.multiPressDelay, :468).
func (s *Server) SetMultiPressDelay(d time.Duration) {
	s.mu.Lock()
	s.multiPressDelay = cmpOr(d, DefaultMultiPressDelay)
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
	s.drain()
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
// SwitchServer.ts:177-190, the currentPosition$Changed reactor :91). The
// written position supersedes position writes still queued, not the
// events queued before it. A position outside the range is refused with
// CONSTRAINT_ERROR (:86); an unchanged one changes nothing. ctx is the
// host's, entered as [Server.SetRawPosition] enters it.
func (s *Server) SetCurrentPosition(ctx context.Context, position uint8) error {
	ctx = hostcall.Enter(ctx)
	s.mu.Lock()
	if err := s.assertPositionInRange(position); err != nil {
		s.mu.Unlock()
		return err
	}
	s.writeCurrentPosition(ctx, position)
	s.mu.Unlock()
	s.drain()
	return nil
}

// writeCurrentPosition is a write of currentPosition: matter.js runs the
// currentPosition$Changed reactor (#handleWrittenPosition) before any
// later observer, so its events leave before the change, which is
// reported under ctx. The caller holds s.mu.
func (s *Server) writeCurrentPosition(ctx context.Context, position uint8) {
	if position == s.currentPosition {
		return
	}
	old := s.currentPosition
	s.currentPosition = position
	s.handleWrittenPosition(ctx, position)
	s.push(delivery{ctx: ctx, kind: changeCurrentPosition, oldValue: old, newValue: position})
}

// handleRawPosition mirrors matter.js SwitchServer.ts:128-151.
func (s *Server) handleRawPosition(ctx context.Context, position uint8) {
	s.debounceTimer.stop()

	// Nothing is left to debounce for the decided position, such as after
	// ResetState resynchronized rawPosition (:131-134).
	if position == s.previouslyReportedPosition {
		return
	}

	// With a debounce delay the raw position is debounced, else it is used
	// at once (:136-143).
	if s.debounceDelay > 0 {
		s.startTimer(ctx, &s.debounceTimer, s.debounceDelay, func(ctx context.Context) { s.handleDebouncedPosition(ctx, position) })
		return
	}

	// With nothing queued currentPosition equals the decided position, so
	// a direct write is decided correctly (:145-150).
	if len(s.results) > 0 {
		s.handleDebouncedPosition(ctx, position)
	} else {
		s.writeCurrentPosition(ctx, position)
	}
}

// handleDebouncedPosition mirrors matter.js SwitchServer.ts:153-157.
func (s *Server) handleDebouncedPosition(ctx context.Context, position uint8) {
	if s.queuePosition(ctx, position) {
		s.resultsQueued()
	}
}

// queuePosition decides a change to position and queues its events and
// its write of currentPosition; false if the position is unchanged.
// Mirrors matter.js SwitchServer.ts:164-171.
func (s *Server) queuePosition(ctx context.Context, position uint8) bool {
	if position == s.previouslyReportedPosition {
		return false
	}
	s.decidePosition(ctx, position)
	s.results = append(s.results, result{ctx: ctx, isWrite: true, position: position})
	return true
}

// handleWrittenPosition mirrors matter.js SwitchServer.ts:177-190: a write
// by the application is an input of its own; the server's own writes were
// decided when they were queued.
func (s *Server) handleWrittenPosition(ctx context.Context, position uint8) {
	if int(position) == s.positionBeingWritten {
		s.positionBeingWritten = -1
		return
	}

	// The written position supersedes queued writes, which would revert
	// it, but not the events queued before it (:183-184).
	s.results = slices.DeleteFunc(s.results, func(r result) bool { return r.isWrite })

	if position != s.previouslyReportedPosition {
		s.decidePosition(ctx, position)
	}
	s.applyResults()
}

// resultsQueued is matter.js's resultsQueued observable, whose reactor
// #applyQueuedResults runs with the switch state lock (:95, :192-196):
// while the lock is held the application waits for its release.
func (s *Server) resultsQueued() {
	if s.held {
		s.applyPending = true
		return
	}
	for s.applyResults() {
	}
}

// applyResults applies queued results in order, up to and including the
// next position write, so each write commits on its own and no change is
// coalesced away; it reports whether results remain. Mirrors matter.js
// SwitchServer.ts:204-217.
func (s *Server) applyResults() bool {
	for len(s.results) > 0 {
		r := s.results[0]
		s.results = s.results[1:]
		if !r.isWrite {
			s.push(delivery{ctx: r.ctx, kind: changeEvent, event: r.event, payload: r.payload})
			continue
		}
		s.positionBeingWritten = int(r.position)
		s.writeCurrentPosition(r.ctx, r.position)
		break
	}
	return len(s.results) > 0
}

// queueEvent mirrors matter.js SwitchServer.ts:219-227. An event the
// feature selection does not emit is dropped when it is applied, as
// matter.js's `event(server.events)?.emit` finds no such event.
func (s *Server) queueEvent(ctx context.Context, event datatype.EventID, payload any) {
	s.results = append(s.results, result{ctx: ctx, event: event, payload: payload})
}

// decidePosition decides the events of a change to position and starts or
// stops the timers it affects. Mirrors matter.js SwitchServer.ts:230-326.
func (s *Server) decidePosition(ctx context.Context, position uint8) {
	previousPosition := s.previouslyReportedPosition
	s.previouslyReportedPosition = position

	if s.ls {
		// A latching switch reports each change of position (:234-238;
		// Application Cluster §1.13.6.1).
		s.queueEvent(ctx, swdef.EventSwitchLatched, swdef.SwitchLatchedEvent{NewPosition: position})
		return
	}

	neutral := s.neutralPosition
	isPressed := position != neutral

	// A move between two pressed positions, as with a joystick, continues
	// the press instead of starting a new one (:243-244).
	isMove := isPressed && previousPosition != neutral

	// A press reported as long stays one press until its release; an
	// action switch reports one press per cycle (:248-251).
	var isNewPress bool
	if s.as {
		isNewPress = !isMove && !s.multiPressSequenceActive
	} else {
		isNewPress = !isMove || !s.currentIsLongPress
	}

	// Momentary switch (:253-262).
	if isPressed && isNewPress {
		if !s.multiPressReportingAborted {
			s.queueEvent(ctx, swdef.EventInitialPress, swdef.InitialPressEvent{NewPosition: position})
			s.currentPressReported = true
		} else if !isMove {
			s.currentPressReported = false
		}
	}

	switch {
	case s.msl:
		switch {
		case !isPressed:
			if s.currentIsLongPress {
				// Released after a LongPress since the previous
				// InitialPress (:266-270).
				s.queueEvent(ctx, swdef.EventLongRelease, swdef.LongReleaseEvent{PreviousPosition: previousPosition})
			} else if s.currentLongPressPosition >= 0 && !s.as && s.currentPressReported {
				// Released with no LongPress since the previous
				// InitialPress (:271-280).
				s.queueEvent(ctx, swdef.EventShortRelease, swdef.ShortReleaseEvent{PreviousPosition: previousPosition})
			}
			s.longPressTimer.stop()
			s.currentIsLongPress = false
			s.currentLongPressPosition = -1
		case isMove && (s.as || s.currentIsLongPress):
			// Long press detection restarts with each InitialPress, which
			// this move does not report (:285-287).
			s.currentLongPressPosition = int(position)
		default:
			// :288-296.
			s.longPressTimer.stop()
			s.currentIsLongPress = false
			s.currentLongPressPosition = int(position)
			s.startTimer(ctx, &s.longPressTimer, s.longPressDelay, s.handleLongPress)
		}
	case s.msr && !isPressed && s.currentPressReported:
		// Without MSL a release is short, even after a long hold
		// (:297-301).
		s.queueEvent(ctx, swdef.EventShortRelease, swdef.ShortReleaseEvent{PreviousPosition: previousPosition})
	}

	if !isPressed {
		s.currentPressReported = false
	}

	if s.msm {
		// :307-325.
		if !isPressed {
			if s.multiPressSequenceActive {
				s.previousMultiPressPosition = int(previousPosition)
				s.startTimer(ctx, &s.multiPressTimer, s.multiPressDelay, s.handleMultiPressComplete)
			}
		} else if !isMove {
			s.multiPressTimer.stop()
			if !s.multiPressSequenceActive {
				s.multiPressSequenceActive = true
			} else if !s.multiPressReportingAborted {
				s.countFurtherPress(ctx, position)
			}
		}
	}
}

// countFurtherPress mirrors matter.js SwitchServer.ts:328-340.
func (s *Server) countFurtherPress(ctx context.Context, position uint8) {
	s.currentNumberOfPresses++
	counted := s.currentNumberOfPresses

	if counted > int(s.pressMax()) {
		s.multiPressReportingAborted = true
		return
	}

	if !s.as {
		s.queueEvent(ctx, swdef.EventMultiPressOngoing, swdef.MultiPressOngoingEvent{
			NewPosition: position, CurrentNumberOfPressesCounted: uint8(counted), //nolint:gosec // counted ≤ multiPressMax, a uint8
		})
	}
}

// handleLongPress runs when the switch was held in one press for the
// long-press delay. Mirrors matter.js SwitchServer.ts:343-354: a long press
// only starts a cycle of its own; inside a multi-press sequence it counts
// as a press.
func (s *Server) handleLongPress(ctx context.Context) {
	position := s.currentLongPressPosition
	if position < 0 || s.currentNumberOfPresses > 1 {
		return
	}
	s.queueEvent(ctx, swdef.EventLongPress, swdef.LongPressEvent{NewPosition: uint8(position)}) //nolint:gosec // a position, a uint8
	s.currentIsLongPress = true
	s.endMultiPressSequence()
	s.resultsQueued()
}

// handleMultiPressComplete runs when the switch stayed released for the
// multi-press delay. Mirrors matter.js SwitchServer.ts:357-370.
func (s *Server) handleMultiPressComplete(ctx context.Context) {
	if prev := s.previousMultiPressPosition; prev >= 0 {
		total := s.currentNumberOfPresses
		if s.multiPressReportingAborted {
			total = 0
		}
		s.queueEvent(ctx, swdef.EventMultiPressComplete, swdef.MultiPressCompleteEvent{
			PreviousPosition:            uint8(prev),  //nolint:gosec // a position, a uint8
			TotalNumberOfPressesCounted: uint8(total), //nolint:gosec // ≤ multiPressMax + 1, a uint8 count
		})
		s.resultsQueued()
	}
	s.endMultiPressSequence()
}

// endMultiPressSequence mirrors matter.js SwitchServer.ts:372-377.
func (s *Server) endMultiPressSequence() {
	s.multiPressSequenceActive = false
	s.currentNumberOfPresses = 1
	s.multiPressReportingAborted = false
	s.previousMultiPressPosition = -1
}

// ResetState starts a clean cycle, mainly for automated tests: it waits
// for the switch state lock, then drops pending debounced positions,
// timers and results not applied yet, so nothing from before the reset is
// reported or written after it, and continues from the current position.
// Mirrors matter.js SwitchServer.ts:98-119. ctx is the host's, entered as
// [Server.SetRawPosition] enters it.
func (s *Server) ResetState(ctx context.Context) {
	ctx = hostcall.Enter(ctx)
	s.mu.Lock()
	for s.held {
		s.lockFree.Wait()
	}
	s.resetLocked(ctx)
	s.mu.Unlock()
	s.drain()
}

// resetLocked is resetState's body (:106-116) under the lock, decided
// under ctx.
func (s *Server) resetLocked(ctx context.Context) {
	s.debounceTimer.stop()
	s.multiPressTimer.stop()
	s.longPressTimer.stop()
	s.results = nil
	s.positionBeingWritten = -1
	s.previouslyReportedPosition = s.currentPosition
	s.currentLongPressPosition = -1
	s.currentIsLongPress = false
	s.currentPressReported = false
	s.endMultiPressSequence()
	s.setRawPositionLocked(ctx, s.currentPosition)
}

// MatterClose implements [contract.Lifecycle]: the bridge calls it
// when the server leaves the topology or stops, and it stops the debounce,
// long-press and multi-press timers, so none fires an event or a position
// write after the bridge let the server go. The server stays usable; the
// next input arms them again. Mirrors matter.js
// packages/node/src/behaviors/switch/SwitchServer.ts:379-384 at effbe2151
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

// hold takes matter.js's switch state lock for another transaction: until
// [Server.release], queued results wait and ResetState waits. It is the
// seam of the parity tests' holdingSwitchLock (SwitchServerTest.ts:98-104).
func (s *Server) hold() {
	s.mu.Lock()
	s.held = true
	s.mu.Unlock()
}

// release releases the lock taken by hold: the results queued meanwhile
// apply, then a waiting ResetState runs.
func (s *Server) release() {
	s.mu.Lock()
	s.held = false
	if s.applyPending {
		s.applyPending = false
		for s.applyResults() {
		}
	}
	s.lockFree.Broadcast()
	s.mu.Unlock()
	s.drain()
}

// startTimer arms slot to run fn under s.mu after d, unless it is stopped
// or re-armed first; the caller holds s.mu. fn decides under ctx — the
// context of the input that armed the timer — entered (hostcall.Enter,
// concept v15 A15): its host values, none of its request's.
func (s *Server) startTimer(ctx context.Context, slot *timerSlot, d time.Duration, fn func(ctx context.Context)) {
	slot.stop()
	gen, armed := slot.gen, hostcall.Enter(ctx)
	slot.t = s.clock.AfterFunc(d, func() {
		s.mu.Lock()
		if slot.gen != gen {
			s.mu.Unlock()
			return
		}
		slot.t = nil
		fn(armed)
		s.mu.Unlock()
		s.drain()
	})
}

// push appends one delivery to the outbox; the caller holds s.mu.
func (s *Server) push(d delivery) { s.outbox = append(s.outbox, d) }

// drain delivers the outbox in order with no lock held. One goroutine
// drains at a time; an input on another goroutine meanwhile appends and
// leaves its deliveries to the running drain, so the order holds.
func (s *Server) drain() {
	s.mu.Lock()
	if s.draining {
		s.mu.Unlock()
		return
	}
	s.draining = true
	for len(s.outbox) > 0 {
		d := s.outbox[0]
		s.outbox = s.outbox[1:]
		observe := s.observe
		s.mu.Unlock()
		s.deliver(observe, d)
		s.mu.Lock()
	}
	s.draining = false
	s.mu.Unlock()
}

func (s *Server) deliver(observe func(changeKind, uint8, uint8), d delivery) {
	switch d.kind {
	case changeEvent:
		// An event outside EventList is dropped (#queueEvent :225).
		_ = s.EmitEvent(d.ctx, d.event, d.payload)
		return
	case changeCurrentPosition:
		// Validated on input; CurrentPosition is served and reportable,
		// so the report cannot fail. The Source answers the new value.
		s.reported.Store(uint32(d.newValue))
		_ = s.MarkChanged(d.ctx, swdef.AttrCurrentPosition)
	case changeRawPosition:
	}
	if observe != nil {
		observe(d.kind, d.oldValue, d.newValue)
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
// CurrentPosition; the decided position and rawPosition follow it, so a
// later position input is decided from there. An event the server does
// not serve is not queued and answers [ErrEventNotServed]. Both are
// delivered under ctx, entered.
func (s *Server) gesture(ctx context.Context, event datatype.EventID, payload any, position uint8, move bool) error {
	ctx = hostcall.Enter(ctx)
	var err error
	served := slices.Contains(s.MatterDescribe().Events, event)
	if !served {
		err = fmt.Errorf("%w: event 0x%02X", ErrEventNotServed, uint32(event))
	}
	s.mu.Lock()
	if served {
		s.push(delivery{ctx: ctx, kind: changeEvent, event: event, payload: payload})
	}
	if move && position < s.positions() && position != s.currentPosition {
		old := s.currentPosition
		s.currentPosition, s.rawPosition, s.previouslyReportedPosition = position, position, position
		s.push(delivery{ctx: ctx, kind: changeCurrentPosition, oldValue: old, newValue: position})
	}
	s.mu.Unlock()
	s.drain()
	return err
}

// The host methods the typed server's Host returns (brief CK-2).
var _ swdef.Host = (*Server)(nil)
