// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Package levelcontrol contains the Matter LevelControl cluster server
// (0x0008) — the cluster Matter offers for a characteristic that moves
// along a continuous scale, as against the labelled choices of
// ModeSelect.
//
// The server owns no level. Every attribute it answers is read from a
// [lvldef.LevelSource] the host implements; a server that moved an internal
// field and reported Success would tell a controller the device changed
// without anything having reached it.
//
// # Two ways to move the level
//
// A device that ramps by itself takes the eight conformance-M commands as
// they arrive: by default the server forwards each to the port method of
// the same name, and the host applies TransitionTime and Rate natively
// (notes/parity/by_design.md BD-Matter-LevelControl-NativeRamp).
//
// A device that cannot ramp turns on the module's transition engine with
// [PortConfig.Transitions]. The server then runs matter.js LevelControlServer
// itself — MoveToLevel, Move, Step and Stop, their On/Off coupling, the
// ExecuteIfOff gate, CoupleColorTempToLevel — on the transition engine of
// [transition] (matter.js behavior/Transitions.ts), and the host receives
// the levels it steps through as [LevelSource.MoveToLevel] requests with
// TransitionTime 0. CurrentLevel and RemainingTime are then reported by
// the server's own rules (see [Server.OnAttributeChange]).
//
// # What is served, and what is deliberately not
//
// Three attributes carry conformance "M": CurrentLevel (0x0), Options (0xf)
// and OnLevel (0x11) (matter.js
// packages/model/src/standard/elements/level-control.element.ts:29-32, :65,
// :49-52), and MinLevel (0x2) / MaxLevel (0x3), whose "Rev >= v7, O" makes
// them mandatory at the revision served (:34-41; matter.js sets both on every
// LevelControl, LevelControlServer.ts:114-120). With LT in its Features the
// server advertises the LT feature and adds the two attributes LT makes
// mandatory, RemainingTime (0x1) and StartUpCurrentLevel (0x4000) (:33,
// :66-69); MinLevel is then 1. Every other attribute is feature-gated or
// optional and is absent here, because advertising an attribute whose feature
// bit is clear is the shape a controller can end a commissioning over:
//
//   - CurrentFrequency (0x4), MinFrequency (0x5) and MaxFrequency (0x6)
//     carry "FQ" (level-control.element.ts:42-47);
//   - OnOffTransitionTime (0x10) and DefaultMoveRate (0x14) carry "O" (:48,
//     :61-64) and are served when the configuration states them. The server
//     holds them and fills them in where a MoveToLevel gives no
//     TransitionTime and a Move no Rate; without them such a command applies
//     at once;
//   - OnTransitionTime (0x12) and OffTransitionTime (0x13) carry "O" (:53-60)
//     and are not served: matter.js's server reads neither.
//
// MoveToClosestFrequency (0x8) is likewise absent: conformance "FQ"
// (level-control.element.ts:118-124). The eight commands this server does
// handle are all conformance "M" (:71-116), so they are accepted whatever the
// FeatureMap says.
//
// # The On/Off coupling
//
// Four of the eight commands are the "with On/Off" variants, which differ
// from their plain forms only in that they also drive the endpoint's OnOff
// cluster. Forwarded, they reach the host through their own port methods
// rather than through a flag on a shared call: a flag inside a request struct
// is a field a host implementation can leave unread and still compile, which
// turns "turn the speaker on and set it to 40" into a silent "set it to 40
// while it stays muted". A separate method cannot be left unimplemented — the
// interface does not accept the host until each of the eight exists.
//
// Forwarded, the server does not decide whether a plain (non-On/Off)
// command executes while the device is off. That gate reads the OnOff
// attribute of a different cluster on the same endpoint
// (matter.js LevelControlServer.ts:861-863 #optionsAllowExecution at
// 2fc8945be), which the host owns. The arithmetic that *is* this cluster's —
// folding OptionsMask and OptionsOverride onto the Options attribute — is
// [EffectiveOptions], so a host applies the gate without re-deriving the bitmap
// rule. With the engine the host names its On/Off state in [Transitions.OnOff]
// and the server applies the gate and the coupling itself.
//
// # The generated definition
//
// The cluster's identity is the generated definition (cluster/spec/
// levelcontrol, ADR 0013): ids, revision, the attribute and command lists
// of the selection, the Options bits the selection makes conformant, the
// write checks (OnLevel's "minLevel to maxLevel" through the definition's
// peer bound) and the write privileges. Each command takes its generated
// request alone (lvldef.MoveToLevelRequest, …WithOnOffRequest), by value
// or by pointer: the bridge decodes every payload through the definition,
// giving an omitted TransitionTime or Rate — mandatory but nullable — its null
// fallback first (bridge/fields_definition.go requestFallbacks,
// notes/parity/by_design.md BD-Matter-LevelControl-LenientDecoders). The engine
// and a host's [lvldef.LevelSource] receive the same generated requests
// (port.go).
package levelcontrol

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/cluster"
	"thingfabric.dev/go-fabric/cluster/spec"
	lvldef "thingfabric.dev/go-fabric/cluster/spec/levelcontrol"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/cluster/transition"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/changetx"
	"thingfabric.dev/go-fabric/internal/opqueue"
	"thingfabric.dev/go-fabric/internal/versiondef"
	"thingfabric.dev/go-fabric/schema"
)

// OptionsBitmap bits (level-control.element.ts:126-130). ExecuteIfOff carries
// conformance "LT | OO" and CoupleColorTempToLevel carries "LT".
const (
	// OptionExecuteIfOff, when set, lets a plain (non-On/Off) command pass
	// although the device is off (level-control.resource.ts:190-199).
	OptionExecuteIfOff = uint8(lvldef.OptionsExecuteIfOff)
	// OptionCoupleColorTempToLevel, when set, moves the ColorControl
	// colour temperature along with the level. LT-gated: accepted with
	// [lvldef.FeatureLighting] only.
	OptionCoupleColorTempToLevel = uint8(lvldef.OptionsCoupleColorTempToLevel)
)

// optionsSupportedMask is the set of Options bits this server serves
// without LT: ExecuteIfOff ("LT | OO"); CoupleColorTempToLevel needs LT
// ([Server.optionsMask]). A
// write carrying any other bit is refused rather than stored, because a
// stored bit would be read back as a capability the cluster does not
// have.
const optionsSupportedMask = OptionExecuteIfOff

