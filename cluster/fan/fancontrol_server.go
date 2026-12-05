// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

// Package fan contains the Matter FanControl cluster server (0x0202), the
// mandatory application cluster of the Fan (0x002B), AirPurifier (0x002D)
// and ExtractorHood (0x007A) device types.
//
// The server owns no fan state. The host reports its fan as one [fanState]
// snapshot and applies changes through [source.ApplyFanSettings];
// the server validates every write against the cluster's constraints and
// resolves the coupling between FanMode, PercentSetting and SpeedSetting
// before the host sees it, so a host receives one consistent [settings]
// per write instead of having to re-derive the rules.
//
// What matter.js does, and what this package adds. matter.js
// FanControlServer
// (packages/node/src/behaviors/fan-control/FanControlServer.ts:13-19)
// only defaults FanMode to Off in initialize(); the generated behavior
// validates types, enum members and the "max 100" / "max speedMax"
// constraints, and everything else is the application's. The coupling
// rules are specification text — matter.js carries it in
// packages/model/src/standard/resources/fan-control.resource.ts — and
// they are the same for every fan, so they live here; notes/parity/by_design.md
// records the addition and its sources. The Percent Rules (§4.4.6.3.1)
// and Speed Rules (§4.4.6.6.1) the resource refers to are not in the
// matter.js tree; the two formulas used for them are the ones
// connectedhomeip's FanControlCluster applies
// (src/app/clusters/fan-control-server/FanControlCluster.cpp:197, :224
// at 6170af84).
//
// The cluster's identity is the generated definition (cluster/spec/
// fancontrol, ADR 0013): ids, revision, the enums and bitmaps, the
// FanModeSequence / Auto pairing ("[!AUT].a" / "[AUT].b"), the attribute
// and command lists, the write privileges and every write check but
// FanMode's — the definition refuses the deprecated On and Smart, which
// this server maps the way connectedhomeip does. Step keeps its
// hand-written decoder: [clusterwire.FanStepRequest] is what a [Stepper]
// host receives.
package fan

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sync/atomic"

	"thingfabric.dev/go-fabric/cluster"
	"thingfabric.dev/go-fabric/cluster/spec"
	fandef "thingfabric.dev/go-fabric/cluster/spec/fancontrol"
	"thingfabric.dev/go-fabric/cluster/specserver"
	clusterwire "thingfabric.dev/go-fabric/cluster/wire"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
)

// ClusterID is the FanControl cluster id.
const ClusterID = fandef.ClusterID

// Device types that mandate FanControl (schema/devicetypes.go, from
// matter.js fan.element.ts, air-purifier.element.ts,
// extractor-hood.element.ts).
const (
	DeviceTypeFan           datatype.DeviceTypeID = 0x002B
	DeviceTypeAirPurifier   datatype.DeviceTypeID = 0x002D
	DeviceTypeExtractorHood datatype.DeviceTypeID = 0x007A
)

// Attribute ids (fan-control.element.ts:32-67).
const (
	AttrFanMode          = fandef.AttrFanMode          // M, RW VO
	AttrFanModeSequence  = fandef.AttrFanModeSequence  // M, fixed
	AttrPercentSetting   = fandef.AttrPercentSetting   // M, RW VO, nullable, max 100
	AttrPercentCurrent   = fandef.AttrPercentCurrent   // M, max 100
	AttrSpeedMax         = fandef.AttrSpeedMax         // SPD, fixed, 1 to 100
	AttrSpeedSetting     = fandef.AttrSpeedSetting     // SPD, RW VO, nullable, max speedMax
	AttrSpeedCurrent     = fandef.AttrSpeedCurrent     // SPD, max speedMax
	AttrRockSupport      = fandef.AttrRockSupport      // RCK, fixed, min 1
	AttrRockSetting      = fandef.AttrRockSetting      // RCK, RW VO
	AttrWindSupport      = fandef.AttrWindSupport      // WND, fixed, min 1
	AttrWindSetting      = fandef.AttrWindSetting      // WND, RW VO
	AttrAirflowDirection = fandef.AttrAirflowDirection // DIR, RW VO
)

// CmdStep is the Step command (STEP feature).
const CmdStep = fandef.CmdStep

// Feature is a FanControl FeatureMap bit (fan-control.element.ts:22-30).
type Feature = fandef.Feature

// FeatureMap bits; all six are conformance "O".
const (
	FeatureMultiSpeed       = fandef.FeatureMultiSpeed       // SPD
	FeatureAuto             = fandef.FeatureAuto             // AUT
	FeatureRocking          = fandef.FeatureRocking          // RCK
	FeatureWind             = fandef.FeatureWind             // WND
	FeatureStep             = fandef.FeatureStep             // STEP
	FeatureAirflowDirection = fandef.FeatureAirflowDirection // DIR
)

// FanMode is the FanModeEnum (fan-control.element.ts:99-108).
//
//nolint:revive // FanMode mirrors the Matter FanModeEnum and the FanMode attribute verbatim.
type FanMode = fandef.FanModeEnum

// FanModeEnum values. On and Smart are deprecated (conformance "D").
const (
	FanModeOff    = fandef.FanModeOff
	FanModeLow    = fandef.FanModeLow
	FanModeMedium = fandef.FanModeMedium
	FanModeHigh   = fandef.FanModeHigh
	FanModeOn     = fandef.FanModeOn
	FanModeAuto   = fandef.FanModeAuto
	FanModeSmart  = fandef.FanModeSmart
)

// Sequence is the FanModeSequenceEnum (fan-control.element.ts:110-118).
type Sequence = fandef.FanModeSequenceEnum

