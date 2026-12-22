// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package alarm contains the Matter SmokeCoAlarm cluster server (0x005C),
// the one mandatory application cluster of the SmokeCoAlarm device type
// (0x0076).
//
// The server owns no alarm state. The host reports its device as one
// [sdef.State] snapshot through a [sdef.StateSource]; the server projects it onto
// the cluster's attributes, derives ExpressedState from it, gates the
// SelfTestRequest command, and turns transitions between two snapshots
// into the events the cluster specification requires.
//
// What matter.js does, and what this package adds. matter.js
// SmokeCoAlarmServer
// (packages/node/src/behaviors/smoke-co-alarm/SmokeCoAlarmServer.ts:19-43)
// only seeds defaults in initialize(): ExpressedState, SmokeState,
// CoState and BatteryAlert Normal, TestInProgress and HardwareFaultAlert
// false, EndOfServiceAlert Normal. Everything else — choosing the
// expressed condition, refusing a self-test while alarming, emitting the
// events — is left to the application. A bridge host is that
// application, but the rules are cluster rules, not device knowledge, so
// they live here and are recorded as an addition in
// notes/parity/by_design.md. Their source is the specification text
// matter.js itself carries in
// packages/model/src/standard/resources/smoke-co-alarm-cluster.resource.ts.
//
// The server instance is long-lived: events are emitted from the
// instance the bridge wired an emitter into at reassembly, so a host
// returns the same *Server from every MatterClusterServers call and
// calls [Server.Refresh] after each change to its device state.
//
// The cluster's identity is the generated definition (cluster/spec/
// smokecoalarm, ADR 0013): ids, revision, the enums, the feature
// selection check, the attribute, command and event lists the selection
// and the declared optionals yield, the event priorities, the write check
// and the write privileges. ExpressedState derivation, the SelfTestRequest
// gate and the event diffing stay here.
package alarm

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync/atomic"

	"thingfabric.dev/go-fabric/cluster/spec"
	sdef "thingfabric.dev/go-fabric/cluster/spec/smokecoalarm"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/hostcall"
)

// DeviceTypeSmokeCoAlarm is the device type the cluster is mandatory on
// (matter.js smoke-co-alarm-device.element.ts).
const DeviceTypeSmokeCoAlarm datatype.DeviceTypeID = 0x0076

// alarming reports whether the state is Warning or Critical, the two states
// whose entry every alarm event reports
// (smoke-co-alarm-cluster.resource.ts:124, :133, :142-143 at effbe2151).
func alarming(a sdef.AlarmStateEnum) bool {
	return a == sdef.AlarmStateWarning || a == sdef.AlarmStateCritical
}

// optionalAttributes are the attributes a host may declare it serves
// ([Config.Attributes]). Each one is a promise: the attribute joins
// AttributeList and reads from the [sdef.State] the source reports.
// ContaminationState and SmokeSensitivityLevel are "[SMOKE]"; Unmounted is
// "[Rev >= v2]", optional at the revision matter.js HEAD ships.
var optionalAttributes = []datatype.AttributeID{
	sdef.AttrDeviceMuted, sdef.AttrInterconnectSmokeAlarm, sdef.AttrInterconnectCoAlarm,
	sdef.AttrContaminationState, sdef.AttrSmokeSensitivityLevel, sdef.AttrExpiryDate, sdef.AttrUnmounted,
}

