// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2026 Project CHIP Authors, Apache-2.0.

// Package alarmbase contains one server for the Matter AlarmBase cluster
// family, instantiated for its three derivations: DishwasherAlarm
// (0x005D), RefrigeratorAlarm (0x0057) and TemperatureAlarm (0x0064).
//
// The server is built on the generated definitions
// (cluster/spec/dishwasheralarm, cluster/spec/refrigeratoralarm,
// cluster/spec/temperaturealarm; ADR 0013): ids, the AlarmBitmap of each
// derivation, the feature-dependent attribute, command and event lists,
// FeatureMap, ClusterRevision, the privileges and the write answers come
// from them. matter.js adds no logic to the generated behaviors —
// DishwasherAlarmServer, RefrigeratorAlarmServer and TemperatureAlarmServer
// (packages/node/src/behaviors/<name>/<Name>Server.ts) are empty
// subclasses — so the rules this server adds are connectedhomeip's
// AlarmBase server at the harness pin 043d5633caf595cf69465d9fe9ae69d58b729ab9
// (src/app/clusters/alarm-base-server/AlarmBaseCluster.cpp):
//
//   - Supported and Latch are fixed: they are configured once and never
//     change (alarm-base-server/README.md "Fixed attributes");
//   - a Mask that is not a subset of Supported is refused; a Mask that no
//     longer covers State clears the masked-off bits of State, ignoring the
//     latch (SetMask, AlarmBaseCluster.cpp:34-46);
//   - a State that is not a subset of Supported or of Mask is refused; with
//     the Reset feature, the latched bits of the current State stay set
//     (SetStateInternal :58-71);
//   - a State change emits Notify with the bits that became active, those
//     that became inactive, the new State and the Mask; an unchanged State
//     emits nothing (AlarmBaseCluster.cpp:73-81, DishwasherAlarmCluster.cpp:25-37,
//     RefrigeratorAlarmCluster.cpp:25-37);
//   - Reset: alarms not a subset of Supported answer INVALID_COMMAND, a
//     host refusal FAILURE (here the status the error names, if it names
//     one: [Delegate]); otherwise the alarms are cleared from State,
//     latch or not (HandleReset, AlarmBaseCluster.cpp:162-175, ResetLatchedAlarms, :84-91);
//   - ModifyEnabledAlarms: a mask not a subset of Supported answers
//     INVALID_COMMAND, a host refusal as for Reset; otherwise the mask is set as
//     SetMask sets it (HandleModifyEnabledAlarms :177-190);
//   - the initial Mask is set before the initial State
//     (dishwasher-alarm-server/CodegenIntegration.cpp:158-167).
package alarmbase

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"

	"thingfabric.dev/go-fabric/cluster/spec"
	dwa "thingfabric.dev/go-fabric/cluster/spec/dishwasheralarm"
	rfa "thingfabric.dev/go-fabric/cluster/spec/refrigeratoralarm"
	tma "thingfabric.dev/go-fabric/cluster/spec/temperaturealarm"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/hostcall"
	"thingfabric.dev/go-fabric/internal/specbase"
	"thingfabric.dev/go-fabric/internal/versiondef"
	"thingfabric.dev/go-fabric/schema"
)

// featureReset is the Reset feature (RESET), bit 0 in every derivation.
const featureReset = uint32(dwa.FeatureReset)

// Delegate is the host port chip's AlarmBase::Delegate is
// (alarm-base-server/Delegate.h): it is asked before a command changes
// Mask or State. An error refuses the command — the server answers the
// status the error names (a contract.StatusError or an im.StatusCodeError),
// FAILURE for any other, and changes nothing. A nil Delegate accepts every
// command, as chip's default implementation does (Delegate.h:63,
// Delegate.h:82).
//
// The server asks it one command at a time: a second Reset or
// ModifyEnabledAlarms waits until the first one's call returned and its
// change is stored, so Mask and State end at what the Delegate heard last.
// The Delegate may call the host setters (SetMask, SetState,
// ResetLatchedAlarms); they do not wait for the command.
type Delegate interface {
	// ModifyEnabledAlarms is asked before Mask becomes mask.
	ModifyEnabledAlarms(ctx context.Context, mask uint32) error
	// ResetAlarms is asked before the alarms are cleared from State.
	ResetAlarms(ctx context.Context, alarms uint32) error
}

