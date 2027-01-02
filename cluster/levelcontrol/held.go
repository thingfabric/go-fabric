// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package levelcontrol

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/cluster/spec"
	lvldef "thingfabric.dev/go-fabric/cluster/spec/levelcontrol"
	"thingfabric.dev/go-fabric/schema"

	"thingfabric.dev/go-fabric/clock"
	gddef "thingfabric.dev/go-fabric/cluster/spec/generaldiagnostics"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/hostcall"
	"thingfabric.dev/go-fabric/internal/onoffseam"
	"thingfabric.dev/go-fabric/internal/versiondef"
)

// HeldConfig carries the construction parameters of a LevelControl server
// that holds its level itself ([New]). It is the device layer's default for
// LevelControl. matter.js's server keeps its attributes in its behavior
// state (packages/node/src/behaviors/level-control/LevelControlServer.ts:909-950
// at 2fc8945be, the State class with managedTransitionTimeHandling, :917).
type HeldConfig struct {
	// Version is the profile of the Matter version the server is built at;
	// required.
	Version *schema.VersionProfile
	// Features is the FeatureMap: [lvldef.FeatureOnOff] and [lvldef.FeatureLighting],
	// each optional (matter.js's LevelControlServer without features is a
	// device type's LevelControl that couples to no OnOff, a speaker's
	// volume); [lvldef.FeatureFrequency] is not served ([ErrFeatures]).
	Features lvldef.Feature
	// CurrentLevel, OnLevel and Options are the values the server starts
	// with; a nil level is null (matter.js's default for both).
	CurrentLevel, OnLevel *uint8
	Options               uint8
	// StartUpCurrentLevel is the StartUpCurrentLevel the server starts
	// with — the host's persisted value (quality N); nil is null. With
	// [lvldef.FeatureLighting] it is applied to CurrentLevel at start-up — 0 is
	// MinLevel, null keeps CurrentLevel, any other value is the level —
	// unless the boot reason is SoftwareUpdateCompleted or the server is
	// Bridged (matter.js LevelControlServer.ts:222-245).
	StartUpCurrentLevel *uint8
	// OnOffTransitionTime and DefaultMoveRate, when not nil, are the values the
	// two optional attributes start with; nil leaves the attribute out. The
	// first, in tenths of a second, is the TransitionTime of a MoveToLevel that
	// gives none, the second the Rate of a Move that gives none
	// (LevelControlServer.ts:395, :340 at 2fc8945be); a controller may write
	// both, and neither is kept over a restart.
	OnOffTransitionTime *uint16
	DefaultMoveRate     *spec.Nullable[uint8]
	// BootReason is the node's GeneralDiagnostics BootReason
	// (BootReasonEnum); SoftwareUpdateCompleted (5) skips
	// StartUpCurrentLevel, and the zero value, Unspecified, applies it.
	BootReason gddef.BootReasonEnum
	// Bridged marks a server on an endpoint under the Aggregator, where
	// matter.js does not apply StartUpCurrentLevel
	// (`!this.endpoint.ownerOfType(AggregatorEndpoint)`,
	// LevelControlServer.ts:224); the device layer sets it, as it sets
	// onoff.Config.Bridged.
	Bridged bool
	// ManageTransitions runs the commands as gradual transitions, stepping
	// the level every StepInterval and reporting RemainingTime (matter.js
	// managedTransitionTimeHandling). Without it every command applies its
	// target level at once, matter.js's default
	// (LevelControlServer.ts:910-917).
	ManageTransitions bool
	// StepInterval is the time between two steps; zero is
	// [transition.DefaultStepInterval].
	StepInterval time.Duration
	// OnOff is the On/Off cluster beside this one on the endpoint, as
	// [Transitions.OnOff]: the gate and the "with On/Off" coupling use it
	// with or without [lvldef.FeatureOnOff]. With the feature, and when it
	// also reports its changes ([contract.AttributeChangeNotifier]), the
	// server follows it ([Server.followOnOff]): OnOff turning on moves
	// CurrentLevel to a non-null OnLevel, turning off stops a running
	// transition (matter.js initializeOnOff and handleOnOffChange,
	// LevelControlServer.ts:144-146, :786-797 at 2fc8945be).
	OnOff OnOff
	// ColorTemperature is the ColorControl cluster on the same endpoint,
	// as [Transitions.ColorTemperature].
	ColorTemperature ColorTemperatureCoupling
	// LevelWriter is asked for every level a command, a step or a scene recall
	// gives the server, before the level is stored, and may refuse it: its own
	// documentation has the rules. Nil asks nobody.
	LevelWriter lvldef.LevelWriter
	// Clock paces the steps and the CurrentLevel quieter; nil is
	// [clock.System].
	Clock clock.Clock
}

