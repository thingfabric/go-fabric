// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2023-2025 Project CHIP Authors, Apache-2.0.

// Structure: parallel to src/app/clusters/boolean-state-configuration-server/BooleanStateConfigurationCluster.cpp (connectedhomeip) — pin lifts are followed function by function.

// Package boolcfg contains the server for the Matter
// BooleanStateConfiguration cluster (0x0080), the optional companion of
// BooleanState on ContactSensor, WaterLeakDetector, RainSensor and
// WaterFreezeDetector: a sensitivity level, visual / audible alarms that a
// controller enables, disables and suppresses, and sensor faults.
//
// It is built on the generated definition
// (cluster/spec/booleanstateconfiguration, ADR 0013) and the generated
// server ([specserver.Server]): ids, the feature-dependent element lists,
// FeatureMap, ClusterRevision, privileges, the codecs and the write checks
// the definition carries come from there. matter.js adds no logic to the
// generated behavior (BooleanStateConfigurationServer is an empty
// subclass), so the command rules are connectedhomeip's, at the commit of
// the harness image (CHIP_TEST_IMAGE_COMMIT 043d5633):
// src/app/clusters/boolean-state-configuration-server/
// BooleanStateConfigurationCluster.cpp, cited by line below.
package boolcfg

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"

	"thingfabric.dev/go-fabric/cluster/spec"
	def "thingfabric.dev/go-fabric/cluster/spec/booleanstateconfiguration"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/hostcall"
	"thingfabric.dev/go-fabric/internal/outbox"
	"thingfabric.dev/go-fabric/internal/specbase"
	"thingfabric.dev/go-fabric/internal/versiondef"
	"thingfabric.dev/go-fabric/schema"
)

// allKnownAlarmModes is every AlarmModeBitmap member (chip
// BooleanStateConfigurationCluster.cpp:39-40, kAllKnownAlarmModes).
const allKnownAlarmModes = def.AlarmModeVisual | def.AlarmModeAudible

// Sensitivity-level bounds: chip clamps SupportedSensitivityLevels into
// them (BooleanStateConfigurationCluster.h:33-34, .cpp:85-86); the
// definition's constraint is the same "2 to 10".
const (
	MinSupportedSensitivityLevels uint8 = 2
	MaxSupportedSensitivityLevels uint8 = 10
)

// Config carries the construction parameters.
type Config struct {
	// Version is the profile of the Matter version the server is built at;
	// required.
	Version  *schema.VersionProfile
	Features def.Feature
	// Attributes lists the optional attributes the server serves, the
	// set chip's OptionalAttributesSet names
	// (BooleanStateConfigurationCluster.h:36-40): DefaultSensitivityLevel
	// ("[SENSLVL]", served with SENSLVL), AlarmsEnabled ("[VIS | AUD]",
	// served with VIS or AUD) and SensorFault ("O"). Every other id is
	// ignored.
	Attributes []datatype.AttributeID
	// Events lists the optional events the server emits beyond the
	// selection's mandatory ones: SensorFault without
	// FAULTEV ("FAULTEV, O"). An event the cluster does not have, or one the
	// features do not allow (AlarmsStateChanged without VIS and AUD), is
	// [ErrInvalidConfig], where Attributes ignores an id it cannot serve.
	Events []datatype.EventID
	// SupportedSensitivityLevels is fixed (SENSLVL); clamped into
	// [MinSupportedSensitivityLevels, MaxSupportedSensitivityLevels] as
	// chip clamps it (.cpp:85-86).
	SupportedSensitivityLevels uint8
	// DefaultSensitivityLevel is fixed; capped at
	// SupportedSensitivityLevels-1 (.cpp:87).
	DefaultSensitivityLevel uint8
	// CurrentSensitivityLevel is the level the host persisted; nil starts
	// at DefaultSensitivityLevel, and a level out of range is capped at
	// SupportedSensitivityLevels-1 (.cpp:97-103).
	CurrentSensitivityLevel *uint8
	// AlarmsSupported is fixed (VIS | AUD): the alarm modes the device
	// has.
	AlarmsSupported def.AlarmModeBitmap
	// AlarmsEnabled is the set the host persisted; chip starts at 0 when
	// nothing is stored (.cpp:104-107).
	AlarmsEnabled def.AlarmModeBitmap
	// Delegate is the optional host port.
	Delegate def.Delegate
}