// DishwasherAlarmConfig carries the construction parameters of a
// DishwasherAlarm server ([NewDishwasherAlarm]).
type DishwasherAlarmConfig struct {
	// Version is the profile of the Matter version the server is built at;
	// required.
	Version *schema.VersionProfile
	// Features is the FeatureMap: [dwa.FeatureReset] or none.
	Features dwa.Feature
	// Supported (fixed) is the set of alarms the device has.
	Supported uint32
	// Latch (fixed, with Reset) is the set of alarms that stay set until a
	// Reset clears them.
	Latch uint32
	// Mask is the initial set of enabled alarms, a subset of Supported.
	Mask uint32
	// State is the initial set of active alarms, a subset of Mask.
	State uint32
	// Commands lists the optional commands the server accepts:
	// ModifyEnabledAlarms. A command the cluster does not define is
	// refused.
	Commands []datatype.CommandID
	// Delegate is asked before a command changes Mask or State; optional.
	Delegate Delegate
}

// RefrigeratorAlarmConfig carries the construction parameters of a
// RefrigeratorAlarm server ([NewRefrigeratorAlarm]). The cluster disallows
// its Reset feature and both commands ("X"), so it has no feature, no
// Latch, no command and no Delegate to configure.
type RefrigeratorAlarmConfig struct {
	// Version is the profile of the Matter version the server is built at;
	// required.
	Version *schema.VersionProfile
	// Supported (fixed) is the set of alarms the device has.
	Supported uint32
	// Mask is the initial set of enabled alarms, a subset of Supported.
	Mask uint32
	// State is the initial set of active alarms, a subset of Mask.
	State uint32
}

// TemperatureAlarmConfig carries the construction parameters of a
// TemperatureAlarm server ([NewTemperatureAlarm]).
type TemperatureAlarmConfig struct {
	// Version is the profile of the Matter version the server is built at;
	// required.
	Version *schema.VersionProfile
	// Features is the FeatureMap: [tma.FeatureReset] and the threshold
	// features; the *ADJ features are refused ([ErrAdjustableThresholds]).
	Features tma.Feature
	// Supported (fixed) is the set of alarms the device has.
	Supported uint32
	// Latch (fixed, with Reset) is the set of alarms that stay set until a
	// Reset clears them.
	Latch uint32
	// Mask is the initial set of enabled alarms, a subset of Supported.
	Mask uint32
	// State is the initial set of active alarms, a subset of Mask.
	State uint32
	// Commands lists the optional commands the server accepts:
	// ModifyEnabledAlarms. A command the cluster does not define is
	// refused.
	Commands []datatype.CommandID
	// Delegate is asked before a command changes Mask or State; optional.
	Delegate Delegate
	// Thresholds holds the threshold attributes (in 0.01 °C) the feature
	// selection serves, by attribute id; every served one is required.
	Thresholds map[datatype.AttributeID]int16
}

// config is what every derivation is built from.
type config struct {
	features                      uint32
	supported, latch, mask, state uint32
	commands                      []datatype.CommandID
	delegate                      Delegate
	thresholds                    map[datatype.AttributeID]int16
}