// FanModeSequenceEnum values. The three without Auto carry "[!AUT].a",
// the three with it "[AUT].b".
const (
	SequenceOffLowMedHigh     = fandef.FanModeSequenceOffLowMedHigh
	SequenceOffLowHigh        = fandef.FanModeSequenceOffLowHigh
	SequenceOffLowMedHighAuto = fandef.FanModeSequenceOffLowMedHighAuto
	SequenceOffLowHighAuto    = fandef.FanModeSequenceOffLowHighAuto
	SequenceOffHighAuto       = fandef.FanModeSequenceOffHighAuto
	SequenceOffHigh           = fandef.FanModeSequenceOffHigh
)

// RockBitmap is the RockBitmap (fan-control.element.ts:76-81).
type RockBitmap = fandef.RockBitmap

// RockBitmap bits.
const (
	RockLeftRight = fandef.RockRockLeftRight
	RockUpDown    = fandef.RockRockUpDown
	RockRound     = fandef.RockRockRound
)

// WindBitmap is the WindBitmap (fan-control.element.ts:83-87).
type WindBitmap = fandef.WindBitmap

// WindBitmap bits.
const (
	WindSleep   = fandef.WindSleepWind
	WindNatural = fandef.WindNaturalWind
)

// AirflowDirection is the AirflowDirectionEnum
// (fan-control.element.ts:93-97).
type AirflowDirection = fandef.AirflowDirectionEnum

// AirflowDirectionEnum values.
const (
	AirflowForward = fandef.AirflowDirectionForward
	AirflowReverse = fandef.AirflowDirectionReverse
)

// StepDirectionEnum values, as the uint8 [clusterwire.FanStepRequest]
// carries.
const (
	StepIncrease = uint8(fandef.StepDirectionIncrease)
	StepDecrease = uint8(fandef.StepDirectionDecrease)
)

// fanState is one observation of the host's fan.
type fanState struct {
	FanMode FanMode
	// PercentSetting is nil for null — the value FanMode Auto requires
	// (resource :82-84).
	PercentSetting *uint8
	PercentCurrent uint8
	// SpeedSetting is nil for null; read only with MultiSpeed.
	SpeedSetting     *uint8
	SpeedCurrent     uint8
	RockSetting      RockBitmap
	WindSetting      WindBitmap
	AirflowDirection AirflowDirection
}

// setting is a resolved PercentSetting or SpeedSetting: a value, or the
// attribute's null.
type setting struct {
	Null  bool
	Value uint8
}

// settings is what one FanMode, PercentSetting or SpeedSetting write — or
// one Step — resolves to under the coupling rules. A nil field is one
// the rules do not determine: the device's own mapping decides it, and
// the host reports the outcome in its next [fanState].
//
//   - FanMode Off   → PercentSetting 0, SpeedSetting 0.
//   - FanMode Auto  → PercentSetting null, SpeedSetting null
//     (resource :82-84, :120-122).
//   - FanMode Low / Medium / High → both nil: which percentage a mode
//     means is the manufacturer's.
//   - PercentSetting p → SpeedSetting ceil(SpeedMax × p / 100); FanMode
//     Off when p is 0, nil otherwise.
//   - SpeedSetting s → PercentSetting floor(s × 100 / SpeedMax); FanMode
//     Off when s is 0, nil otherwise.
type settings struct {
	FanMode        *FanMode
	PercentSetting *setting
	// SpeedSetting is always nil without MultiSpeed.
	SpeedSetting *setting
}

// StateSource is the host port in the generated types
// (fancontroldef.StateSource): FanState is read on every attribute read
// and must not block on the device; ApplyFanSettings carries every
// change a controller's write or a Step resolved to as a Patch — the
// fields the coupling rules determine, a null setting in Null, the rock,
// wind and airflow settings too.
//
// A host that cannot honour a change in the fan's current state returns
// [ErrInvalidInState] (or an error wrapping it): the specification's
// answer for "the fan is not in a state where this attribute can be
// changed to the requested value" (resource :53-55, :87-88, :126-128).
//
// A controller's write reaches ApplyFanSettings (or the Rock, Wind and
// Airflow setters) only when the written value differs from the one
// FanState reads at that moment; a write of the held value reaches no
// setter. A write that reaches a setter counts as a change — its
// DataVersion advances and it is reported — whether or not FanState
// shows it when the setter returns, so a host may apply it later.
type StateSource = fandef.StateSource

// source is the port the server drives internally (port.go carries a
// StateSource over to it).
type source interface {
	FanState() fanState
	ApplyFanSettings(ctx context.Context, s settings) error
}

// rockSetter applies a RockSetting write; required with Rocking.
type rockSetter interface {
	SetRockSetting(ctx context.Context, rock RockBitmap) error
}

// windSetter applies a WindSetting write; required with Wind.
type windSetter interface {
	SetWindSetting(ctx context.Context, wind WindBitmap) error
}

// airflowSetter applies an AirflowDirection write; required with
// AirflowDirection.
type airflowSetter interface {
	SetAirflowDirection(ctx context.Context, dir AirflowDirection) error
}

// Stepper is the optional capability that takes the Step command over
// entirely. How a step maps onto the speed-oriented attributes "is
// implementation specific" (resource :214-215); a host with its own
// idea implements Stepper, and one without gets the server's default
// (see [Server.MatterInvoke]). It takes the generated request
// (fancontroldef.StepRequest), what fancontroldef.Declare's Stepper is.
type Stepper = fandef.Stepper

// Config carries the construction parameters for [Server].
type Config struct {
	// Source is the fan: its fanState, and a Patch for every setting a
	// controller's write or a Step resolves to — what fancontroldef.Declare
	// carries.
	Source StateSource
	// Stepper takes the Step command over; nil steps by the server's own
	// rule.
	Stepper  Stepper
	Features Feature
	// Sequence is FanModeSequence (fixed). It must be one of the three
	// sequences with Auto when FeatureAuto is set and one of the three
	// without it otherwise.
	Sequence Sequence
	// SpeedMax is required with MultiSpeed, 1 to 100.
	SpeedMax uint8
	// RockSupport is required with Rocking: at least one bit.
	RockSupport RockBitmap
	// WindSupport is required with Wind: at least one bit.
	WindSupport WindBitmap
	// DeviceType, when set, is checked against the device type's own
	// restrictions on the cluster: ExtractorHood excludes RCK, WND and
	// DIR (extractor-hood.element.ts).
	DeviceType datatype.DeviceTypeID
}