// source is the LevelSource the server drives, in the generated requests,
// a WithOnOff command in the plain request its payload shares. The
// host implements it over whatever actually owns the level; nothing in
// this package caches or invents a value.
//
// CurrentLevel and OnLevel report (value, known). known=false becomes a TLV
// null, which is what quality X asks for on both
// (level-control.element.ts:29-32, :49-52) — the spec's own way of saying the
// value is not known, as opposed to reporting level 0 for a device that has
// not answered yet. Options carries no X quality (:65), so it has no unknown
// reading: the host names the bitmap a controller should see.
//
// The eight command methods own the southbound urgency of the writes
// they perform: the cluster contract carries no priority, so a host whose
// command queue ranks by urgency names the value it wants inside its own
// implementation, where the device vocabulary is in scope.
//
// The four WithOnOff methods exist separately from their plain forms on
// purpose — see the package doc. Implementing one by delegating to the
// other is a decision the host writes down; forgetting the coupling is
// not something it can do by accident.
//
// Under [PortConfig.Transitions] the server calls MoveToLevel alone, with
// TransitionTime 0 and ExecuteIfOff forced, once per level it applies;
// the other seven command methods are not called.
//
// A host's [lvldef.LevelSource] reaches the server through portSource, the
// module's [NativeSource] directly.
type source interface {
	// CurrentLevel reports the level the device is at; ctx is the
	// operation's that reads it.
	CurrentLevel(ctx context.Context) (level uint8, known bool)
	// Options reports the stored OptionsBitmap.
	Options(ctx context.Context) (options uint8)
	// OnLevel reports the configured on-level.
	OnLevel(ctx context.Context) (level uint8, known bool)

	// SetOptions persists a bitmap the server has already checked
	// against the advertised FeatureMap; it is called only for a bitmap
	// that differs from what Options read.
	SetOptions(ctx context.Context, options uint8) error
	// SetOnLevel persists a new on-level; level is nil for a null write,
	// which is the spec's "OnLevel has no effect". It is called only for
	// an on-level that differs from what OnLevel read.
	SetOnLevel(ctx context.Context, level *uint8) error

	// MoveToLevel drives the device to req.Level without touching OnOff.
	MoveToLevel(ctx context.Context, req lvldef.MoveToLevelRequest) error
	// Move starts a continuous move without touching OnOff.
	Move(ctx context.Context, req lvldef.MoveRequest) error
	// Step applies one step without touching OnOff.
	Step(ctx context.Context, req lvldef.StepRequest) error
	// Stop halts a running move or step without touching OnOff.
	Stop(ctx context.Context, req lvldef.StopRequest) error
	// MoveToLevelWithOnOff drives the device to req.Level and drives the
	// endpoint's OnOff state with it.
	MoveToLevelWithOnOff(ctx context.Context, req lvldef.MoveToLevelRequest) error
	// MoveWithOnOff starts a continuous move and drives the endpoint's
	// OnOff state with it.
	MoveWithOnOff(ctx context.Context, req lvldef.MoveRequest) error
	// StepWithOnOff applies one step and drives the endpoint's OnOff
	// state with it.
	StepWithOnOff(ctx context.Context, req lvldef.StepRequest) error
	// StopWithOnOff halts a running move or step and drives the
	// endpoint's OnOff state with it.
	StopWithOnOff(ctx context.Context, req lvldef.StopRequest) error
}

// EffectiveOptions folds a command's OptionsMask and OptionsOverride onto the
// stored Options attribute and returns the temporary bitmap that is in effect
// for that command (level-control.resource.ts:182-186).
//
// Per bit: a set mask bit takes the bit from override, a clear mask bit
// keeps the attribute's bit. Mirrors matter.js
// LevelControlServer.ts:846-859 #calculateEffectiveOptions at 2fc8945be
//
//	executeIfOff: optionsMask.executeIfOff ? optionsOverride.executeIfOff : options.executeIfOff
//
// The result is masked to [optionsSupportedMask] for the same reason a
// write is: a bit whose feature is not advertised has no meaning here.
//
// It is exported because the ExecuteIfOff gate itself belongs to the
// host — it reads the OnOff cluster's state, which this server cannot
// see — and the host should not have to restate the bitmap rule to
// apply it.
func EffectiveOptions(attribute, mask, override uint8) uint8 {
	return ((attribute &^ mask) | (override & mask)) & optionsSupportedMask
}

// Config is the construction parameters of [New], one of two variants
// that exclude each other: [HeldConfig], a server that holds its level
// itself, and [PortConfig], a server over the host's port. It is sealed:
// no other package implements it.
type Config interface{ levelConfig() }

// PortConfig carries the construction parameters of a [Server] over the
// host's port ([New]).
type PortConfig struct {
	// Version is the profile of the Matter version the server is built at;
	// required.
	Version *schema.VersionProfile
	// Source is the level the server drives: a host's [lvldef.LevelSource] or the
	// module's own ([NativeSource]). A nil Source makes every attribute
	// read null and every command fail — the server never pretends to have
	// moved a device it cannot reach.
	Source lvldef.LevelSource
	// Features is the FeatureMap the server advertises: OO and LT, each
	// optional, so every subset conforms; zero selects none, as for a
	// [HeldConfig] — matter.js's LevelControlServer drops the features
	// its base enables and leaves the selection to its consumer
	// (packages/node/src/behaviors/level-control/LevelControlServer.ts:990-991
	// at 2fc8945be, `LevelControlBaseServer.with()`).
	// [lvldef.FeatureFrequency] is not served ([ErrFeatures]). LT is the lighting surface: MinLevel 1,
	// RemainingTime, StartUpCurrentLevel and the CoupleColorTempToLevel
	// option (level-control.element.ts:25, :33, :66-69, :127-130). A light
	// needs it — every lighting device type marks LT mandatory. This server
	// keeps StartUpCurrentLevel itself and reports it, but does not apply
	// it: the level is the host's port's, and a host that powers up its
	// device applies the value itself. The server that holds its own
	// level ([New]) applies it at start-up unless it is bridged or
	// restarts after a software update, the two cases in which matter.js
	// skips it (LevelControlServer.ts:221-245, [HeldConfig.StartUpCurrentLevel]).
	Features lvldef.Feature
	// Transitions, when non-nil, runs the module's transition engine
	// instead of forwarding the commands (see the package doc). Nil keeps
	// the hand-off path, where the host ramps natively and RemainingTime
	// reads 0.
	Transitions *Transitions
	// OnOffTransitionTime and DefaultMoveRate are [HeldConfig]'s. The server
	// holds them, not Source: a command that gives no TransitionTime or no Rate
	// reaches Source with the attribute's.
	OnOffTransitionTime *uint16
	DefaultMoveRate     *spec.Nullable[uint8]
}

func (HeldConfig) levelConfig() {}
func (PortConfig) levelConfig() {}