// DefaultExpressedStatePriority is the order ExpressedState is derived in
// when the host gives none: the condition earliest in the list that holds is
// the one expressed. The specification leaves the order to the manufacturer
// (smoke-co-alarm-cluster.resource.ts:27-30); this default is the order
// connectedhomeip's smoke-co-alarm example application passes to
// SmokeCoAlarmServer::SetExpressedStateByPriority — Inoperative first, then
// these eight in this order
// (examples/smoke-co-alarm-app/silabs/src/SmokeCoAlarmManager.cpp:33-37,
// telink/src/SmokeCoAlarmManager.cpp:31-35, at the harness pin 043d5633).
// Inoperative is not in it: when the host reports ExpressedState Inoperative
// it is expressed ahead of everything, because an alarm that cannot detect
// has nothing else to say truthfully.
var DefaultExpressedStatePriority = []sdef.ExpressedStateEnum{
	sdef.ExpressedStateSmokeAlarm,
	sdef.ExpressedStateInterconnectSmoke,
	sdef.ExpressedStateCoAlarm,
	sdef.ExpressedStateInterconnectCo,
	sdef.ExpressedStateHardwareFault,
	sdef.ExpressedStateTesting,
	sdef.ExpressedStateEndOfService,
	sdef.ExpressedStateBatteryAlert,
}

// Config carries the construction parameters for [Server].
type Config struct {
	// Source is the host port; nil reads as the matter.js initial state.
	Source sdef.StateSource
	// Features is the FeatureMap. At least one of SMOKE and CO is
	// required (conformance "O.a+").
	Features sdef.Feature
	// Attributes lists the optional attributes the server serves:
	// DeviceMuted, InterconnectSmokeAlarm, InterconnectCoAlarm,
	// ContaminationState, SmokeSensitivityLevel, ExpiryDate and Unmounted.
	// Every other id is ignored.
	Attributes []datatype.AttributeID
	// ExpressedStatePriority overrides [DefaultExpressedStatePriority].
	// Every entry must be a condition the server can evaluate.
	ExpressedStatePriority []sdef.ExpressedStateEnum
	// Logger receives the server's diagnostics; nil logs to
	// slog.Default().
	Logger *slog.Logger
}

// Server implements [contract.ClusterServer] for SmokeCoAlarm.
type Server struct {
	version contract.DataVersionTracker

	src      sdef.StateSource
	features sdef.Feature
	priority []sdef.ExpressedStateEnum
	inst     *specserver.Elements
	// held routes MatterInvoke through [specserver.InvokeHeld] — the request
	// admitted and the response checked with the server's attributes, a
	// host handler ([Server.Handle]) ahead of the server's own logic
	// (decision 154); events and veto are the server's.
	held   specserver.SelfHeld
	events specserver.Events
	veto   specserver.WriteVeto

	// refresh serialises Refresh and guards last: held across reading the
	// source, swapping the baseline and handing the events over, so two
	// overlapping calls cannot swap in the older state last
	// (R2-P6-conc-1503). A one-slot channel, so that a waiter is durably
	// blocked for a testing/synctest bubble.
	refresh chan struct{}
	// last is the state the previous Refresh saw; events are the
	// differences between it and the next one. Its zero value is the state
	// matter.js SmokeCoAlarmBaseServer.initialize seeds
	// (SmokeCoAlarmServer.ts:20-41 at effbe2151): everything Normal, nothing
	// in progress or faulted.
	last sdef.State
	// endpoint is the one the events of a Refresh are addressed to; 0
	// before [Server.SetEndpoint].
	endpoint atomic.Uint32

	// admitted holds, per enum attribute, the last defined value the host
	// reported, served in place of an undefined one (R2-C2-wire-1553);
	// before any, the first value of the enum the instance admits.
	admitted map[datatype.AttributeID]*atomic.Uint32
	// log is Config.Logger; nil logs to slog.Default() ([Server.logger]).
	log *slog.Logger
}

// enumAttrs are the enum attributes [Server.MatterRead] holds to their
// enum on the way out.
var enumAttrs = []datatype.AttributeID{
	sdef.AttrSmokeState, sdef.AttrCoState, sdef.AttrBatteryAlert, sdef.AttrDeviceMuted, sdef.AttrEndOfServiceAlert,
	sdef.AttrInterconnectSmokeAlarm, sdef.AttrInterconnectCoAlarm, sdef.AttrContaminationState, sdef.AttrSmokeSensitivityLevel,
}

// Compile-time assertions.
var (
	_ contract.ClusterServer      = (*Server)(nil)
	_ contract.ClusterDataVersion = (*Server)(nil)
	_ contract.EventReceiver      = (*Server)(nil)
)