// Configuration errors.
var (
	ErrNoSource          = errors.New("fan: FanControl needs a source")
	ErrUnknownFeature    = errors.New("fan: unknown FeatureMap bits")
	ErrSequence          = errors.New("fan: FanModeSequence does not match the Auto feature")
	ErrSpeedMax          = errors.New("fan: MultiSpeed needs SpeedMax 1 to 100")
	ErrRockSupport       = errors.New("fan: Rocking needs a RockSupport with at least one known bit")
	ErrWindSupport       = errors.New("fan: Wind needs a WindSupport with at least one known bit")
	ErrDeviceTypeFeature = errors.New("fan: the device type excludes a configured feature")
)

// ErrInvalidInState is what a host returns when the fan cannot take a
// change in its current state; it reaches the controller as
// INVALID_IN_STATE.
var ErrInvalidInState error = statusError{im.StatusInvalidInState, "fan: not in a state where the change can be applied"}

// Server implements [contract.ClusterServer] for FanControl.
type Server struct {
	embedded cluster.DataVersionTracker
	src      source
	cfg      Config
	inst     *specserver.Elements
	host     specserver.HostHandlers
	events   specserver.Events
	veto     specserver.WriteVeto

	// fanMode and airflow are the last FanMode and AirflowDirection the
	// host reported that the selection admits, served in place of one it
	// does not (R2-P6-wire-1564); zero is Off and Forward, both mandatory.
	fanMode, airflow atomic.Uint32
}

// Compile-time assertions.
var (
	_ contract.ClusterServer          = (*Server)(nil)
	_ contract.ClusterDataVersion     = (*Server)(nil)
	_ contract.ClusterAttributeLister = (*Server)(nil)
	_ contract.ClusterCommandLister   = (*Server)(nil)
	_ contract.EventReceiver          = (*Server)(nil)
	_ specserver.AttributeSetter      = (*Server)(nil)
	_ specserver.CommandRegistrar     = (*Server)(nil)
	_ specserver.EventEmitting        = (*Server)(nil)
	_ specserver.BeforeWriteSetter    = (*Server)(nil)
)

// NewServer validates cfg against the cluster's conformance and
// constraints and returns the server.
func NewServer(cfg Config) (*Server, error) {
	if cfg.Source == nil {
		return nil, ErrNoSource
	}
	if err := spec.CheckFeatures(fandef.Definition, uint32(cfg.Features)); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrUnknownFeature, err)
	}
	// FanModeSequenceEnum: the three sequences without Auto are
	// "[!AUT].a", the three with it "[AUT].b".
	if !spec.EnumSupported(fandef.FanModeSequenceEnumDef, uint64(cfg.Sequence), spec.Context(fandef.Definition, uint32(cfg.Features))) {
		return nil, fmt.Errorf("%w: sequence %d", ErrSequence, cfg.Sequence)
	}
	if cfg.Features&FeatureMultiSpeed != 0 && (cfg.SpeedMax < 1 || cfg.SpeedMax > 100) {
		return nil, ErrSpeedMax
	}
	if cfg.Features&FeatureRocking != 0 {
		if cfg.RockSupport == 0 || uint64(cfg.RockSupport)&^fandef.RockBitmapDef.Defined() != 0 {
			return nil, ErrRockSupport
		}
	}
	if cfg.Features&FeatureWind != 0 {
		if cfg.WindSupport == 0 || uint64(cfg.WindSupport)&^fandef.WindBitmapDef.Defined() != 0 {
			return nil, ErrWindSupport
		}
	}
	if cfg.DeviceType == DeviceTypeExtractorHood && cfg.Features&(FeatureRocking|FeatureWind|FeatureAirflowDirection) != 0 {
		return nil, ErrDeviceTypeFeature
	}
	// Without declared optionals the feature check above is the only
	// refusal New can make.
	inst, _ := specserver.NewElements(fandef.Definition, specserver.Selection{Features: uint32(cfg.Features)})
	return &Server{src: sourceOf(cfg.Source, cfg.Stepper), cfg: cfg, inst: inst}, nil
}

// Revision returns the cluster revision of the generated definition.
func Revision() uint16 { return fandef.Revision }

func (s *Server) tracker() *cluster.DataVersionTracker {
	return &s.embedded
}

func (s *Server) has(f Feature) bool { return s.cfg.Features&f != 0 }

// MatterClusterID returns 0x0202.
func (*Server) MatterClusterID() datatype.ClusterID { return ClusterID }

// MatterDataVersion implements [contract.ClusterDataVersion].
func (s *Server) MatterDataVersion() datatype.DataVersion { return s.tracker().Current() }

// MatterAttributes implements [contract.ClusterAttributeLister]: the four
// mandatory attributes and those of each advertised feature, in id order.
func (s *Server) MatterAttributes() []datatype.AttributeID { return s.inst.MatterAttributes() }

// MatterReportable lists the served attributes that move; the fixed ones
// (FanModeSequence, SpeedMax, RockSupport, WindSupport — quality F) are
// left out.
func (s *Server) MatterReportable() []datatype.AttributeID { return s.inst.MatterReportable() }

// MatterAcceptedCommands implements [contract.ClusterCommandLister].
func (s *Server) MatterAcceptedCommands() []datatype.CommandID {
	return s.inst.MatterAcceptedCommands()
}