// newHeldServer returns a server that holds its own level: the commands
// run on the module's transition engine against the server's state. A host
// that owns the level in its device builds the server over its port with a
// [PortConfig] instead. matter.js sets the transitions up over its own
// state in initialize (LevelControlServer.ts:114-150).
func newHeldServer(cfg HeldConfig) (*Server, error) {
	if err := versiondef.Check(cfg.Version, "levelcontrol.HeldConfig"); err != nil {
		return nil, err
	}
	if extra := cfg.Features &^ servedFeatures; extra != 0 {
		return nil, fmt.Errorf("%w: 0x%X", ErrFeatures, uint32(extra))
	}
	h := &heldLevel{options: cfg.Options}
	h.level, h.levelKnown = levelOf(cfg.CurrentLevel)
	h.onLevel = clonePtr(cfg.OnLevel)
	s, err := newServer(cfg.Version, h, cfg.Features, cfg.OnOffTransitionTime, cfg.DefaultMoveRate)
	if err != nil {
		return nil, err
	}
	s.held, s.writer = h, cfg.LevelWriter
	if s.lighting {
		s.startUp = clonePtr(cfg.StartUpCurrentLevel)
		// Mirrors matter.js
		// packages/node/src/behaviors/level-control/LevelControlServer.ts:209-246
		// at 2fc8945be (initializeLighting): not after a software update,
		// not under an Aggregator.
		if !cfg.Bridged && cfg.BootReason != bootReasonSoftwareUpdateCompleted {
			s.startUpRule = true
			s.applyStartUpLevel()
		}
	}
	s.limitCurrentLevelToRange()
	s.initEngine(Transitions{
		OnOff: cfg.OnOff, ColorTemperature: cfg.ColorTemperature,
		StepInterval: cfg.StepInterval, Clock: clock.Or(cfg.Clock),
	}, cfg.ManageTransitions, cfg.Features&lvldef.FeatureOnOff != 0)
	return s, nil
}

// bootReasonSoftwareUpdateCompleted is GeneralDiagnostics
// BootReasonEnum.SoftwareUpdateCompleted.
const bootReasonSoftwareUpdateCompleted = gddef.BootReasonSoftwareUpdateCompleted

// RestoreAttributes implements [specserver.Restorer]: the values a store
// kept across a restart, set as [Server.SetAttributes] sets them, and then
// StartUpCurrentLevel applied again where New applied it, so the server
// starts as New would have started it with the kept values.
//
// ctx is the restoring caller's, entered as a host call
// (internal/hostcall.Enter) by [Server.SetAttributes].
func (s *Server) RestoreAttributes(ctx context.Context, patch specserver.Patch) error {
	if err := s.SetAttributes(ctx, patch); err != nil {
		return err
	}
	s.observe.Lock()
	defer s.observe.Unlock()
	if s.startUpRule {
		s.applyStartUpLevel()
	}
	s.limitCurrentLevelToRange()
	// The next change starts from the level the start-up left.
	level, known := s.held.CurrentLevel(ctx)
	s.mu.Lock()
	s.level, s.levelKnown = level, known
	s.mu.Unlock()
	return nil
}

// limitCurrentLevelToRange is matter.js #limitCurrentLevelToRange
// (packages/node/src/behaviors/level-control/LevelControlServer.ts:255-268,
// called in initialize :141, at 2fc8945be): on every start-up — also for a
// retained CurrentLevel and after a software update, where
// StartUpCurrentLevel is not applied — CurrentLevel is limited to
// MinLevel..MaxLevel; a null one stays null. The held level is not
// reported: the server is being built, or restored before it is served.
func (s *Server) limitCurrentLevelToRange() {
	s.held.mu.Lock()
	defer s.held.mu.Unlock()
	if s.held.levelKnown {
		s.held.level = CropLevel(s.held.level, s.minLevel())
	}
}

