// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

// Package pump contains the Matter PumpConfigurationAndControl cluster
// server (0x0200), the cluster the Pump device type (0x0303) mandates
// next to OnOff.
//
// The server owns no pump state. The pump's fixed limits arrive in
// [Config]; its live state is read from a [pumpdef.StateSource] on every read;
// the four writable attributes reach the host through the setters it
// implements, after the server has checked each value against the
// cluster's enum, feature and range rules. The alarm events are the
// host's to raise through [Server.Emit], because only the device knows
// when its supply voltage dropped.
//
// matter.js PumpConfigurationAndControlServer
// (packages/node/src/behaviors/pump-configuration-and-control/PumpConfigurationAndControlServer.ts)
// adds nothing to the generated behavior, and neither does this server:
// it is built on the generated definition
// (cluster/spec/pumpconfigurationandcontrol, ADR 0013), which decides the
// attribute list from the features and the declared optionals ("<feature>,
// [AUTO]" limit pairs included), the feature selection ("O.a+" over the
// five control features), the event priorities, the write privileges
// ("RW VM") and every write check — feature-gated enum values, the
// nullable ranges. The OperationMode / ControlMode rule that an unsupported
// mode is CONSTRAINT_ERROR is the specification text matter.js carries in
// pump-configuration-and-control.resource.ts, and the definition's enum
// check answers it so. What remains here is the host port.
package pump

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"sync/atomic"

	"thingfabric.dev/go-fabric/cluster"
	"thingfabric.dev/go-fabric/cluster/spec"
	pumpdef "thingfabric.dev/go-fabric/cluster/spec/pumpconfigurationandcontrol"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
)

// DeviceTypePump is the Pump device type (pump.element.ts), which
// mandates this cluster and OnOff.
const DeviceTypePump datatype.DeviceTypeID = 0x0303

// Optional names the optional attributes a host declares it serves.
type Optional uint32

// Optional attributes (all conformance "O").
const (
	OptionalPumpStatus Optional = 1 << iota
	OptionalSpeed
	// OptionalLifetimeRunningHours needs a [pumpdef.RunningHoursSetter] source.
	OptionalLifetimeRunningHours
	OptionalPower
	// OptionalLifetimeEnergyConsumed needs an [pumpdef.EnergyConsumedSetter] source.
	OptionalLifetimeEnergyConsumed
	// OptionalControlMode needs a [pumpdef.ControlModeSetter] source.
	OptionalControlMode
	// OptionalAutomaticLimits serves, with AUTO, the Min/Max limit pairs
	// of every control feature that is not advertised — their
	// conformance is "<feature>, [AUTO]".
	OptionalAutomaticLimits
)

// optionalAttributes are the attributes each Optional bit declares.
var optionalAttributes = []struct {
	opt   Optional
	attrs []datatype.AttributeID
}{
	{OptionalPumpStatus, []datatype.AttributeID{pumpdef.AttrPumpStatus}},
	{OptionalSpeed, []datatype.AttributeID{pumpdef.AttrSpeed}},
	{OptionalLifetimeRunningHours, []datatype.AttributeID{pumpdef.AttrLifetimeRunningHours}},
	{OptionalPower, []datatype.AttributeID{pumpdef.AttrPower}},
	{OptionalLifetimeEnergyConsumed, []datatype.AttributeID{pumpdef.AttrLifetimeEnergyConsumed}},
	{OptionalControlMode, []datatype.AttributeID{pumpdef.AttrControlMode}},
	{OptionalAutomaticLimits, []datatype.AttributeID{
		pumpdef.AttrMinConstPressure, pumpdef.AttrMaxConstPressure, pumpdef.AttrMinCompPressure, pumpdef.AttrMaxCompPressure, pumpdef.AttrMinConstSpeed,
		pumpdef.AttrMaxConstSpeed, pumpdef.AttrMinConstFlow, pumpdef.AttrMaxConstFlow, pumpdef.AttrMinConstTemp, pumpdef.AttrMaxConstTemp,
	}},
}

// OptionalFor is the Optional set that serves attrIDs: an optional
// attribute among them sets its bit (any one of the automatic limits sets
// OptionalAutomaticLimits), every other id is ignored.
func OptionalFor(attrIDs []datatype.AttributeID) Optional {
	var o Optional
	for _, a := range optionalAttributes {
		for _, id := range a.attrs {
			if slices.Contains(attrIDs, id) {
				o |= a.opt
			}
		}
	}
	return o
}