// Server implements [contract.ClusterServer] for LevelControl (0x0008).
type Server struct {
	// profile is the Matter version the server is built at.
	profile *schema.VersionProfile

	src      source
	lighting bool
	// featureBits is the advertised FeatureMap: OO, and LT with lighting.
	featureBits lvldef.Feature
	inst        *specserver.Elements

	// held is the server's own state when [New] built it; nil over a
	// host's [lvldef.LevelSource].
	held *heldLevel
	// writer is asked for the levels of held, nil for none.
	writer lvldef.LevelWriter
	// clock paces the engine and bounds the call that takes an On back.
	clock clock.Clock
	// host, events and veto are the typed server's command handlers,
	// event path and write veto (typed.go).
	host   specserver.HostHandlers
	events specserver.Events
	veto   specserver.WriteVeto

	// The transition engine and what it couples to; engine is nil on the
	// hand-off path.
	engine *transition.Engine
	// manages: the engine runs transitions over time.
	manages bool
	onOff   OnOff
	ct      ColorTemperatureCoupling
	// cmd serialises the commands the engine runs. Its place among the
	// endpoint's queues is in internal/opqueue.
	cmd opqueue.Queue
	// changes and quiet report CurrentLevel and RemainingTime under the
	// engine.
	changes cluster.AttributeChanges
	quiet   *cluster.Quieter
	// levelOrigin is the contract.Origin of the last level change, for the
	// quieter's report of it.
	levelOrigin atomic.Uint32
	// forwarding counts the commands being forwarded to the port on the
	// hand-off path and the levels the engine is handing it, so a change
	// the host's notifier reports meanwhile is the command's.
	forwarding atomic.Int32
	// stepCtx is the context the engine's steps reach the host under
	// ([Server.stepContext]).
	stepCtx atomic.Pointer[armedContext]

	// mu guards startUp, transitionTime and moveRate.
	mu sync.Mutex
	// startUp is StartUpCurrentLevel; nil is null.
	startUp *uint8
	// transitionTime is OnOffTransitionTime and moveRate DefaultMoveRate; nil
	// is an attribute that is not served, fixed at construction.
	transitionTime *uint16
	moveRate       *spec.Nullable[uint8]
	// startUpRule: New applied StartUpCurrentLevel, so a restore applies
	// it again ([Server.RestoreAttributes]).
	startUpRule bool
	// level / levelKnown is the CurrentLevel last seen, so a change is
	// reported once, by the quieter rules.
	level      uint8
	levelKnown bool
	// coupling is what the running transition couples to, recorded under
	// couplingGen, the generation of the command that started it
	// ([Server.nextCoupling]).
	coupling    coupling
	couplingGen uint64
	// levelSwitch counts the On/Off switches a level command is making,
	// per direction — index [switchIndex] of the value it sets
	// ([Server.switchOnOff]) —, so the reaction to the On/Off cluster's
	// change skips its own and only its own ([Server.followOnOff]).
	levelSwitch [2]atomic.Int32
	// observe orders the changes of CurrentLevel: a held server stores the
	// level in it, and every server reads its source and compares and queues
	// what it saw ([Server.noteLevel]).
	observe sync.Mutex
	// listeners counts the change listeners and forwards holds the
	// callbacks [Server.OnMatterValueChanged] forwards the host's
	// notifications to, in registration order; the host's notifier is
	// subscribed once while either has one ([Server.reconcileHost]).
	listeners  int
	forwards   []forward
	forwardSeq uint64
	unsubSrc   func()
	// subMu serialises subscribing to and leaving the host's notifier.
	subMu sync.Mutex
	// wasOn is the OnOff the server last saw (followHostOnOff).
	wasOn bool
	// hostOnOff is the host's own On/Off port the server follows, nil for none, and
	// unfollow takes its listener off, nil while there is none.
	hostOnOff contract.AttributeChangeNotifier
	unfollow  func()

	// scenes is the endpoint's ScenesManagement ([Server.SetScenes]); nil
	// without one.
	scenes atomic.Pointer[scenesRef]
}

// Compile-time assertions.
var (
	_ contract.ClusterServer           = (*Server)(nil)
	_ contract.ChangeNotifier          = (*Server)(nil)
	_ contract.AttributeChangeNotifier = (*Server)(nil)
	_ contract.AttributeReportNotifier = (*Server)(nil)
	_ contract.Lifecycle               = (*Server)(nil)
)

// New constructs a LevelControl server: one that holds its own level for
// a [HeldConfig], one over the host's port for a [PortConfig]. A
// configuration of neither variant — a nil Config, or a pointer to a
// variant — is refused with [ErrConfig], naming its type.
func New(cfg Config) (*Server, error) {
	switch c := cfg.(type) {
	case HeldConfig:
		return newHeldServer(c)
	case PortConfig:
		return newPortServer(c)
	default:
		return nil, fmt.Errorf("%w: %T", ErrConfig, cfg)
	}
}

// newPortServer constructs a LevelControl server over the host port in cfg.
func newPortServer(cfg PortConfig) (*Server, error) {
	if err := versiondef.Check(cfg.Version, "levelcontrol.PortConfig"); err != nil {
		return nil, err
	}
	if extra := cfg.Features &^ servedFeatures; extra != 0 {
		return nil, fmt.Errorf("%w: 0x%X", ErrFeatures, uint32(extra))
	}
	features := cfg.Features
	s, err := newServer(cfg.Version, sourceOf(cfg.Source), features, cfg.OnOffTransitionTime, cfg.DefaultMoveRate)
	if err != nil {
		return nil, err
	}
	if cfg.Transitions != nil {
		t := *cfg.Transitions
		// The gate and the "with On/Off" coupling follow the presence of
		// the On/Off cluster, as [New]'s do; the reaction to its changes
		// needs OO ([Server.followOnOff]).
		s.initEngine(t, true, features&lvldef.FeatureOnOff != 0)
	} else if s.src != nil {
		s.level, s.levelKnown = s.src.CurrentLevel(context.Background()) // no request: construction
	}
	return s, nil
}

// servedFeatures are the features either variant serves: OO and LT.
const servedFeatures = lvldef.FeatureOnOff | lvldef.FeatureLighting

// newServer is a server over src advertising features — OO and LT, each
// optional: every subset is a conformant selection, so the instance has
// nothing to refuse. MinLevel and MaxLevel are "Rev >= v7, O": served at
// the revision advertised. OnOffTransitionTime and DefaultMoveRate are served
// when they are not nil; a rate of 0 is refused, for the attribute has none.
func newServer(p *schema.VersionProfile, src source, features lvldef.Feature, transitionTime *uint16, moveRate *spec.Nullable[uint8]) (*Server, error) {
	s := &Server{profile: p, src: src, lighting: features&lvldef.FeatureLighting != 0, featureBits: features}
	attributes := []datatype.AttributeID{lvldef.AttrMinLevel, lvldef.AttrMaxLevel}
	if transitionTime != nil {
		s.transitionTime = clonePtr(transitionTime)
		attributes = append(attributes, lvldef.AttrOnOffTransitionTime)
	}
	if moveRate != nil {
		s.moveRate = clonePtr(moveRate)
		attributes = append(attributes, lvldef.AttrDefaultMoveRate)
	}
	s.inst, _ = specserver.NewElements(lvldef.Definition(p), specserver.Selection{Features: uint32(features), Attributes: attributes})
	if moveRate != nil && !moveRate.Null {
		if _, err := s.inst.CheckSet(lvldef.AttrDefaultMoveRate, moveRate.Value, s.peer); err != nil {
			return nil, fmt.Errorf("levelcontrol: %w", err)
		}
	}
	return s, nil
}