// Configuration and setter errors.
var (
	// ErrNotSupported: a Mask, State or Reset set with an alarm outside
	// Supported, or a State with an alarm outside Mask — what chip answers
	// with Status::Failure (AlarmBaseCluster.cpp:36, :62-63, :86).
	ErrNotSupported = errors.New("alarmbase: alarms outside Supported or Mask")
	// ErrThresholds: a served TemperatureAlarm threshold missing, not
	// served, or outside its type.
	ErrThresholds = errors.New("alarmbase: temperature thresholds")
	// ErrAdjustableThresholds: a TemperatureAlarm *ADJ feature, which
	// mandates SetTemperatureAlarmThresholds. Neither matter.js
	// (TemperatureAlarmServer is empty) nor chip at the pin (no
	// temperature-alarm-server) gives that command a rule, so the server
	// does not accept it.
	ErrAdjustableThresholds = errors.New("alarmbase: SetTemperatureAlarmThresholds has no source rule; the *ADJ features are not supported")
)

// variant is what distinguishes the derivations.
type variant struct {
	define func(*schema.VersionProfile) *spec.Cluster
	// def is define's at the server's version ([newServer]).
	def    *spec.Cluster
	notify func(active, inactive, state, mask uint32) any
	// alarmsOf extracts the bitmap of a Reset / ModifyEnabledAlarms
	// request; false for a payload of another type.
	resetOf, maskOf func(fields any) (uint32, bool)
}

var (
	dishwasher = variant{
		define: dwa.Definition,
		notify: func(a, i, s, m uint32) any {
			return dwa.NotifyEvent{Active: dwa.AlarmBitmap(a), Inactive: dwa.AlarmBitmap(i), State: dwa.AlarmBitmap(s), Mask: dwa.AlarmBitmap(m)}
		},
		resetOf: func(f any) (uint32, bool) {
			r, ok := specserver.RequestOf[dwa.ResetRequest](f)
			return uint32(r.Alarms), ok
		},
		maskOf: func(f any) (uint32, bool) {
			r, ok := specserver.RequestOf[dwa.ModifyEnabledAlarmsRequest](f)
			return uint32(r.Mask), ok
		},
	}
	refrigerator = variant{
		define: rfa.Definition,
		notify: func(a, i, s, m uint32) any {
			return rfa.NotifyEvent{Active: rfa.AlarmBitmap(a), Inactive: rfa.AlarmBitmap(i), State: rfa.AlarmBitmap(s), Mask: rfa.AlarmBitmap(m)}
		},
		// No resetOf or maskOf: RefrigeratorAlarm disallows Reset and
		// ModifyEnabledAlarms ("X"), and RefrigeratorAlarmConfig cannot
		// select either, so no request reaches a handler.
	}
	temperature = variant{
		define: tma.Definition,
		notify: func(a, i, s, m uint32) any {
			return tma.NotifyEvent{Active: tma.AlarmBitmap(a), Inactive: tma.AlarmBitmap(i), State: tma.AlarmBitmap(s), Mask: tma.AlarmBitmap(m)}
		},
		resetOf: func(f any) (uint32, bool) {
			r, ok := specserver.RequestOf[tma.ResetRequest](f)
			return uint32(r.Alarms), ok
		},
		maskOf: func(f any) (uint32, bool) {
			r, ok := specserver.RequestOf[tma.ModifyEnabledAlarmsRequest](f)
			return uint32(r.Mask), ok
		},
	}
)

// adjustable is the TemperatureAlarm *ADJ feature set.
const adjustable = tma.FeatureOverCriticalAdjustable | tma.FeatureOverMajorAdjustable |
	tma.FeatureOverMinorAdjustable | tma.FeatureUnderMinorAdjustable |
	tma.FeatureUnderMajorAdjustable | tma.FeatureUnderCriticalAdjustable

// thresholdAttrs are the TemperatureAlarm threshold attributes.
var thresholdAttrs = []datatype.AttributeID{
	tma.AttrCriticalOverTemperatureThreshold, tma.AttrMajorOverTemperatureThreshold,
	tma.AttrMinorOverTemperatureThreshold, tma.AttrMinorUnderTemperatureThreshold,
	tma.AttrMajorUnderTemperatureThreshold, tma.AttrCriticalUnderTemperatureThreshold,
}