// Limits are the fixed (quality F), nullable limit attributes; nil is
// null, "if the value is invalid" (resource :35-133).
type Limits struct {
	MaxPressure      *int16
	MaxSpeed         *uint16
	MaxFlow          *uint16
	MinConstPressure *int16
	MaxConstPressure *int16
	MinCompPressure  *int16
	MaxCompPressure  *int16
	MinConstSpeed    *uint16
	MaxConstSpeed    *uint16
	MinConstFlow     *uint16
	MaxConstFlow     *uint16
	MinConstTemp     *int16
	MaxConstTemp     *int16
}

// Config carries the construction parameters for [Server].
type Config struct {
	Source   pumpdef.StateSource
	Features pumpdef.Feature
	Optional Optional
	Limits   Limits
	// Events lists the optional events the host raises through
	// [Server.Emit]; they make up EventList.
	Events []datatype.EventID
}

// Configuration errors.
var (
	ErrNoSource        = errors.New("pump: PumpConfigurationAndControl needs a StateSource")
	ErrNoControlMode   = errors.New("pump: at least one of PRSCONST, PRSCOMP, FLW, SPD and TEMP is required")
	ErrUnknownFeature  = errors.New("pump: unknown FeatureMap bits")
	ErrSetterMissing   = errors.New("pump: a writable optional attribute needs its setter on the source")
	ErrAutoLimits      = errors.New("pump: OptionalAutomaticLimits needs the AUTO feature")
	ErrUnknownEvent    = errors.New("pump: not a PumpConfigurationAndControl event")
	ErrEventUndeclared = errors.New("pump: event not declared in Config.Events")
)

// Server implements [contract.ClusterServer] for
// PumpConfigurationAndControl.
type Server struct {
	embedded cluster.DataVersionTracker
	src      pumpdef.StateSource
	cfg      Config
	inst     *specserver.Elements
	host     specserver.HostHandlers
	veto     specserver.WriteVeto

	// mu guards emitter and endpoint.
	mu       sync.Mutex
	emitter  contract.EventEmitter
	endpoint datatype.EndpointNumber
	mounted  bool // the endpoint is known ([Server.SetEndpoint])

	// admitted holds, per mode attribute, the last value the host
	// reported that the selection admits, served in place of one it does
	// not (R2-C2-wire-1553); before any, the first value of the enum the
	// selection admits.
	admitted map[datatype.AttributeID]*atomic.Uint32
}

// Compile-time assertions.
var (
	_ contract.ClusterServer                  = (*Server)(nil)
	_ contract.ClusterDataVersion             = (*Server)(nil)
	_ contract.ClusterAttributeLister         = (*Server)(nil)
	_ contract.ClusterCommandLister           = (*Server)(nil)
	_ contract.ClusterEventLister             = (*Server)(nil)
	_ contract.EventReceiver                  = (*Server)(nil)
	_ contract.ClusterAttributeWritePrivilege = (*Server)(nil)
	_ specserver.AttributeSetter              = (*Server)(nil)
	_ specserver.CommandRegistrar             = (*Server)(nil)
	_ specserver.EventEmitting                = (*Server)(nil)
	_ specserver.BeforeWriteSetter            = (*Server)(nil)
)