// Configuration errors.
var (
	// ErrNoAlarmFeature: neither SMOKE nor CO — the "O.a+" choice is
	// unsatisfied.
	ErrNoAlarmFeature = errors.New("alarm: SmokeCoAlarm needs at least one of SMOKE and CO")
	// ErrOptionalNeedsSmoke: ContaminationState or SmokeSensitivityLevel
	// without SMOKE; both are "[SMOKE]".
	ErrOptionalNeedsSmoke = errors.New("alarm: ContaminationState and SmokeSensitivityLevel need the SMOKE feature")
	// ErrSensitivityNotWritable: SmokeSensitivityLevel served by a source
	// that cannot apply a write to it.
	ErrSensitivityNotWritable = errors.New("alarm: SmokeSensitivityLevel needs a source implementing SensitivitySetter")
	// ErrPriorityEntry: a priority entry the server cannot evaluate for
	// this configuration.
	ErrPriorityEntry = errors.New("alarm: ExpressedStatePriority names a condition this configuration cannot express")
)

// New validates cfg against the cluster's conformance and returns
// the server.
func New(cfg Config) (*Server, error) {
	if err := spec.CheckFeatures(sdef.Definition, uint32(cfg.Features)); err != nil {
		if errors.Is(err, spec.ErrUnknownFeature) {
			return nil, fmt.Errorf("alarm: %w", err)
		}
		return nil, fmt.Errorf("%w: %w", ErrNoAlarmFeature, err)
	}
	sensitivity := slices.Contains(cfg.Attributes, sdef.AttrSmokeSensitivityLevel)
	if (sensitivity || slices.Contains(cfg.Attributes, sdef.AttrContaminationState)) && cfg.Features&sdef.FeatureSmokeAlarm == 0 {
		return nil, ErrOptionalNeedsSmoke
	}
	if sensitivity {
		if _, ok := cfg.Source.(sdef.SensitivitySetter); !ok {
			return nil, ErrSensitivityNotWritable
		}
	}
	s := &Server{
		log:      cfg.Logger,
		refresh:  make(chan struct{}, 1),
		src:      cfg.Source,
		features: cfg.Features,
		priority: DefaultExpressedStatePriority,
	}
	srv, err := newHeld(sdef.Definition, instanceOptions(cfg), specserver.LocalRead(s), s.invoke)
	if err != nil {
		return nil, fmt.Errorf("alarm: %w", err)
	}
	s.inst, s.held = srv.Elements, specserver.NewSelfHeld(srv)
	s.admitted = make(map[datatype.AttributeID]*atomic.Uint32, len(enumAttrs))
	for _, id := range enumAttrs {
		s.admitted[id] = new(atomic.Uint32)
		for v := range uint64(256) {
			if _, err := s.inst.CheckValue(id, v, nil); err == nil {
				s.admitted[id].Store(uint32(v))
				break
			}
		}
	}
	if cfg.ExpressedStatePriority != nil {
		for _, e := range cfg.ExpressedStatePriority {
			if !s.canExpress(e) || e == sdef.ExpressedStateNormal || e == sdef.ExpressedStateInoperative {
				return nil, fmt.Errorf("%w: %d", ErrPriorityEntry, e)
			}
		}
		s.priority = slices.Clone(cfg.ExpressedStatePriority)
	}
	return s, nil
}

// SetAttributes implements specserver.AttributeSetter: every attribute is the
// StateSource's — the host changes the alarm there and notifies through
// the source's contract.ChangeNotifier ([specserver.ErrNotHeld]).
func (*Server) SetAttributes(_ context.Context, patch specserver.Patch) error {
	values := patch.AttributeValues()
	for id := range values {
		return fmt.Errorf("%w: alarm: attribute 0x%04X is the StateSource's", specserver.ErrNotHeld, id)
	}
	return nil
}