// Server implements [contract.ClusterServer] for one AlarmBase
// derivation. Reads, the read-only write answers, the command dispatch,
// the data version, the change notifications and the event priority are
// the generated server's ([specserver.Server]); the lists, globals and
// privileges its embedded [specserver.Elements]'s. What stays here are chip's
// AlarmBase rules.
type Server struct {
	*specserver.Elements
	// SelfHeld is the typed server's command handlers, event path and
	// write veto over srv (typed.go).
	specserver.SelfHeld

	v         variant
	srv       *specserver.Server
	supported uint32
	latch     uint32
	delegate  Delegate

	// cmd serialises Reset and ModifyEnabledAlarms from the Delegate's
	// call to the store, so Mask and State end at what the Delegate heard
	// last; a one-slot channel, so a waiter can leave with its request
	// context. The host setters do not take it: a Delegate may call them.
	cmd chan struct{}
	// op serialises the read-modify-write of Mask and State and the Notify
	// that reports it.
	op sync.Mutex
	// mu guards endpoint.
	mu       sync.Mutex
	endpoint datatype.EndpointNumber
}

// Compile-time assertions.
var (
	_ contract.ClusterServer           = (*Server)(nil)
	_ contract.ClusterDataVersion      = (*Server)(nil)
	_ contract.AttributeChangeNotifier = (*Server)(nil)
	_ contract.EventReceiver           = (*Server)(nil)
)

// NewDishwasherAlarm builds a DishwasherAlarm (0x005D) server.
func NewDishwasherAlarm(cfg DishwasherAlarmConfig) (*Server, error) {
	if err := versiondef.Check(cfg.Version, "alarmbase.DishwasherAlarmConfig"); err != nil {
		return nil, err
	}
	return newServer(cfg.Version, dishwasher, config{
		features: uint32(cfg.Features), supported: cfg.Supported, latch: cfg.Latch, mask: cfg.Mask, state: cfg.State,
		commands: cfg.Commands, delegate: cfg.Delegate,
	})
}

// NewRefrigeratorAlarm builds a RefrigeratorAlarm (0x0057) server. Its
// Reset feature and ModifyEnabledAlarms are disallowed ("X").
func NewRefrigeratorAlarm(cfg RefrigeratorAlarmConfig) (*Server, error) {
	if err := versiondef.Check(cfg.Version, "alarmbase.RefrigeratorAlarmConfig"); err != nil {
		return nil, err
	}
	return newServer(cfg.Version, refrigerator, config{supported: cfg.Supported, mask: cfg.Mask, state: cfg.State})
}

// NewTemperatureAlarm builds a TemperatureAlarm (0x0064) server. The
// threshold attributes the feature selection serves come from
// TemperatureAlarmConfig.Thresholds; the *ADJ features are refused
// ([ErrAdjustableThresholds]).
func NewTemperatureAlarm(cfg TemperatureAlarmConfig) (*Server, error) {
	if err := versiondef.Check(cfg.Version, "alarmbase.TemperatureAlarmConfig"); err != nil {
		return nil, err
	}
	if cfg.Features&adjustable != 0 {
		return nil, ErrAdjustableThresholds
	}
	return newServer(cfg.Version, temperature, config{
		features: uint32(cfg.Features), supported: cfg.Supported, latch: cfg.Latch, mask: cfg.Mask, state: cfg.State,
		commands: cfg.Commands, delegate: cfg.Delegate, thresholds: cfg.Thresholds,
	})
}

