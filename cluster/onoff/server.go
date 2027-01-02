// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/node/src/behaviors/on-off/OnOffServer.ts (matter.js) — pin lifts are followed function by function.

package onoff

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	gddef "thingfabric.dev/go-fabric/cluster/spec/generaldiagnostics"
	"thingfabric.dev/go-fabric/schema"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/cluster"
	"thingfabric.dev/go-fabric/cluster/spec"
	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/changetx"
	"thingfabric.dev/go-fabric/internal/hostcall"
	"thingfabric.dev/go-fabric/internal/observe"
	"thingfabric.dev/go-fabric/internal/onoffseam"
	"thingfabric.dev/go-fabric/internal/opqueue"
	"thingfabric.dev/go-fabric/internal/specbase"
	"thingfabric.dev/go-fabric/internal/timedstate"
	"thingfabric.dev/go-fabric/internal/versiondef"
)

// Parts of this file are ported from matter.js:
//   - packages/node/src/behaviors/on-off/OnOffServer.ts: the server's commands, timers and scene handling.

// bootReasonSoftwareUpdateCompleted is GeneralDiagnostics
// BootReasonEnum.SoftwareUpdateCompleted (generaldiagnostics definition,
// value 5); matter.js does not apply StartUpOnOff after it
// (OnOffServer.ts:36).
const bootReasonSoftwareUpdateCompleted = gddef.BootReasonSoftwareUpdateCompleted

// tickPeriod is the period of both countdown timers: matter.js
// Time.getPeriodicTimer(…, Millis(100), …) (OnOffServer.ts:231-235,
// :259-263). OnTime and OffWaitTime are in tenths of a second.
const tickPeriod = 100 * time.Millisecond

// hold is the OnTime / OffWaitTime value that holds a countdown
// indefinitely (OnOffServer.ts:219-220, :241, :312).
const hold = 0xFFFF

// Sink is the optional host port: told about every OnOff change the
// server's on and off logic makes — a command, a countdown that ends —
// before the change is stored. An error refuses the change: a command
// answers FAILURE and nothing it would have changed is stored. It is the
// Go form of a matter.js host overriding on() / off(), which is "enough"
// for the timed actions as well (OnOffServer.ts:143-146, :195-198).
// The host's own changes ([Server.Set]) and the StartUpOnOff applied by
// [New] do not call it.
//
// The Sink runs with no lock held that [Server.Set] or a read of the
// server takes: it may confirm the change through [Server.Set] before it
// returns, on its own goroutine or from any other, and it may read the
// server. Commands, writes and the countdown ticks stay serialised behind
// it — the next one waits until it returned, so one the Sink itself sends
// is refused ([ErrInCommand]). A Set that lands while the
// Sink runs is stored at once; when the Sink consents, the
// command stores its own OnOff over it (see [Server.Set]). A Sink that
// confirms from inside the call passes on the context it was given: the change
// is then a part of the command and told with it. One under any other context
// is told while the Sink runs.
type Sink interface {
	SetOnOff(ctx context.Context, on bool) error
}

// ScenesSetter is the capability of a server whose commands reach the
// endpoint's ScenesManagement ([Scenes]): [Server], and the LevelControl
// and ColorControl servers that share the port. The endpoint layer hands
// it the endpoint's one when it mounts ScenesManagement; a wrapper of such
// a server forwards it, or its commands silently leave the current scene
// valid.
type ScenesSetter interface {
	SetScenes(sc Scenes)
}

// Scenes is the optional port to the endpoint's ScenesManagement: the
// three operations matter.js's OnOffServer calls on
// ScenesManagementServer, named after them. cluster/core's
// ScenesManagement implements it; the endpoint layer hands the endpoint's
// one to the server ([Server.SetScenes]).
type Scenes interface {
	// MakeAllFabricSceneInfoEntriesInvalid ends the current scene's
	// validity: a command changed OnOff (OnOffServer.ts:98-101,
	// :115-118, :120-123).
	MakeAllFabricSceneInfoEntriesInvalid()
	// StoreGlobalScene stores the endpoint's scene-able values as the
	// fabric's global scene (OffWithEffect, OnOffServer.ts:160-166).
	StoreGlobalScene(ctx context.Context, fabricIndex datatype.FabricIndex)
	// RecallGlobalScene applies the fabric's global scene, if stored
	// (OnWithRecallGlobalScene, OnOffServer.ts:176-185). The OnOff value
	// comes back to the server through [Server.MatterApplySceneValues] with
	// ctx. It runs outside the server's queue: it waits for the endpoint's
	// other servers, which may wait for this one.
	RecallGlobalScene(ctx context.Context, fabricIndex datatype.FabricIndex)
}

// timerClock is the timer seam. AfterFunc runs f once after d; stop
// prevents a run that has not begun. Monotonic is the clock's elapsed reading
// ([clock.Clock]).
type timerClock interface {
	Monotonic() time.Duration
	AfterFunc(d time.Duration, f func()) (stop func() bool)
}

// portClock is a [clock.Clock] as the server's timer seam.
type portClock struct{ c clock.Clock }

func (p portClock) Monotonic() time.Duration { return p.c.Monotonic() }

func (p portClock) AfterFunc(d time.Duration, f func()) func() bool {
	return p.c.AfterFunc(d, f).Stop
}

// Config carries the construction parameters.
type Config struct {
	// Version is the profile of the Matter version the server is built at;
	// required.
	Version *schema.VersionProfile
	// Features is the FeatureMap selection.
	Features onoffdef.Feature
	// Sink is the optional host port.
	Sink Sink
	// Initial holds the values the server starts with — the persisted
	// OnOff and StartUpOnOff (quality N), say — checked against the
	// model; setting an attribute the selection does not serve is refused.
	// A served attribute it leaves out starts at false / 0 / null
	// (OnOff, GlobalSceneControl, OnTime and OffWaitTime; StartUpOnOff),
	// the values matter.js's logic reads an unset attribute as
	// (OnOffServer.ts:40, :106, :133, :160).
	Initial onoffdef.Patch
	// BootReason optionally returns the node's GeneralDiagnostics
	// BootReason; StartUpOnOff is not applied after a software update
	// (OnOffServer.ts:36, #getBootReason :325-330, at 2fc8945be). nil
	// applies it.
	BootReason func() gddef.BootReasonEnum
	// TimeSource paces the OnTime / OffWaitTime countdown and the scene
	// transitions; nil is [clock.System].
	TimeSource clock.Clock
	// Bridged marks a server on an endpoint under the Aggregator: matter.js
	// does not apply StartUpOnOff there (OnOffServer.ts:38,
	// `!this.endpoint.ownerOfType(AggregatorEndpoint)`). The device layer sets
	// it for a device added under the Aggregator.
	Bridged bool
	// Scenes is the optional ScenesManagement port; nil serves OnOff
	// without scenes, and the endpoint layer sets it where the endpoint
	// mounts ScenesManagement ([Server.SetScenes]).
	Scenes Scenes
}

// ErrInvalidConfig reports a configuration the cluster's model refuses.
var ErrInvalidConfig = errors.New("onoff: configuration outside the cluster's model")

// reportNotifier is the capability [Server] takes over from its store.
type reportNotifier = contract.AttributeReportNotifier