// Handle implements specserver.CommandRegistrar ([specserver.SelfHeld.Handle]).
func (s *Server) Handle(cmdID datatype.CommandID, fn specserver.CommandHandler) error {
	return s.held.Handle(cmdID, fn)
}

// SetBeforeWrite implements specserver.BeforeWriteSetter: the veto of a
// controller's SmokeSensitivityLevel write, before the source takes it.
func (s *Server) SetBeforeWrite(fn func(ctx context.Context, attrID datatype.AttributeID, value any) error) {
	s.veto.Set(fn)
}

// The typed server's optional interfaces.
var (
	_ specserver.AttributeSetter   = (*Server)(nil)
	_ specserver.CommandRegistrar  = (*Server)(nil)
	_ specserver.EventEmitting     = (*Server)(nil)
	_ specserver.BeforeWriteSetter = (*Server)(nil)
	_ contract.ChangeNotifier      = (*Server)(nil)
)

// instanceOptions declares the optional elements cfg serves: the optional
// attributes, SelfTestRequest when the source can run one, AlarmMuted and
// MuteEnded with DeviceMuted, and each Interconnect event with its
// attribute while its feature is advertised ("[SMOKE]" / "[CO]").
func instanceOptions(cfg Config) specserver.Selection {
	opts := specserver.Selection{Features: uint32(cfg.Features)}
	for _, id := range optionalAttributes {
		if slices.Contains(cfg.Attributes, id) {
			opts.Attributes = append(opts.Attributes, id)
		}
	}
	if _, ok := cfg.Source.(sdef.SelfTester); ok {
		opts.Commands = []datatype.CommandID{sdef.CmdSelfTestRequest}
	}
	if slices.Contains(opts.Attributes, sdef.AttrDeviceMuted) {
		opts.Events = append(opts.Events, sdef.EventAlarmMuted, sdef.EventMuteEnded)
	}
	if cfg.Features&sdef.FeatureSmokeAlarm != 0 && slices.Contains(opts.Attributes, sdef.AttrInterconnectSmokeAlarm) {
		opts.Events = append(opts.Events, sdef.EventInterconnectSmokeAlarm)
	}
	if cfg.Features&sdef.FeatureCoAlarm != 0 && slices.Contains(opts.Attributes, sdef.AttrInterconnectCoAlarm) {
		opts.Events = append(opts.Events, sdef.EventInterconnectCoAlarm)
	}
	return opts
}

// Revision returns the cluster revision of the generated definition.
func Revision() uint16 { return sdef.Revision }

// canExpress reports whether ExpressedState may take e under the configured
// features and optional attributes: SmokeAlarm needs SMOKE, CoAlarm needs CO,
// the two Interconnect values need their attribute
// (smoke-co-alarm-cluster.element.ts:89-101).
func (s *Server) canExpress(e sdef.ExpressedStateEnum) bool {
	switch e {
	case sdef.ExpressedStateSmokeAlarm:
		return s.features&sdef.FeatureSmokeAlarm != 0
	case sdef.ExpressedStateCoAlarm:
		return s.features&sdef.FeatureCoAlarm != 0
	case sdef.ExpressedStateInterconnectSmoke:
		return s.inst.Serves(sdef.AttrInterconnectSmokeAlarm)
	case sdef.ExpressedStateInterconnectCo:
		return s.inst.Serves(sdef.AttrInterconnectCoAlarm)
	case sdef.ExpressedStateNormal, sdef.ExpressedStateBatteryAlert, sdef.ExpressedStateTesting, sdef.ExpressedStateHardwareFault,
		sdef.ExpressedStateEndOfService, sdef.ExpressedStateInoperative:
		return true
	default:
		return false
	}
}

// state reads the host's alarm under ctx, or the matter.js initial state
// without a source. Of the source's ExpressedState only Inoperative counts:
// that the device cannot detect smoke or CO is the host's to know, and the
// specification permits it only when BatteryAlert is Critical,
// HardwareFaultAlert is true or Unmounted is true
// (smoke-co-alarm-cluster.resource.ts:315-326).
func (s *Server) state(ctx context.Context) sdef.State {
	if s.src == nil {
		return sdef.State{SmokeSensitivityLevel: sdef.SensitivityStandard}
	}
	return s.src.SmokeCOState(ctx)
}