// NewServer validates cfg against the cluster's conformance and returns
// the server.
func NewServer(cfg Config) (*Server, error) {
	if cfg.Source == nil {
		return nil, ErrNoSource
	}
	if err := spec.CheckFeatures(pumpdef.Definition, uint32(cfg.Features)); err != nil {
		if errors.Is(err, spec.ErrUnknownFeature) {
			return nil, fmt.Errorf("%w: %w", ErrUnknownFeature, err)
		}
		return nil, fmt.Errorf("%w: %w", ErrNoControlMode, err)
	}
	if cfg.Optional&OptionalAutomaticLimits != 0 && cfg.Features&pumpdef.FeatureAutomatic == 0 {
		return nil, ErrAutoLimits
	}
	for _, req := range []struct {
		opt Optional
		ok  bool
	}{
		{OptionalControlMode, implements[pumpdef.ControlModeSetter](cfg.Source)},
		{OptionalLifetimeRunningHours, implements[pumpdef.RunningHoursSetter](cfg.Source)},
		{OptionalLifetimeEnergyConsumed, implements[pumpdef.EnergyConsumedSetter](cfg.Source)},
	} {
		if cfg.Optional&req.opt != 0 && !req.ok {
			return nil, ErrSetterMissing
		}
	}
	// The event ids first, so ErrUnknownEvent names an unknown event and
	// nothing else (R2-P6-err-1590).
	for _, id := range cfg.Events {
		if pumpdef.Definition.Event(id) == nil {
			return nil, fmt.Errorf("%w: 0x%02X", ErrUnknownEvent, id)
		}
	}
	opts := specserver.Selection{Features: uint32(cfg.Features), Events: cfg.Events}
	for _, o := range optionalAttributes {
		if cfg.Optional&o.opt != 0 {
			opts.Attributes = append(opts.Attributes, o.attrs...)
		}
	}
	inst, err := specserver.NewElements(pumpdef.Definition, opts)
	if err != nil {
		return nil, fmt.Errorf("pump: %w", err)
	}
	s := &Server{src: cfg.Source, cfg: cfg, inst: inst, admitted: map[datatype.AttributeID]*atomic.Uint32{}}
	for id, def := range modeEnums {
		s.admitted[id] = new(atomic.Uint32)
		for i := range def.Values {
			if _, err := inst.CheckValue(id, def.Values[i].Value, nil); err == nil {
				s.admitted[id].Store(uint32(def.Values[i].Value)) //nolint:gosec // an enum8 value
				break
			}
		}
	}
	return s, nil
}

func implements[T any](v any) bool {
	_, ok := v.(T)
	return ok
}

// Revision returns the cluster revision of the generated definition.
func Revision() uint16 { return pumpdef.Revision }

func (s *Server) tracker() *cluster.DataVersionTracker {
	return &s.embedded
}

// MatterClusterID returns 0x0200.
func (*Server) MatterClusterID() datatype.ClusterID { return pumpdef.ClusterID }

// MatterDataVersion implements [contract.ClusterDataVersion].
func (s *Server) MatterDataVersion() datatype.DataVersion { return s.tracker().Current() }

// MatterAttributes implements [contract.ClusterAttributeLister], in id
// order.
func (s *Server) MatterAttributes() []datatype.AttributeID { return s.inst.MatterAttributes() }

// MatterReportable lists the served attributes that move: everything
// but the fixed limits (0x0000-0x000C).
func (s *Server) MatterReportable() []datatype.AttributeID { return s.inst.MatterReportable() }

// MatterAcceptedCommands implements [contract.ClusterCommandLister]; the
// cluster has no commands.
func (s *Server) MatterAcceptedCommands() []datatype.CommandID {
	return s.inst.MatterAcceptedCommands()
}

// MatterGeneratedCommands implements [contract.ClusterCommandLister].
func (s *Server) MatterGeneratedCommands() []datatype.CommandID {
	return s.inst.MatterGeneratedCommands()
}

// MatterEvents implements [contract.ClusterEventLister]: the declared
// events, in id order.
func (s *Server) MatterEvents() []datatype.EventID { return s.inst.MatterEvents() }

// MatterInvoke rejects every command: the cluster defines none.
func (*Server) MatterInvoke(_ context.Context, cmdID datatype.CommandID, _ any) (any, error) {
	return nil, im.UnsupportedCommandf("pump: unknown command 0x%02X", cmdID)
}

// SetAttributes implements [specserver.AttributeSetter]. The values are checked
// against the attributes' types and constraints first, all or nothing;
// none is then the server's to set: the moving attributes (PumpStatus,
// the effective modes, Capacity, Speed, the lifetime counters, Power,
// OperationMode, ControlMode) are the [pumpdef.StateSource]'s — the host reports
// a change through it — and the limits are fixed by [Config.Limits].
// Each refuses with [specserver.ErrNotHeld]; an empty map changes nothing.
func (s *Server) SetAttributes(values map[datatype.AttributeID]any) error {
	ids := slices.Sorted(maps.Keys(values))
	for _, id := range ids {
		if _, err := s.inst.CheckSet(id, values[id], nil); err != nil {
			return err
		}
	}
	if len(ids) > 0 {
		return fmt.Errorf("%w: pump: attribute 0x%04X is the StateSource's or the Config's", specserver.ErrNotHeld, ids[0])
	}
	return nil
}