// MatterGeneratedCommands implements [contract.ClusterCommandLister]; Step
// answers with a status.
func (s *Server) MatterGeneratedCommands() []datatype.CommandID {
	return s.inst.MatterGeneratedCommands()
}

// MinWritePrivilege implements [contract.ClusterAttributeWritePrivilege]:
// every writable attribute is "RW VO".
func (s *Server) MinWritePrivilege(attrID datatype.AttributeID) uint8 {
	return s.inst.MinWritePrivilege(attrID)
}

// MatterRead resolves an attribute. Host values are held to the
// attribute constraints on the way out, so a device reporting 120 % or a
// speed above SpeedMax cannot put a constraint violation on the wire: the
// percentages and speeds are clamped, RockSetting and WindSetting masked
// to the Support bitmaps, and a FanMode or AirflowDirection the selection
// does not admit (a value outside the enum, Auto without the Auto
// feature) is logged and the last admitted one served instead — Off and
// Forward before the host reported one (R2-P6-wire-1564).
func (s *Server) MatterRead(attrID datatype.AttributeID) (any, bool) {
	if v, ok := s.inst.ReadGlobal(attrID); ok {
		return v, true
	}
	if !s.inst.Serves(attrID) {
		return nil, false
	}
	st := s.src.FanState()
	switch attrID {
	case AttrFanMode:
		return s.admitted(AttrFanMode, uint8(st.FanMode), &s.fanMode), true
	case AttrFanModeSequence:
		return uint8(s.cfg.Sequence), true
	case AttrPercentSetting:
		return nullableCapped(st.PercentSetting, 100)
	case AttrPercentCurrent:
		return min(st.PercentCurrent, 100), true
	case AttrSpeedMax:
		return s.cfg.SpeedMax, true
	case AttrSpeedSetting:
		return nullableCapped(st.SpeedSetting, s.cfg.SpeedMax)
	case AttrSpeedCurrent:
		return min(st.SpeedCurrent, s.cfg.SpeedMax), true
	case AttrRockSupport:
		return uint8(s.cfg.RockSupport), true
	case AttrRockSetting:
		return uint8(st.RockSetting & s.cfg.RockSupport), true
	case AttrWindSupport:
		return uint8(s.cfg.WindSupport), true
	case AttrWindSetting:
		return uint8(st.WindSetting & s.cfg.WindSupport), true
	default: // AttrAirflowDirection, the last one MatterAttributes can list
		return s.admitted(AttrAirflowDirection, uint8(st.AirflowDirection), &s.airflow), true
	}
}

// logger is the server's logger: the process default (Config carries
// none).
func (*Server) logger() *slog.Logger { return slog.Default() }

// admitted is the host's enum value v of attrID when the selection admits
// it, remembered in last; the last admitted one otherwise, with a warning.
func (s *Server) admitted(attrID datatype.AttributeID, v uint8, last *atomic.Uint32) uint8 {
	if _, err := s.inst.CheckValue(attrID, uint64(v), nil); err == nil {
		last.Store(uint32(v))
		return v
	}
	served := uint8(last.Load()) //nolint:gosec // a stored uint8
	s.logger().Warn("matter.fancontrol.inbound_value_not_admitted",
		slog.Int("attribute", int(attrID)), slog.Int("value", int(v)), slog.Int("served", int(served)))
	return served
}

func nullableCapped(v *uint8, ceiling uint8) (any, bool) {
	if v == nil {
		return nil, true
	}
	return min(*v, ceiling), true
}

// MatterWrite applies a write to one of the six writable attributes
// (access "RW VO"). The definition checks every write but FanMode's —
// served, writable, the type, "max 100", "max speedMax", the defined bits
// of RockBitmap / WindBitmap, the AirflowDirectionEnum values; the rules
// beyond it (FanMode's deprecated values and sequence, the Support masks,
// the coupling) are the server's. A value equal to the one the host holds
// reaches no setter and leaves the DataVersion, as a null PercentSetting
// or SpeedSetting does; any other value reaches the host's setter and
// advances it once ([Server.MatterWriteChanged]).
func (s *Server) MatterWrite(ctx context.Context, attrID datatype.AttributeID, value any) error {
	_, err := s.MatterWriteChanged(ctx, attrID, value)
	return err
}

// MatterWriteChanged implements [contract.ChangeReportingWriter]: the
// write of [Server.MatterWrite], changed when it reached the host's
// setter. The written value, checked and resolved, is compared with the
// one the host's state holds before the host is called: an equal value
// reaches no setter and answers unchanged; a different one is applied and
// answers changed, advancing the server's own version once, whatever the
// host's state reads when the setter returns — a host that applies a
// write later is judged by what was written, and a host's own change
// around the write is never undone by a write that answers unchanged. A
// host's setter is therefore called only for a value that differs from
// what its state read. matter.js notes a change, and runs a reactor, only
// for a value that differs from the held one
// (packages/node/src/behavior/state/managed/Datasource.ts:1476-1492 at
// db021da0, #noteIfChanged); its FanControlServer adds no behaviour to a
// write (packages/node/src/behaviors/fan-control/FanControlServer.ts:13-19).
func (s *Server) MatterWriteChanged(ctx context.Context, attrID datatype.AttributeID, value any) (bool, error) {
	changed, err := s.MatterWriteCommit(ctx, attrID, value)
	return len(changed) > 0, err
}