// OnMatterValueChanged implements [contract.ChangeNotifier] over the
// source's: the server refreshes — emits the events of the change — and
// then cb runs. A source that notifies nothing never calls cb. The refresh
// and cb run under the source's notification context.
func (s *Server) OnMatterValueChanged(cb func(ctx context.Context)) (unsubscribe func()) {
	n, ok := s.src.(contract.ChangeNotifier)
	if !ok || cb == nil {
		return func() {}
	}
	return n.OnMatterValueChanged(func(ctx context.Context) {
		s.Refresh(ctx)
		cb(ctx)
	})
}

// holds reports whether the condition behind e is present in st: an expressed
// state has its own attribute away from Normal
// (smoke-co-alarm-cluster.resource.ts:30-34), read here from the other side.
func holds(e sdef.ExpressedStateEnum, st sdef.State) bool {
	switch e {
	case sdef.ExpressedStateSmokeAlarm:
		return alarming(st.SmokeState)
	case sdef.ExpressedStateCoAlarm:
		return alarming(st.CoState)
	case sdef.ExpressedStateBatteryAlert:
		return alarming(st.BatteryAlert)
	case sdef.ExpressedStateTesting:
		return st.TestInProgress
	case sdef.ExpressedStateHardwareFault:
		return st.HardwareFaultAlert
	case sdef.ExpressedStateEndOfService:
		return st.EndOfServiceAlert == sdef.EndOfServiceExpired
	case sdef.ExpressedStateInterconnectSmoke:
		return alarming(st.InterconnectSmokeAlarm)
	case sdef.ExpressedStateInterconnectCo:
		return alarming(st.InterconnectCoAlarm)
	default:
		return false
	}
}

// ExpressedStateOf derives ExpressedState from a snapshot: Inoperative
// when the host reports it, otherwise the first condition of the
// priority order that holds, otherwise Normal. Only conditions the
// configuration can express are considered, so a value the
// ExpressedStateEnum conformance forbids never reaches the wire.
func (s *Server) ExpressedStateOf(st sdef.State) sdef.ExpressedStateEnum {
	if st.ExpressedState == sdef.ExpressedStateInoperative {
		return sdef.ExpressedStateInoperative
	}
	for _, e := range s.priority {
		if s.canExpress(e) && holds(e, st) {
			return e
		}
	}
	return sdef.ExpressedStateNormal
}

// MatterDataVersion implements [contract.ClusterDataVersion].
func (s *Server) MatterDataVersion() datatype.DataVersion { return s.version.Current() }

// MatterRead resolves an attribute. Every attribute is non-nullable, so
// a value is always returned; an attribute this configuration does not
// serve reads as unsupported. A host enum value outside its enum is
// logged and the last defined one served instead (R2-C2-wire-1553).
func (s *Server) MatterRead(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	if v, ok := s.inst.ReadGlobal(attrID); ok {
		return v, true
	}
	if !s.inst.Serves(attrID) {
		return nil, false
	}
	st := s.state(ctx)
	switch attrID {
	case sdef.AttrExpressedState:
		return uint8(s.ExpressedStateOf(st)), true
	case sdef.AttrSmokeState:
		return s.admit(attrID, uint8(st.SmokeState)), true
	case sdef.AttrCoState:
		return s.admit(attrID, uint8(st.CoState)), true
	case sdef.AttrBatteryAlert:
		return s.admit(attrID, uint8(st.BatteryAlert)), true
	case sdef.AttrDeviceMuted:
		return s.admit(attrID, uint8(st.DeviceMuted)), true
	case sdef.AttrTestInProgress:
		return st.TestInProgress, true
	case sdef.AttrHardwareFaultAlert:
		return st.HardwareFaultAlert, true
	case sdef.AttrEndOfServiceAlert:
		return s.admit(attrID, uint8(st.EndOfServiceAlert)), true
	case sdef.AttrInterconnectSmokeAlarm:
		return s.admit(attrID, uint8(st.InterconnectSmokeAlarm)), true
	case sdef.AttrInterconnectCoAlarm:
		return s.admit(attrID, uint8(st.InterconnectCoAlarm)), true
	case sdef.AttrContaminationState:
		return s.admit(attrID, uint8(st.ContaminationState)), true
	case sdef.AttrSmokeSensitivityLevel:
		return s.admit(attrID, uint8(st.SmokeSensitivityLevel)), true
	case sdef.AttrExpiryDate:
		return st.ExpiryDate, true
	default: // AttrUnmounted, the last one description Attributes can list
		return st.Unmounted, true
	}
}