// Server is the default OnOff server: matter.js OnOffBaseServer
// (packages/node/src/behaviors/on-off/OnOffServer.ts at 2fc8945be). The
// lists, globals, privileges, codecs and write checks come from the
// generated definition through [specserver.Server]; the command logic, the
// StartUpOnOff at construction and the two countdown timers (timed on,
// delayed off) are matter.js's, cited by line.
//
// The DeadFrontBehavior feature has no logic here, as it has none in
// matter.js (OnOffServer.ts:27-28). With a [Scenes] port the scene paths are
// matter.js's: a change of OnOff by a command invalidates the current scene
// (:98-101, :116-118, :120-123), with GlobalSceneControl OffWithEffect stores
// the global scene (:160-166), OnWithRecallGlobalScene recalls it
// (:176-185), and a scene's OnOff value is applied by the server itself — at
// once without a transition time, after it otherwise
// ([Server.MatterApplySceneValues], :268-309).
//
// The recall reaches the endpoint's other servers, whose commands may hold
// their own queue and wait for this one's, so it runs outside op
// ([Server.onWithRecallGlobalScene]).
//
// Two locks. Every operation the server starts itself — a command, a write, a
// timer tick, a scene apply — runs in one queue (op), as matter.js runs the
// timer callbacks with `lock: true` (OnOffServer.ts:234, :262), and stores
// its changes at once when it succeeds, as a matter.js command's transaction
// commits. The listeners are told once the queue is released, in the order the
// changes were stored, a host's [Server.Set] among them
// (cluster.AttributeChanges.PauseChanges): a listener may send the server a
// command. While another goroutine tells, a Set leaves its change to that one and
// returns. The stored state has its own lock (mu), held only while a state is
// read or stored and never across a host port: the host's [Server.Set] takes
// only mu, so a [Sink] that confirms through it — synchronously or from
// another goroutine — never waits on the command that called it (issue #63).
// The cover server's Mover follows the same rule (cluster/cover
// windowcovering_server.go invokeMover).
type Server struct {
	*specserver.Elements
	// OnAttributeReport is srv's: the changes that go on the wire, all of them
	// but the steps of OnTime and OffWaitTime a version with the two as quieter
	// leaves out ([Server.reportsTime]).
	reportNotifier

	srv   *specserver.Server
	host  specserver.HostHandlers
	sink  Sink
	clock timerClock
	// deadlines is clock's as the port's calls are bounded on.
	deadlines clock.Clock
	lighting  bool
	// startUp: New applied StartUpOnOff, so a restore applies it again
	// ([Server.RestoreAttributes]); base is OnOff before it was last
	// applied, under mu after New.
	startUp    bool
	base       bool
	timedOn    ticker
	delayedOff ticker
	// timed is the duration of an OnWithTimedOff, which outlives the server
	// ([contract.KeptState]); started, under mu, that the bridge serves it.
	timed   timedstate.State
	started bool

	// sceneApply is the pending transition-delayed scene apply (matter.js
	// applySceneDelayTimer / applyScenePendingOnOff, OnOffServer.ts:284-289),
	// under mu: [Server.Set] drops it when it changes OnOff.
	sceneApply pendingSceneApply

	// recalling is held over an OnWithRecallGlobalScene, so a second one finds
	// what the first left. It is taken before op and before anything a server
	// the recall reaches takes.
	recalling opqueue.Queue
	// op is the queue: commands, writes, timer ticks, scene applies and
	// the timers' running state. The host never takes it. It is the last of
	// the endpoint's queues (internal/opqueue): its holder calls no other
	// server.
	op opqueue.Queue
	// switches says whether anything switched the device since, which an
	// OnWithRecallGlobalScene asks after its recall; under op.
	switches switches
	// mu guards the stored state's read-modify-write ([Server.load],
	// [Server.commit], [Server.Set]) and sceneApply. It is never held
	// while a host port runs, nor while change listeners are told: srv's
	// changes are paused while it is ([Server.lockState], [Server.queued]).
	mu sync.Mutex

	// counting: the change being stored is a countdown's ([Server.reportsTime]),
	// under mu.
	counting bool

	// followers hear each change of OnOff as it is stored
	// ([onoffseam.Follow]), under mu.
	followers []func(onoffseam.Switched) (tell func(ctx context.Context))

	// scenes is the ScenesManagement port, nil without one. It has its
	// own lock so [Server.SetScenes] never waits for a command (a host
	// may reassemble from inside its sink).
	scenesMu sync.RWMutex
	scenes   Scenes
}

// pendingSceneApply is one scene OnOff value waiting for its transition
// time; gen tells a stale timer run to do nothing.
type pendingSceneApply struct {
	pending bool
	onOff   bool
	gen     uint64
	stop    func() bool
}

// Compile-time assertions.
var (
	_ contract.ClusterServer           = (*Server)(nil)
	_ contract.ClusterDataVersion      = (*Server)(nil)
	_ contract.AttributeChangeNotifier = (*Server)(nil)
	_ contract.AttributeReportNotifier = (*Server)(nil)
	_ contract.Lifecycle               = (*Server)(nil)
	_ contract.KeptStateKeeper         = (*Server)(nil)
	_ contract.EventReceiver           = (*Server)(nil)
	_ specserver.AttributeSetter       = (*Server)(nil)
	_ specserver.Restorer              = (*Server)(nil)
	_ specserver.CommandRegistrar      = (*Server)(nil)
	_ specserver.EventEmitting         = (*Server)(nil)
	_ specserver.BeforeWriteSetter     = (*Server)(nil)
)

// New builds an OnOff server. With LT, StartUpOnOff is applied to OnOff
// unless the boot reason is SoftwareUpdateCompleted or the server is
// Bridged (OnOffServer.ts:34-51).
func New(cfg Config) (*Server, error) {
	if err := versiondef.Check(cfg.Version, "onoff.Config"); err != nil {
		return nil, err
	}
	s := &Server{sink: cfg.Sink, clock: portClock{clock.Or(cfg.TimeSource)}, deadlines: clock.Or(cfg.TimeSource), scenes: cfg.Scenes}
	handlers := map[datatype.CommandID]specserver.CommandHandler{
		onoffdef.CmdOff:                     s.command(func(ctx context.Context, st *state, _ any) error { return s.off(ctx, st) }),
		onoffdef.CmdOn:                      s.command(func(ctx context.Context, st *state, _ any) error { return s.on(ctx, st) }),
		onoffdef.CmdToggle:                  s.command(s.toggle),
		onoffdef.CmdOffWithEffect:           s.command(s.offWithEffect),
		onoffdef.CmdOnWithRecallGlobalScene: s.onWithRecallGlobalScene,
		onoffdef.CmdOnWithTimedOff:          s.command(s.onWithTimedOff),
	}
	srv, err := specserver.New(onoffdef.Definition(cfg.Version), specserver.Selection{Features: uint32(cfg.Features)}, specserver.Config{Handlers: handlers})
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidConfig, err)
	}
	decideQuiet(srv, s.reportsTime)
	s.Elements, s.reportNotifier, s.srv, s.lighting = srv.Elements, srv, srv, srv.HasFeature(onoffdef.FeatureLighting)
	initial := map[datatype.AttributeID]any{onoffdef.AttrOnOff: false}
	if s.lighting {
		initial[onoffdef.AttrGlobalSceneControl] = false
		initial[onoffdef.AttrOnTime] = uint16(0)
		initial[onoffdef.AttrOffWaitTime] = uint16(0)
		initial[onoffdef.AttrStartUpOnOff] = nil
	}
	maps.Copy(initial, cfg.Initial.AttributeValues())
	// No request: construction runs before the server is served.
	if err := srv.SetAttributes(context.Background(), specbase.Values(initial)); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidConfig, err)
	}
	// OnOffServer.ts:34-39: lighting, not after a software update, not
	// under an Aggregator.
	if s.lighting && !cfg.Bridged && (cfg.BootReason == nil || cfg.BootReason() != bootReasonSoftwareUpdateCompleted) {
		s.startUp, s.base = true, s.OnOff()
		mode, _ := s.srv.Value(onoffdef.AttrStartUpOnOff)
		_ = s.srv.Set(context.Background(), onoffdef.AttrOnOff, startUpOnOff(mode, s.base)) // no request: construction
	}
	return s, nil
}