// Handle implements [specserver.CommandRegistrar]. The cluster defines no
// command, so every handler is refused with [specserver.ErrNotAccepted].
func (s *Server) Handle(cmdID datatype.CommandID, fn specserver.CommandHandler) error {
	return s.host.Register(s.inst, cmdID, fn)
}

// SetBeforeWrite implements [specserver.BeforeWriteSetter]: fn vetoes a
// controller's write of OperationMode, ControlMode or a lifetime counter
// after the definition's checks and before it reaches the setter, with the
// value in its stored form (a uint8 enum, a uint32 counter, nil for null).
func (s *Server) SetBeforeWrite(fn func(ctx context.Context, attrID datatype.AttributeID, value any) error) {
	s.veto.Set(fn)
}

// MatterRead resolves an attribute. Host values are held to the
// attribute on the way out: PumpStatus is masked to its defined bits, the
// nullable ranges are capped, and an OperationMode, ControlMode or their
// Effective twin the selection does not admit is logged and the last
// admitted one served instead (R2-C2-wire-1553).
func (s *Server) MatterRead(attrID datatype.AttributeID) (any, bool) {
	if v, ok := s.inst.ReadGlobal(attrID); ok {
		return v, true
	}
	if !s.inst.Serves(attrID) {
		return nil, false
	}
	if v, ok := s.readLimit(attrID); ok {
		return v, true
	}
	st := s.src.PumpState()
	switch attrID {
	case pumpdef.AttrPumpStatus:
		// A bitmap carries only its defined bits.
		return uint16(st.PumpStatus) & uint16(pumpdef.PumpStatusBitmapDef.Defined()), true //nolint:gosec // a map16's bits
	case pumpdef.AttrEffectiveOperationMode:
		return s.admit(attrID, uint8(st.EffectiveOperationMode)), true
	case pumpdef.AttrEffectiveControlMode:
		return s.admit(attrID, uint8(st.EffectiveControlMode)), true
	case pumpdef.AttrCapacity:
		return nullableInt16(st.Capacity), true
	case pumpdef.AttrSpeed:
		return nullableUint16(st.Speed), true
	case pumpdef.AttrLifetimeRunningHours:
		return nullableUint32(st.LifetimeRunningHours, maxUint24), true
	case pumpdef.AttrPower:
		return nullableUint32(st.Power, maxUint24), true
	case pumpdef.AttrLifetimeEnergyConsumed:
		return nullableUint32(st.LifetimeEnergyConsumed, maxUint32), true
	case pumpdef.AttrOperationMode:
		return s.admit(attrID, uint8(st.OperationMode)), true
	default: // AttrControlMode, the last one MatterAttributes can list
		return s.admit(attrID, uint8(st.ControlMode)), true
	}
}

// logger is the server's logger: the process default (Config carries
// none).
func (*Server) logger() *slog.Logger { return slog.Default() }

// modeEnums are the enum attributes [Server.MatterRead] holds to the
// selection on the way out.
var modeEnums = map[datatype.AttributeID]*spec.Enum{
	pumpdef.AttrEffectiveOperationMode: pumpdef.OperationModeEnumDef,
	pumpdef.AttrOperationMode:          pumpdef.OperationModeEnumDef,
	pumpdef.AttrEffectiveControlMode:   pumpdef.ControlModeEnumDef,
	pumpdef.AttrControlMode:            pumpdef.ControlModeEnumDef,
}

// admit is the host's enum value v of attrID when the selection admits
// it, remembered as the last admitted one; the last admitted one
// otherwise, with a warning (R2-C2-wire-1553).
func (s *Server) admit(attrID datatype.AttributeID, v uint8) uint8 {
	last := s.admitted[attrID]
	if _, err := s.inst.CheckValue(attrID, uint64(v), nil); err == nil {
		last.Store(uint32(v))
		return v
	}
	served := uint8(last.Load()) //nolint:gosec // a stored uint8
	s.logger().Warn("matter.pump.inbound_value_not_admitted",
		slog.Int("attribute", int(attrID)), slog.Int("value", int(v)), slog.Int("served", int(served)))
	return served
}