// MatterWriteCommit implements [contract.ChangeNamingWriter]: the write of
// [Server.MatterWriteChanged], and the attributes it changed — the written
// one when it reached the host, and each sibling the coupling rules hand
// the host with it (PercentSetting, SpeedSetting, FanMode) whose value
// differs from the one the host's state held before the write; none for
// the held value. The version advances once for the whole list. Mirrors
// matter.js: a commit names a property only when its value differs and
// advances once (packages/node/src/behavior/state/managed/Datasource.ts:1476-1481,
// :1456-1457, the list handed on at :1319, at db021da0); the sibling
// movement itself is connectedhomeip's (percentSettings, speedSettings;
// F-db021da0-57).
func (s *Server) MatterWriteCommit(ctx context.Context, attrID datatype.AttributeID, value any) ([]datatype.AttributeID, error) {
	before := s.src.FanState()
	var (
		set    settings
		stored bool
		err    error
	)
	if attrID == AttrFanMode {
		set, stored, err = s.writeFanMode(ctx, value)
	} else {
		set, stored, err = s.writeChecked(ctx, attrID, value)
	}
	if err != nil || !stored {
		return nil, err
	}
	changed := []datatype.AttributeID{attrID}
	name := func(id datatype.AttributeID, moved bool) {
		if moved && id != attrID {
			changed = append(changed, id)
		}
	}
	name(AttrFanMode, set.FanMode != nil && *set.FanMode != before.FanMode)
	name(AttrPercentSetting, set.PercentSetting != nil && !set.PercentSetting.equals(before.PercentSetting))
	name(AttrSpeedSetting, set.SpeedSetting != nil && !set.SpeedSetting.equals(before.SpeedSetting))
	s.tracker().Bump()
	return changed, nil
}

// equals reports whether the resolved setting is the held value (nil for
// null).
func (v *setting) equals(held *uint8) bool {
	if v.Null || held == nil {
		return v.Null == (held == nil)
	}
	return v.Value == *held
}

// writeChecked applies a write the definition has checked; stored reports
// whether it reached the host — a value equal to the held one does not —
// and set what a PercentSetting or SpeedSetting write handed it.
func (s *Server) writeChecked(ctx context.Context, attrID datatype.AttributeID, value any) (set settings, stored bool, err error) {
	v, err := s.inst.ValidateWrite(attrID, value, s.peer)
	if err != nil {
		return settings{}, false, err
	}
	// The host's veto hears a change only: each case below compares with
	// the held value first ([specserver.WriteVeto.Check]).
	veto := func() error {
		return s.veto.Check(ctx, attrID, spec.Stored(fandef.Definition.Attribute(attrID).Type, v))
	}
	n, isNum := v.(uint64) // per ValidateWrite: nil only for a nullable null
	switch attrID {
	case AttrPercentSetting:
		if !isNum {
			return settings{}, false, nil // null: "the attribute value shall NOT change" (resource :86-87)
		}
		if held := s.src.FanState().PercentSetting; held != nil && uint64(*held) == n {
			return settings{}, false, nil
		}
		if err := veto(); err != nil {
			return settings{}, false, err
		}
		set = s.percentSettings(uint8(n)) //nolint:gosec // ≤ 100 per ValidateWrite
		return set, true, s.apply(ctx, "PercentSetting write", set)
	case AttrSpeedSetting:
		if !isNum {
			return settings{}, false, nil // null, as PercentSetting
		}
		if held := s.src.FanState().SpeedSetting; held != nil && uint64(*held) == n {
			return settings{}, false, nil
		}
		if err := veto(); err != nil {
			return settings{}, false, err
		}
		set = s.speedSettings(uint8(n)) //nolint:gosec // ≤ SpeedMax per ValidateWrite
		return set, true, s.apply(ctx, "SpeedSetting write", set)
	case AttrRockSetting:
		stored, err = s.writeRockSetting(ctx, RockBitmap(n), veto) //nolint:gosec // a map8 per ValidateWrite
		return settings{}, stored, err
	case AttrWindSetting:
		stored, err = s.writeWindSetting(ctx, WindBitmap(n), veto) //nolint:gosec // a map8 per ValidateWrite
		return settings{}, stored, err
	default: // AttrAirflowDirection, the last writable attribute
		dir := AirflowDirection(n) //nolint:gosec // an enum8 per ValidateWrite
		if s.src.FanState().AirflowDirection == dir {
			return settings{}, false, nil
		}
		if err := veto(); err != nil {
			return settings{}, false, err
		}
		setter, _ := s.src.(airflowSetter) // guaranteed by NewServer
		if err := setter.SetAirflowDirection(ctx, dir); err != nil {
			return settings{}, false, fmt.Errorf("fan: AirflowDirection write: %w", err)
		}
		return settings{}, true, nil
	}
}

// peer resolves the one sibling a FanControl constraint names: SpeedMax,
// for SpeedSetting's "max speedMax".
func (s *Server) peer(datatype.AttributeID) (any, bool) { return s.cfg.SpeedMax, true }

// supports reports whether FanMode m is one the FanModeSequence offers:
// Off and High always, Low "if and only if the FanModeSequence attribute
// value is less than 4", Medium "if and only if [it] is 0 or 2"
// (resource :48-51), Auto with the three Auto sequences.
func (s *Server) supports(m FanMode) bool {
	switch m {
	case FanModeOff, FanModeHigh:
		return true
	case FanModeLow:
		return s.cfg.Sequence < SequenceOffHighAuto
	case FanModeMedium:
		return s.cfg.Sequence == SequenceOffLowMedHigh || s.cfg.Sequence == SequenceOffLowMedHighAuto
	case FanModeAuto:
		return s.has(FeatureAuto)
	default:
		return false
	}
}