// logger is the server's logger: Config.Logger, the process default when
// nil.
func (s *Server) logger() *slog.Logger {
	if s.log != nil {
		return s.log
	}
	return slog.Default()
}

// admit is the host's enum value v of attrID when the instance admits it,
// remembered as the last admitted one; the last admitted one otherwise,
// with a warning (R2-C2-wire-1553).
func (s *Server) admit(attrID datatype.AttributeID, v uint8) uint8 {
	last := s.admitted[attrID]
	if _, err := s.inst.CheckValue(attrID, uint64(v), nil); err == nil {
		last.Store(uint32(v))
		return v
	}
	served := uint8(last.Load()) //nolint:gosec // a stored uint8
	s.logger().Warn("matter.smokecoalarm.inbound_value_not_admitted",
		slog.Int("attribute", int(attrID)), slog.Int("value", int(v)), slog.Int("served", int(served)))
	return served
}

// MatterWrite applies the one writable attribute, SmokeSensitivityLevel
// (access "RW VM"). The definition checks the write — served, writable, a
// SensitivityEnum member, as matter.js validates an enum write before any
// behavior runs and answers ConstraintError otherwise.
//
// It names the written attribute when it reached the host's
// setter. The written level, checked, is compared with the one the host's
// state holds before the host is called: the held level reaches no setter
// and answers unchanged; another is applied and answers changed,
// advancing the server's own version once, whatever the host's state
// reads when the setter returns. A host's setter is therefore called only
// for a level that differs from what its state read. matter.js notes a
// change, and runs a reactor, only for a value that differs from the held
// one (packages/node/src/behavior/state/managed/Datasource.ts:1692-1708 at
// effbe2151, #noteIfChanged); its SmokeCoAlarmServer adds no behaviour to
// a write (packages/node/src/behaviors/smoke-co-alarm/
// SmokeCoAlarmServer.ts:18-42).
func (s *Server) MatterWrite(ctx context.Context, attrID datatype.AttributeID, value any) ([]datatype.AttributeID, error) {
	v, err := s.inst.ValidateWrite(attrID, value, nil)
	if err != nil {
		return nil, err
	}
	n, _ := v.(uint64)               // an enum8 per ValidateWrite
	level := sdef.SensitivityEnum(n) //nolint:gosec // an enum8 per ValidateWrite
	if s.state(ctx).SmokeSensitivityLevel == level {
		return nil, nil
	}
	// The host's veto hears a change only ([specserver.WriteVeto.Check]).
	if err := s.veto.Check(ctx, attrID, spec.Stored(sdef.Definition.Attribute(attrID).Type, v)); err != nil {
		return nil, err
	}
	setter, _ := s.src.(sdef.SensitivitySetter) // guaranteed by New
	if err := setter.SetSmokeSensitivityLevel(ctx, level); err != nil {
		return nil, fmt.Errorf("alarm: SmokeSensitivityLevel write: %w", err)
	}
	s.version.Bump()
	return []datatype.AttributeID{attrID}, nil
}