// signedLimits and unsignedLimits read the fixed limit attributes of
// Config.Limits, built once rather than on every read (R2-P6-bound-1591).
var (
	signedLimits = map[datatype.AttributeID]func(Limits) *int16{
		pumpdef.AttrMaxPressure:      func(l Limits) *int16 { return l.MaxPressure },
		pumpdef.AttrMinConstPressure: func(l Limits) *int16 { return l.MinConstPressure },
		pumpdef.AttrMaxConstPressure: func(l Limits) *int16 { return l.MaxConstPressure },
		pumpdef.AttrMinCompPressure:  func(l Limits) *int16 { return l.MinCompPressure },
		pumpdef.AttrMaxCompPressure:  func(l Limits) *int16 { return l.MaxCompPressure },
		pumpdef.AttrMinConstTemp:     func(l Limits) *int16 { return l.MinConstTemp },
		pumpdef.AttrMaxConstTemp:     func(l Limits) *int16 { return l.MaxConstTemp },
	}
	unsignedLimits = map[datatype.AttributeID]func(Limits) *uint16{
		pumpdef.AttrMaxSpeed:      func(l Limits) *uint16 { return l.MaxSpeed },
		pumpdef.AttrMaxFlow:       func(l Limits) *uint16 { return l.MaxFlow },
		pumpdef.AttrMinConstSpeed: func(l Limits) *uint16 { return l.MinConstSpeed },
		pumpdef.AttrMaxConstSpeed: func(l Limits) *uint16 { return l.MaxConstSpeed },
		pumpdef.AttrMinConstFlow:  func(l Limits) *uint16 { return l.MinConstFlow },
		pumpdef.AttrMaxConstFlow:  func(l Limits) *uint16 { return l.MaxConstFlow },
	}
)

// readLimit answers the fixed limit attributes from Config.Limits.
func (s *Server) readLimit(attrID datatype.AttributeID) (any, bool) {
	if get, ok := signedLimits[attrID]; ok {
		v := get(s.cfg.Limits)
		// A numeric lower bound ("min -27315" on the temperature limits).
		if b := pumpdef.Definition.Attribute(attrID).Constraint.Min; b.IsInt() && v != nil && int64(*v) < b.Int {
			floor := int16(b.Int) //nolint:gosec // an int16 attribute's own bound
			v = &floor
		}
		return nullableInt16(v), true
	}
	if get, ok := unsignedLimits[attrID]; ok {
		return nullableUint16(get(s.cfg.Limits)), true
	}
	return nil, false
}

// Nullable widths: the null of a nullable int16 is -32768, of a uint16
// 0xFFFF, of a uint24 0xFFFFFF and of a uint32 0xFFFFFFFF, so a real
// value is held one step inside each.
const (
	maxUint24 uint32 = 0xFFFFFE
	maxUint32 uint32 = 0xFFFFFFFE
)

func nullableInt16(v *int16) any {
	if v == nil {
		return nil
	}
	return max(*v, -32767)
}

func nullableUint16(v *uint16) any {
	if v == nil {
		return nil
	}
	return min(*v, 0xFFFE)
}

func nullableUint32(v *uint32, ceiling uint32) any {
	if v == nil {
		return nil
	}
	return min(*v, ceiling)
}

// MatterWrite applies one of the four writable attributes (access
// "RW VM"). The definition checks the write — served, writable, a
// supported enum value or a value inside the nullable range — and the
// setter the host implements applies it.
func (s *Server) MatterWrite(ctx context.Context, attrID datatype.AttributeID, value any) error {
	_, err := s.MatterWriteChanged(ctx, attrID, value)
	return err
}