// ErrInvalidConfig reports a configuration the cluster's model refuses.
var ErrInvalidConfig = errors.New("boolcfg: configuration outside the cluster's model")

// Server implements [contract.ClusterServer] for BooleanStateConfiguration.
// Reads, the data version, the change notifications, the command dispatch
// and the event priority are the generated server's; what stays here is
// chip's state machine over AlarmsActive, AlarmsSuppressed and
// AlarmsEnabled.
//
// The state is the generated server's store. A change of it is judged and
// stored in one hold of mu and told once mu is released, by the outbox, in
// the order the changes were stored.
type Server struct {
	*specserver.Elements
	// SelfHeld is the typed server's command handlers, event path and
	// write veto over srv (typed.go).
	specserver.SelfHeld

	srv       *specserver.Server
	delegate  def.Delegate
	supported uint8 // SupportedSensitivityLevels after the clamp
	alarmsSup def.AlarmModeBitmap

	// cmd serialises EnableDisableAlarm and SuppressAlarm from their read
	// of the state across the Delegate's calls to the store, so the
	// alarm attributes end at what the Delegate heard last; a one-slot
	// channel, so a waiter can leave with its request context. The host
	// setters do not take it. Nothing is told while a command holds it, so
	// a change listener that invokes a command on the goroutine that tells
	// it does not wait for cmd.
	cmd chan struct{}

	told outbox.Queue

	// mu orders the changes of the alarms and the sensor fault: it is held
	// from the read a change is judged on to its store and its place in
	// told. It guards enabled and fault.
	mu sync.Mutex
	// enabled and fault are AlarmsEnabled and SensorFault, kept here because
	// the rules need them where the optional attributes are not served
	// (chip keeps mAlarmsEnabled the same way,
	// BooleanStateConfigurationCluster.h:128-132).
	enabled def.AlarmModeBitmap
	fault   def.SensorFaultBitmap
}

// Compile-time assertions.
var (
	_ contract.ClusterServer           = (*Server)(nil)
	_ contract.ClusterDataVersion      = (*Server)(nil)
	_ contract.AttributeChangeNotifier = (*Server)(nil)
	_ contract.EventReceiver           = (*Server)(nil)
)