// resolveFanMode validates a written FanMode and maps the two deprecated
// values the way connectedhomeip does: On becomes High, Smart becomes
// Auto where the sequence offers Auto and High otherwise. Mirrors
// connectedhomeip src/app/clusters/fan-control-server/
// FanControlCluster.cpp:401-411 (SetFanMode) at the harness pin
// 6170af8461b10b1766044122ac83332c6d00ab20; matter.js's FanControlServer
// adds no behaviour to the model (packages/node/src/behaviors/fan-control/
// FanControlServer.ts). A value outside the enum, or one the sequence
// does not offer, is CONSTRAINT_ERROR (resource :62-63; TC_FAN_3_3 and
// TC_FAN_3_4 assert it) — connectedhomeip answers INVALID_IN_STATE for the
// second until its cases move (:394-398, a TODO for CONSTRAINT_ERROR).
func (s *Server) resolveFanMode(value any) (FanMode, error) {
	n, ok := cluster.AsUintMax(value, uint64(FanModeSmart))
	if !ok {
		return 0, statusError{im.StatusConstraintError, fmt.Sprintf("fan: FanMode %v is not a FanModeEnum value", value)}
	}
	m := FanMode(n) //nolint:gosec // range-checked against FanModeSmart by AsUintMax above
	switch m {
	case FanModeOn:
		m = FanModeHigh
	case FanModeSmart:
		m = FanModeHigh
		if s.supports(FanModeAuto) {
			m = FanModeAuto
		}
	case FanModeOff, FanModeLow, FanModeMedium, FanModeHigh, FanModeAuto:
		// Current values pass through to the sequence check.
	}
	if !s.supports(m) {
		return 0, statusError{im.StatusConstraintError, fmt.Sprintf("fan: FanMode %d is not offered by FanModeSequence %d", m, s.cfg.Sequence)}
	}
	return m, nil
}

// fanModeSettings is what a FanMode resolves to.
func (s *Server) fanModeSettings(m FanMode) settings {
	out := settings{FanMode: &m}
	switch m {
	case FanModeOff:
		out.PercentSetting = &setting{Value: 0}
		if s.has(FeatureMultiSpeed) {
			out.SpeedSetting = &setting{Value: 0}
		}
	case FanModeAuto:
		out.PercentSetting = &setting{Null: true}
		if s.has(FeatureMultiSpeed) {
			out.SpeedSetting = &setting{Null: true}
		}
	case FanModeLow, FanModeMedium, FanModeHigh, FanModeOn, FanModeSmart:
		// The percentage a speed mode means is the manufacturer's: both
		// settings stay nil for the device's own mapping.
	}
	return out
}

// percentSettings is what a PercentSetting p resolves to: with
// MultiSpeed, SpeedSetting = ceil(SpeedMax × p / 100); FanMode Off at 0.
// Mirrors connectedhomeip FanControlCluster.cpp:179-202
// (ApplyPercentSettingChanged: `(mSpeedMax * percent + 99) / 100`, Off at
// 0) at the harness pin; the FanMode of a non-zero percentage stays the
// device's (:136-166 is connectedhomeip's own 33/66 split).
func (s *Server) percentSettings(p uint8) settings {
	out := settings{PercentSetting: &setting{Value: p}}
	if p == 0 {
		off := FanModeOff
		out.FanMode = &off
	}
	if s.has(FeatureMultiSpeed) {
		speed := uint8((uint16(s.cfg.SpeedMax)*uint16(p) + 99) / 100) //nolint:gosec // p ≤ 100 and SpeedMax ≤ 100: at most SpeedMax
		out.SpeedSetting = &setting{Value: speed}
	}
	return out
}

// speedSettings is what a SpeedSetting v resolves to: PercentSetting =
// floor(v × 100 / SpeedMax); FanMode Off at 0. Mirrors connectedhomeip
// FanControlCluster.cpp:204-228 (ApplySpeedSettingChanged:
// `(speedSetting * 100) / mSpeedMax`, Off at 0) at the harness pin.
func (s *Server) speedSettings(v uint8) settings {
	percent := uint8(uint16(v) * 100 / uint16(s.cfg.SpeedMax)) //nolint:gosec // v ≤ SpeedMax: at most 100
	out := settings{PercentSetting: &setting{Value: percent}, SpeedSetting: &setting{Value: v}}
	if v == 0 {
		off := FanModeOff
		out.FanMode = &off
	}
	return out
}

func (s *Server) apply(ctx context.Context, what string, set settings) error {
	if err := s.src.ApplyFanSettings(ctx, set); err != nil {
		return fmt.Errorf("fan: %s: %w", what, err)
	}
	return nil
}

// writeFanMode applies a FanMode write; stored reports whether it reached
// the host — the FanMode the host holds, written again, does not — and
// set what it handed the host.
func (s *Server) writeFanMode(ctx context.Context, value any) (set settings, stored bool, err error) {
	m, err := s.resolveFanMode(value)
	if err != nil {
		return settings{}, false, err
	}
	if s.src.FanState().FanMode == m {
		return settings{}, false, nil
	}
	if err := s.veto.Check(ctx, AttrFanMode, spec.Stored(fandef.Definition.Attribute(AttrFanMode).Type, m)); err != nil {
		return settings{}, false, err
	}
	set = s.fanModeSettings(m)
	return set, true, s.apply(ctx, "FanMode write", set)
}

// writeRockSetting: "Each bit shall only be set to 1, if the
// corresponding bit in the RockSupport attribute is set to 1, otherwise a
// status code of CONSTRAINT_ERROR shall be returned" (resource :162-164).
// Picking the lowest bit of a supported-but-impossible combination
// (:166-168) needs to know which combinations the device runs, so the
// host does that.
// The RockSetting the host holds, written again, reaches no setter
// (stored false).
func (s *Server) writeRockSetting(ctx context.Context, rock RockBitmap, veto func() error) (stored bool, err error) {
	if rock&^s.cfg.RockSupport != 0 {
		return false, statusError{im.StatusConstraintError, fmt.Sprintf("fan: RockSetting 0x%02X outside RockSupport 0x%02X", rock, s.cfg.RockSupport)}
	}
	if s.src.FanState().RockSetting == rock {
		return false, nil
	}
	if err := veto(); err != nil {
		return false, err
	}
	setter, _ := s.src.(rockSetter) // guaranteed by NewServer
	if err := setter.SetRockSetting(ctx, rock); err != nil {
		return false, fmt.Errorf("fan: RockSetting write: %w", err)
	}
	return true, nil
}