// heldValue is the value of an attribute the server keeps itself whatever moves
// the level — StartUpCurrentLevel, OnOffTransitionTime, DefaultMoveRate — in
// its stored form, nil for null; ok is false for one that is not served.
func (s *Server) heldValue(attrID datatype.AttributeID) (value any, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.heldValueLocked(attrID)
}

func (s *Server) heldValueLocked(attrID datatype.AttributeID) (value any, ok bool) {
	switch {
	case attrID == lvldef.AttrStartUpCurrentLevel && s.lighting:
		if s.startUp != nil {
			value = *s.startUp
		}
		return value, true
	case attrID == lvldef.AttrOnOffTransitionTime && s.transitionTime != nil:
		return *s.transitionTime, true
	case attrID == lvldef.AttrDefaultMoveRate && s.moveRate != nil:
		if !s.moveRate.Null {
			value = s.moveRate.Value
		}
		return value, true
	}
	return nil, false
}

// setHeldValue sets an attribute the server holds — one of [Server.heldValue],
// and Options and OnLevel of a server without a port — to a checked value in its
// stored form, tells the change from origin and reports whether there was one.
// tx is the host set it is a part of, nil outside one.
func (s *Server) setHeldValue(ctx context.Context, tx *changetx.Tx, origin contract.Origin, attrID datatype.AttributeID, value any) bool {
	lock, held := sync.Locker(&s.mu), func(id datatype.AttributeID) any {
		v, _ := s.heldValueLocked(id)
		return v
	}
	if attrID == lvldef.AttrOptions || attrID == lvldef.AttrOnLevel {
		lock, held = &s.held.mu, func(id datatype.AttributeID) any { return s.held.valueLocked(id, s.optionsMask()) }
	}
	st := changetx.Or(tx, &s.changes).Lock(lock)
	defer st.Unlock()
	before := changetx.Snapshot([]datatype.AttributeID{attrID}, held)
	switch attrID {
	case lvldef.AttrOptions:
		s.held.options, _ = value.(uint8)
	case lvldef.AttrOnLevel:
		s.held.onLevel = setUint8(value)
	case lvldef.AttrStartUpCurrentLevel:
		s.startUp = setUint8(value)
	case lvldef.AttrOnOffTransitionTime:
		v, _ := value.(uint16)
		s.transitionTime = &v
	case lvldef.AttrDefaultMoveRate:
		v := nullableOf(setUint8(value))
		s.moveRate = &v
	}
	changed := changetx.Changed(before, held)
	st.NotifyValues(ctx, origin, changed)
	return len(changed) > 0
}

// transitionTimeOr is the TransitionTime a MoveToLevel runs with: its own, or
// OnOffTransitionTime for a null one (matter.js moveToLevelLogic,
// LevelControlServer.ts:395 at 2fc8945be); null where neither gives one.
func (s *Server) transitionTimeOr(given spec.Nullable[uint16]) spec.Nullable[uint16] {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !given.Null || s.transitionTime == nil {
		return given
	}
	return spec.ValueOf(*s.transitionTime)
}

// moveRateOr is the Rate a Move runs with: its own, or DefaultMoveRate for a null
// one (matter.js #assertRateValue, LevelControlServer.ts:335-343 at
// 2fc8945be); null where neither gives one.
func (s *Server) moveRateOr(given spec.Nullable[uint8]) spec.Nullable[uint8] {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !given.Null || s.moveRate == nil {
		return given
	}
	return *s.moveRate
}

// nullableOf is v as a nullable, null for nil.
func nullableOf[T any](v *T) spec.Nullable[T] {
	if v == nil {
		return spec.NullOf[T]()
	}
	return spec.ValueOf(*v)
}

// minLevel is MinLevel: 1 under the Lighting feature, 0 otherwise
// (matter.js LevelControlServer.ts:89-91).
func (s *Server) minLevel() uint8 {
	if s.lighting {
		return lvldef.LightingLevelMin
	}
	return lvldef.LevelMin
}

// optionsMask is the set of Options bits the advertised FeatureMap makes
// conformant: the OptionsBitmap members whose conformance ("LT | OO",
// "LT") the selection does not disallow.
func (s *Server) optionsMask() uint8 {
	var mask uint64
	ctx := s.inst.Context()
	for i := range lvldef.OptionsBitmapDef(s.profile).Members {
		if m := &lvldef.OptionsBitmapDef(s.profile).Members[i]; m.Conformance.Applicability(ctx) != schema.ApplicabilityNone {
			mask |= m.Mask()
		}
	}
	return uint8(mask) //nolint:gosec // a map8's members
}

// features is the advertised FeatureMap.
func (s *Server) features() lvldef.Feature { return s.featureBits }

// OnMatterValueChanged implements [contract.ChangeNotifier] by forwarding the
// host port's own notifier. CurrentLevel carries quality "N ... Q"
// (level-control.element.ts:29-32) and is the attribute this server reports;
// without this hop a level the device changed by itself — a speaker turned up
// at the device — would reach a controller only on its next read. Mirrors the
// forwarding in cluster/modeselect/modeselect_server.go. Returns a no-op
// unsubscribe when the port cannot notify.
//
// Under the engine the server reports CurrentLevel itself (see
// [Server.OnAttributeChange]) and this hop stays silent.
//
// A host notification reaches every forwarded callback before the server
// observes CurrentLevel for its change listeners ([Server.observeLevel]):
// a notifier wiring that compares the values it reads sees the change
// first, and the change the listeners are told of after is one it saw —
// the bridge advances the cluster's DataVersion once for it, not again
// for the listeners' change (bridge quieterChanged). The server keeps no
// DataVersion of its own: the dispatcher reports the endpoint's
// (endpoint/dispatcher.go clusterDataVersionFor).
//
// cb gets the context the host's notifier handed the change.
func (s *Server) OnMatterValueChanged(cb func(ctx context.Context)) (unsubscribe func()) {
	n, ok := s.src.(contract.ChangeNotifier)
	if !ok || n == nil || s.engine != nil {
		return func() {}
	}
	s.mu.Lock()
	id := s.forwardSeq
	s.forwardSeq++
	s.forwards = append(s.forwards, forward{id: id, cb: cb})
	s.mu.Unlock()
	s.reconcileHost()
	var once sync.Once
	return func() {
		once.Do(func() {
			s.mu.Lock()
			s.forwards = slices.DeleteFunc(s.forwards, func(f forward) bool { return f.id == id })
			s.mu.Unlock()
			s.reconcileHost()
		})
	}
}