// RestoreAttributes implements [specserver.Restorer]: the values a store
// kept across a restart, set as [Server.SetAttributes] sets them, with
// StartUpOnOff applied again where New applied it — to the restored OnOff,
// or, when the patch carries none, to the OnOff New applied it to — so the
// server starts as New would have started it with the kept values as its
// Initial (OnOffServer.ts:34-51). It is one change, told as what the server
// starts with.
//
// ctx is the restoring caller's, entered as a host call
// (internal/hostcall.Enter); the change listeners see the entered context.
func (s *Server) RestoreAttributes(ctx context.Context, patch specserver.Patch) error {
	ctx = hostcall.Enter(ctx)
	if !s.startUp {
		return s.SetAttributes(ctx, patch)
	}
	values := maps.Clone(patch.AttributeValues())
	defer s.lockState()()
	if _, ok := values[onoffdef.AttrOnOff]; !ok {
		values[onoffdef.AttrOnOff] = s.base
	}
	// In their stored form; the store refuses what the check refuses.
	restored, err := s.CheckSet(onoffdef.AttrOnOff, values[onoffdef.AttrOnOff], nil)
	if err != nil {
		return err
	}
	mode, _ := s.srv.Value(onoffdef.AttrStartUpOnOff)
	if kept, ok := values[onoffdef.AttrStartUpOnOff]; ok {
		if mode, err = s.CheckSet(onoffdef.AttrStartUpOnOff, kept, nil); err != nil {
			return err
		}
	}
	base, _ := restored.(bool)
	values[onoffdef.AttrOnOff] = startUpOnOff(mode, base)
	if err := s.storeLocked(ctx, onoffseam.Switched{Origin: contract.OriginHostSet}, values); err != nil {
		return err
	}
	s.base = base
	return nil
}

// startUpOnOff is OnOffServer.ts:40-50: the OnOff a server that had onOff
// starts with under mode, the stored StartUpOnOff — Toggle inverts it, On and
// Off set it, null leaves it.
func startUpOnOff(mode any, onOff bool) bool {
	switch m, set := mode.(uint8); {
	case !set:
		return onOff
	case m == uint8(onoffdef.StartUpOnOffToggle):
		return !onOff
	default:
		return m == uint8(onoffdef.StartUpOnOffOn)
	}
}

// state is the working copy one operation changes; [Server.commit]
// stores it and reconciles the timers.
type state struct {
	onOff, globalSceneControl bool
	onTime, offWaitTime       uint16
	timedOnRunning            bool
	delayedOffRunning         bool
	// stored is OnOff as stored when st was loaded or last brought up to
	// date ([Server.setOnOff]): the baseline that tells a host's
	// [Server.Set] apart from the operation's own, not yet stored, change.
	stored bool
	// device is asked in the Sink's place, nil for the Sink itself
	// (internal/onoffseam).
	device *onoffseam.Device
	// then is asked once the device took the switch, nil for nothing; stands is
	// its refusal where the device did not switch back, the answer of a command
	// that is stored all the same ([Server.setOnOff]).
	then   *onoffseam.Then
	stands error
	// by is who switches ([onoffseam.WithAuthor]), nil for a command.
	by any
	// counting: a countdown changes the state, no command
	// ([Server.reportsTime]).
	counting bool
	// limits: the operation states how long On lasts, as OnWithTimedOff does;
	// continues: it goes on with a time already kept ([Server.keepTimed]).
	limits, continues bool
	// closed: the server was closed from inside this operation
	// ([Server.MatterClose]).
	closed bool
}

// load reads the stored state; the caller holds s.op (the timers' running
// state is op's), load takes s.mu.
func (s *Server) load() state {
	s.mu.Lock()
	defer s.mu.Unlock()
	on := s.OnOff()
	// A time a start gave anew ends with the host's off ([Server.SetAttributesFrom]),
	// which cannot stop the timer.
	dropped := s.timed.Resumed() && s.timed.Duration() == 0
	st := state{onOff: on, stored: on, timedOnRunning: s.timedOn.running && !dropped, delayedOffRunning: s.delayedOff.running}
	if s.lighting {
		if v, ok := s.srv.Value(onoffdef.AttrGlobalSceneControl); ok {
			st.globalSceneControl, _ = v.(bool)
		}
		st.onTime = s.uint16Value(onoffdef.AttrOnTime)
		st.offWaitTime = s.uint16Value(onoffdef.AttrOffWaitTime)
	}
	return st
}

func (s *Server) uint16Value(attrID datatype.AttributeID) uint16 {
	v, _ := s.srv.Value(attrID)
	u, _ := v.(uint16)
	return u
}

// queued runs fn in the queue (s.op) and, once the queue is released, tells
// what is stored and not told yet, in the order of the stores: an observer may
// call the server back from the change, also with a command. Another goroutine that
// tells already tells what fn stored too; who needs to know that it did calls
// [Server.SettleChanges]. A wait for the queue ends with ctx, whose error is
// then the answer; fn has not run.
func (s *Server) queued(ctx context.Context, fn func() error) error {
	if err := s.op.LockContext(ctx); err != nil {
		return fmt.Errorf("onoff: waiting for the running command: %w", err)
	}
	resume := pauseOf(s.srv)
	defer func() { s.op.Unlock(); resume(); s.timed.Tell(ctx); s.passTimed(ctx) }()
	return fn()
}

// lockState takes s.mu for a store outside the queue; what is stored is told
// once unlock released it, and not while an operation has the queue: the caller
// may be the host inside its [Sink].
func (s *Server) lockState() (unlock func()) { return paused(s.srv, &s.mu) }

// FollowLevel begins an operation of the LevelControl server that may switch the
// device: what changes here meanwhile is told when done is called, once the
// operation holds no lock a command of LevelControl takes. Each done is called
// once. A switch outside such an operation tells by itself.
func (s *Server) FollowLevel() (done func()) { return pauseOf(s.srv) }

// CallLevelPort calls a host's port of the operation [Server.FollowLevel] began:
// what changes here meanwhile, and not by the operation, does not wait for it.
func (s *Server) CallLevelPort(ctx context.Context, call func(ctx context.Context) error) error {
	return callPortOf(s.srv, ctx, call)
}

// paused takes l and pauses srv's changes until done released it.
func paused(srv *specserver.Server, l sync.Locker) (done func()) {
	l.Lock()
	resume := pauseOf(srv)
	return func() {
		l.Unlock()
		resume()
	}
}

// storeLocked stores values, checked, as one change of sw's origin and author,
// to be told under ctx: what the followers of OnOff make of it, then the change
// listeners. The data version advances with the store. The caller holds s.mu and
// has the changes paused.
func (s *Server) storeLocked(ctx context.Context, sw onoffseam.Switched, values map[datatype.AttributeID]any) error {
	ctx = hostcall.Enter(ctx)
	return storeIn(s.srv, ctx, sw.Origin, values, func(st *cluster.Storing, values []contract.AttributeValue) {
		i := slices.IndexFunc(values, func(v contract.AttributeValue) bool { return v.ID == onoffdef.AttrOnOff })
		if i < 0 {
			return
		}
		sw.On, _ = values[i].New.(bool)
		for _, stored := range s.followers {
			if tell := stored(sw); tell != nil {
				st.Then(func() { tell(ctx) })
			}
		}
	})
}

func init() {
	onoffseam.Follow = func(srv any, stored func(onoffseam.Switched) (tell func(ctx context.Context))) bool {
		// A type that embeds the server has the method as well.
		own, ok := srv.(interface{ module() *Server })
		if !ok {
			return false
		}
		s := own.module()
		s.mu.Lock()
		s.followers = append(s.followers, stored)
		s.mu.Unlock()
		return true
	}
}

func (s *Server) module() *Server { return s }

// storeIn is a Set that says what is told ahead of its change ([changetx.Set]);
// pauseOf pauses the changes ([changetx.PauseOf]); callPortOf calls a host's port in
// the pause ([changetx.CallPortOf]); decideQuiet hands the
// reports of the quieter attributes to the server ([changetx.Quiet]).
//
//nolint:errcheck,forcetypeassert // a seam of the wrong type is a build defect: it panics at initialisation, by design
var (
	storeIn     = changetx.Set.(func(*specserver.Server, context.Context, contract.Origin, map[datatype.AttributeID]any, func(st *cluster.Storing, values []contract.AttributeValue)) error)
	decideQuiet = changetx.Quiet.(func(*specserver.Server, func(contract.Origin, datatype.AttributeID, any, any) bool))
	pauseOf     = changetx.PauseOf.(func(*specserver.Server) (resume func()))
	callPortOf  = changetx.CallPortOf.(func(*specserver.Server, context.Context, func(context.Context) error) error)
)