// MatterWriteChanged implements [contract.ChangeReportingWriter]: the
// write of [Server.MatterWrite], changed when it reached the host's
// setter. The written value, checked and in its stored form, is compared
// with the one the host's state holds before the host is called: an equal
// value reaches no setter and answers unchanged; a different one is
// applied and answers changed, advancing the server's own version once,
// whatever the host's state reads when the setter returns. A host's
// setter is therefore called only for a value that differs from what its
// state read. matter.js notes a change, and runs a reactor, only for a
// value that differs from the held one
// (packages/node/src/behavior/state/managed/Datasource.ts:1476-1492 at
// db021da0, #noteIfChanged); its PumpConfigurationAndControlServer adds
// no behaviour to a write (packages/node/src/behaviors/
// pump-configuration-and-control/PumpConfigurationAndControlServer.ts:18).
func (s *Server) MatterWriteChanged(ctx context.Context, attrID datatype.AttributeID, value any) (bool, error) {
	v, err := s.inst.ValidateWrite(attrID, value, nil)
	if err != nil {
		return false, err
	}
	// The held value reaches no veto: the host's veto hears a change only
	// ([specserver.WriteVeto.Check]).
	if heldEquals(s.src.PumpState(), attrID, v) {
		return false, nil
	}
	if err := s.veto.Check(ctx, attrID, spec.Stored(pumpdef.Definition.Attribute(attrID).Type, v)); err != nil {
		return false, err
	}
	n, _ := v.(uint64) // an enum8 or a counter per ValidateWrite; nil for null
	switch attrID {
	case pumpdef.AttrOperationMode:
		err = s.src.SetOperationMode(ctx, pumpdef.OperationModeEnum(n)) //nolint:gosec // an enum8 per ValidateWrite
	case pumpdef.AttrControlMode:
		setter, _ := s.src.(pumpdef.ControlModeSetter)               // guaranteed by NewServer
		err = setter.SetControlMode(ctx, pumpdef.ControlModeEnum(n)) //nolint:gosec // an enum8 per ValidateWrite
	case pumpdef.AttrLifetimeRunningHours:
		setter, _ := s.src.(pumpdef.RunningHoursSetter) // guaranteed by NewServer
		err = setter.SetLifetimeRunningHours(ctx, counter(v))
	default: // AttrLifetimeEnergyConsumed, the last writable attribute
		setter, _ := s.src.(pumpdef.EnergyConsumedSetter) // guaranteed by NewServer
		err = setter.SetLifetimeEnergyConsumed(ctx, counter(v))
	}
	if err != nil {
		return false, fmt.Errorf("pump: attribute 0x%04X write: %w", attrID, err)
	}
	s.tracker().Bump()
	return true, nil
}

// heldEquals reports whether st holds v, a validated value of the
// writable attribute attrID, already: the mode as its enum, a lifetime
// counter by value (null as null).
func heldEquals(st pumpdef.State, attrID datatype.AttributeID, v any) bool {
	n, _ := v.(uint64)
	switch attrID {
	case pumpdef.AttrOperationMode:
		return uint64(st.OperationMode) == n
	case pumpdef.AttrControlMode:
		return uint64(st.ControlMode) == n
	case pumpdef.AttrLifetimeRunningHours:
		return sameCounter(st.LifetimeRunningHours, counter(v))
	default: // AttrLifetimeEnergyConsumed, the last writable attribute
		return sameCounter(st.LifetimeEnergyConsumed, counter(v))
	}
}

// sameCounter reports whether two nullable counters are the same value.
func sameCounter(a, b *uint32) bool {
	return (a == nil) == (b == nil) && (a == nil || *a == *b)
}

// counter is a validated nullable lifetime counter: nil for null.
func counter(v any) *uint32 {
	n, ok := v.(uint64)
	if !ok {
		return nil
	}
	c := uint32(n) //nolint:gosec // ≤ the uint32 null-less range per ValidateWrite
	return &c
}

// MinWritePrivilege implements [contract.ClusterAttributeWritePrivilege]:
// every writable attribute of the cluster is "RW VM", written with
// Manage.
func (s *Server) MinWritePrivilege(attrID datatype.AttributeID) uint8 {
	return s.inst.MinWritePrivilege(attrID)
}

// SupportsOperationMode reports whether the configuration offers m:
// Normal always, Minimum and Maximum with SPD, Local with LOCAL.
func (s *Server) SupportsOperationMode(m pumpdef.OperationModeEnum) bool {
	return s.inst.EnumSupported(pumpdef.OperationModeEnumDef, uint64(m))
}

// SupportsControlMode reports whether the configuration offers m, each
// value gated on its feature.
func (s *Server) SupportsControlMode(m pumpdef.ControlModeEnum) bool {
	return s.inst.EnumSupported(pumpdef.ControlModeEnumDef, uint64(m))
}

// SetMatterEventEmitter implements [contract.EventReceiver].
func (s *Server) SetMatterEventEmitter(emitter contract.EventEmitter) {
	s.mu.Lock()
	s.emitter = emitter
	s.mu.Unlock()
}