func newServer(p *schema.VersionProfile, v variant, cfg config) (*Server, error) {
	if v.def = v.define(p); v.def == nil {
		return nil, fmt.Errorf("alarmbase: %w", specserver.ErrNoDefinition)
	}
	opts := specserver.Selection{Features: cfg.features, Commands: slices.Clone(cfg.commands)}
	initial := map[datatype.AttributeID]any{
		dwa.AttrSupported: cfg.supported,
		dwa.AttrMask:      uint32(0),
		dwa.AttrState:     uint32(0),
	}
	if v.def.ID == tma.ClusterID {
		inst, err := specserver.NewElements(v.def, opts)
		if err != nil {
			return nil, fmt.Errorf("alarmbase: %w", err)
		}
		for _, id := range thresholdAttrs {
			if !inst.Serves(id) {
				continue
			}
			t, ok := cfg.thresholds[id]
			if !ok {
				return nil, fmt.Errorf("%w: %s missing", ErrThresholds, v.def.Attribute(id).Name)
			}
			initial[id] = t
		}
	}
	if cfg.features&featureReset != 0 {
		initial[dwa.AttrLatch] = cfg.latch
	}
	s := &Server{v: v, supported: cfg.supported, latch: cfg.latch, delegate: cfg.delegate, cmd: make(chan struct{}, 1)}
	handlers := map[datatype.CommandID]specserver.CommandHandler{
		dwa.CmdReset:               s.handleReset,
		dwa.CmdModifyEnabledAlarms: s.handleModifyEnabledAlarms,
	}
	srv, err := specserver.New(v.def, opts, specserver.Config{Handlers: handlers})
	if err != nil {
		return nil, fmt.Errorf("alarmbase: %w", err)
	}
	// no request: the constructor's initial store, before any observer.
	if err := srv.SetAttributes(context.Background(), specbase.Values(initial)); err != nil {
		return nil, fmt.Errorf("alarmbase: %w", err)
	}
	s.Elements, s.srv, s.SelfHeld = srv.Elements, srv, specserver.NewSelfHeld(srv)
	// The initial Mask, then the initial State, as chip's integration sets
	// them (dishwasher-alarm-server/CodegenIntegration.cpp:158-167). No
	// emitter is attached yet, so the State's Notify goes nowhere, as
	// chip's goes nowhere before Startup (DishwasherAlarmCluster.cpp:28).
	if err := s.SetMask(context.Background(), cfg.mask); err != nil { // no request: assembly
		return nil, err
	}
	if err := s.SetState(context.Background(), cfg.state); err != nil { // no request: assembly
		return nil, err
	}
	return s, nil
}

// MatterDataVersion implements [contract.ClusterDataVersion].
func (s *Server) MatterDataVersion() datatype.DataVersion { return s.srv.MatterDataVersion() }

// OnAttributeChange implements [contract.AttributeChangeNotifier]: cb gets
// the change's context without its cancellation.
func (s *Server) OnAttributeChange(cb func(ctx context.Context, change contract.Change)) (unsubscribe func()) {
	return s.srv.OnAttributeChange(cb)
}

// SettleChanges implements [contract.ChangeSettler].
func (s *Server) SettleChanges(ctx context.Context) { s.srv.SettleChanges(ctx) }

// MatterRead resolves an attribute.
func (s *Server) MatterRead(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	return s.srv.MatterRead(ctx, attrID)
}

// MatterWrite answers every write: every attribute is read-only.
//
// It names the attributes the generated server's write changed.
func (s *Server) MatterWrite(ctx context.Context, attrID datatype.AttributeID, value any) ([]datatype.AttributeID, error) {
	return s.srv.MatterWrite(ctx, attrID, value)
}

// MatterInvoke dispatches an accepted command — to the host's handler
// when one is registered ([specserver.SelfHeld.Handle]); the generated server
// answers any other with UNSUPPORTED_COMMAND.
func (s *Server) MatterInvoke(ctx context.Context, cmdID datatype.CommandID, fields any) (any, error) {
	return specserver.InvokeHeld(ctx, &s.SelfHeld, cmdID, fields)
}

// SetMatterEventEmitter implements [contract.EventReceiver].
func (s *Server) SetMatterEventEmitter(emitter contract.EventEmitter) {
	s.srv.SetMatterEventEmitter(emitter)
}

