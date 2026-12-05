// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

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
// the harness image (CHIP_TEST_IMAGE_COMMIT 6170af84):
// src/app/clusters/boolean-state-configuration-server/
// BooleanStateConfigurationCluster.cpp, cited by line below.
package boolcfg

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"sync"

	"thingfabric.dev/go-fabric/cluster/spec"
	def "thingfabric.dev/go-fabric/cluster/spec/booleanstateconfiguration"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/changetx"
	"thingfabric.dev/go-fabric/internal/specseam"
)

// ClusterID is the BooleanStateConfiguration cluster id.
const ClusterID = def.ClusterID

// Generated types the server speaks.
type (
	// Feature is a FeatureMap bit.
	Feature = def.Feature
	// AlarmMode is the AlarmModeBitmap.
	AlarmMode = def.AlarmModeBitmap
	// SensorFault is the SensorFaultBitmap.
	SensorFault = def.SensorFaultBitmap
)

// Features (every one optional; SPRS needs VIS or AUD).
const (
	FeatureVisual           = def.FeatureVisual
	FeatureAudible          = def.FeatureAudible
	FeatureAlarmSuppress    = def.FeatureAlarmSuppress
	FeatureSensitivityLevel = def.FeatureSensitivityLevel
	FeatureFaultEvents      = def.FeatureFaultEvents
)

// Alarm modes and the sensor fault bit.
const (
	AlarmVisual        = def.AlarmModeVisual
	AlarmAudible       = def.AlarmModeAudible
	SensorFaultGeneral = def.SensorFaultGeneralFault
)

// allKnownAlarmModes is every AlarmModeBitmap member (chip
// BooleanStateConfigurationCluster.cpp:39-40, kAllKnownAlarmModes).
const allKnownAlarmModes = AlarmVisual | AlarmAudible

// Sensitivity-level bounds: chip clamps SupportedSensitivityLevels into
// them (BooleanStateConfigurationCluster.h:33-34, .cpp:85-86); the
// definition's constraint is the same "2 to 10".
const (
	MinSupportedSensitivityLevels uint8 = 2
	MaxSupportedSensitivityLevels uint8 = 10
)

// Optional names the optional attributes a host serves.
type Optional uint32

// Optional attributes, the set chip's OptionalAttributesSet names
// (BooleanStateConfigurationCluster.h:36-40).
const (
	// OptionalDefaultSensitivityLevel serves DefaultSensitivityLevel
	// ("[SENSLVL]").
	OptionalDefaultSensitivityLevel Optional = 1 << iota
	// OptionalAlarmsEnabled serves AlarmsEnabled ("[VIS | AUD]").
	OptionalAlarmsEnabled
	// OptionalSensorFault serves SensorFault ("O").
	OptionalSensorFault
)

// Delegate is the host port: told about every change a controller makes
// before the server applies it. An error refuses the change, and the
// command or write answers FAILURE — chip's delegate callbacks returning
// false (BooleanStateConfigurationCluster.cpp:160, :194, :206, :329, :423).
// The device-side setters ([Server.SetAlarmsActive] and the rest) are the
// host's own changes and do not call it.
//
// EnableDisableAlarm and SuppressAlarm reach it one command at a time: a
// second command waits until the first one's calls returned and its change
// is stored, so the alarm attributes end at what the Delegate heard last.
// The Delegate may call the device-side setters; they do not wait for the
// command, and what they change is published once the command ends.
type Delegate = def.Delegate

// Config carries the construction parameters.
type Config struct {
	Features Feature
	Optional Optional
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
	AlarmsSupported AlarmMode
	// AlarmsEnabled is the set the host persisted; chip starts at 0 when
	// nothing is stored (.cpp:104-107).
	AlarmsEnabled AlarmMode
	// Delegate is the optional host port.
	Delegate Delegate
}

// ErrInvalidConfig reports a configuration the cluster's model refuses.
var ErrInvalidConfig = errors.New("boolcfg: configuration outside the cluster's model")