// commit stores st and starts or stops the timers to match it; a
// timer it starts runs under ctx's values ([timerContext]). A server closed
// from inside the operation starts none. The caller holds s.op ([Server.queued]),
// commit takes s.mu for the store.
func (s *Server) commit(ctx context.Context, st state) {
	s.store(ctx, st)
	s.keepTimed(st)
	if st.closed {
		var ends *time.Duration
		if st.timedOnRunning {
			at := s.clock.Monotonic() + time.Duration(st.onTime)*tickPeriod
			ends = &at
		}
		s.timed.Close(ends)
		return
	}
	s.setTimer(ctx, &s.timedOn, st.timedOnRunning, s.timedOnTick)
	s.setTimer(ctx, &s.delayedOff, st.delayedOffRunning, s.delayedOffTick)
}

// store is commit's attribute half, stored under s.mu and told under ctx once
// the queue is released.
func (s *Server) store(ctx context.Context, st state) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// matter.js clears a pending scene apply whenever OnOff changes
	// (OnOffServer.ts:63 reactTo(onOff$Changed,
	// #clearDelayedSceneApplyData)); the event fires after the transaction
	// commits (packages/node/src/behavior/state/managed/Datasource.ts:1494),
	// so a value a command armed and then changed OnOff past is dropped here.
	if st.onOff != s.OnOff() {
		s.clearSceneApply()
	}
	values := map[datatype.AttributeID]any{onoffdef.AttrOnOff: st.onOff}
	if s.lighting {
		values[onoffdef.AttrGlobalSceneControl] = st.globalSceneControl
		values[onoffdef.AttrOnTime] = st.onTime
		values[onoffdef.AttrOffWaitTime] = st.offWaitTime
	}
	s.counting = st.counting
	defer func() { s.counting = false }()
	_ = s.storeLocked(ctx, onoffseam.Switched{Origin: contract.OriginCommand, By: st.by}, values) // every value is one the model admits
}

// timeReportDelta is the step a command moves OnTime or OffWaitTime by without
// a report, where the two are quieter ([Server.reportsTime]).
const timeReportDelta = 10

// reportsTime reports whether a change of OnTime or OffWaitTime goes on the
// wire where the definition has them as quieter; where it does not, every
// change does and nothing asks. A change to 0 is reported. Otherwise a command
// reports a step of more than [timeReportDelta] tenths of a second and the
// countdown nothing. What a controller writes is reported, and so is the reset
// to 0 when the level cluster switches the light.
//
// Mirrors connectedhomeip src/app/clusters/on-off-server/OnOffLightingCluster.cpp:222-246
// (SetOnTime, SetOffWaitTime), :294-328 (TimerFired), :163-197 (WriteAttribute,
// WriteImpl) and :262-292 (SetOnOffWithTimeReset) at 043d5633, with the
// step of OnOffLightingCluster.h:109 (kValueDeltaReportTrigger).
//
// Every change the host sets is reported as well. That is this module's own: an
// application there calls SetOnTime and SetOffWaitTime, which leave a small step out.
// The caller holds s.mu.
func (s *Server) reportsTime(origin contract.Origin, _ datatype.AttributeID, old, now any) bool {
	was, _ := old.(uint16)
	is, _ := now.(uint16)
	switch {
	case is == 0 || origin != contract.OriginCommand:
		return true
	case s.counting:
		return false
	default:
		return max(was, is)-min(was, is) > timeReportDelta
	}
}

// command wraps one command's logic in the queue and the
// commit-on-success the handlers share. Only op is held while fn runs, so
// the Sink fn calls runs outside s.mu.
func (s *Server) command(fn func(ctx context.Context, st *state, fields any) error) specserver.CommandHandler {
	return func(ctx context.Context, fields any) (any, error) {
		if s.runningIn(ctx) != nil {
			return nil, ErrInCommand
		}
		by := onoffseam.AuthorOf(ctx)
		ctx, then := onoffseam.TakeThen(ctx)
		err := s.queued(ctx, func() error {
			st := s.load()
			st.by, st.then = by, then
			if err := fn(ctx, &st, fields); err != nil {
				return err
			}
			s.commitCommand(ctx, st)
			return st.stands
		})
		observe.Raise(err) // what st.then raised, now that the switch is undone or stored
		return nil, err
	}
}

// commitCommand is [Server.commit] of a command, whose values the countdowns
// count from now on. The caller holds s.op.
func (s *Server) commitCommand(ctx context.Context, st state) {
	s.commit(ctx, st)
	now := s.clock.Monotonic()
	s.timedOn.countFrom(now)
	s.delayedOff.countFrom(now)
}

// setOnOff tells the sink, which may refuse, and then re-loads OnOff: when
// the stored value moved since st was loaded — a [Server.Set] the host
// made while the sink ran, the confirmation of this very change or
// another — st takes it, so the handler compares against what the host
// stored, not what it read before. When it did not move, st keeps its
// own value: an operation's change that is not stored yet (the scene
// recall inside OnWithRecallGlobalScene) is not undone. Only OnOff can
// have moved: the host's setter changes nothing else, and every other
// change waits in the queue (s.op) the caller holds. The caller holds
// neither s.mu nor anything [Server.Set] takes. The host's call runs under a
// context that names it, so what it sends this server is refused instead of
// waiting for it ([ErrInCommand]).
//
// What the switch depends on beside the sink (st.then) is asked next, and its
// refusal takes the switch back: the sink is told the former value, and the
// operation ends with the error before it changed anything. A sink that refuses
// this too, or has not answered after [onoffseam.TakeBackLimit], leaves the device
// switched, which st then says. A panic of st.then is such a refusal until the
// operation is over ([Server.command]).
func (s *Server) setOnOff(ctx context.Context, st *state, on bool) error {
	ctx, end := s.within(ctx, st)
	defer end()
	before := st.onOff
	if err := s.tellDevice(ctx, st, on); err != nil || st.then == nil {
		return err
	}
	err := observe.Caught(func() error { return callPortOf(s.srv, ctx, st.then.Ask) }) // raised by [Server.command]
	s.reload(st)
	if err == nil || before == on {
		return err
	}
	if back := onoffseam.TakeBack(ctx, s.deadlines, func(ctx context.Context) error { return s.tellDevice(ctx, st, before) }); back != nil {
		st.stands = onoffseam.Stays(err, back)
		return nil
	}
	if s.OnOff() != before { // the host confirmed the switch, not its end
		st.onOff = before
		s.store(ctx, *st)
	}
	return err
}

// tellDevice is the host's call of [Server.setOnOff]. ctx names it.
func (s *Server) tellDevice(ctx context.Context, st *state, on bool) error {
	switch {
	case st.device != nil:
		if err := callPortOf(s.srv, ctx, st.device.Call); err != nil {
			return err
		}
	case s.sink == nil:
		s.switches.count(st)
		return nil
	default:
		if err := callPortOf(s.srv, ctx, func(ctx context.Context) error { return s.tellSink(ctx, on) }); err != nil {
			return err
		}
	}
	s.switches.count(st)
	s.reload(st)
	return nil
}

// reload brings st up to date with an OnOff the host set meanwhile.
func (s *Server) reload(st *state) {
	if now := s.OnOff(); now != st.stored {
		st.onOff, st.stored = now, now
	}
}

// tellSink hands the change to the host's Sink; its refusal is the answer.
func (s *Server) tellSink(ctx context.Context, on bool) error {
	if err := s.sink.SetOnOff(ctx, on); err != nil {
		if specserver.CarriesStatus(err) { // a host's contract.StatusError or an im.StatusCodeError
			return err
		}
		return spec.Errorf(contract.StatusFailure, "OnOff: change to %t refused: %w", on, err)
	}
	return nil
}