// SetEndpoint stamps the endpoint the server is mounted on (the bridge
// calls it at assembly); [Server.Endpoint] reads it back.
func (s *Server) SetEndpoint(endpoint datatype.EndpointNumber) {
	s.mu.Lock()
	s.endpoint, s.mounted = endpoint, true
	s.mu.Unlock()
}

// EmitEvent emits eventID on the endpoint the server is mounted on — the
// call the typed Record<Event> makes — at the priority matter.js declares
// for it. Every alarm event of the cluster is fieldless: whatever data
// carries, the event's generated payload (an empty structure) is sent. An event not in Config.Events is refused
// ([ErrEventUndeclared]), so EventList never under-reports what the server
// sends; one while the server is not in the topology (no endpoint or no
// emitter) is [specserver.ErrNotMounted].
func (s *Server) EmitEvent(eventID datatype.EventID, _ any) error {
	if !s.inst.Emits(eventID) {
		return fmt.Errorf("%w: %w: 0x%02X", ErrEventUndeclared, specserver.ErrNotEmitted, eventID)
	}
	s.mu.Lock()
	endpoint, emitter, mounted := s.endpoint, s.emitter, s.mounted
	s.mu.Unlock()
	if !mounted || emitter == nil {
		return fmt.Errorf("%w: PumpConfigurationAndControl event 0x%02X", specserver.ErrNotMounted, eventID)
	}
	emitter.MatterEmitEvent(endpoint, pumpdef.ClusterID, eventID, eventPayloads[eventID], s.inst.EventPriority(eventID))
	return nil
}

// Endpoint returns the endpoint the server is mounted on, as stamped by
// [Server.SetEndpoint]; 0 before the bridge assembled it.
func (s *Server) Endpoint() datatype.EndpointNumber {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.endpoint
}

// OnMatterValueChanged implements [contract.ChangeNotifier] over the
// StateSource's: a change the host reports there moves the server's data
// version, then cb runs — the bridge hears a pull server's change through
// it. A StateSource that notifies nothing never calls cb.
func (s *Server) OnMatterValueChanged(cb func()) (unsubscribe func()) {
	n, ok := s.src.(contract.ChangeNotifier)
	if !ok || n == nil {
		return func() {}
	}
	return n.OnMatterValueChanged(func() {
		s.tracker().Bump()
		if cb != nil {
			cb()
		}
	})
}

// eventPayloads are the generated payloads of the cluster's events, all
// fieldless (an empty structure on the wire).
var eventPayloads = map[datatype.EventID]spec.Encodable{
	pumpdef.EventSupplyVoltageLow:          pumpdef.SupplyVoltageLowEvent{},
	pumpdef.EventSupplyVoltageHigh:         pumpdef.SupplyVoltageHighEvent{},
	pumpdef.EventPowerMissingPhase:         pumpdef.PowerMissingPhaseEvent{},
	pumpdef.EventSystemPressureLow:         pumpdef.SystemPressureLowEvent{},
	pumpdef.EventSystemPressureHigh:        pumpdef.SystemPressureHighEvent{},
	pumpdef.EventDryRunning:                pumpdef.DryRunningEvent{},
	pumpdef.EventMotorTemperatureHigh:      pumpdef.MotorTemperatureHighEvent{},
	pumpdef.EventPumpMotorFatalFailure:     pumpdef.PumpMotorFatalFailureEvent{},
	pumpdef.EventElectronicTemperatureHigh: pumpdef.ElectronicTemperatureHighEvent{},
	pumpdef.EventPumpBlocked:               pumpdef.PumpBlockedEvent{},
	pumpdef.EventSensorFailure:             pumpdef.SensorFailureEvent{},
	pumpdef.EventElectronicNonFatalFailure: pumpdef.ElectronicNonFatalFailureEvent{},
	pumpdef.EventElectronicFatalFailure:    pumpdef.ElectronicFatalFailureEvent{},
	pumpdef.EventGeneralFault:              pumpdef.GeneralFaultEvent{},
	pumpdef.EventLeakage:                   pumpdef.LeakageEvent{},
	pumpdef.EventAirDetection:              pumpdef.AirDetectionEvent{},
	pumpdef.EventTurbineOperation:          pumpdef.TurbineOperationEvent{},
}