// forward is one callback [Server.OnMatterValueChanged] forwards to.
type forward struct {
	id uint64
	cb func(ctx context.Context)
}

// onHost is the server's one subscription to the host's notifier: the
// forwarded callbacks first, then, while a
// change listener is registered, the server's own observation of
// CurrentLevel, all under ctx, the host notification's context. The
// observation runs under it without its cancellation: the host's ctx
// never ends the read of CurrentLevel, and its values stay — a change
// reported as OriginCommand while a command is handed to the port
// carries that request's subject.
//
//nolint:contextcheck // a nil ctx is the background one; any other is inherited, its cancellation stripped
func (s *Server) onHost(ctx context.Context) {
	raw := ctx
	if ctx == nil {
		ctx = context.Background()
	}
	ctx = context.WithoutCancel(ctx)
	s.mu.Lock()
	cbs := make([]func(context.Context), len(s.forwards))
	for i, f := range s.forwards {
		cbs[i] = f.cb
	}
	follow := s.listeners > 0
	s.mu.Unlock()
	for _, cb := range cbs {
		if cb != nil {
			cb(raw)
		}
	}
	if follow {
		s.observeLevel(ctx, s.sourceOrigin())
	}
}

// reconcileHost subscribes to the host's notifier while a change listener
// or a forwarded callback is registered and leaves it when neither is.
func (s *Server) reconcileHost() {
	n, ok := s.src.(contract.ChangeNotifier)
	if !ok || n == nil {
		return
	}
	s.subMu.Lock()
	defer s.subMu.Unlock()
	s.mu.Lock()
	need := s.listeners > 0 || len(s.forwards) > 0
	have := s.unsubSrc != nil
	s.mu.Unlock()
	switch {
	case need && !have:
		stop := n.OnMatterValueChanged(s.onHost)
		s.mu.Lock()
		s.unsubSrc = stop
		s.mu.Unlock()
	case !need && have:
		s.mu.Lock()
		stop := s.unsubSrc
		s.unsubSrc = nil
		s.mu.Unlock()
		stop()
	}
}

// MatterRead resolves the three conformance-M attributes plus the two
// universal globals every cluster server answers itself.
//
// With no host port all three read as TLV null. Only CurrentLevel and
// OnLevel carry quality X, so null is not the reading the spec asks for
// on Options — but the alternative is a bitmap the host never stated,
// and a value invented here is indistinguishable on the wire from one
// the host confirmed.
func (s *Server) MatterRead(ctx context.Context, attrID datatype.AttributeID) (value any, ok bool) {
	switch attrID {
	case lvldef.AttrCurrentLevel, lvldef.AttrOptions, lvldef.AttrOnLevel:
		if s.src == nil {
			return nil, true
		}
		return s.readFromSource(ctx, attrID)
	case lvldef.AttrMinLevel:
		return s.minLevel(), true
	case lvldef.AttrMaxLevel:
		return lvldef.LevelMax, true
	case lvldef.AttrRemainingTime:
		if !s.lighting {
			return nil, false
		}
		return s.remainingTime(), true
	case lvldef.AttrStartUpCurrentLevel, lvldef.AttrOnOffTransitionTime, lvldef.AttrDefaultMoveRate:
		return s.heldValue(attrID)
	default:
		return s.inst.ReadGlobal(attrID)
	}
}

// readFromSource projects one host-reported value onto the wire types
// the encoder expects: uint8 for the two level attributes and for the
// map8 bitmap. Only reached with a non-nil port; the port reads under
// ctx, the read's.
func (s *Server) readFromSource(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	switch attrID {
	case lvldef.AttrCurrentLevel:
		return nullableLevel(s.src.CurrentLevel(ctx))
	case lvldef.AttrOnLevel:
		return nullableLevel(s.src.OnLevel(ctx))
	case lvldef.AttrOptions:
		// Masked on the way out for the same reason a write is checked:
		// a bit whose feature is not advertised must not be readable as
		// though the cluster honoured it.
		return s.src.Options(ctx) & s.optionsMask(), true
	default:
		return nil, false
	}
}

// nullableLevel maps a host reading onto (value, true) or the TLV null
// the quality-X attributes carry when nothing has been observed.
func nullableLevel(level uint8, known bool) (any, bool) {
	if !known {
		return nil, true
	}
	return level, true
}

// writeChanged applies the write, changed when it moved the attribute — the
// comparison that gives the commit its verdict and notifies.
func (s *Server) writeChanged(ctx context.Context, attrID datatype.AttributeID, value any) (bool, error) {
	v, err := s.inst.ValidateWrite(attrID, value, s.peer)
	if err != nil {
		return false, err
	}
	// The host's veto ([Server.SetBeforeWrite]) is consulted behind the
	// server's own rules and its comparison with the held value, for a
	// write that changes it only ([specserver.WriteVeto.Check]).
	switch attrID {
	case lvldef.AttrOptions:
		n, _ := v.(uint64)                   // a map8 per ValidateWrite
		return s.writeOptions(ctx, uint8(n)) //nolint:gosec // a map8 per ValidateWrite
	case lvldef.AttrOnLevel:
		return s.writeOnLevel(ctx, nullableUint8Of(v))
	default: // the attributes of heldValue, the other writable ones
		next := storedUint8(v)
		if n, ok := v.(uint64); ok && attrID == lvldef.AttrOnOffTransitionTime {
			next = uint16(n) //nolint:gosec // a uint16 per ValidateWrite
		}
		// A write of the value in effect changes nothing and leaves the
		// DataVersion (Datasource.ts:1672-1673, :1692-1696 at 2fc8945be
		// #noteIfChanged).
		if held, _ := s.heldValue(attrID); held == next {
			return false, nil
		}
		if err := s.veto.Check(ctx, attrID, next); err != nil {
			return false, err
		}
		return s.setHeldValue(ctx, nil, contract.OriginControllerWrite, attrID, next), nil
	}
}