// on is OnOffServer.ts:98-113: a change to on invalidates the current
// scene (:99-101); OnOff true; with LT GlobalSceneControl true, and with
// OnTime 0 the delayed-off timer stops and OffWaitTime is cleared
// (OffWaitTime is kept during a timed-on phase, :105-111). The invalidation
// follows the sink's consent: matter.js would roll it back with the
// refused command's transaction. "A change to on" is OnOff at command
// start not on — matter.js tests this.state.onOff before the command
// changes it (OnOffServer.ts:99-101 at 2fc8945be), so the host's synchronous echo of
// this very change through [Server.Set] does not hide it — or OnOff as
// stored after the sink returned not on, a host value the command
// overwrites (notes/parity/by_design.md
// BD-Matter-HostPort-OutsideTheSetterLock).
func (s *Server) on(ctx context.Context, st *state) error {
	before := st.onOff
	if err := s.setOnOff(ctx, st, true); err != nil {
		return err
	}
	if !before || !st.onOff {
		s.invalidateScenes()
	}
	st.onOff = true
	if s.lighting {
		st.globalSceneControl = true
		if st.onTime == 0 {
			st.delayedOffRunning = false
			st.offWaitTime = 0
		}
	}
	return nil
}

// off is OnOffServer.ts:120-140: a change to off invalidates the current
// scene (:121-123); OnOff false; with LT the timed-on timer stops, OnTime
// is 0, and OffWaitTime in 1..0xFFFE starts the delayed-off timer
// (:130-138). As in on, the change is judged on OnOff at command start
// (this.state.onOff, OnOffServer.ts:121-123 at 2fc8945be) or as stored
// after the sink returned.
func (s *Server) off(ctx context.Context, st *state) error {
	before := st.onOff
	if err := s.setOnOff(ctx, st, false); err != nil {
		return err
	}
	if before || st.onOff {
		s.invalidateScenes()
	}
	st.onOff = false
	if s.lighting {
		st.timedOnRunning = false
		st.onTime = 0
		if st.offWaitTime > 0 && st.offWaitTime != hold && !st.delayedOffRunning {
			st.delayedOffRunning = true
		}
	}
	return nil
}

// toggle is OnOffServer.ts:147-153.
func (s *Server) toggle(ctx context.Context, st *state, _ any) error {
	if st.onOff {
		return s.off(ctx, st)
	}
	return s.on(ctx, st)
}

// offWithEffect is OnOffServer.ts:159-170: the effect is ignored; while
// GlobalSceneControl is true the global scene of the accessing fabric is
// stored (:161-166, a remote actor with a fabric) and GlobalSceneControl
// goes false; then off.
func (s *Server) offWithEffect(ctx context.Context, st *state, _ any) error {
	if st.globalSceneControl {
		if sc := s.scenesPort(); sc != nil {
			if fabric := accessingFabric(ctx); fabric != 0 {
				sc.StoreGlobalScene(ctx, datatype.FabricIndex(fabric))
			}
		}
		st.globalSceneControl = false
	}
	return s.off(ctx, st)
}

// onWithRecallGlobalScene is OnOffServer.ts:172-192: nothing while
// GlobalSceneControl is true; else the global scene of the accessing
// fabric is recalled (:176-185), GlobalSceneControl goes true, OffWaitTime
// is cleared with OnTime 0, then on. The recall's OnOff value is applied to
// this command's state (the same matter.js transaction), through the
// context it carries, and stored with it at the end.
//
// The queue is not held while the scene is recalled. The recall takes the
// queues of the endpoint's other servers, and a "with On/Off" level command
// holds its own while it switches this server: each would wait for the other.
// matter.js locks both clusters in one transaction, and refuses an operation
// that would close such a circle.
//
// So another operation may switch the device between the recall and the end of
// this command. A command, a countdown or a scene that did came later, and what
// it made of OnOff stands: this command then stores nothing, so
// GlobalSceneControl and OffWaitTime stay as that operation left them. The
// switch of a
// level command is not one of them: the recall gives the level the scene's
// value after it, and the device is to be on at that level.
func (s *Server) onWithRecallGlobalScene(ctx context.Context, _ any) (any, error) {
	if s.runningIn(ctx) != nil {
		return nil, ErrInCommand
	}
	if err := s.recalling.LockContext(ctx); err != nil {
		return nil, fmt.Errorf("onoff: waiting for a running recall: %w", err)
	}
	defer s.recalling.Unlock()
	r := &recall{}
	recalls := false
	if err := s.queued(ctx, func() error {
		st := s.load()
		r.onOff, r.stored, r.switches = st.onOff, st.stored, s.switches
		recalls = !st.globalSceneControl
		return nil
	}); err != nil || !recalls {
		return nil, err
	}
	s.recallGlobalScene(ctx, r)
	// The recall may have switched the device: its state is stored also when
	// the request has ended by now.
	return nil, s.queued(context.WithoutCancel(ctx), func() error {
		if s.switches.own != r.switches.own {
			if !s.OnOff() {
				s.invalidateScenes() // the recall made its scene the current one
			}
			return nil
		}
		st := s.load()
		on := st.onOff // the device was last told to be on
		if s.switches == r.switches {
			on = r.switched && r.onOff
			st.onOff, st.stored = r.onOff, r.stored
			if r.switched && !r.onOff {
				st.timedOnRunning, st.onTime = false, 0 // as [Server.off] left them
			}
		}
		st.globalSceneControl = true
		if st.onTime == 0 {
			st.offWaitTime = 0
		}
		if on {
			// It is at the scene's level; a second call could take it to
			// another one.
			st.device = &onoffseam.Device{Call: func(context.Context) error { return nil }}
		}
		if err := s.on(ctx, &st); err != nil {
			return err
		}
		s.commitCommand(ctx, st)
		return nil
	})
}

// recall is what the recall of a running OnWithRecallGlobalScene has made of
// the command's OnOff, under op.
type recall struct {
	// onOff and stored are the command's ([state]).
	onOff, stored bool
	// switched: the recall told the device onOff.
	switched bool
	// switches is the server's as the command knows it: another count says
	// that another operation switched the device since.
	switches switches
}

// switches counts the times the device was told On or Off and took it: by a
// level command's switch ([onoffseam.WithAuthor]), and by an operation of this
// server's own.
type switches struct{ coupled, own uint64 }

// count adds the switch of the operation whose state st is.
func (n *switches) count(st *state) {
	if st.by != nil {
		n.coupled++
		return
	}
	n.own++
}

// recallGlobalScene recalls the accessing fabric's global scene, if there is
// one to recall, for the command r is of.
func (s *Server) recallGlobalScene(ctx context.Context, r *recall) {
	sc, fabric := s.scenesPort(), accessingFabric(ctx)
	if sc == nil || fabric == 0 {
		return
	}
	in := &inCommand{srv: s, recall: r}
	defer in.over.Store(true)
	sc.RecallGlobalScene(context.WithValue(ctx, inCommandKey{}, in), datatype.FabricIndex(fabric))
}

// inRecall runs fn, which may switch the device, on the state of the command
// whose recall r is. What fn makes of OnOff is stored by that command. An
// operation that switched the device since r last did came later: fn is then
// left out.
func (s *Server) inRecall(ctx context.Context, r *recall, fn func(ctx context.Context, st *state) error) error {
	return s.queued(ctx, func() error {
		if s.switches.own != r.switches.own {
			return nil
		}
		st := s.load()
		if s.switches == r.switches {
			st.onOff, st.stored = r.onOff, r.stored
		}
		before := s.switches
		if err := fn(ctx, &st); err != nil {
			return err
		}
		r.onOff, r.stored, r.switched = st.onOff, st.stored, r.switched || s.switches != before
		r.switches = s.switches
		return nil
	})
}

// accessingFabric is the fabric of the session a command arrived on, 0 for
// none — as matter.js asks for a remote actor with a fabric
// (OnOffServer.ts:161, :177-178).
func accessingFabric(ctx context.Context) uint8 {
	fabric, _ := contract.SubjectOf(ctx).AccessingFabric()
	return uint8(fabric)
}

// invalidateScenes is OnOffServer.ts:115-118 #invalidateScenes.
func (s *Server) invalidateScenes() {
	if sc := s.scenesPort(); sc != nil {
		sc.MakeAllFabricSceneInfoEntriesInvalid()
	}
}

func (s *Server) scenesPort() Scenes {
	s.scenesMu.RLock()
	defer s.scenesMu.RUnlock()
	return s.scenes
}