// SetEndpoint stamps the endpoint Notify is addressed to; the bridge calls
// it when it attaches the emitter.
func (s *Server) SetEndpoint(endpoint datatype.EndpointNumber) {
	s.mu.Lock()
	s.endpoint = endpoint
	s.mu.Unlock()
	s.srv.SetEndpoint(endpoint) // the store emits on it (EmitEvent, the typed Record<Event>)
}

// Supported returns the fixed Supported bitmap.
func (s *Server) Supported() uint32 { return s.supported }

// Latch returns the fixed Latch bitmap (served with the Reset feature).
func (s *Server) Latch() uint32 { return s.latch }

// Mask returns the current Mask.
func (s *Server) Mask() uint32 { return s.bitmap(dwa.AttrMask) }

// State returns the current State.
func (s *Server) State() uint32 { return s.bitmap(dwa.AttrState) }

func (s *Server) bitmap(attrID datatype.AttributeID) uint32 {
	v, _ := s.srv.Value(attrID)
	n, _ := v.(uint32)
	return n
}

// SetMask records the alarms the device has enabled — chip's SetMask
// (AlarmBaseCluster.cpp:34-46). A mask with an alarm outside Supported is
// refused ([ErrNotSupported]); an active alarm the new mask disables is
// cleared from State, latched or not, and Notify reports it.
//
// ctx is the host's: entered (internal/hostcall.Enter), the change's
// observers and the Notify event see it, and the call is not abortable.
func (s *Server) SetMask(ctx context.Context, mask uint32) error {
	ctx = hostcall.Enter(ctx)
	s.op.Lock()
	defer s.op.Unlock()
	return s.setMask(ctx, nil, contract.OriginHostSet, mask)
}

func (s *Server) setMask(ctx context.Context, tx *specserver.Tx, origin contract.Origin, mask uint32) error {
	if mask&^s.supported != 0 {
		return fmt.Errorf("%w: Mask 0x%X, Supported 0x%X", ErrNotSupported, mask, s.supported)
	}
	if mask == s.Mask() {
		// SetAttributeValue reports no change: chip returns before it
		// looks at State (AlarmBaseCluster.cpp:37).
		return nil
	}
	if err := setIn(ctx, s.srv, tx, origin, dwa.Patch{Mask: new(dwa.AlarmBitmap(mask))}); err != nil {
		return fmt.Errorf("alarmbase: %w", err)
	}
	if state := s.State(); state&^mask != 0 {
		return s.setState(ctx, tx, origin, state&mask, true)
	}
	return nil
}

// SetState records the alarms that are active — chip's SetState
// (AlarmBaseCluster.cpp:48-82). A state with an alarm outside Supported or
// Mask is refused ([ErrNotSupported]). With the Reset feature, a latched
// alarm that is active stays active until a Reset clears it. A change
// emits Notify. ctx is the host's, entered as [Server.SetMask] enters it.
func (s *Server) SetState(ctx context.Context, state uint32) error {
	ctx = hostcall.Enter(ctx)
	s.op.Lock()
	defer s.op.Unlock()
	return s.setState(ctx, nil, contract.OriginHostSet, state, false)
}

// ResetLatchedAlarms clears alarms from State, latched or not — chip's
// ResetLatchedAlarms (AlarmBaseCluster.cpp:84-91). Alarms outside
// Supported are refused ([ErrNotSupported]). ctx is the host's, entered as
// [Server.SetMask] enters it.
func (s *Server) ResetLatchedAlarms(ctx context.Context, alarms uint32) error {
	ctx = hostcall.Enter(ctx)
	s.op.Lock()
	defer s.op.Unlock()
	return s.resetLatched(ctx, contract.OriginHostSet, alarms)
}