// selfTestBusy lists the ExpressedState values under which a self-test is
// refused with BUSY (smoke-co-alarm-cluster.resource.ts:201-204).
var selfTestBusy = []sdef.ExpressedStateEnum{
	sdef.ExpressedStateSmokeAlarm, sdef.ExpressedStateCoAlarm, sdef.ExpressedStateTesting,
	sdef.ExpressedStateInterconnectSmoke, sdef.ExpressedStateInterconnectCo,
}

// MatterInvoke dispatches SelfTestRequest.
//
// The specification's rule (smoke-co-alarm-cluster.resource.ts:201-204):
// while ExpressedState is SmokeAlarm, CoAlarm, Testing, InterconnectSmoke or
// InterconnectCO no self-test starts and the command answers BUSY. Otherwise
// the request reaches the host; on success the server refreshes, so the
// TestInProgress / Testing the host now reports is diffed from here on.
func (s *Server) MatterInvoke(ctx context.Context, cmdID datatype.CommandID, fields any) (any, error) {
	if _, ok := s.src.(sdef.SelfTester); cmdID != sdef.CmdSelfTestRequest || !ok {
		return nil, im.UnsupportedCommandf("alarm: unknown command 0x%02X", cmdID)
	}
	return specserver.InvokeHeld(ctx, &s.held, cmdID, fields)
}

// invoke is the server's own SelfTestRequest, which [specserver.InvokeHeld] runs
// when the host registered no handler.
func (s *Server) invoke(ctx context.Context, _ datatype.CommandID, _ any) (any, error) {
	tester, _ := s.src.(sdef.SelfTester) // MatterInvoke admitted only a SelfTester's
	if slices.Contains(selfTestBusy, s.ExpressedStateOf(s.state(ctx))) {
		return nil, spec.Errorf(contract.StatusBusy, "alarm: SelfTestRequest while alarming or testing")
	}
	if err := tester.SelfTest(ctx); err != nil {
		return nil, fmt.Errorf("alarm: SelfTestRequest: %w", err)
	}
	s.version.Bump()
	s.refreshUnder(ctx)
	return nil, nil
}

// MatterDescribe implements [contract.ClusterServer].
//
// The description's ID returns 0x005C.
func (s *Server) MatterDescribe() contract.ClusterDescription {
	d := s.inst.MatterDescribe()
	d.ID = sdef.ClusterID
	return d
}

// SetMatterEventEmitter implements [contract.EventReceiver].
func (s *Server) SetMatterEventEmitter(emitter contract.EventEmitter) { s.events.SetEmitter(emitter) }

// SetEndpoint stamps the endpoint the events are addressed to; the
// bridge calls it at reassembly.
func (s *Server) SetEndpoint(endpoint datatype.EndpointNumber) {
	s.endpoint.Store(uint32(endpoint))
	s.events.SetEndpoint(endpoint) // EmitEvent, the typed Record<Event>
}

// EmitEvent emits eventID on the endpoint the server is mounted on
// ([specserver.Events.EmitEvent]) — the call the typed Record<Event> makes.
// ctx is the host's, entered as [Server.Refresh] enters it.
func (s *Server) EmitEvent(ctx context.Context, eventID datatype.EventID, data any) error {
	return s.events.EmitEvent(hostcall.Enter(ctx), s.inst, eventID, data)
}