// ErrInCommand is the refusal of a command, a write, a [Server.Switch] or a
// scene's values that a host sends the server from inside the call the server
// makes for a command it is running: the [Sink]'s, or the
// levelcontroldef.NativeRamp's in its place. It would wait for that command,
// which waits for the call. The server knows it by the call's context; under
// another one it does wait, and neither returns.
//
// What another goroutine sends under the call's context while the call runs is
// refused as well, though it would only have waited: the server cannot tell
// whether the call waits for it. Once the call returned, its context is any
// other.
//
// A write veto ([Server.SetBeforeWrite]) runs in the server's queue too, and
// its context names nothing: a command it sends this server waits for the
// write, and neither returns.
var ErrInCommand = errors.New("onoff: sent from inside the host's call of a running OnOff command, which it would wait for")

// inCommandKey marks a context as inside a command this server is running.
type inCommandKey struct{}

// ModuleRequestKey marks inCommandKey as a module-owned context key
// (internal/hostcall.RequestKey): a host call's entry masks it.
func (inCommandKey) ModuleRequestKey() {}

// inCommand is one stretch of a command of srv: the recall of
// OnWithRecallGlobalScene, whose OnOff value goes into that command's state
// ([Server.inRecall]), or, with recall nil, the host's call, which changes
// nothing of the command's and is made while it holds the queue. closing is
// set by a [Server.MatterClose] from inside a host's call, over when the
// stretch ended: a context the host kept says nothing any more.
type inCommand struct {
	srv     *Server
	recall  *recall
	closing atomic.Bool
	over    atomic.Bool
}

// close leaves a close to the end of the stretch, and reports whether it can:
// not when the stretch ended meanwhile, whose end may have looked before.
func (in *inCommand) close() bool {
	in.closing.Store(true)
	return !in.over.Load()
}

// within is ctx inside the host's call of the running command whose state st
// is, until end, which the command runs.
func (s *Server) within(ctx context.Context, st *state) (inside context.Context, end func()) {
	in := &inCommand{srv: s}
	return context.WithValue(ctx, inCommandKey{}, in), func() {
		in.over.Store(true)
		if in.closing.Load() {
			st.closed = true
			s.quiesceLocked(ctx)
		}
	}
}

// runningIn returns the command of this server ctx is inside of, nil for none.
func (s *Server) runningIn(ctx context.Context) *inCommand {
	in, _ := ctx.Value(inCommandKey{}).(*inCommand)
	if in == nil || in.srv != s || in.over.Load() {
		return nil
	}
	return in
}

// timerContext is the context a timer armed under ctx runs its sink calls
// under: ctx entered (internal/hostcall.Enter) — the host's values, the
// handler context among them (node.Config.HandlerContext, issue 810), so
// an action a controller's command started does not reach the sink
// context-less because a timer finished it; without ctx's cancellation
// and deadline, since the run comes after the request returned; and
// without any module request value — the subject, the write transaction,
// the after-response hook, the in-command mark, whose state the command
// has committed by then. A timer holds nothing of the request.
func timerContext(ctx context.Context) context.Context {
	return hostcall.Enter(ctx)
}

// MatterApplySceneValues implements cluster/core's SceneValuesApplier:
// matter.js #applySceneValues (OnOffServer.ts:268-290 at 2fc8945be), registered with
// ScenesManagementServer.implementScenes (:61-64). A pending delayed apply
// is dropped; a value that is not a boolean (0 / 1) or equals OnOff is
// ignored; with transition time 0 the server turns on or off at once,
// otherwise after transitionMs on the server's clock
// (#applyDelayedSceneOnOffValue, :298-309). A change of OnOff in between
// drops the pending value (:63, :292-296). An immediate On or Off that
// fails is the error.
func (s *Server) MatterApplySceneValues(ctx context.Context, values map[datatype.AttributeID]uint64, transitionMs uint32) error {
	if in := s.runningIn(ctx); in != nil {
		if in.recall == nil {
			return ErrInCommand
		}
		return s.inRecall(ctx, in.recall, func(ctx context.Context, st *state) error {
			_, err := s.applySceneValues(ctx, st, values, transitionMs)
			return err
		})
	}
	return s.queued(ctx, func() error {
		st := s.load()
		changed, err := s.applySceneValues(ctx, &st, values, transitionMs)
		if changed {
			s.commit(ctx, st)
		}
		return err
	})
}