// Server implements [contract.ClusterServer] for BooleanStateConfiguration.
// Reads, the data version, the change notifications, the command dispatch
// and the event priority are the generated server's; what stays here is
// chip's state machine over AlarmsActive, AlarmsSuppressed and
// AlarmsEnabled, which the server keeps whether or not the optional
// attributes are served (chip keeps mAlarmsEnabled the same way,
// BooleanStateConfigurationCluster.h:128-132).
type Server struct {
	*specserver.Elements
	// SelfHeld is the typed server's command handlers, event path and
	// write veto over srv (typed.go).
	specserver.SelfHeld

	srv       *specserver.Server
	delegate  Delegate
	supported uint8 // SupportedSensitivityLevels after the clamp
	alarmsSup AlarmMode

	// publishing, when set, runs as a publish of values begins: a test
	// seam that holds one publish while another path stores and publishes.
	publishing func(values map[datatype.AttributeID]any)

	// sinkSet, when set, runs once the Sink of a controller's
	// CurrentSensitivityLevel write set the field, before the generated
	// server stores the write: a test seam that holds the write there.
	sinkSet func()

	// cmd serialises EnableDisableAlarm and SuppressAlarm from their read
	// of the state across the Delegate's calls to the store, so the
	// alarm attributes end at what the Delegate heard last (R4-conc-4252);
	// a one-slot channel, so a waiter can leave with its request context.
	// The changes are published after cmd is released, and the host
	// setters do not take it.
	cmd chan struct{}

	// held is true while a command holds cmd; later collects, in the order
	// they were stored, the publishes of that command and those of the
	// device-side setters that ran meanwhile, with their events, and the
	// command runs them once cmd is released — so a change listener that
	// invokes a command on the goroutine that tells it does not wait for
	// cmd (R5-conc-5501). Both are guarded by mu.
	held  bool
	later []func()

	// mu guards active, current, enabled, endpoint, fault and suppressed.
	mu         sync.Mutex
	endpoint   datatype.EndpointNumber
	current    uint8
	active     AlarmMode
	suppressed AlarmMode
	enabled    AlarmMode
	fault      SensorFault
}

// Compile-time assertions.
var (
	_ contract.ClusterServer                  = (*Server)(nil)
	_ contract.ClusterDataVersion             = (*Server)(nil)
	_ contract.ClusterAttributeLister         = (*Server)(nil)
	_ contract.ClusterCommandLister           = (*Server)(nil)
	_ contract.ClusterEventLister             = (*Server)(nil)
	_ contract.ClusterAttributeWritePrivilege = (*Server)(nil)
	_ contract.ClusterCommandInvokePrivilege  = (*Server)(nil)
	_ contract.AttributeChangeNotifier        = (*Server)(nil)
	_ contract.EventReceiver                  = (*Server)(nil)
)