// applyStartUpLevel is the switch of LevelControlServer.ts:230-244: a
// StartUpCurrentLevel of 0 sets CurrentLevel to MinLevel, null keeps it,
// any other value sets it. The held level is not reported: the server is
// being built, or restored before it is served.
func (s *Server) applyStartUpLevel() {
	s.mu.Lock()
	startUp := clonePtr(s.startUp)
	s.mu.Unlock()
	if startUp == nil {
		return
	}
	target := *startUp
	if target == 0 {
		target = s.minLevel()
	}
	s.held.mu.Lock()
	s.held.level, s.held.levelKnown = target, true
	s.held.mu.Unlock()
}

// ErrFeatures is the refusal of a feature selection the server does not
// serve: FQ, in either variant.
var ErrFeatures = errors.New("levelcontrol: feature selection not served")

// ErrConfig is [New]'s refusal of a Config that is neither a
// [HeldConfig] nor a [PortConfig]: a nil Config, or a pointer to a
// variant (its method set holds the variant's, so it compiles).
var ErrConfig = errors.New("levelcontrol: Config is neither a HeldConfig nor a PortConfig")

// heldLevel is the [lvldef.LevelSource] a held server keeps its state in: the
// level the engine applies and the two writable attributes. The server stores
// both kinds itself and reports the changes: the level in [Server.noteLevel], the
// attributes in [Server.setHeldValue].
type heldLevel struct {
	// mu guards level, levelKnown, onLevel, options, moved and inflight. A store of the
	// level once the server is served holds Server.observe too.
	mu         sync.Mutex
	level      uint8
	levelKnown bool
	onLevel    *uint8
	options    uint8
	// moved counts what set the level but the reaction to an On
	// ([heldLevel.followOn]).
	moved uint64
	// inflight is the level a [lvldef.LevelWriter] is being handed, nil while
	// none is ([heldLevel.handOver]).
	inflight *uint8
}

func levelOf(p *uint8) (uint8, bool) {
	if p == nil {
		return 0, false
	}
	return *p, true
}

func clonePtr[T any](p *T) *T {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

// setLevel stores a level; nil is null. One that confirms the level being handed
// to the writer is no change of its own: the command stores it. Any other stands
// over the command's ([heldLevel.take]).
func (h *heldLevel) setLevel(p *uint8) {
	level, known := levelOf(p)
	h.mu.Lock()
	defer h.mu.Unlock()
	if known && h.inflight != nil && *h.inflight == level {
		return
	}
	h.level, h.levelKnown = level, known
	h.moved++
}

// handOver begins the hand-over of level to the host; at is for
// [heldLevel.take]. differs is false, and nothing begun, for the held level.
func (h *heldLevel) handOver(level uint8) (at uint64, differs bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	differs = !h.levelKnown || h.level != level
	if differs {
		h.inflight = &level
	}
	return h.moved, differs
}

// take ends a hand-over the host consented to: level is stored unless the host set
// another one since at.
func (h *heldLevel) take(at uint64, level uint8) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.inflight = nil
	if h.moved == at {
		h.level, h.levelKnown = level, true
		h.moved++
	}
}

// drop ends a hand-over, if one is open: the host refused it, or panicked.
func (h *heldLevel) drop() {
	h.mu.Lock()
	h.inflight = nil
	h.mu.Unlock()
}

// valueLocked is Options, its bits limited to mask, or OnLevel as a read answers
// it. The caller holds h.mu.
func (h *heldLevel) valueLocked(attrID datatype.AttributeID, mask uint8) any {
	if attrID == lvldef.AttrOptions {
		return h.options & mask
	}
	v, _ := nullableLevel(levelOf(h.onLevel))
	return v
}