// applySceneValues is #applySceneValues on st; it reports whether st
// changed, and the error of an immediate On or Off. The caller holds s.op.
func (s *Server) applySceneValues(ctx context.Context, st *state, values map[datatype.AttributeID]uint64, transitionMs uint32) (bool, error) {
	s.mu.Lock()
	s.clearSceneApply()
	s.mu.Unlock()
	v, ok := values[onoffdef.AttrOnOff]
	if !ok || v > 1 || (v == 1) == st.onOff {
		return false, nil
	}
	on := v == 1
	if transitionMs == 0 {
		var err error
		if on {
			err = s.on(ctx, st)
		} else {
			err = s.off(ctx, st)
		}
		return err == nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sceneApply.pending, s.sceneApply.onOff = true, on
	s.sceneApply.gen++
	gen := s.sceneApply.gen
	// The timer's run outlives the call that started it, as matter.js runs
	// #applyDelayedSceneOnOffValue as its own callback
	// (OnOffServer.ts:285-289); it keeps the arming call's values
	// ([timerContext]).
	armed := timerContext(ctx)
	s.sceneApply.stop = s.clock.AfterFunc(time.Duration(transitionMs)*time.Millisecond, observe.Contained(nil, "matter.onoff.panic", "scene", func() {
		s.applyDelayedSceneOnOffValue(armed, gen)
	}))
	return false, nil
}

// clearSceneApply is #clearDelayedSceneApplyData (OnOffServer.ts:292-296 at
// 2fc8945be). The caller holds s.mu.
func (s *Server) clearSceneApply() {
	if !s.sceneApply.pending {
		return
	}
	s.sceneApply.pending = false
	s.sceneApply.gen++
	if s.sceneApply.stop != nil {
		s.sceneApply.stop()
		s.sceneApply.stop = nil
	}
}

// applyDelayedSceneOnOffValue is #applyDelayedSceneOnOffValue
// (OnOffServer.ts:298-309 at 2fc8945be): the pending value, if still pending,
// turns the server on or off, under the values of the call that armed it
// (ctx, [timerContext]).
func (s *Server) applyDelayedSceneOnOffValue(ctx context.Context, gen uint64) {
	_ = s.queued(ctx, func() error { // a refusal has no caller to reach
		s.mu.Lock()
		if !s.sceneApply.pending || s.sceneApply.gen != gen {
			s.mu.Unlock()
			return nil
		}
		turn := s.off
		if s.sceneApply.onOff {
			turn = s.on
		}
		s.clearSceneApply()
		s.mu.Unlock()
		st := s.load()
		if err := turn(ctx, &st); err != nil {
			return err
		}
		s.commit(ctx, st)
		return nil
	})
}

// SetScenes sets the ScenesManagement port ([Config].Scenes); nil removes
// it. The endpoint layer calls it with the endpoint's ScenesManagement
// whenever it mounts one.
func (s *Server) SetScenes(sc Scenes) {
	s.scenesMu.Lock()
	defer s.scenesMu.Unlock()
	s.scenes = sc
}

// MatterInvalidatesScenes implements cluster/core's SceneInvalidator: with
// a [Scenes] port the server invalidates the current scene itself, only
// when a command changes OnOff (OnOffServer.ts:98-101, :120-123).
func (s *Server) MatterInvalidatesScenes() bool {
	return s.scenesPort() != nil
}

// onWithTimedOff is OnOffServer.ts:199-226.
func (s *Server) onWithTimedOff(ctx context.Context, st *state, fields any) error {
	req, ok := specserver.RequestOf[onoffdef.OnWithTimedOffRequest](fields)
	if !ok {
		return spec.Errorf(contract.StatusInvalidCommand, "OnWithTimedOff payload %T", fields)
	}
	if req.OnOffControl&onoffdef.OnOffControlAcceptOnlyWhenOn != 0 && !st.onOff {
		return nil
	}
	if st.offWaitTime > 0 && !st.onOff { // delayed off — only lower OffWaitTime
		st.offWaitTime = min(req.OffWaitTime, st.offWaitTime)
		if !st.delayedOffRunning && st.offWaitTime > 0 && st.offWaitTime != hold {
			st.delayedOffRunning = true
		}
		return nil
	}
	st.onTime = max(req.OnTime, st.onTime)
	st.offWaitTime = req.OffWaitTime
	if st.onTime != 0 && st.onTime != hold {
		st.timedOnRunning, st.limits = true, true
	} else {
		st.timedOnRunning = false
	}
	return s.on(ctx, st)
}

// timedOnTick is OnOffServer.ts:240-254: 0xFFFF holds (the timer stops);
// otherwise OnTime counts down by the tenths that passed, and at 0 the timer
// stops, OffWaitTime is cleared and the server turns off, under ctx — the values of the
// command that started the timer ([timerContext]). The caller holds s.op.
func (s *Server) timedOnTick(ctx context.Context, passed int) {
	st := s.load()
	st.counting = true
	if !st.timedOnRunning {
		s.commit(ctx, st)
		return
	}
	if st.onTime == hold {
		st.timedOnRunning = false
		s.commit(ctx, st)
		return
	}
	t := int(st.onTime) - passed
	if t <= 0 {
		t = 0
		st.timedOnRunning = false
		st.offWaitTime = 0
		if err := s.off(ctx, &st); err != nil {
			// The sink refused: the timer has stopped (matter.js stops it
			// before off(), OnOffServer.ts:249), the state stays as it was. The
			// duration stays kept for the next start.
			s.setTimer(ctx, &s.timedOn, false, nil)
			s.timed.WaitAgain()
			return
		}
	}
	st.onTime = uint16(t) //nolint:gosec // 0 ≤ t < 0xFFFF
	s.commit(ctx, st)
}

// delayedOffTick is OnOffServer.ts:311-323: 0xFFFF holds (the timer
// stops); otherwise OffWaitTime counts down by the tenths that passed and the
// timer stops at 0.
// The caller holds s.op.
func (s *Server) delayedOffTick(ctx context.Context, passed int) {
	st := s.load()
	st.counting = true
	if st.offWaitTime == hold {
		st.delayedOffRunning = false
		s.commit(ctx, st)
		return
	}
	t := int(st.offWaitTime) - passed
	if t <= 0 {
		t = 0
		st.delayedOffRunning = false
	}
	st.offWaitTime = uint16(t) //nolint:gosec // 0 ≤ t < 0xFFFF
	s.commit(ctx, st)
}

// MatterDataVersion implements [contract.ClusterDataVersion].
func (s *Server) MatterDataVersion() datatype.DataVersion { return s.srv.MatterDataVersion() }

// OnAttributeChange implements [contract.AttributeChangeNotifier]: cb
// gets the change's context, its cancellation stripped.
func (s *Server) OnAttributeChange(cb func(ctx context.Context, change contract.Change)) (unsubscribe func()) {
	return s.srv.OnAttributeChange(cb)
}

// SettleChanges implements [contract.ChangeSettler].
func (s *Server) SettleChanges(ctx context.Context) {
	s.srv.SettleChanges(ctx)
}

// MatterRead resolves an attribute.
func (s *Server) MatterRead(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	return s.srv.MatterRead(ctx, attrID)
}

// MatterWrite applies a controller write to OnTime, OffWaitTime or
// StartUpOnOff after the definition's checks. A write never starts a
// countdown; one that parks the running countdown's attribute at 0 or
// 0xFFFF stops it (OnOffServer.ts:53-59, #stopHeldTimer :72-85).
//
// It names the attributes the generated server's write changed.
func (s *Server) MatterWrite(ctx context.Context, attrID datatype.AttributeID, value any) ([]datatype.AttributeID, error) {
	if s.runningIn(ctx) != nil {
		return nil, ErrInCommand
	}
	var changed []datatype.AttributeID
	err := s.queued(ctx, func() (err error) {
		if changed, err = s.srv.MatterWrite(ctx, attrID, value); err != nil {
			return err
		}
		if s.lighting && (attrID == onoffdef.AttrOnTime || attrID == onoffdef.AttrOffWaitTime) {
			s.stopHeldTimer(ctx)
			t := &s.timedOn
			if attrID == onoffdef.AttrOffWaitTime {
				t = &s.delayedOff
			}
			t.countFrom(s.clock.Monotonic())
			if t == &s.timedOn {
				s.restateTimed()
			}
		}
		return nil
	})
	return changed, err
}

// stopHeldTimer is OnOffServer.ts:72-85; the caller holds s.op.
func (s *Server) stopHeldTimer(ctx context.Context) {
	st := s.load()
	if st.onOff {
		if s.timedOn.running && (st.onTime == 0 || st.onTime == hold) {
			s.setTimer(ctx, &s.timedOn, false, nil)
		}
	} else if s.delayedOff.running && (st.offWaitTime == 0 || st.offWaitTime == hold) {
		s.setTimer(ctx, &s.delayedOff, false, nil)
	}
}

// MatterInvoke dispatches an accepted command; the generated server
// answers any other with UNSUPPORTED_COMMAND — On and Toggle with
// OFFONLY, the three LT commands without LT, as their conformance
// disables them (OnOffServer.ts:26).
func (s *Server) MatterInvoke(ctx context.Context, cmdID datatype.CommandID, fields any) (any, error) {
	if resp, handled, err := s.host.Invoke(ctx, cmdID, fields); handled {
		return resp, err
	}
	return s.srv.MatterInvoke(ctx, cmdID, fields)
}

// Switch runs the On or Off command's logic whatever the features — the
// [Sink], the scene invalidation of a change, and with LT GlobalSceneControl,
// OnTime and OffWaitTime — as another server of the endpoint switches the
// cluster: matter.js's coupling calls the methods OnOffServer.on() / off()
// (LevelControlServer.ts:715, :756 at 2fc8945be), which exist on the class
// whatever its features; only the commands are disabled by conformance
// (OnOffServer.ts:26, on :98-113, off :120-140 at 2fc8945be). So a
// LevelControl "with On/Off" command switches an OFFONLY server on, whose On
// command answers UNSUPPORTED_COMMAND ([Server.MatterInvoke]). It bypasses a
// host's handler for the command ([Server.Handle]), which runs only when the
// command is invoked.
func (s *Server) Switch(ctx context.Context, on bool) error {
	ctx, device := onoffseam.Take(ctx)
	run := func(ctx context.Context, st *state, _ any) error {
		st.device = device
		defer func() { st.device = nil }()
		if on {
			return s.on(ctx, st)
		}
		return s.off(ctx, st)
	}
	// Inside a command of this server — the recall of
	// OnWithRecallGlobalScene — the switch is that command's.
	if in := s.runningIn(ctx); in != nil && in.recall != nil {
		return s.inRecall(ctx, in.recall, func(ctx context.Context, st *state) error { return run(ctx, st, nil) })
	}
	_, err := s.command(run)(ctx, nil)
	return err
}

// Handle implements [specserver.CommandRegistrar]; fn runs outside the server's
// queue. A command the selection does not accept (On and Toggle with
// OFFONLY, the LT commands without LT) is refused with
// [specserver.ErrNotAccepted]. A scene recall reaches the server's own on and
// off, never fn ([Server.MatterApplySceneValues]).
func (s *Server) Handle(cmdID datatype.CommandID, fn specserver.CommandHandler) error {
	return s.host.Register(s.Elements, cmdID, fn)
}

// EmitEvent implements [specserver.EventEmitting]. OnOff defines no event, so
// every event is refused with [specserver.ErrNotEmitted]. ctx is the
// host's, entered as a host call (internal/hostcall.Enter).
func (s *Server) EmitEvent(ctx context.Context, eventID datatype.EventID, data any) error {
	return s.srv.EmitEvent(ctx, eventID, data)
}

// SetMatterEventEmitter implements [contract.EventReceiver].
func (s *Server) SetMatterEventEmitter(emitter contract.EventEmitter) {
	s.srv.SetMatterEventEmitter(emitter)
}

// SetBeforeWrite implements [specserver.BeforeWriteSetter]: fn vetoes a
// controller's write of OnTime, OffWaitTime or StartUpOnOff after the
// definition's checks and before it is stored.
func (s *Server) SetBeforeWrite(fn func(ctx context.Context, attrID datatype.AttributeID, value any) error) {
	s.srv.SetBeforeWrite(fn)
}

// MatterClose implements [contract.Lifecycle]: both countdown
// timers stop without a report, as OnOffServer.ts's asyncDispose stops
// them (:91-96). A timed on that was running is not lost with its timer: the
// bridge hands it to the server that takes this one's place, and a start that
// finds the device still on gives it its whole time again
// ([contract.KeptState]). OffWaitTime is not kept. A later command starts
// the timers again. A pending
// transition-delayed scene apply is dropped as well, which matter.js's
// asyncDispose does not name: a quiesced server changes nothing on its
// own.
//
// From inside the host's call of a running command, under the call's context,
// it does not wait for that command: the timers stop when the call returned,
// and the command starts none. A change stored before the close may be told
// after it, by a goroutine that is telling.
//
// Otherwise it waits for a running command until ctx ends at most. It then
// returns ctx's error, and the timers stop with that command's end.
func (s *Server) MatterClose(ctx context.Context) error {
	if in := s.runningIn(ctx); in != nil && in.recall == nil && in.close() {
		return nil
	}
	if err := s.op.Close(ctx, func() { s.quiesceLocked(ctx) }); err != nil {
		return fmt.Errorf("onoff: close behind a running command: %w", err)
	}
	return nil
}

// quiesceLocked stops the timers and drops a pending scene apply; the caller
// holds s.op.
func (s *Server) quiesceLocked(ctx context.Context) {
	s.closeTimed()
	s.setTimer(ctx, &s.timedOn, false, nil)
	s.setTimer(ctx, &s.delayedOff, false, nil)
	s.mu.Lock()
	s.clearSceneApply()
	s.mu.Unlock()
}

// MatterStart implements [contract.Lifecycle]: a timed on that another start left
// running gets its whole time again if the device is still on
// ([Server.resumeTimed]). Otherwise Server arms nothing ahead; the work
// MatterClose ends starts with the command or report that needs it.
func (s *Server) MatterStart(ctx context.Context) error {
	s.mu.Lock()
	s.started = true
	s.mu.Unlock()
	s.timed.Start()
	return s.resumeTimed(ctx)
}

// Set records an OnOff change the device made itself: the value is
// stored and reported, the sink is not called and no timer moves — a
// matter.js host setting the state rather than invoking a command.
//
// Set takes only the state lock, never the command queue, so it may be
// called from inside the [Sink] — before SetOnOff returns, on the same
// goroutine — and from any other goroutine while a Sink call is in
// flight, without waiting for the command (issue #63). Its value is
// stored at once and told at once, on another goroutine while a Sink call is in
// flight. With the context the Sink was given it is told once the command let go of the queue, which a listener's own command takes. A
// command whose Sink is in flight then compares with it (a scene is invalidated only if the command changes
// what Set stored) and, once the Sink consents, stores its own OnOff over
// it: the command wins its own attribute, and the host's echo of the very
// change carries the same value.
//
// ctx is the host's: the call enters it (internal/hostcall.Enter) — its
// cancellation and deadline stripped, every module request value masked —
// and the change listeners see the entered context. Set is not abortable.
func (s *Server) Set(ctx context.Context, on bool) {
	_ = s.SetAttributes(ctx, specbase.Values{onoffdef.AttrOnOff: on})
}

// SetAttributes implements [specserver.AttributeSetter]: the host's own
// change of any served attribute, checked against its type and constraint and
// stored and reported all or nothing — [Server.Set] for several attributes. A
// change of OnOff drops a pending scene apply (OnOffServer.ts:63,
// onOff$Changed); no timer moves and the [Sink] is not called. It takes the
// state lock only, as Set does. ctx is the host's, entered as [Server.Set]
// enters it.
func (s *Server) SetAttributes(ctx context.Context, patch specserver.Patch) error {
	return s.SetAttributesFrom(ctx, contract.OriginHostSet, patch)
}

// SetAttributesFrom is [Server.SetAttributes] reported with origin: the
// change another server makes on its own after a command — the "with
// On/Off" coupling of a LevelControl server, which matter.js makes by
// calling OnOffServer.on() and off() in the level command's transaction
// (LevelControlServer.ts:709-715, :750-756) — is reported as
// [contract.OriginCommand], not as the host's Set (issue #658).
//
// ctx is the caller's, entered as [Server.Set] enters it
// (internal/hostcall.Enter): the coupled server's command context reaches
// the listeners with its values but without the request's own — the
// origin says it was a command.
func (s *Server) SetAttributesFrom(ctx context.Context, origin contract.Origin, patch specserver.Patch) error {
	ctx = hostcall.Enter(ctx)
	values := patch.AttributeValues()
	defer s.timed.Tell(ctx)
	// Stored under s.mu, told after it (specserver.Server's lock rule): a
	// listener that sets the server again does not wait for s.mu.
	defer s.lockState()()
	before := s.OnOff()
	values = s.endsResumed(values)
	if err := s.storeLocked(ctx, onoffseam.Switched{Origin: origin}, values); err != nil {
		return err
	}
	if s.OnOff() != before {
		s.clearSceneApply() // onOff$Changed
	}
	s.hostSetTimed(ctx, values)
	return nil
}

// OnOff returns the current OnOff value.
func (s *Server) OnOff() bool {
	v, _ := s.srv.Value(onoffdef.AttrOnOff)
	b, _ := v.(bool)
	return b
}

// ticker is a periodic timer built on timerClock.AfterFunc: one pending
// run at a time, re-armed after each tick while running. The ticks are due at
// the start and every [tickPeriod] after it: one that runs late counts the
// periods that have passed, and the next is due where it would have been, so a
// countdown follows the clock however late its ticks run. gen tells a
// stale run (one that was already due when the timer stopped) to do
// nothing.
type ticker struct {
	running bool
	gen     uint64
	stop    func() bool
	// due is when the next tick is due, a reading of the clock's Monotonic.
	due time.Duration
}

// countFrom lets the value a command or a write has just set lose nothing of
// the time before now: a tick that is overdue then is due a period later.
func (t *ticker) countFrom(now time.Duration) {
	if t.due <= now {
		t.due = now + tickPeriod
	}
}

// setTimer starts or stops t; a start of a running timer and a stop of a
// stopped one change nothing. A start runs t's ticks under ctx's values
// ([timerContext]). The caller holds s.op, not s.mu.
func (s *Server) setTimer(ctx context.Context, t *ticker, run bool, tick func(ctx context.Context, passed int)) {
	switch {
	case run && !t.running:
		t.running = true
		t.gen++
		t.due = s.clock.Monotonic() + tickPeriod
		s.arm(timerContext(ctx), t, t.gen, tick)
	case !run && t.running:
		t.running = false
		t.gen++
		if t.stop != nil {
			t.stop()
			t.stop = nil
		}
	}
}

// arm runs t's next tick under ctx, the values of the operation that started
// the timer. tick is told how many periods have passed since the one before.
// A tick whose host port panics stops the timer, as one the sink refuses
// does.
func (s *Server) arm(ctx context.Context, t *ticker, gen uint64, tick func(ctx context.Context, passed int)) {
	t.stop = s.clock.AfterFunc(max(t.due-s.clock.Monotonic(), 0), observe.Contained(nil, "matter.onoff.panic", "timer", func() {
		_ = s.queued(ctx, func() error { // fn returns no error, and ctx does not end
			if !t.running || t.gen != gen {
				return nil
			}
			if late := s.clock.Monotonic() - t.due; late >= 0 {
				passed := 1 + int(late/tickPeriod)
				t.due += time.Duration(passed) * tickPeriod
				if observe.Contain(nil, "matter.onoff.panic", "tick", func() { tick(ctx, passed) }) {
					s.setTimer(ctx, t, false, nil)
					if t == &s.timedOn {
						s.timed.WaitAgain()
					}
				}
			}
			if t.running && t.gen == gen {
				s.arm(ctx, t, gen, tick)
			}
			return nil
		})
	}))
}