// New builds a BooleanStateConfiguration server.
func New(cfg Config) (*Server, error) {
	features := uint32(cfg.Features)
	alarms := cfg.Features&(FeatureVisual|FeatureAudible) != 0
	// SPRS needs VIS or AUD (conformance "[VIS | AUD]"; chip refuses the
	// start-up otherwise, .cpp:109-114).
	if cfg.Features&FeatureAlarmSuppress != 0 && !alarms {
		return nil, fmt.Errorf("%w: SPRS without VIS or AUD", ErrInvalidConfig)
	}
	var opts specserver.Selection
	opts.Features = features
	if cfg.Optional&OptionalDefaultSensitivityLevel != 0 && cfg.Features&FeatureSensitivityLevel != 0 {
		opts.Attributes = append(opts.Attributes, def.AttrDefaultSensitivityLevel)
	}
	if cfg.Optional&OptionalAlarmsEnabled != 0 && alarms {
		opts.Attributes = append(opts.Attributes, def.AttrAlarmsEnabled)
	}
	if cfg.Optional&OptionalSensorFault != 0 {
		opts.Attributes = append(opts.Attributes, def.AttrSensorFault)
	}

	s := &Server{delegate: cfg.Delegate, alarmsSup: cfg.AlarmsSupported, enabled: cfg.AlarmsEnabled, cmd: make(chan struct{}, 1)}
	s.supported = min(max(cfg.SupportedSensitivityLevels, MinSupportedSensitivityLevels), MaxSupportedSensitivityLevels)
	defaultLevel := min(cfg.DefaultSensitivityLevel, s.supported-1)
	s.current = defaultLevel
	if cfg.CurrentSensitivityLevel != nil {
		s.current = *cfg.CurrentSensitivityLevel
	}
	if s.current >= s.supported {
		s.current = s.supported - 1
	}
	// AlarmModeBitmap's Visual bit has conformance "VIS" and Audible "AUD"
	// (the generated AlarmModeBitmapDef): a mode is supported only with
	// its feature.
	var featured AlarmMode
	if cfg.Features&FeatureVisual != 0 {
		featured |= AlarmVisual
	}
	if cfg.Features&FeatureAudible != 0 {
		featured |= AlarmAudible
	}
	if cfg.AlarmsSupported&^featured != 0 || cfg.AlarmsEnabled&^cfg.AlarmsSupported != 0 {
		return nil, fmt.Errorf("%w: AlarmsSupported 0x%02X / AlarmsEnabled 0x%02X", ErrInvalidConfig, cfg.AlarmsSupported, cfg.AlarmsEnabled)
	}

	handlers := map[datatype.CommandID]specserver.CommandHandler{
		def.CmdEnableDisableAlarm: s.enableDisableAlarm,
		def.CmdSuppressAlarm:      s.suppressAlarm,
	}
	srv, err := specserver.New(def.Definition, opts, specserver.Config{Handlers: handlers, Sink: sensitivitySink{s}})
	if err != nil {
		return nil, fmt.Errorf("boolcfg: %w", err)
	}
	s.srv, s.Elements, s.SelfHeld = srv, srv.Elements, specserver.NewSelfHeld(srv)
	initial := s.served(map[datatype.AttributeID]any{
		def.AttrCurrentSensitivityLevel:    s.current,
		def.AttrSupportedSensitivityLevels: s.supported,
		def.AttrDefaultSensitivityLevel:    defaultLevel,
		def.AttrAlarmsActive:               AlarmMode(0),
		def.AttrAlarmsSuppressed:           AlarmMode(0),
		def.AttrAlarmsEnabled:              s.enabled,
		def.AttrAlarmsSupported:            s.alarmsSup,
		def.AttrSensorFault:                SensorFault(0),
	})
	if err := srv.SetAttributes(initial); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidConfig, err)
	}
	return s, nil
}

// served keeps the values of the attributes the instance serves.
func (s *Server) served(values map[datatype.AttributeID]any) map[datatype.AttributeID]any {
	out := make(map[datatype.AttributeID]any, len(values))
	for id, v := range values {
		if s.Serves(id) {
			out[id] = v
		}
	}
	return out
}

// publish stores the served attributes among values; the generated server
// reports the ones that changed. Every value is one the model admits, so
// it cannot fail.
//
// The state is kept twice — in the fields under s.mu, which the commands
// judge, and in the generated store, which reads and reports serve — and
// two paths may publish in the other order than they stored. So publish
// stores the fields' values as they are now, not the ones its caller
// stored, and stores again while they move under it: the last publish
// leaves the store at the fields (R2-C2-conc-1551). A value of values
// that is not one of the fields is stored as given. tx is the host set
// the store is a part of (internal/changetx), nil outside one.
func (s *Server) publish(tx *changetx.Tx, origin contract.Origin, values map[datatype.AttributeID]any) {
	if s.publishing != nil {
		s.publishing(values)
	}
	for {
		s.mu.Lock()
		now := s.fieldsLocked(values)
		s.mu.Unlock()
		_ = specseam.SetAttributesIn(s.srv, tx, origin, s.served(now))
		s.mu.Lock()
		again := s.fieldsLocked(values)
		s.mu.Unlock()
		if maps.Equal(now, again) {
			return
		}
	}
}

// fieldsLocked is values with every attribute the server keeps in a field
// replaced by the field's value; the caller holds s.mu.
func (s *Server) fieldsLocked(values map[datatype.AttributeID]any) map[datatype.AttributeID]any {
	out := make(map[datatype.AttributeID]any, len(values))
	for id, v := range values {
		switch id {
		case def.AttrCurrentSensitivityLevel:
			v = s.current
		case def.AttrAlarmsEnabled:
			v = s.enabled
		case def.AttrAlarmsActive:
			v = s.active
		case def.AttrAlarmsSuppressed:
			v = s.suppressed
		case def.AttrSensorFault:
			v = s.fault
		}
		out[id] = v
	}
	return out
}