// Refresh reads the host's state and emits the events its change since
// the previous Refresh calls for. The baseline before the first Refresh
// is the matter.js initial state, so an alarm that is already sounding
// when the bridge starts is reported once. Overlapping calls run one
// after the other, each from its own read of the source, so the baseline
// never falls back to an older state (R2-P6-conc-1503); the source's
// SmokeCOState must not call Refresh itself.
//
// Each rule is the specification's, as matter.js carries it in
// smoke-co-alarm-cluster.resource.ts (at effbe2151): SmokeAlarm / CoAlarm /
// LowBattery when the attribute becomes Warning or Critical (:124, :133,
// :142-143); the Interconnect events stand for a smoke or CO alarm an
// interconnected sensor passed on (:174-176, :184-186), which connectedhomeip maps
// onto the Interconnect attribute's change to Warning or Critical
// (SmokeCoAlarmCluster.cpp:189-194, :212-216 at 043d5633), as here;
// HardwareFault when
// HardwareFaultAlert becomes true (:154); EndOfService when
// EndOfServiceAlert is set to Expired (:159); SelfTestComplete when
// TestInProgress changes to false (:163); AlarmMuted / MuteEnded on the
// DeviceMuted flips (:168, :171-172); AllClear when ExpressedState returns to
// Normal (:197). Priorities are the element's, read from the definition.
//
// Without an emitter the baseline still advances: a change nobody could
// be told about is not replayed later as if it had just happened.
//
// ctx is the host's: entered (internal/hostcall.Enter), the source is
// read and the events are emitted under it, and the call is not
// abortable.
func (s *Server) Refresh(ctx context.Context) {
	s.refreshUnder(hostcall.Enter(ctx))
}

// refreshUnder is [Server.Refresh] under ctx as it is: a command's, whose
// source read may end with it; the events are emitted under it without
// its cancellation.
func (s *Server) refreshUnder(ctx context.Context) {
	s.refresh <- struct{}{}
	defer func() { <-s.refresh }()
	was, now := s.last, s.state(ctx)
	s.last = now
	ctx = context.WithoutCancel(ctx)
	endpoint := datatype.EndpointNumber(s.endpoint.Load()) //nolint:gosec // a stored endpoint number
	for _, t := range s.transitions(was, now) {
		if t.happened && s.inst.Emits(t.event) {
			_ = s.events.Emit(ctx, s.inst, endpoint, t.event, t.data) // refuses an event it does not emit, nothing else
		}
	}
}

// transition is one event rule applied to a change of the state.
type transition struct {
	event    datatype.EventID
	happened bool
	data     any
}

// transitions applies the event rules to the change from was to now, in
// event-id order with AllClear last. The selection decides which of the
// events the server has.
func (s *Server) transitions(was, now sdef.State) []transition {
	raised := func(id datatype.EventID, was, now sdef.AlarmStateEnum) transition {
		return transition{id, now != was && alarming(now), sdef.SmokeAlarmEvent{AlarmSeverityLevel: now}}
	}
	return []transition{
		raised(sdef.EventSmokeAlarm, was.SmokeState, now.SmokeState),
		raised(sdef.EventCoAlarm, was.CoState, now.CoState),
		raised(sdef.EventLowBattery, was.BatteryAlert, now.BatteryAlert),
		{sdef.EventHardwareFault, !was.HardwareFaultAlert && now.HardwareFaultAlert, sdef.HardwareFaultEvent{}},
		{sdef.EventEndOfService, was.EndOfServiceAlert != sdef.EndOfServiceExpired && now.EndOfServiceAlert == sdef.EndOfServiceExpired, sdef.EndOfServiceEvent{}},
		{sdef.EventSelfTestComplete, was.TestInProgress && !now.TestInProgress, sdef.SelfTestCompleteEvent{}},
		{sdef.EventAlarmMuted, was.DeviceMuted != sdef.MuteStateMuted && now.DeviceMuted == sdef.MuteStateMuted, sdef.AlarmMutedEvent{}},
		{sdef.EventMuteEnded, was.DeviceMuted == sdef.MuteStateMuted && now.DeviceMuted == sdef.MuteStateNotMuted, sdef.MuteEndedEvent{}},
		raised(sdef.EventInterconnectSmokeAlarm, was.InterconnectSmokeAlarm, now.InterconnectSmokeAlarm),
		raised(sdef.EventInterconnectCoAlarm, was.InterconnectCoAlarm, now.InterconnectCoAlarm),
		{sdef.EventAllClear, s.ExpressedStateOf(was) != sdef.ExpressedStateNormal && s.ExpressedStateOf(now) == sdef.ExpressedStateNormal, sdef.AllClearEvent{}},
	}
}

// The host methods the typed server's Host returns (brief CK-2).
var _ sdef.Host = (*Server)(nil)