// followOn is what an On that happens now makes of the level: move, run when
// the On is told, sets it to the OnLevel of now, unless anything set it since.
// nil for a null OnLevel.
func (h *heldLevel) followOn() (move func()) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.onLevel == nil {
		return nil
	}
	at, onLevel := h.moved, *h.onLevel
	return func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.moved == at {
			h.level, h.levelKnown = onLevel, true
		}
	}
}

// CurrentLevel implements [lvldef.LevelSource].
func (h *heldLevel) CurrentLevel(context.Context) (uint8, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.level, h.levelKnown
}

// Options implements [lvldef.LevelSource].
func (h *heldLevel) Options(context.Context) uint8 {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.options
}

// OnLevel implements [lvldef.LevelSource].
func (h *heldLevel) OnLevel(context.Context) (uint8, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return levelOf(h.onLevel)
}

// SetOptions implements [lvldef.LevelSource].
func (h *heldLevel) SetOptions(_ context.Context, options uint8) error {
	h.mu.Lock()
	h.options = options
	h.mu.Unlock()
	return nil
}

// SetOnLevel implements [lvldef.LevelSource].
func (h *heldLevel) SetOnLevel(_ context.Context, level *uint8) error {
	h.mu.Lock()
	h.onLevel = clonePtr(level)
	h.mu.Unlock()
	return nil
}

// MoveToLevel implements [lvldef.LevelSource]: under the engine, the level it
// applies — the only command method a held server calls.
func (h *heldLevel) MoveToLevel(_ context.Context, req lvldef.MoveToLevelRequest) error {
	h.setLevel(&req.Level)
	return nil
}

// The other seven command methods are never called: the engine runs the
// commands and applies each level through MoveToLevel ([lvldef.LevelSource]).

func (h *heldLevel) MoveToLevelWithOnOff(ctx context.Context, req lvldef.MoveToLevelRequest) error {
	return h.MoveToLevel(ctx, req)
}

func (*heldLevel) Move(context.Context, lvldef.MoveRequest) error          { return nil }
func (*heldLevel) Step(context.Context, lvldef.StepRequest) error          { return nil }
func (*heldLevel) Stop(context.Context, lvldef.StopRequest) error          { return nil }
func (*heldLevel) MoveWithOnOff(context.Context, lvldef.MoveRequest) error { return nil }
func (*heldLevel) StepWithOnOff(context.Context, lvldef.StepRequest) error { return nil }
func (*heldLevel) StopWithOnOff(context.Context, lvldef.StopRequest) error { return nil }

var _ source = (*heldLevel)(nil)

// followOnOff is matter.js initializeOnOff and #reactToOnOffChange
// (packages/node/src/behaviors/level-control/LevelControlServer.ts:279-285,
// handleOnOffChange :786-797 at 2fc8945be): with the OO feature the server
// reacts to every change of OnOff that no level command of its own made — an
// On/Off command, a host's set, a scene recall, an On/Off timer. Off stops a
// running level transition, as the Stop command's logic does (a cancel: the
// level settles, RemainingTime 0); on moves a held server's CurrentLevel to a
// non-null OnLevel, from the origin of the change it follows (on a host's
// port the host applies OnLevel itself). The switch of a "with On/Off"
// command is skipped ([Server.switchOnOff]), so its transition starts from
// CurrentLevel: matter.js binds the skip to the level command's own
// transaction (#reactToOnOffChange, :279-282, #expectOnOffChange, :763-765),
// so what the hardware feeds back afterwards is followed (handleOnOffChange,
// :767-797). Here the skip covers the change the call is making: a change
// towards the value a level command's switch is setting while that switch
// runs (s.levelSwitch, per direction), so a change the other way meanwhile —
// another goroutine's Off while the command switches on — is not the
// command's and is followed.
//
// An Off that is not skipped cancels what ran when it arrived, and the
// listener never waits for the engine: it runs where the On/Off cluster
// tells its change, which may hold that cluster's command queue (a host's own
// OnOff server), while an engine operation may wait for that queue
// from inside (a step's commit switches the device off through the On/Off
// command, [Server.switchOnOff]; a host's write may do the same). So the
// cancel runs at once when the engine is free ([transition.Engine.TryCancelAllAt])
// and otherwise on a goroutine of its own after the running operation —
// also an Off the host's notifier tells from inside a step's host write,
// whose operation holds the engine on this goroutine. The order of the
// two locks is then one way only, engine before On/Off: nothing waits
// for the engine while holding the On/Off queue. The delayed cancel is
// bound to the engine's mark of the Off ([transition.Engine.CancelAllAt]):
// it ends only the transitions that ran when the Off arrived, not one a
// later command started, and nothing after MatterClose; it reports with
// the Off's own context, set when the cancel runs.
//
// The module's OnOff server tells its changes after its queue is released, by
// when OnOff may have changed again and a later command may run. There the
// server follows each change as it is stored, its value and who switched with
// it ([onoffseam.Follower]): the mark is the engine's when the Off was stored,
// and an On moves to the OnLevel of then, unless since then a transition
// started (the mark) or anything moved the level: the host, a command, or a
// step of a transition that was running. matter.js runs the reaction with the change, so nothing
// comes between the two there.
// A host's own On/Off port is followed by its change listener and the OnOff it
// reads then, until MatterClose and from MatterStart on again
// ([Server.followHostOnOff]): the port may outlive the server.
func (s *Server) followOnOff(n contract.AttributeChangeNotifier) {
	if f, ok := n.(onoffseam.Follower); ok && f.FollowOnOff(func(sw onoffseam.Switched) func(ctx context.Context) {
		if sw.By == s {
			return nil
		}
		react := s.onOffChanged(sw.On)
		if react == nil {
			return nil
		}
		return func(ctx context.Context) { react(ctx, sw.Origin) }
	}) {
		return
	}
	s.mu.Lock()
	s.hostOnOff = n
	s.mu.Unlock()
	s.followHostOnOff()
}