// writeWindSetting is writeRockSetting for WindSetting (resource :186-188).
func (s *Server) writeWindSetting(ctx context.Context, wind WindBitmap, veto func() error) (stored bool, err error) {
	if wind&^s.cfg.WindSupport != 0 {
		return false, statusError{im.StatusConstraintError, fmt.Sprintf("fan: WindSetting 0x%02X outside WindSupport 0x%02X", wind, s.cfg.WindSupport)}
	}
	if s.src.FanState().WindSetting == wind {
		return false, nil
	}
	if err := veto(); err != nil {
		return false, err
	}
	setter, _ := s.src.(windSetter) // guaranteed by NewServer
	if err := setter.SetWindSetting(ctx, wind); err != nil {
		return false, fmt.Errorf("fan: WindSetting write: %w", err)
	}
	return true, nil
}

// MatterInvoke dispatches Step.
//
// A [Stepper] host decides what a step means. Without one the server
// steps itself, along the axis the fan exposes: with MultiSpeed one unit
// of SpeedSetting (0 or 1 … SpeedMax), resolved as a SpeedSetting write;
// without it one rung of the FanModeSequence's speed modes (Off, Low,
// Medium, High as offered), resolved as a FanMode write — the reading
// the specification's own example gives (resource :219-224). Off is a
// rung only with LowestOff; Wrap carries a step past either end round
// to the other, and without it the step stops at the end.
func (s *Server) MatterInvoke(ctx context.Context, cmdID datatype.CommandID, fields any) (any, error) {
	if cmdID != CmdStep || !s.has(FeatureStep) {
		return nil, im.UnsupportedCommandf("fan: unknown command 0x%02X", cmdID)
	}
	if resp, handled, err := s.host.Invoke(ctx, cmdID, fields); handled {
		return resp, err
	}
	req, err := stepRequestFrom(fields)
	if err != nil {
		return nil, err
	}
	before := s.src.FanState()
	if stepper, ok := s.src.(Stepper); ok {
		if err := stepper.Step(ctx, stepRequestOf(req)); err != nil {
			return nil, fmt.Errorf("fan: Step: %w", err)
		}
		s.bumpIfChanged(before)
		return nil, nil
	}
	st := before
	var set settings
	if s.has(FeatureMultiSpeed) {
		current := st.SpeedCurrent
		if st.SpeedSetting != nil {
			current = *st.SpeedSetting
		}
		set = s.speedSettings(stepValue(current, req, s.cfg.SpeedMax))
	} else {
		set = s.fanModeSettings(s.stepMode(st.FanMode, req))
	}
	if err := s.apply(ctx, "Step", set); err != nil {
		return nil, err
	}
	s.bumpIfChanged(before)
	return nil, nil
}

// bumpIfChanged advances the DataVersion when the fan the host reports
// differs from before: a Step that left the fan as it was changes no
// attribute. Mirrors matter.js
// packages/node/src/behavior/state/managed/Datasource.ts:1456-1457 and
// :1476-1481 at db021da0 (#noteIfChanged returns for an equal value; the
// version advances only when the commit changed something).
func (s *Server) bumpIfChanged(before fanState) {
	if sameFanState(before, s.src.FanState()) {
		return
	}
	s.tracker().Bump()
}

// sameFanState reports whether a and b observe the same fan, the nullable
// settings compared by value.
func sameFanState(a, b fanState) bool {
	sameNullable := func(x, y *uint8) bool { return (x == nil) == (y == nil) && (x == nil || *x == *y) }
	return a.FanMode == b.FanMode && sameNullable(a.PercentSetting, b.PercentSetting) &&
		a.PercentCurrent == b.PercentCurrent && sameNullable(a.SpeedSetting, b.SpeedSetting) &&
		a.SpeedCurrent == b.SpeedCurrent && a.RockSetting == b.RockSetting &&
		a.WindSetting == b.WindSetting && a.AirflowDirection == b.AirflowDirection
}

// stepValue moves current one unit along [lowest, ceiling].
func stepValue(current uint8, req clusterwire.FanStepRequest, ceiling uint8) uint8 {
	lowest := uint8(1)
	if req.LowestOff {
		lowest = 0
	}
	current = min(max(current, lowest), ceiling)
	if req.Direction == StepIncrease {
		if current < ceiling {
			return current + 1
		}
		if req.Wrap {
			return lowest
		}
		return ceiling
	}
	if current > lowest {
		return current - 1
	}
	if req.Wrap {
		return ceiling
	}
	return lowest
}

// stepMode moves one rung along the sequence's speed modes. Off below the
// ladder and Auto above it are positions, not rungs, unless LowestOff
// makes Off one.
func (s *Server) stepMode(current FanMode, req clusterwire.FanStepRequest) FanMode {
	var rungs []FanMode
	for _, m := range []FanMode{FanModeOff, FanModeLow, FanModeMedium, FanModeHigh} {
		if (m != FanModeOff || req.LowestOff) && s.supports(m) {
			rungs = append(rungs, m)
		}
	}
	last := len(rungs) - 1
	pos := slices.Index(rungs, current)
	if pos < 0 {
		// Off (not a rung) sits below the first rung; Auto and the
		// deprecated values above the last.
		pos = -1
		if current != FanModeOff {
			pos = len(rungs)
		}
	}
	if req.Direction == StepIncrease {
		switch {
		case pos < last:
			return rungs[pos+1]
		case req.Wrap:
			return rungs[0]
		case pos == last:
			return rungs[last]
		default:
			return current
		}
	}
	switch {
	case pos > last:
		return rungs[last]
	case pos > 0:
		return rungs[pos-1]
	case req.Wrap:
		return rungs[last]
	case pos == 0:
		return rungs[0]
	default:
		return current
	}
}