// MatterWrite applies the writable attributes: Options and OnLevel
// ("RW VO"), StartUpCurrentLevel ("RW VM") with [lvldef.FeatureLighting], and
// OnOffTransitionTime and DefaultMoveRate ("RW VO") where they are served.
// The definition checks the write — served (UNSUPPORTED_ATTRIBUTE
// otherwise), writable (UNSUPPORTED_WRITE), the type and null, the
// OptionsBitmap's defined bits, OnLevel's "minLevel to maxLevel", the
// nullable uint8 range of StartUpCurrentLevel; the Options bits the
// FeatureMap does not make conformant are the server's to refuse.
//
// It names the written attribute when [Server.writeChanged] reports a change.
func (s *Server) MatterWrite(ctx context.Context, attrID datatype.AttributeID, value any) ([]datatype.AttributeID, error) {
	changed, err := s.writeChanged(ctx, attrID, value)
	if err != nil || !changed {
		return nil, err
	}
	return []datatype.AttributeID{attrID}, nil
}

// peer resolves the MinLevel and MaxLevel bounds of OnLevel's
// "minLevel to maxLevel".
func (s *Server) peer(attrID datatype.AttributeID) (any, bool) {
	if attrID == lvldef.AttrMinLevel {
		return s.minLevel(), true
	}
	return lvldef.LevelMax, true
}

// storedUint8 is a validated value of a (nullable) uint8 attribute in its
// stored form, as the write veto receives it: a uint8, nil for null.
func storedUint8(v any) any {
	if p := nullableUint8Of(v); p != nil {
		return *p
	}
	return nil
}

// nullableUint8Of is a validated nullable uint8: nil for null.
func nullableUint8Of(v any) *uint8 {
	n, ok := v.(uint64)
	if !ok {
		return nil
	}
	b := uint8(n) //nolint:gosec // a nullable uint8 per ValidateWrite
	return &b
}

// writeOptions forwards an Options write. The bitmap carries constraint
// "desc"; what "desc" resolves to here is [Server.optionsMask] — the bits
// whose conformance the advertised FeatureMap satisfies.
func (s *Server) writeOptions(ctx context.Context, options uint8) (changed bool, err error) {
	if options&^s.optionsMask() != 0 {
		return false, spec.Errorf(contract.StatusConstraintError, "levelcontrol: Options 0x%02X sets a bit that is not conformant under FeatureMap 0x%02X", options, s.features())
	}
	if s.src == nil {
		return false, errNoSource("Options write")
	}
	// The value in effect, written again, reaches no setter and changes
	// nothing; another reaches the setter, advances the DataVersion and is
	// reported to the server's listeners, whatever the host's state reads
	// when the setter returns (Datasource.ts:1672-1673, :1692-1708
	// #noteIfChanged; LevelControlServer.ts:275-277 reacts to OnOff alone;
	// both at 2fc8945be).
	if s.src.Options(ctx) == options {
		return false, nil
	}
	if err := s.veto.Check(ctx, lvldef.AttrOptions, options); err != nil {
		return false, err
	}
	if s.held != nil {
		return s.setHeldValue(ctx, nil, contract.OriginControllerWrite, lvldef.AttrOptions, options), nil
	}
	if err := s.src.SetOptions(ctx, options); err != nil {
		return false, fmt.Errorf("levelcontrol: Options write: %w", err)
	}
	s.changes.NotifyUnstated(ctx, contract.OriginControllerWrite, lvldef.AttrOptions)
	return true, nil
}

// writeOnLevel forwards an OnLevel write. A null clears the on-level, which
// the spec reads as "it has no effect" (level-control.resource.ts:146-149).
func (s *Server) writeOnLevel(ctx context.Context, level *uint8) (changed bool, err error) {
	if s.src == nil {
		return false, errNoSource("OnLevel write")
	}
	// The on-level in effect, written again, reaches no setter and changes
	// nothing, as for Options above.
	if held, known := s.src.OnLevel(ctx); known == (level != nil) && (!known || held == *level) {
		return false, nil
	}
	var vetoed any // the stored form: a uint8, nil for null
	if level != nil {
		vetoed = *level
	}
	if err := s.veto.Check(ctx, lvldef.AttrOnLevel, vetoed); err != nil {
		return false, err
	}
	if s.held != nil {
		return s.setHeldValue(ctx, nil, contract.OriginControllerWrite, lvldef.AttrOnLevel, vetoed), nil
	}
	if err := s.src.SetOnLevel(ctx, level); err != nil {
		return false, fmt.Errorf("levelcontrol: OnLevel write: %w", err)
	}
	s.changes.NotifyUnstated(ctx, contract.OriginControllerWrite, lvldef.AttrOnLevel)
	return true, nil
}

// MatterInvoke dispatches the eight conformance-M commands. Forwarded,
// each one reaches the host port; none reports Success on its own, and a
// host refusal is returned as an error so the dispatcher maps it to a
// failure status rather than to Success. Under the engine the server runs
// the command (transitions.go) and the host receives the levels it steps
// through.
//
// A command reports a change only when it succeeded and moved
// CurrentLevel ([Server.finish]).
//
// A command the host replaced through [Server.Handle] is the host's
// handler alone ([specserver.CommandRegistrar]): the server runs no gate, no
// transition and no scene invalidation for it.
func (s *Server) MatterInvoke(ctx context.Context, cmdID datatype.CommandID, fields any) (any, error) {
	if resp, handled, err := s.host.Invoke(ctx, cmdID, fields); handled {
		return resp, err
	}
	switch cmdID &^ withOnOff {
	case lvldef.CmdMoveToLevel:
		return s.invokeMoveToLevel(ctx, cmdID, fields)
	case lvldef.CmdMove:
		return s.invokeMove(ctx, cmdID, fields)
	case lvldef.CmdStep:
		return s.invokeStep(ctx, cmdID, fields)
	case lvldef.CmdStop:
		return s.invokeStop(ctx, cmdID, fields)
	default:
		return nil, im.UnsupportedCommandf("levelcontrol: unknown command 0x%02X", cmdID)
	}
}

// invokeMoveToLevel handles MoveToLevel (0x0) and MoveToLevelWithOnOff (0x4),
// which share a payload (level-control.element.ts:101, type "MoveToLevel").
func (s *Server) invokeMoveToLevel(ctx context.Context, cmdID datatype.CommandID, fields any) (any, error) {
	name := commandName(cmdID)
	req, err := requestFrom(cmdID, name, fields, func(r lvldef.MoveToLevelWithOnOffRequest) lvldef.MoveToLevelRequest {
		return lvldef.MoveToLevelRequest(r)
	})
	if err != nil {
		return nil, err
	}
	if req.Level > lvldef.LevelMax {
		// constraint "max 254" (level-control.element.ts:73).
		return nil, spec.Errorf(contract.StatusConstraintError, "levelcontrol: %s Level %d violates constraint max %d", name, req.Level, lvldef.LevelMax)
	}
	if s.src == nil {
		return nil, errNoSource(name)
	}
	req.TransitionTime = s.transitionTimeOr(req.TransitionTime)
	s.readStart(ctx)
	if s.engine != nil {
		return s.finish(name, s.runMoveToLevel(ctx, req, cmdID == lvldef.CmdMoveToLevelWithOnOff))
	}
	call := s.src.MoveToLevel
	if cmdID == lvldef.CmdMoveToLevelWithOnOff {
		call = s.src.MoveToLevelWithOnOff
	}
	executes := s.handOffExecutes(cmdID == lvldef.CmdMoveToLevelWithOnOff, uint8(req.OptionsMask), uint8(req.OptionsOverride))
	return s.forward(ctx, name, executes, func(ctx context.Context) error { return call(ctx, req) })
}