// MatterDataVersion implements [contract.ClusterDataVersion].
func (s *Server) MatterDataVersion() datatype.DataVersion { return s.srv.MatterDataVersion() }

// OnAttributeChange implements [contract.AttributeChangeNotifier].
func (s *Server) OnAttributeChange(cb func(change contract.Change)) (unsubscribe func()) {
	return s.srv.OnAttributeChange(cb)
}

// MatterRead resolves an attribute.
func (s *Server) MatterRead(attrID datatype.AttributeID) (any, bool) { return s.srv.MatterRead(attrID) }

// MatterWrite applies a CurrentSensitivityLevel write, the one writable
// attribute; the definition answers every other write.
func (s *Server) MatterWrite(ctx context.Context, attrID datatype.AttributeID, value any) error {
	_, err := s.MatterWriteChanged(ctx, attrID, value)
	return err
}

// MatterWriteChanged implements [contract.ChangeReportingWriter]: the
// generated server's write and its verdict.
//
// A write's Sink sets the field and the generated server stores the
// written level after it, so a host's SetCurrentSensitivityLevel between
// the two leaves the field at the host's level and the store at the
// written one. After every accepted CurrentSensitivityLevel write, the
// field is published again, so the store ends at the field as after every
// publish (R3-conc-3203); the publish stores nothing when they agree.
func (s *Server) MatterWriteChanged(ctx context.Context, attrID datatype.AttributeID, value any) (bool, error) {
	changed, err := s.srv.MatterWriteChanged(ctx, attrID, value)
	if err == nil && attrID == def.AttrCurrentSensitivityLevel {
		s.publish(nil, contract.OriginHostSet, map[datatype.AttributeID]any{def.AttrCurrentSensitivityLevel: nil})
	}
	return changed, err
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
func (s *Server) SetEndpoint(endpoint datatype.EndpointNumber) {
	s.mu.Lock()
	s.endpoint = endpoint
	s.mu.Unlock()
	s.srv.SetEndpoint(endpoint) // the store emits on it (EmitEvent, the typed Record<Event>)
}

// State is a snapshot of the changing state.
type State struct {
	CurrentSensitivityLevel uint8
	AlarmsActive            AlarmMode
	AlarmsSuppressed        AlarmMode
	AlarmsEnabled           AlarmMode
	SensorFault             SensorFault
}

// State returns the current state.
func (s *Server) State() State {
	s.mu.Lock()
	defer s.mu.Unlock()
	return State{
		CurrentSensitivityLevel: s.current,
		AlarmsActive:            s.active,
		AlarmsSuppressed:        s.suppressed,
		AlarmsEnabled:           s.enabled,
		SensorFault:             s.fault,
	}
}

// statusErr answers a command or write with an IM status.
func statusErr(status im.StatusCode, format string, args ...any) error {
	return spec.Errorf(status, "BooleanStateConfiguration: "+format, args...)
}

// delegateError is the answer to the delegate's refusal of a change: the
// status a host's contract.StatusError or an im.StatusCodeError names,
// FAILURE for any other error (docs/guides/ports.md).
func delegateError(what string, err error) error {
	if specserver.CarriesStatus(err) {
		return err
	}
	return statusErr(im.StatusFailure, "%s refused: %v", what, err)
}

// hasAlarms reports VIS or AUD.
func (s *Server) hasAlarms() bool { return s.HasFeature("VIS") || s.HasFeature("AUD") }

// sensitivitySink carries out a controller's CurrentSensitivityLevel write
// after the definition's checks: chip's SetCurrentSensitivityLevel
// (.cpp:321-337). The definition's bound "max supportedSensitivityLevels -
// 1" (chip .cpp:324) is computed by the generated checks against the
// served SupportedSensitivityLevels (cluster/specserver/bound_expr.go, matter.js
// Constraint.ts:969-1096 at db91886c) and answers CONSTRAINT_ERROR before
// the sink runs.
type sensitivitySink struct{ s *Server }

// MatterWriteAttribute implements [specserver.Sink].
func (k sensitivitySink) MatterWriteAttribute(ctx context.Context, _ datatype.AttributeID, value any) error {
	level, _ := value.(uint8)
	s := k.s
	s.mu.Lock()
	same := s.current == level
	s.mu.Unlock()
	if same { // .cpp:325: no change is a success without a delegate call
		return nil
	}
	if s.delegate != nil { // .cpp:327-330
		if err := s.delegate.CurrentSensitivityLevelChanged(ctx, level); err != nil {
			return delegateError("CurrentSensitivityLevel", err)
		}
	}
	s.mu.Lock()
	s.current = level
	s.mu.Unlock()
	if s.sinkSet != nil {
		s.sinkSet()
	}
	return nil
}

// SetCurrentSensitivityLevel records a level the device changed itself;
// it is refused at or above SupportedSensitivityLevels (.cpp:324).
func (s *Server) SetCurrentSensitivityLevel(level uint8) error {
	if !s.HasFeature("SENSLVL") {
		return fmt.Errorf("%w: no SENSLVL", ErrInvalidConfig)
	}
	if level >= s.supported {
		return fmt.Errorf("%w: CurrentSensitivityLevel %d ≥ %d", ErrInvalidConfig, level, s.supported)
	}
	notify := func() {
		s.publish(nil, contract.OriginHostSet, map[datatype.AttributeID]any{def.AttrCurrentSensitivityLevel: level})
	}
	s.mu.Lock()
	s.current = level
	s.notifyUnlock(notify)
	return nil
}

// enableDisableAlarm carries out EnableDisableAlarm (.cpp:148-218): the
// request must name supported modes only (CONSTRAINT_ERROR otherwise);
// AlarmsEnabled becomes the request; every known mode the request leaves
// out is cleared from AlarmsActive and AlarmsSuppressed, and a cleared bit
// emits AlarmsStateChanged.
func (s *Server) enableDisableAlarm(ctx context.Context, fields any) (any, error) {
	req, ok := specserver.RequestOf[def.EnableDisableAlarmRequest](fields)
	if !ok {
		return nil, statusErr(im.StatusInvalidCommand, "EnableDisableAlarm payload %T", fields)
	}
	alarms := req.AlarmsToEnableDisable
	if alarms&^s.alarmsSup != 0 { // .cpp:154
		return nil, statusErr(im.StatusConstraintError, "EnableDisableAlarm 0x%02X outside AlarmsSupported 0x%02X", alarms, s.alarmsSup)
	}
	if err := s.lockCommand(ctx, "EnableDisableAlarm"); err != nil {
		return nil, err
	}
	// What the command stored is published once cmd is released — also
	// when a later Delegate call refuses, as before — so a change listener
	// that invokes a command on this goroutine does not wait for this one.
	// AlarmsStateChanged follows only a command that ran to its end
	// (.cpp:213-216).
	event, finished := false, false
	defer func() {
		for _, f := range s.unlockCommand() {
			f()
		}
		if event && finished {
			s.alarmsStateChanged()
		}
	}()

	s.mu.Lock()
	enabled, active, suppressed := s.enabled, s.active, s.suppressed
	s.mu.Unlock()

	if enabled != alarms { // .cpp:156-173
		if s.delegate != nil {
			if err := s.delegate.AlarmsEnabledChanged(ctx, alarms); err != nil {
				return nil, delegateError("AlarmsEnabled", err)
			}
		}
		s.mu.Lock()
		s.enabled = alarms
		s.storeLocked(map[datatype.AttributeID]any{def.AttrAlarmsEnabled: alarms})
		s.mu.Unlock()
	}

	disable := ^alarms & allKnownAlarmModes // .cpp:182-185

	if active&disable != 0 { // .cpp:188-199
		next := active &^ disable
		if s.delegate != nil {
			if err := s.delegate.AlarmsActiveChanged(ctx, next); err != nil {
				return nil, delegateError("AlarmsActive", err)
			}
		}
		// Re-read under the lock: an alarm the host raised or cleared while
		// the delegate ran stays; the command clears the disabled modes
		// (R2-P6-conc-1510).
		s.mu.Lock()
		next = s.active &^ disable
		s.active = next
		s.storeLocked(map[datatype.AttributeID]any{def.AttrAlarmsActive: next})
		s.mu.Unlock()
		event = true
	}
	if suppressed&disable != 0 { // .cpp:200-211
		next := suppressed &^ disable
		if s.delegate != nil {
			if err := s.delegate.AlarmsSuppressedChanged(ctx, next); err != nil {
				return nil, delegateError("AlarmsSuppressed", err)
			}
		}
		s.mu.Lock()
		next = s.suppressed &^ disable // re-read, as AlarmsActive
		s.suppressed = next
		s.storeLocked(map[datatype.AttributeID]any{def.AttrAlarmsSuppressed: next})
		s.mu.Unlock()
		event = true
	}
	finished = true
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
		return nil, statusErr(im.StatusInvalidCommand, "SuppressAlarm payload %T", fields)
	}
	alarms := req.AlarmsToSuppress
	if alarms&^s.alarmsSup != 0 { // .cpp:410
		return nil, statusErr(im.StatusConstraintError, "SuppressAlarm 0x%02X outside AlarmsSupported 0x%02X", alarms, s.alarmsSup)
	}
	if err := s.lockCommand(ctx, "SuppressAlarm"); err != nil {
		return nil, err
	}
	next, err := s.suppressLocked(ctx, alarms)
	// What the device-side setters changed meanwhile, before this
	// command's store.
	for _, f := range s.unlockCommand() {
		f()
	}
	if err != nil || next == nil {
		return nil, err
	}
	// Published once cmd is released, as EnableDisableAlarm's changes.
	s.publish(nil, contract.OriginCommand, map[datatype.AttributeID]any{def.AttrAlarmsSuppressed: *next})
	s.alarmsStateChanged()
	return nil, nil
}