// New builds a BooleanStateConfiguration server.
func New(cfg Config) (*Server, error) {
	if err := versiondef.Check(cfg.Version, "boolcfg.Config"); err != nil {
		return nil, err
	}
	features := uint32(cfg.Features)
	alarms := cfg.Features&(def.FeatureVisual|def.FeatureAudible) != 0
	// SPRS needs VIS or AUD (conformance "[VIS | AUD]"; chip refuses the
	// start-up otherwise, .cpp:109-114).
	if cfg.Features&def.FeatureAlarmSuppress != 0 && !alarms {
		return nil, fmt.Errorf("%w: SPRS without VIS or AUD", ErrInvalidConfig)
	}
	var opts specserver.Selection
	opts.Features = features
	opts.Events = cfg.Events
	if slices.Contains(cfg.Attributes, def.AttrDefaultSensitivityLevel) && cfg.Features&def.FeatureSensitivityLevel != 0 {
		opts.Attributes = append(opts.Attributes, def.AttrDefaultSensitivityLevel)
	}
	if slices.Contains(cfg.Attributes, def.AttrAlarmsEnabled) && alarms {
		opts.Attributes = append(opts.Attributes, def.AttrAlarmsEnabled)
	}
	if slices.Contains(cfg.Attributes, def.AttrSensorFault) {
		opts.Attributes = append(opts.Attributes, def.AttrSensorFault)
	}

	s := &Server{delegate: cfg.Delegate, alarmsSup: cfg.AlarmsSupported, enabled: cfg.AlarmsEnabled, cmd: make(chan struct{}, 1)}
	s.supported = min(max(cfg.SupportedSensitivityLevels, MinSupportedSensitivityLevels), MaxSupportedSensitivityLevels)
	defaultLevel := min(cfg.DefaultSensitivityLevel, s.supported-1)
	level := defaultLevel
	if cfg.CurrentSensitivityLevel != nil {
		level = min(*cfg.CurrentSensitivityLevel, s.supported-1)
	}
	// AlarmModeBitmap's Visual bit has conformance "VIS" and Audible "AUD"
	// (the generated AlarmModeBitmapDef): a mode is supported only with
	// its feature.
	var featured def.AlarmModeBitmap
	if cfg.Features&def.FeatureVisual != 0 {
		featured |= def.AlarmModeVisual
	}
	if cfg.Features&def.FeatureAudible != 0 {
		featured |= def.AlarmModeAudible
	}
	if cfg.AlarmsSupported&^featured != 0 || cfg.AlarmsEnabled&^cfg.AlarmsSupported != 0 {
		return nil, fmt.Errorf("%w: AlarmsSupported 0x%02X / AlarmsEnabled 0x%02X", ErrInvalidConfig, cfg.AlarmsSupported, cfg.AlarmsEnabled)
	}

	handlers := map[datatype.CommandID]specserver.CommandHandler{
		def.CmdEnableDisableAlarm: s.enableDisableAlarm,
		def.CmdSuppressAlarm:      s.suppressAlarm,
	}
	srv, err := specserver.New(def.Definition(cfg.Version), opts, specserver.Config{Handlers: handlers, Sink: sensitivitySink{s}})
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidConfig, err)
	}
	s.srv, s.Elements, s.SelfHeld = srv, srv.Elements, specserver.NewSelfHeld(srv)
	none, noFault := def.AlarmModeBitmap(0), def.SensorFaultBitmap(0)
	// no request: the constructor's initial store, before any observer.
	if err := srv.SetAttributes(context.Background(), s.served(def.Patch{
		CurrentSensitivityLevel:    &level,
		SupportedSensitivityLevels: &s.supported,
		DefaultSensitivityLevel:    &defaultLevel,
		AlarmsActive:               &none,
		AlarmsSuppressed:           &none,
		AlarmsEnabled:              &s.enabled,
		AlarmsSupported:            &s.alarmsSup,
		SensorFault:                &noFault,
	})); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidConfig, err)
	}
	return s, nil
}

// served is patch without the attributes the instance does not serve.
func (s *Server) served(patch def.Patch) specserver.Patch {
	values := patch.AttributeValues()
	maps.DeleteFunc(values, func(id datatype.AttributeID, _ any) bool { return !s.Serves(id) })
	return specbase.Values(values)
}

// change runs f, which judges and stores a change, under mu and then tells
// what is told. ctx is the caller's.
func (s *Server) change(ctx context.Context, f func() error) error {
	s.mu.Lock()
	err := f()
	s.mu.Unlock()
	s.told.Deliver(contract.SubjectOf(ctx).IsPeer())
	return err
}

// storeLocked stores patch as one change, told under ctx when the returned
// function is called. Every value is one the model admits, so the store
// cannot refuse it. The caller holds mu.
func (s *Server) storeLocked(ctx context.Context, origin contract.Origin, patch def.Patch) (tell func()) {
	if patch.AlarmsEnabled != nil {
		s.enabled = *patch.AlarmsEnabled
	}
	if patch.SensorFault != nil {
		s.fault = *patch.SensorFault
	}
	tx := s.srv.Begin(ctx)
	_ = tx.SetAttributes(origin, s.served(patch))
	return tx.Commit
}