// resetLatched clears alarms from State with the change's origin: the
// host's [Server.ResetLatchedAlarms] reports [contract.OriginHostSet], as
// SetMask and SetState do, and the Reset command
// [contract.OriginCommand]; the change and Notify run under ctx.
func (s *Server) resetLatched(ctx context.Context, origin contract.Origin, alarms uint32) error {
	if alarms&^s.supported != 0 {
		return fmt.Errorf("%w: alarms 0x%X, Supported 0x%X", ErrNotSupported, alarms, s.supported)
	}
	return s.setState(ctx, nil, origin, s.State()&^alarms, true)
}

// setState is chip's SetStateInternal; tx is the host set it is a part
// of, nil outside one. The change and Notify run under ctx.
func (s *Server) setState(ctx context.Context, tx *specserver.Tx, origin contract.Origin, state uint32, ignoreLatch bool) error {
	mask := s.Mask()
	if state&^s.supported != 0 || state&^mask != 0 {
		return fmt.Errorf("%w: State 0x%X, Supported 0x%X, Mask 0x%X", ErrNotSupported, state, s.supported, mask)
	}
	current := s.State()
	if !ignoreLatch && s.FeatureMap()&featureReset != 0 {
		state |= s.latch & current
	}
	if state == current {
		// An unchanged State is no change and no Notify
		// (AlarmBaseCluster.cpp:73).
		return nil
	}
	if err := setIn(ctx, s.srv, tx, origin, dwa.Patch{State: new(dwa.AlarmBitmap(state))}); err != nil {
		return fmt.Errorf("alarmbase: %w", err)
	}
	// Notify: became active, became inactive, the new State, the Mask
	// (AlarmBaseCluster.cpp:75-80).
	// A server not in the topology (specserver.ErrNotMounted) has no event log
	// to record in: the state change stands, the event is dropped.
	if err := s.srv.EmitEvent(ctx, dwa.EventNotify, s.v.notify(state&^current, current&^state, state, mask)); !errors.Is(err, specserver.ErrNotMounted) {
		return err
	}
	return nil
}

// handleReset is chip's HandleReset (AlarmBaseCluster.cpp:162-175).
func (s *Server) handleReset(ctx context.Context, fields any) (any, error) {
	alarms, ok := s.v.resetOf(fields)
	if !ok {
		return nil, spec.Errorf(contract.StatusInvalidCommand, "alarmbase: Reset fields %T", fields)
	}
	if alarms&^s.supported != 0 {
		return nil, spec.Errorf(contract.StatusInvalidCommand, "alarmbase: Reset 0x%X outside Supported 0x%X", alarms, s.supported)
	}
	return nil, s.command(ctx, "Reset", func() error {
		if s.delegate != nil {
			if err := s.delegate.ResetAlarms(ctx, alarms); err != nil {
				return delegateError("Reset", err)
			}
		}
		s.op.Lock()
		defer s.op.Unlock()
		return s.resetLatched(ctx, contract.OriginCommand, alarms)
	})
}

// handleModifyEnabledAlarms is chip's HandleModifyEnabledAlarms
// (AlarmBaseCluster.cpp:177-190).
func (s *Server) handleModifyEnabledAlarms(ctx context.Context, fields any) (any, error) {
	mask, ok := s.v.maskOf(fields)
	if !ok {
		return nil, spec.Errorf(contract.StatusInvalidCommand, "alarmbase: ModifyEnabledAlarms fields %T", fields)
	}
	if mask&^s.supported != 0 {
		return nil, spec.Errorf(contract.StatusInvalidCommand, "alarmbase: ModifyEnabledAlarms 0x%X outside Supported 0x%X", mask, s.supported)
	}
	return nil, s.command(ctx, "ModifyEnabledAlarms", func() error {
		if s.delegate != nil {
			if err := s.delegate.ModifyEnabledAlarms(ctx, mask); err != nil {
				return delegateError("ModifyEnabledAlarms", err)
			}
		}
		s.op.Lock()
		defer s.op.Unlock()
		return s.setMask(ctx, nil, contract.OriginCommand, mask)
	})
}