// invokeMove handles Move (0x1) and MoveWithOnOff (0x5), which share a
// payload (level-control.element.ts:105, type "Move").
func (s *Server) invokeMove(ctx context.Context, cmdID datatype.CommandID, fields any) (any, error) {
	name := commandName(cmdID)
	req, err := requestFrom(cmdID, name, fields, func(r lvldef.MoveWithOnOffRequest) lvldef.MoveRequest { return lvldef.MoveRequest(r) })
	if err != nil {
		return nil, err
	}
	if err := checkMoveMode(name, req.MoveMode); err != nil {
		return nil, err
	}
	if !req.Rate.Null && req.Rate.Value == 0 {
		// matter.js LevelControlServer.ts:335-344 (at 2fc8945be) #assertRateValue:
		// `Illegal move rate of 0`, Status.InvalidCommand.
		return nil, spec.Errorf(contract.StatusInvalidCommand, "levelcontrol: %s carries an illegal move rate of 0", name)
	}
	req.Rate = s.moveRateOr(req.Rate)
	if s.src == nil {
		return nil, errNoSource(name)
	}
	s.readStart(ctx)
	if err := s.assertCurrentLevelKnown(ctx, name); err != nil {
		return nil, err
	}
	if s.engine != nil {
		return s.finish(name, s.runMove(ctx, req, cmdID == lvldef.CmdMoveWithOnOff))
	}
	call := s.src.Move
	if cmdID == lvldef.CmdMoveWithOnOff {
		call = s.src.MoveWithOnOff
	}
	executes := s.handOffExecutes(cmdID == lvldef.CmdMoveWithOnOff, uint8(req.OptionsMask), uint8(req.OptionsOverride))
	return s.forward(ctx, name, executes, func(ctx context.Context) error { return call(ctx, req) })
}

// invokeStep handles Step (0x2) and StepWithOnOff (0x6), which share a
// payload (level-control.element.ts:109, type "Step").
func (s *Server) invokeStep(ctx context.Context, cmdID datatype.CommandID, fields any) (any, error) {
	name := commandName(cmdID)
	req, err := requestFrom(cmdID, name, fields, func(r lvldef.StepWithOnOffRequest) lvldef.StepRequest { return lvldef.StepRequest(r) })
	if err != nil {
		return nil, err
	}
	if err := checkStepMode(name, req.StepMode); err != nil {
		return nil, err
	}
	if req.StepSize == 0 {
		// Mirrors matter.js
		// packages/node/src/behaviors/level-control/LevelControlServer.ts:350-354
		// (at 2fc8945be) #assertStepSize, called first in step and
		// stepWithOnOff (:491, :517): before Options, on every path.
		return nil, spec.Errorf(contract.StatusInvalidCommand, "levelcontrol: %s carries an illegal step size of 0", name)
	}
	if s.src == nil {
		return nil, errNoSource(name)
	}
	s.readStart(ctx)
	if err := s.assertCurrentLevelKnown(ctx, name); err != nil {
		return nil, err
	}
	if s.engine != nil {
		return s.finish(name, s.runStep(ctx, req, cmdID == lvldef.CmdStepWithOnOff))
	}
	call := s.src.Step
	if cmdID == lvldef.CmdStepWithOnOff {
		call = s.src.StepWithOnOff
	}
	executes := s.handOffExecutes(cmdID == lvldef.CmdStepWithOnOff, uint8(req.OptionsMask), uint8(req.OptionsOverride))
	return s.forward(ctx, name, executes, func(ctx context.Context) error { return call(ctx, req) })
}

// invokeStop handles Stop (0x3) and StopWithOnOff (0x7), which share a
// payload (level-control.element.ts:113, type "Stop").
func (s *Server) invokeStop(ctx context.Context, cmdID datatype.CommandID, fields any) (any, error) {
	name := commandName(cmdID)
	req, err := requestFrom(cmdID, name, fields, func(r lvldef.StopWithOnOffRequest) lvldef.StopRequest { return lvldef.StopRequest(r) })
	if err != nil {
		return nil, err
	}
	if s.src == nil {
		return nil, errNoSource(name)
	}
	s.readStart(ctx)
	if s.engine != nil {
		return s.finish(name, s.runStop(ctx, req, cmdID == lvldef.CmdStopWithOnOff))
	}
	call := s.src.Stop
	if cmdID == lvldef.CmdStopWithOnOff {
		call = s.src.StopWithOnOff
	}
	executes := s.handOffExecutes(cmdID == lvldef.CmdStopWithOnOff, uint8(req.OptionsMask), uint8(req.OptionsOverride))
	return s.forward(ctx, name, executes, func(ctx context.Context) error { return call(ctx, req) })
}

// forward runs a command on the hand-off path — call hands it to the
// port — and reports the level the port moved, from the command
// ([Server.handOff]); a change the host's notifier reports while
// call runs is the command's too. A command that executes
// ([Server.handOffExecutes]) and that the port accepted ends the current
// scene ([Server.MatterInvalidatesScenes]). ctx is the command's.
func (s *Server) forward(ctx context.Context, name string, executes bool, call func(ctx context.Context) error) (any, error) {
	err := s.handOff(ctx, call)
	if err == nil && executes {
		s.invalidateScenes()
	}
	return s.finish(name, err)
}

// finish turns a port result into the (response, error) pair the
// dispatcher expects. A command reports the change of CurrentLevel it
// made through [Server.observeLevel] — under the engine every change,
// on the hand-off path the level the port moved ([Server.forward]) — and
// a refusal reports nothing.
func (s *Server) finish(name string, err error) (any, error) {
	if err != nil {
		return nil, fmt.Errorf("levelcontrol: %s: %w", name, err)
	}
	return nil, nil
}

// assertCurrentLevelKnown is matter.js #assertCurrentLevelKnown
// (packages/node/src/behaviors/level-control/LevelControlServer.ts:363-370 at
// 2fc8945be, called in move, moveWithOnOff, step and stepWithOnOff :418,
// :439, :492, :518): FAILURE for a null CurrentLevel, before Options and on
// every path, the engine's and the hand-off's.
func (s *Server) assertCurrentLevelKnown(ctx context.Context, name string) error {
	if _, known := s.src.CurrentLevel(ctx); !known {
		return spec.Errorf(contract.StatusFailure, "levelcontrol: %s starts from CurrentLevel, which is null", name)
	}
	return nil
}