// stateLocked is the state as it is stored. The caller holds mu.
func (s *Server) stateLocked() def.State {
	var st def.State
	st.FromAttributeValues(s.srv.Value)
	st.AlarmsEnabled, st.SensorFault = s.enabled, s.fault
	return st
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

// MatterWrite applies a CurrentSensitivityLevel write, the one writable
// attribute; the definition answers every other write.
//
// It names the attributes the generated server's write changed.
func (s *Server) MatterWrite(ctx context.Context, attrID datatype.AttributeID, value any) ([]datatype.AttributeID, error) {
	return s.srv.MatterWrite(ctx, attrID, value)
}

// MatterInvoke dispatches an accepted command; the generated server
// answers any other with UNSUPPORTED_COMMAND — SuppressAlarm without SPRS
// and EnableDisableAlarm without VIS or AUD, as chip's AcceptedCommands
// (.cpp:119-134) and SuppressAlarms (.cpp:405-407) answer them.
func (s *Server) MatterInvoke(ctx context.Context, cmdID datatype.CommandID, fields any) (any, error) {
	return specserver.InvokeHeld(ctx, &s.SelfHeld, cmdID, fields) // a host's handler first ([specserver.SelfHeld.Handle])
}

// SetMatterEventEmitter implements [contract.EventReceiver].
func (s *Server) SetMatterEventEmitter(emitter contract.EventEmitter) {
	s.srv.SetMatterEventEmitter(emitter)
}

// SetEndpoint stamps the endpoint the events are addressed to; the bridge
// calls it at reassembly.
func (s *Server) SetEndpoint(endpoint datatype.EndpointNumber) { s.srv.SetEndpoint(endpoint) }

// State is a snapshot of the changing state.
type State struct {
	CurrentSensitivityLevel uint8
	AlarmsActive            def.AlarmModeBitmap
	AlarmsSuppressed        def.AlarmModeBitmap
	AlarmsEnabled           def.AlarmModeBitmap
	SensorFault             def.SensorFaultBitmap
}

// State returns the current state.
func (s *Server) State() State {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.stateLocked()
	return State{
		CurrentSensitivityLevel: st.CurrentSensitivityLevel,
		AlarmsActive:            st.AlarmsActive,
		AlarmsSuppressed:        st.AlarmsSuppressed,
		AlarmsEnabled:           st.AlarmsEnabled,
		SensorFault:             st.SensorFault,
	}
}

// statusErr answers a command or write with an IM status.
func statusErr(status contract.Status, format string, args ...any) error {
	return spec.Errorf(status, "BooleanStateConfiguration: "+format, args...)
}

// delegateError is the answer to the delegate's refusal of a change: the
// status a host's contract.StatusError or an im.StatusCodeError names,
// FAILURE for any other error (docs/guides/ports.md).
func delegateError(what string, err error) error {
	if specserver.CarriesStatus(err) {
		return err
	}
	return statusErr(contract.StatusFailure, "%s refused: %v", what, err)
}

// hasAlarms reports VIS or AUD.
func (s *Server) hasAlarms() bool {
	return s.HasFeature(def.FeatureVisual) || s.HasFeature(def.FeatureAudible)
}

// sensitivitySink carries out a controller's CurrentSensitivityLevel write
// after the definition's checks: chip's SetCurrentSensitivityLevel
// (.cpp:321-337). The definition's bound "max supportedSensitivityLevels -
// 1" (chip .cpp:324) is computed by the generated checks against the
// served SupportedSensitivityLevels (cluster/specserver/bound_expr.go, matter.js
// Constraint.ts:969-1096 at 2fc8945be) and answers CONSTRAINT_ERROR before
// the sink runs, and a write of the held level, a success without a
// delegate call (.cpp:325), does not reach it.
type sensitivitySink struct{ s *Server }

// MatterWriteAttribute implements [specserver.Sink].
func (k sensitivitySink) MatterWriteAttribute(ctx context.Context, _ datatype.AttributeID, value any) error {
	level, _ := value.(uint8)
	if k.s.delegate == nil {
		return nil
	}
	if err := k.s.delegate.CurrentSensitivityLevelChanged(ctx, level); err != nil { // .cpp:327-330
		return delegateError("CurrentSensitivityLevel", err)
	}
	return nil
}

// SetCurrentSensitivityLevel records a level the device changed itself;
// it is refused at or above SupportedSensitivityLevels (.cpp:324).
//
// ctx is the host's: entered (internal/hostcall.Enter), the change's
// observers see it, and the call is not abortable.
func (s *Server) SetCurrentSensitivityLevel(ctx context.Context, level uint8) error {
	ctx = hostcall.Enter(ctx)
	if !s.HasFeature(def.FeatureSensitivityLevel) {
		return fmt.Errorf("%w: no SENSLVL", ErrInvalidConfig)
	}
	if level >= s.supported {
		return fmt.Errorf("%w: CurrentSensitivityLevel %d ≥ %d", ErrInvalidConfig, level, s.supported)
	}
	return s.change(ctx, func() error {
		s.told.Add(s.storeLocked(ctx, contract.OriginHostSet, def.Patch{CurrentSensitivityLevel: &level}))
		return nil
	})
}

// enableDisableAlarm carries out EnableDisableAlarm (.cpp:148-218): the
// request must name supported modes only (CONSTRAINT_ERROR otherwise);
// AlarmsEnabled becomes the request; every known mode the request leaves
// out is cleared from AlarmsActive and AlarmsSuppressed, and a cleared bit
// emits AlarmsStateChanged.
func (s *Server) enableDisableAlarm(ctx context.Context, fields any) (any, error) {
	req, ok := specserver.RequestOf[def.EnableDisableAlarmRequest](fields)
	if !ok {
		return nil, statusErr(contract.StatusInvalidCommand, "EnableDisableAlarm payload %T", fields)
	}
	alarms := req.AlarmsToEnableDisable
	if alarms&^s.alarmsSup != 0 { // .cpp:154
		return nil, statusErr(contract.StatusConstraintError, "EnableDisableAlarm 0x%02X outside AlarmsSupported 0x%02X", alarms, s.alarmsSup)
	}
	if err := s.lockCommand(ctx, "EnableDisableAlarm"); err != nil {
		return nil, err
	}
	// What the command stored is told also when a later Delegate call
	// refuses; AlarmsStateChanged follows only a command that ran to its end
	// (.cpp:213-216).
	defer s.unlockCommand(ctx)

	s.mu.Lock()
	before := s.stateLocked()
	s.mu.Unlock()

	if before.AlarmsEnabled != alarms { // .cpp:156-173
		if s.delegate != nil {
			if err := s.delegate.AlarmsEnabledChanged(ctx, alarms); err != nil {
				return nil, delegateError("AlarmsEnabled", err)
			}
		}
		s.mu.Lock()
		s.told.Add(s.storeLocked(ctx, contract.OriginCommand, def.Patch{AlarmsEnabled: &alarms}))
		s.mu.Unlock()
	}

	disable := ^alarms & allKnownAlarmModes // .cpp:182-185
	cleared := false

	// Each store below reads the state again: an alarm the host raised or
	// cleared while the delegate ran stays; the command clears the disabled
	// modes.
	if before.AlarmsActive&disable != 0 { // .cpp:188-199
		if s.delegate != nil {
			if err := s.delegate.AlarmsActiveChanged(ctx, before.AlarmsActive&^disable); err != nil {
				return nil, delegateError("AlarmsActive", err)
			}
		}
		s.mu.Lock()
		next := s.stateLocked().AlarmsActive &^ disable
		s.told.Add(s.storeLocked(ctx, contract.OriginCommand, def.Patch{AlarmsActive: &next}))
		s.mu.Unlock()
		cleared = true
	}
	if before.AlarmsSuppressed&disable != 0 { // .cpp:200-211
		if s.delegate != nil {
			if err := s.delegate.AlarmsSuppressedChanged(ctx, before.AlarmsSuppressed&^disable); err != nil {
				return nil, delegateError("AlarmsSuppressed", err)
			}
		}
		s.mu.Lock()
		next := s.stateLocked().AlarmsSuppressed &^ disable
		s.told.Add(s.storeLocked(ctx, contract.OriginCommand, def.Patch{AlarmsSuppressed: &next}))
		s.mu.Unlock()
		cleared = true
	}
	if cleared {
		s.mu.Lock()
		s.told.Add(s.alarmsStateChangedLocked(ctx))
		s.mu.Unlock()
	}
	return nil, nil
}

// suppressAlarm carries out SuppressAlarm (.cpp:403-429): the request must
// name supported modes (CONSTRAINT_ERROR) that are active
// (INVALID_IN_STATE); suppressing what is already suppressed is a success
// that changes nothing; otherwise the modes join AlarmsSuppressed and
// AlarmsStateChanged is emitted.
func (s *Server) suppressAlarm(ctx context.Context, fields any) (any, error) {
	req, ok := specserver.RequestOf[def.SuppressAlarmRequest](fields)
	if !ok {
		return nil, statusErr(contract.StatusInvalidCommand, "SuppressAlarm payload %T", fields)
	}
	alarms := req.AlarmsToSuppress
	if alarms&^s.alarmsSup != 0 { // .cpp:410
		return nil, statusErr(contract.StatusConstraintError, "SuppressAlarm 0x%02X outside AlarmsSupported 0x%02X", alarms, s.alarmsSup)
	}
	if err := s.lockCommand(ctx, "SuppressAlarm"); err != nil {
		return nil, err
	}
	defer s.unlockCommand(ctx)

	s.mu.Lock()
	st := s.stateLocked()
	s.mu.Unlock()
	switch {
	case alarms&^st.AlarmsActive != 0: // .cpp:411
		return nil, statusErr(contract.StatusInvalidInState, "SuppressAlarm 0x%02X is not active (0x%02X)", alarms, st.AlarmsActive)
	case st.AlarmsSuppressed&alarms == alarms: // .cpp:414
		return nil, nil
	}
	if s.delegate != nil { // .cpp:418-424
		if err := s.delegate.AlarmsSuppressedChanged(ctx, alarms); err != nil {
			return nil, delegateError("AlarmsSuppressed", err)
		}
	}
	// Judged again: an alarm the host cleared while the delegate ran is not
	// suppressed, and a suppression the host recorded meanwhile stays.
	s.mu.Lock()
	defer s.mu.Unlock()
	st = s.stateLocked()
	if alarms&^st.AlarmsActive != 0 {
		return nil, statusErr(contract.StatusInvalidInState, "SuppressAlarm 0x%02X is no longer active (0x%02X)", alarms, st.AlarmsActive)
	}
	next := st.AlarmsSuppressed | alarms
	s.told.Add(s.storeLocked(ctx, contract.OriginCommand, def.Patch{AlarmsSuppressed: &next}))
	s.told.Add(s.alarmsStateChangedLocked(ctx))
	return nil, nil
}

// lockCommand takes cmd, or returns when ctx ends first.
func (s *Server) lockCommand(ctx context.Context, what string) error {
	select {
	case s.cmd <- struct{}{}:
		s.told.Hold()
		return nil
	case <-ctx.Done():
		return fmt.Errorf("boolcfg: %s: %w", what, ctx.Err())
	}
}

// unlockCommand releases cmd and tells what the command and the
// device-side setters that ran meanwhile stored.
func (s *Server) unlockCommand(ctx context.Context) {
	s.told.Release()
	<-s.cmd
	s.told.Deliver(contract.SubjectOf(ctx).IsPeer())
}

// Device-side errors of the setters.
var (
	// ErrNoAlarms: the server has neither VIS nor AUD.
	ErrNoAlarms = errors.New("boolcfg: no VIS or AUD feature")
	// ErrNotEnabled: an alarm mode that is not enabled cannot go active.
	ErrNotEnabled = errors.New("boolcfg: alarm mode not enabled")
)

// SetAlarmsActive records the alarms the device raised; each must be
// enabled (chip SetAlarmsActive, .cpp:339-357). A change emits
// AlarmsStateChanged. ctx is the host's, entered as
// [Server.SetCurrentSensitivityLevel] enters it.
func (s *Server) SetAlarmsActive(ctx context.Context, alarms def.AlarmModeBitmap) error {
	ctx = hostcall.Enter(ctx)
	if !s.hasAlarms() { // .cpp:341
		return ErrNoAlarms
	}
	return s.change(ctx, func() error {
		if alarms&^s.enabled != 0 { // .cpp:342
			return fmt.Errorf("%w: 0x%02X (enabled 0x%02X)", ErrNotEnabled, alarms, s.enabled)
		}
		if s.stateLocked().AlarmsActive == alarms { // .cpp:345
			return nil
		}
		s.told.Add(s.storeLocked(ctx, contract.OriginHostSet, def.Patch{AlarmsActive: &alarms}))
		s.told.Add(s.alarmsStateChangedLocked(ctx))
		return nil
	})
}

// SetAllEnabledAlarmsActive raises every enabled alarm (chip
// SetAllEnabledAlarmsActive, .cpp:359-375). ctx is the host's, entered as
// [Server.SetCurrentSensitivityLevel] enters it.
func (s *Server) SetAllEnabledAlarmsActive(ctx context.Context) error {
	s.mu.Lock()
	enabled := s.enabled
	s.mu.Unlock()
	return s.SetAlarmsActive(ctx, enabled)
}

// ClearAllAlarms clears AlarmsActive and AlarmsSuppressed and emits
// AlarmsStateChanged when either held a bit (chip ClearAllAlarms,
// .cpp:377-401). ctx is the host's, entered as
// [Server.SetCurrentSensitivityLevel] enters it.
func (s *Server) ClearAllAlarms(ctx context.Context) {
	ctx = hostcall.Enter(ctx)
	_ = s.change(ctx, func() error {
		if st := s.stateLocked(); st.AlarmsActive == 0 && st.AlarmsSuppressed == 0 { // .cpp:379
			return nil
		}
		var none def.AlarmModeBitmap
		s.told.Add(s.storeLocked(ctx, contract.OriginHostSet, def.Patch{AlarmsActive: &none, AlarmsSuppressed: &none}))
		s.told.Add(s.alarmsStateChangedLocked(ctx))
		return nil
	})
}

// SetSensorFault records a sensor fault (chip GenerateSensorFault,
// .cpp:302-319): the SensorFault event is emitted on every call when it is
// selected, by FAULTEV or by [Config].Events, and the SensorFault attribute,
// when served, changes with it. chip has no selection of events and emits it in
// any case (.cpp:306-308). [Server.State] has the fault also where the
// attribute is not served. ctx is the host's, entered as
// [Server.SetCurrentSensitivityLevel] enters it.
func (s *Server) SetSensorFault(ctx context.Context, fault def.SensorFaultBitmap) {
	ctx = hostcall.Enter(ctx)
	_ = s.change(ctx, func() error {
		tell := s.storeLocked(ctx, contract.OriginHostSet, def.Patch{SensorFault: &fault})
		s.told.Add(s.sensorFaultEvent(ctx, fault))
		s.told.Add(tell)
		return nil
	})
}

// sensorFaultEvent emits SensorFault, which not every selection has.
func (s *Server) sensorFaultEvent(ctx context.Context, fault def.SensorFaultBitmap) func() {
	return func() {
		if s.Emits(def.EventSensorFault) {
			_ = s.srv.EmitEvent(ctx, def.EventSensorFault, def.SensorFaultEvent{SensorFault: fault})
		}
	}
}

// alarmsStateChangedLocked emits AlarmsStateChanged with the state as it is
// now (chip GenerateAlarmsStateChangedEvent, .cpp:287-300):
// AlarmsSuppressed is carried only with SPRS. The event is in the EventList
// with VIS or AUD, the only case anything calls this in. The caller holds
// mu; the event is emitted under ctx when the returned function is called.
func (s *Server) alarmsStateChangedLocked(ctx context.Context) (emit func()) {
	st := s.stateLocked()
	ev := def.AlarmsStateChangedEvent{AlarmsActive: st.AlarmsActive}
	if s.HasFeature(def.FeatureAlarmSuppress) {
		ev.AlarmsSuppressed = &st.AlarmsSuppressed
	}
	return func() { _ = s.srv.EmitEvent(ctx, def.EventAlarmsStateChanged, ev) }
}

// The host methods the typed server's Host returns.
var _ def.Host = (*Server)(nil)

// MatterStart implements [contract.Lifecycle]: it starts the
// [specserver.Server] Server wraps, whose lifecycle a type assertion on Server
// would not otherwise find.
func (s *Server) MatterStart(ctx context.Context) error { return s.srv.MatterStart(ctx) }

// MatterClose implements [contract.Lifecycle]: it closes the
// [specserver.Server] Server wraps, so its quieter attributes' timers end
// with the server.
func (s *Server) MatterClose(ctx context.Context) error { return s.srv.MatterClose(ctx) }