// command runs fn — a command's Delegate call and its store — holding cmd,
// so two controllers' commands store in the order the Delegate heard them.
// A command waiting for cmd leaves when ctx ends.
func (s *Server) command(ctx context.Context, what string, fn func() error) error {
	select {
	case s.cmd <- struct{}{}:
	case <-ctx.Done():
		return fmt.Errorf("alarmbase: %s: %w", what, ctx.Err())
	}
	defer func() { <-s.cmd }()
	return fn()
}

// Thresholds returns the served TemperatureAlarm thresholds by attribute
// id; empty for the other derivations.
func (s *Server) Thresholds() map[datatype.AttributeID]int16 {
	out := map[datatype.AttributeID]int16{}
	for _, id := range thresholdAttrs {
		if v, ok := s.srv.Value(id); ok {
			if t, isT := v.(int16); isT {
				out[id] = t
			}
		}
	}
	return out
}

// SetThresholds records TemperatureAlarm thresholds the device changed, by
// attribute id. Every one must be a served threshold and is checked as
// the definition checks it; nothing is stored when one is refused. ctx is
// the host's, entered as [Server.SetMask] enters it.
func (s *Server) SetThresholds(ctx context.Context, thresholds map[datatype.AttributeID]int16) error {
	return s.setThresholds(hostcall.Enter(ctx), nil, thresholds)
}

// setThresholds is [Server.SetThresholds] as a part of the host set tx
// collects; nil outside one.
func (s *Server) setThresholds(ctx context.Context, tx *specserver.Tx, thresholds map[datatype.AttributeID]int16) error {
	var patch tma.Patch
	for id, t := range thresholds {
		if !slices.Contains(thresholdAttrs, id) || !s.Serves(id) {
			return fmt.Errorf("%w: attribute 0x%04X is not a served threshold", ErrThresholds, id)
		}
		switch id {
		case tma.AttrCriticalOverTemperatureThreshold:
			patch.CriticalOverTemperatureThreshold = &t
		case tma.AttrMajorOverTemperatureThreshold:
			patch.MajorOverTemperatureThreshold = &t
		case tma.AttrMinorOverTemperatureThreshold:
			patch.MinorOverTemperatureThreshold = &t
		case tma.AttrMinorUnderTemperatureThreshold:
			patch.MinorUnderTemperatureThreshold = &t
		case tma.AttrMajorUnderTemperatureThreshold:
			patch.MajorUnderTemperatureThreshold = &t
		case tma.AttrCriticalUnderTemperatureThreshold:
			patch.CriticalUnderTemperatureThreshold = &t
		}
	}
	if err := setIn(ctx, s.srv, tx, contract.OriginHostSet, patch); err != nil {
		return fmt.Errorf("%w: %w", ErrThresholds, err)
	}
	return nil
}

// delegateError is the answer to the delegate's refusal of cmd: the status
// a host's contract.StatusError or an im.StatusCodeError names, FAILURE
// for any other error (docs/guides/ports.md).
func delegateError(cmd string, err error) error {
	if specserver.CarriesStatus(err) {
		return err
	}
	return spec.Errorf(contract.StatusFailure, "alarmbase: %s refused: %w", cmd, err)
}

// The host methods the typed server's Host returns.
var (
	_ dwa.Host = (*Server)(nil)
	_ rfa.Host = (*Server)(nil)
	_ tma.Host = (*Server)(nil)
)

// MatterStart implements [contract.Lifecycle]: it starts the
// [specserver.Server] Server wraps, whose lifecycle a type assertion on Server
// would not otherwise find.
func (s *Server) MatterStart(ctx context.Context) error { return s.srv.MatterStart(ctx) }

// MatterClose implements [contract.Lifecycle]: it closes the
// [specserver.Server] Server wraps, so its quieter attributes' timers end
// with the server.
func (s *Server) MatterClose(ctx context.Context) error { return s.srv.MatterClose(ctx) }