// lockCommand takes cmd, or returns when ctx ends first (R4-conc-4252).
func (s *Server) lockCommand(ctx context.Context, what string) error {
	select {
	case s.cmd <- struct{}{}:
		s.mu.Lock()
		s.held = true
		s.mu.Unlock()
		return nil
	case <-ctx.Done():
		return fmt.Errorf("boolcfg: %s: %w", what, ctx.Err())
	}
}

// unlockCommand releases cmd and returns what was handed to later while
// the command held it, for the caller to run in order (R5-conc-5501).
func (s *Server) unlockCommand() []func() {
	s.mu.Lock()
	later := s.later
	s.held, s.later = false, nil
	s.mu.Unlock()
	<-s.cmd
	return later
}

// storeLocked hands the publish of what the command holding cmd stored
// to later; the caller holds s.mu.
func (s *Server) storeLocked(values map[datatype.AttributeID]any) {
	s.later = append(s.later, func() { s.publish(nil, contract.OriginCommand, values) })
}

// notifyUnlock releases s.mu, which the caller holds after storing a
// device-side change, and runs notify — the change's publish and events —
// now, or, while a command holds cmd, hands it to that command, which runs
// it once cmd is released (R5-conc-5501).
func (s *Server) notifyUnlock(notify func()) {
	if s.held {
		s.later = append(s.later, notify)
		s.mu.Unlock()
		return
	}
	s.mu.Unlock()
	notify()
}