// followHostOnOff listens to the host's own On/Off port, when the server follows one
// and does not listen yet.
func (s *Server) followHostOnOff() {
	s.mu.Lock()
	n, listens := s.hostOnOff, s.unfollow != nil
	s.mu.Unlock()
	if n == nil || listens {
		return
	}
	on := s.onOff.OnOff()
	s.mu.Lock()
	s.wasOn = on
	s.mu.Unlock()
	unfollow := n.OnAttributeChange(func(ctx context.Context, c contract.Change) {
		on := s.onOff.OnOff()
		s.mu.Lock()
		changed := on != s.wasOn
		s.wasOn = on
		s.mu.Unlock()
		if !changed {
			return
		}
		if react := s.onOffChanged(on); react != nil {
			react(ctx, c.Origin)
		}
	})
	s.mu.Lock()
	s.unfollow = unfollow
	s.mu.Unlock()
}

// unfollowHostOnOff takes the listener off again.
func (s *Server) unfollowHostOnOff() {
	s.mu.Lock()
	unfollow := s.unfollow
	s.unfollow = nil
	s.mu.Unlock()
	if unfollow != nil {
		unfollow()
	}
}

// onOffChanged is the reaction to a change of OnOff to on that happens now,
// nil for none: what follows from it, to be run when the change is told. It
// waits for nothing.
func (s *Server) onOffChanged(on bool) (react func(ctx context.Context, origin contract.Origin)) {
	switch {
	case s.levelSwitch[switchIndex(on)].Load() > 0:
		return nil
	case !on:
		at := s.engine.Mark()
		return func(ctx context.Context, _ contract.Origin) {
			offCtx := hostcall.Enter(ctx)
			tell := func(bool) {}
			prepare := func() { // only when it cancels: nothing else changed the colour
				s.stepCtx.Store(&armedContext{ctx: offCtx})
				tell = s.operation()
			}
			if !s.engine.TryCancelAllAt(at, prepare) {
				go func() { // after the running operation
					s.engine.CancelAllAt(at, prepare)
					tell(false)
				}()
				return
			}
			tell(false)
		}
	case s.held == nil:
		return nil
	}
	move, at := s.held.followOn(), s.engine.Mark()
	if move == nil {
		return nil
	}
	return func(ctx context.Context, origin contract.Origin) {
		if s.engine.Mark() == at {
			s.noteLevel(ctx, nil, origin, move)
			s.tellQueued()
		}
	}
}