// readStart reads CurrentLevel from the source before a command runs: a
// host whose getter fires its own notifier does so here, outside the lock
// [Server.observeLevel] holds while it reads the level the command moved —
// that notification observes the level itself ([Server.onHost]) and would
// wait on the lock (TestHandOffCommandReportsEveryLevelOnItsOwn).
func (s *Server) readStart(ctx context.Context) { s.sourceLevel(ctx) }

// sourceLevel reads CurrentLevel from the source, which is not nil; the
// level of an unknown one is 0. ctx is the operation's that reads it.
func (s *Server) sourceLevel(ctx context.Context) (uint8, bool) {
	level, known := s.src.CurrentLevel(ctx)
	if !known {
		level = 0
	}
	return level, known
}

// withOnOff is the bit that tells the id of a command with On/Off from that of
// the plain one: MoveToLevel is 0x0 and MoveToLevelWithOnOff 0x4, and so on.
const withOnOff = lvldef.CmdMoveToLevelWithOnOff &^ lvldef.CmdMoveToLevel

// commandName renders a command id for error messages. Only the eight
// ids this server dispatches reach it.
func commandName(cmdID datatype.CommandID) string {
	switch cmdID {
	case lvldef.CmdMoveToLevel:
		return "MoveToLevel"
	case lvldef.CmdMove:
		return "Move"
	case lvldef.CmdStep:
		return "Step"
	case lvldef.CmdStop:
		return "Stop"
	case lvldef.CmdMoveToLevelWithOnOff:
		return "MoveToLevelWithOnOff"
	case lvldef.CmdMoveWithOnOff:
		return "MoveWithOnOff"
	case lvldef.CmdStepWithOnOff:
		return "StepWithOnOff"
	case lvldef.CmdStopWithOnOff:
		return "StopWithOnOff"
	default:
		return fmt.Sprintf("command 0x%02X", cmdID)
	}
}

// checkMoveMode refuses a MoveMode outside MoveModeEnum. The field carries
// constraint "desc" (level-control.element.ts:81) and the enum defines
// exactly Up (0x0) and Down (0x1) (:131-135), so a third value names no
// direction — forwarding it would let a host pick one.
func checkMoveMode(name string, mode lvldef.MoveModeEnum) error {
	if mode != lvldef.MoveModeUp && mode != lvldef.MoveModeDown {
		return spec.Errorf(contract.StatusConstraintError, "levelcontrol: %s MoveMode %d is not in MoveModeEnum", name, mode)
	}
	return nil
}

// checkStepMode mirrors [checkMoveMode] for StepModeEnum
// (level-control.element.ts:89, :136-140).
func checkStepMode(name string, mode lvldef.StepModeEnum) error {
	if mode != lvldef.StepModeUp && mode != lvldef.StepModeDown {
		return spec.Errorf(contract.StatusConstraintError, "levelcontrol: %s StepMode %d is not in StepModeEnum", name, mode)
	}
	return nil
}

// requestFrom reads the request of a command or of its twin with On/Off: the
// command's generated request
// (cluster/spec/levelcontrol), by value or by pointer — what the bridge's
// definition decoder hands over (bridge/fields_definition.go, with the
// fallbacks of notes/parity/by_design.md
// BD-Matter-LevelControl-LenientDecoders) and what an in-process caller
// builds. The WithOnOff request is carried over to the plain one the engine
// drives: the type of the twin is the plain one (level-control.element.ts:101-102,
// MoveToLevelWithOnOff, and the three commands after it).
func requestFrom[Plain, WithOnOff any](cmdID datatype.CommandID, name string, fields any, plain func(WithOnOff) Plain) (Plain, error) {
	if cmdID&withOnOff == 0 {
		return requestOf[Plain](name, fields)
	}
	req, err := requestOf[WithOnOff](name, fields)
	return plain(req), err
}

// requestOf is fields as the generated request T ([specserver.RequestOf]):
// no payload, or a nil *T, is [missingFields]; any other shape is
// [unexpectedFields].
func requestOf[T any](name string, fields any) (T, error) {
	if r, ok := specserver.RequestOf[T](fields); ok {
		return r, nil
	}
	var zero T
	if p, isPtr := fields.(*T); fields == nil || (isPtr && p == nil) {
		return zero, missingFields(name)
	}
	return zero, unexpectedFields(name, fmt.Sprintf("%T", zero), fields)
}

// missingFields reports an invocation that carried no payload at all.
// Every one of the eight commands has at least one conformance-M field,
// so nil is malformed rather than "take the defaults".
func missingFields(name string) error {
	return spec.Errorf(contract.StatusInvalidCommand, "levelcontrol: %s carried no fields", name)
}

// unexpectedFields reports a payload shape this server cannot read.
func unexpectedFields(name, want string, got any) error {
	return spec.Errorf(contract.StatusInvalidCommand, "levelcontrol: %s expected %s, got %T", name, want, got)
}

// errNoSource reports that the server has no host port to reach.
func errNoSource(what string) error {
	return fmt.Errorf("levelcontrol: %s has no host port", what)
}

// The description's Reportable lists the attributes that move while the device runs
// and that the host's change notification reports. Options and OnLevel
// are absent: both change only through a write, which already bumps the
// DataVersion the dispatcher reports. Under the engine the list is
// empty: the server reports CurrentLevel and RemainingTime itself
// ([Server.MatterDescribe]).
func (s *Server) describeReportable() []datatype.AttributeID {
	if s.engine != nil {
		return []datatype.AttributeID{}
	}
	return []datatype.AttributeID{lvldef.AttrCurrentLevel}
}

// MatterDescribe implements [contract.ClusterServer].
//
// The description's ID returns 0x0008.
//
// The description's GeneratedCommands ([contract.ClusterDescription]).
// All eight commands declare response "status", so the server emits no
// command payloads.
//
// The description's Reportable lists the attributes that move while the device runs
// and that the host's change notification reports. Options and OnLevel
// are absent: both change only through a write, which already bumps the
// DataVersion the dispatcher reports. Under the engine the list is
// empty: the server reports CurrentLevel and RemainingTime itself
// ([Server.MatterDescribe]).
//
// The description's SelfReported implements
// [contract.ClusterDescription]: under the engine the server
// reports CurrentLevel and RemainingTime itself.
func (s *Server) MatterDescribe() contract.ClusterDescription {
	d := s.inst.MatterDescribe()
	d.ID = lvldef.ClusterID
	d.GeneratedCommands = nil
	d.Reportable = s.describeReportable()
	d.SelfReported = s.describeSelfReported()
	return d
}