// suppressLocked is SuppressAlarm's state check, Delegate call and store;
// the caller holds cmd and has checked the modes against AlarmsSupported. It returns the stored AlarmsSuppressed, nil when the
// command changes nothing.
func (s *Server) suppressLocked(ctx context.Context, alarms AlarmMode) (*AlarmMode, error) {
	s.mu.Lock()
	active, suppressed := s.active, s.suppressed
	s.mu.Unlock()
	switch {
	case alarms&^active != 0: // .cpp:411
		return nil, statusErr(im.StatusInvalidInState, "SuppressAlarm 0x%02X is not active (0x%02X)", alarms, active)
	case suppressed&alarms == alarms: // .cpp:414
		return nil, nil
	}
	if s.delegate != nil { // .cpp:418-424
		if err := s.delegate.AlarmsSuppressedChanged(ctx, alarms); err != nil {
			return nil, delegateError("AlarmsSuppressed", err)
		}
	}
	// Re-check under the lock: an alarm the host cleared while the
	// delegate ran is not suppressed, and a suppression the host recorded
	// meanwhile stays (R2-P6-conc-1510).
	s.mu.Lock()
	if alarms&^s.active != 0 {
		active := s.active
		s.mu.Unlock()
		return nil, statusErr(im.StatusInvalidInState, "SuppressAlarm 0x%02X is no longer active (0x%02X)", alarms, active)
	}
	next := s.suppressed | alarms
	s.suppressed = next
	s.mu.Unlock()
	return &next, nil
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
// AlarmsStateChanged.
func (s *Server) SetAlarmsActive(alarms AlarmMode) error {
	if !s.hasAlarms() { // .cpp:341
		return ErrNoAlarms
	}
	s.mu.Lock()
	if alarms&^s.enabled != 0 { // .cpp:342
		s.mu.Unlock()
		return fmt.Errorf("%w: 0x%02X (enabled 0x%02X)", ErrNotEnabled, alarms, s.enabled)
	}
	if s.active == alarms { // .cpp:345
		s.mu.Unlock()
		return nil
	}
	s.active = alarms
	s.notifyUnlock(func() {
		s.publish(nil, contract.OriginHostSet, map[datatype.AttributeID]any{def.AttrAlarmsActive: alarms})
		s.alarmsStateChanged()
	})
	return nil
}

// SetAllEnabledAlarmsActive raises every enabled alarm (chip
// SetAllEnabledAlarmsActive, .cpp:359-375).
func (s *Server) SetAllEnabledAlarmsActive() error {
	s.mu.Lock()
	enabled := s.enabled
	s.mu.Unlock()
	return s.SetAlarmsActive(enabled)
}

// ClearAllAlarms clears AlarmsActive and AlarmsSuppressed and emits
// AlarmsStateChanged when either held a bit (chip ClearAllAlarms,
// .cpp:377-401).
func (s *Server) ClearAllAlarms() {
	s.mu.Lock()
	if s.active == 0 && s.suppressed == 0 { // .cpp:379
		s.mu.Unlock()
		return
	}
	s.active, s.suppressed = 0, 0
	s.notifyUnlock(func() {
		s.publish(nil, contract.OriginHostSet, map[datatype.AttributeID]any{def.AttrAlarmsActive: AlarmMode(0), def.AttrAlarmsSuppressed: AlarmMode(0)})
		s.alarmsStateChanged()
	})
}

// SetSensorFault records a sensor fault (chip GenerateSensorFault,
// .cpp:302-319): the SensorFault event is emitted on every call when the
// event is in the EventList, and the SensorFault attribute, when served,
// changes with it.
func (s *Server) SetSensorFault(fault SensorFault) {
	s.setSensorFault(nil, fault)
}

// setSensorFault is [Server.SetSensorFault] as a part of the host set tx
// collects (internal/changetx); nil outside one.
func (s *Server) setSensorFault(tx *changetx.Tx, fault SensorFault) {
	s.mu.Lock()
	s.fault = fault
	s.notifyUnlock(func() {
		if s.Emits(def.EventSensorFault) {
			_ = s.srv.EmitEvent(def.EventSensorFault, def.SensorFaultEvent{SensorFault: fault})
		}
		s.publish(tx, contract.OriginHostSet, map[datatype.AttributeID]any{def.AttrSensorFault: fault})
	})
}

// alarmsStateChanged emits AlarmsStateChanged with the current state
// (chip GenerateAlarmsStateChangedEvent, .cpp:287-300): AlarmsSuppressed
// is carried only with SPRS. The event is in the EventList with VIS or
// AUD, the only case anything calls this in.
func (s *Server) alarmsStateChanged() {
	s.mu.Lock()
	ev := def.AlarmsStateChangedEvent{AlarmsActive: s.active}
	if s.HasFeature("SPRS") {
		suppressed := s.suppressed
		ev.AlarmsSuppressed = &suppressed
	}
	s.mu.Unlock()
	_ = s.srv.EmitEvent(def.EventAlarmsStateChanged, ev)
}

// The host methods the typed server's Host returns (brief CK-2).
var _ def.Host = (*Server)(nil)