// stepRequestFrom normalises the Step payload into the shape a
// [Stepper] host receives. The primary form is the generated
// [fandef.StepRequest], value or pointer, which the generated decoder
// hands over: an absent Wrap reads as false and an absent LowestOff as
// true, the element defaults (fan-control.element.ts:72-73). The
// [clusterwire.FanStepRequest] of the bridge's earlier hand decoder is
// still taken as it is; a generic tag map (a host decoding the command
// itself) is read with the same defaults. Direction is mandatory, and
// must be a StepDirectionEnum value.
func stepRequestFrom(fields any) (clusterwire.FanStepRequest, error) {
	req := clusterwire.FanStepRequest{LowestOff: true}
	if v, ok := specserver.RequestOf[fandef.StepRequest](fields); ok {
		req = fromStepRequest(v)
		return req, checkDirection(req)
	}
	switch v := fields.(type) {
	case clusterwire.FanStepRequest:
		req = v
	case map[uint8]any:
		raw, present := v[clusterwire.FanStepFieldDirection]
		if !present {
			return req, statusError{im.StatusInvalidCommand, "fan: Step without Direction"}
		}
		n, ok := cluster.AsUintMax(raw, 0xFF)
		if !ok {
			return req, statusError{im.StatusInvalidCommand, fmt.Sprintf("fan: Step Direction %v is not an enum", raw)}
		}
		req.Direction = uint8(n) //nolint:gosec // ≤ 0xFF per AsUintMax
		if w, ok := v[clusterwire.FanStepFieldWrap].(bool); ok {
			req.Wrap = w
		}
		if l, ok := v[clusterwire.FanStepFieldLowestOff].(bool); ok {
			req.LowestOff = l
		}
	default:
		return req, statusError{im.StatusInvalidCommand, fmt.Sprintf("fan: Step payload %T", fields)}
	}
	return req, checkDirection(req)
}

// checkDirection refuses a Direction outside StepDirectionEnum.
func checkDirection(req clusterwire.FanStepRequest) error {
	if req.Direction > StepDecrease {
		return statusError{im.StatusConstraintError, fmt.Sprintf("fan: Step Direction %d is not a StepDirectionEnum value", req.Direction)}
	}
	return nil
}

// fromStepRequest carries the generated request over with the element
// defaults for its absent optional fields.
func fromStepRequest(v fandef.StepRequest) clusterwire.FanStepRequest {
	req := clusterwire.FanStepRequest{Direction: uint8(v.Direction), LowestOff: true}
	if v.Wrap != nil {
		req.Wrap = *v.Wrap
	}
	if v.LowestOff != nil {
		req.LowestOff = *v.LowestOff
	}
	return req
}

// SetAttributes implements [specserver.AttributeSetter]. The values are checked
// against the attributes' types and constraints first, all or nothing;
// none is then the server's to set: FanMode, PercentSetting,
// PercentCurrent, SpeedSetting, SpeedCurrent, RockSetting, WindSetting and
// AirflowDirection are the [source]'s — the host reports a change
// through it — and FanModeSequence, SpeedMax, RockSupport and WindSupport
// are fixed by the [Config]. Each refuses with [specserver.ErrNotHeld]; an
// empty map changes nothing.
func (s *Server) SetAttributes(values map[datatype.AttributeID]any) error {
	ids := slices.Sorted(maps.Keys(values))
	for _, id := range ids {
		if _, err := s.inst.CheckSet(id, values[id], s.peer); err != nil {
			return err
		}
	}
	if len(ids) > 0 {
		return fmt.Errorf("%w: fan: attribute 0x%04X is the source's or the Config's", specserver.ErrNotHeld, ids[0])
	}
	return nil
}

// Handle implements [specserver.CommandRegistrar]: fn replaces the server's own
// handling of Step — its checks, the [Stepper] and the default step
// included; nil hands it back. Step is accepted with the Step feature
// only; any other command is refused with [specserver.ErrNotAccepted].
func (s *Server) Handle(cmdID datatype.CommandID, fn specserver.CommandHandler) error {
	return s.host.Register(s.inst, cmdID, fn)
}

// EmitEvent implements [specserver.EventEmitting]. FanControl defines no event, so
// every event is refused with [specserver.ErrNotEmitted].
func (s *Server) EmitEvent(eventID datatype.EventID, data any) error {
	return s.events.EmitEvent(s.inst, eventID, data)
}

// SetMatterEventEmitter implements [contract.EventReceiver].
func (s *Server) SetMatterEventEmitter(emitter contract.EventEmitter) { s.events.SetEmitter(emitter) }

// SetBeforeWrite implements [specserver.BeforeWriteSetter]: fn vetoes a
// controller's write after the definition's (and FanMode's) checks and
// before it reaches the [source], with the value in its stored form
// (a uint8, nil for null; FanMode as the resolved [FanMode]).
func (s *Server) SetBeforeWrite(fn func(ctx context.Context, attrID datatype.AttributeID, value any) error) {
	s.veto.Set(fn)
}

// statusError carries an exact IM status to the dispatcher.
type statusError struct {
	status im.StatusCode
	msg    string
}

func (e statusError) Error() string                   { return e.msg }
func (e statusError) MatterStatusCode() im.StatusCode { return e.status }

var _ im.StatusCodeError = statusError{}

// OnMatterValueChanged implements [contract.ChangeNotifier] over the
// source's: a change the host reports there moves the server's data
// version, then cb runs — the bridge hears a pull server's change through
// it. A source that notifies nothing never calls cb.
func (s *Server) OnMatterValueChanged(cb func()) (unsubscribe func()) {
	n, ok := s.cfg.Source.(contract.ChangeNotifier)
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
