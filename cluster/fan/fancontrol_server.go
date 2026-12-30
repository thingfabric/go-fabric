// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2022-2026 Project CHIP Authors, Apache-2.0.

// Package fan contains the Matter FanControl cluster server (0x0202), the
// mandatory application cluster of the Fan (0x002B), AirPurifier (0x002D)
// and ExtractorHood (0x007A) device types.
//
// The server owns no fan state. The host reports its fan as one [fandef.State]
// snapshot and applies changes through [fandef.StateSource];
// the server validates every write against the cluster's constraints and
// resolves the coupling between FanMode, PercentSetting and SpeedSetting
// before the host sees it, so a host receives one consistent [fandef.Patch]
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
// (src/app/clusters/fan-control-server/FanControlCluster.cpp:197, FanControlCluster.cpp:224
// at 043d5633).
//
// The cluster's identity is the generated definition (cluster/spec/
// fancontrol, ADR 0013): ids, revision, the enums and bitmaps, the
// FanModeSequence / Auto pairing ("[!AUT].a" / "[AUT].b"), the attribute
// and command lists, the write privileges and every write check but
// FanMode's — the definition refuses the deprecated On and Smart, which
// this server maps the way connectedhomeip does. Step takes the generated
// [fandef.StepRequest] alone; a [fandef.Stepper] host receives it with the
// element defaults of its optional fields applied.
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
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiondef"
	"thingfabric.dev/go-fabric/schema"
)

// Device types that mandate FanControl (schema/devicetypes.go, from
// matter.js fan.element.ts, air-purifier.element.ts,
// extractor-hood.element.ts).
const (
	DeviceTypeFan           datatype.DeviceTypeID = 0x002B
	DeviceTypeAirPurifier   datatype.DeviceTypeID = 0x002D
	DeviceTypeExtractorHood datatype.DeviceTypeID = 0x007A
)

// Config carries the construction parameters for [Server].
type Config struct {
	// Version is the profile of the Matter version the server is built at;
	// required.
	Version *schema.VersionProfile
	// Source is the fan: its State, and a Patch for every setting a
	// controller's write or a Step resolves to — what fancontroldef.Declare
	// carries.
	Source fandef.StateSource
	// Stepper takes the Step command over; nil steps by the server's own
	// rule.
	Stepper  fandef.Stepper
	Features fandef.Feature
	// Sequence is FanModeSequence (fixed). It must be one of the three
	// sequences with Auto when FeatureAuto is set and one of the three
	// without it otherwise.
	Sequence fandef.FanModeSequenceEnum
	// SpeedMax is required with MultiSpeed, 1 to 100.
	SpeedMax uint8
	// RockSupport is required with Rocking: at least one bit.
	RockSupport fandef.RockBitmap
	// WindSupport is required with Wind: at least one bit.
	WindSupport fandef.WindBitmap
	// DeviceType, when set, is checked against the device type's own
	// restrictions on the cluster: ExtractorHood excludes RCK, WND and
	// DIR (extractor-hood.element.ts).
	DeviceType datatype.DeviceTypeID
	// Logger receives the server's diagnostics; nil logs to
	// slog.Default().
	Logger *slog.Logger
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
var ErrInvalidInState error = spec.Errorf(contract.StatusInvalidInState, "fan: not in a state where the change can be applied")

// Server implements [contract.ClusterServer] for FanControl.
type Server struct {
	// profile is the Matter version the server is built at.
	profile *schema.VersionProfile

	version contract.DataVersionTracker
	cfg     Config
	inst    *specserver.Elements
	host    specserver.HostHandlers
	events  specserver.Events
	veto    specserver.WriteVeto

	// fanMode and airflow are the last FanMode and AirflowDirection the
	// host reported that the selection admits, served in place of one it
	// does not; zero is Off and Forward, both mandatory.
	fanMode, airflow atomic.Uint32
}

// Compile-time assertions.
var (
	_ contract.ClusterServer       = (*Server)(nil)
	_ contract.ClusterDataVersion  = (*Server)(nil)
	_ contract.EventReceiver       = (*Server)(nil)
	_ specserver.AttributeSetter   = (*Server)(nil)
	_ specserver.CommandRegistrar  = (*Server)(nil)
	_ specserver.EventEmitting     = (*Server)(nil)
	_ specserver.BeforeWriteSetter = (*Server)(nil)
)

// New validates cfg against the cluster's conformance and
// constraints and returns the server.
func New(cfg Config) (*Server, error) {
	if err := versiondef.Check(cfg.Version, "fan.Config"); err != nil {
		return nil, err
	}
	if cfg.Source == nil {
		return nil, ErrNoSource
	}
	if err := spec.CheckFeatures(fandef.Definition(cfg.Version), uint32(cfg.Features)); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrUnknownFeature, err)
	}
	// FanModeSequenceEnum: the three sequences without Auto are
	// "[!AUT].a", the three with it "[AUT].b".
	if !spec.EnumSupported(fandef.FanModeSequenceEnumDef(cfg.Version), uint64(cfg.Sequence), spec.Context(fandef.Definition(cfg.Version), uint32(cfg.Features))) {
		return nil, fmt.Errorf("%w: sequence %d", ErrSequence, cfg.Sequence)
	}
	if cfg.Features&fandef.FeatureMultiSpeed != 0 && (cfg.SpeedMax < 1 || cfg.SpeedMax > 100) {
		return nil, ErrSpeedMax
	}
	if cfg.Features&fandef.FeatureRocking != 0 {
		if cfg.RockSupport == 0 || uint64(cfg.RockSupport)&^fandef.RockBitmapDef(cfg.Version).Defined() != 0 {
			return nil, ErrRockSupport
		}
	}
	if cfg.Features&fandef.FeatureWind != 0 {
		if cfg.WindSupport == 0 || uint64(cfg.WindSupport)&^fandef.WindBitmapDef(cfg.Version).Defined() != 0 {
			return nil, ErrWindSupport
		}
	}
	if cfg.DeviceType == DeviceTypeExtractorHood && cfg.Features&(fandef.FeatureRocking|fandef.FeatureWind|fandef.FeatureAirflowDirection) != 0 {
		return nil, ErrDeviceTypeFeature
	}
	// Without declared optionals the feature check above is the only
	// refusal New can make.
	inst, _ := specserver.NewElements(fandef.Definition(cfg.Version), specserver.Selection{Features: uint32(cfg.Features)})
	return &Server{profile: cfg.Version, cfg: cfg, inst: inst}, nil
}

func (s *Server) has(f fandef.Feature) bool { return s.cfg.Features&f != 0 }

// MatterDataVersion implements [contract.ClusterDataVersion].
func (s *Server) MatterDataVersion() datatype.DataVersion { return s.version.Current() }

// MatterDescribe implements [contract.ClusterServer].
//
// The description's ID returns 0x0202.
func (s *Server) MatterDescribe() contract.ClusterDescription {
	d := s.inst.MatterDescribe()
	d.ID = fandef.ClusterID
	return d
}

// MatterRead resolves an attribute. Host values are held to the
// attribute constraints on the way out, so a device reporting 120 % or a
// speed above SpeedMax cannot put a constraint violation on the wire: the
// percentages and speeds are clamped, RockSetting and WindSetting masked
// to the Support bitmaps, and a FanMode or AirflowDirection the selection
// does not admit (a value outside the enum, Auto without the Auto
// feature) is logged and the last admitted one served instead — Off and
// Forward before the host reported one.
func (s *Server) MatterRead(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	if v, ok := s.inst.ReadGlobal(attrID); ok {
		return v, true
	}
	if !s.inst.Serves(attrID) {
		return nil, false
	}
	st := s.cfg.Source.FanState(ctx)
	switch attrID {
	case fandef.AttrFanMode:
		return s.admitted(fandef.AttrFanMode, uint8(st.FanMode), &s.fanMode), true
	case fandef.AttrFanModeSequence:
		return uint8(s.cfg.Sequence), true
	case fandef.AttrPercentSetting:
		return nullableCapped(st.PercentSetting, 100)
	case fandef.AttrPercentCurrent:
		return min(st.PercentCurrent, 100), true
	case fandef.AttrSpeedMax:
		return s.cfg.SpeedMax, true
	case fandef.AttrSpeedSetting:
		return nullableCapped(st.SpeedSetting, s.cfg.SpeedMax)
	case fandef.AttrSpeedCurrent:
		return min(st.SpeedCurrent, s.cfg.SpeedMax), true
	case fandef.AttrRockSupport:
		return uint8(s.cfg.RockSupport), true
	case fandef.AttrRockSetting:
		return uint8(st.RockSetting & s.cfg.RockSupport), true
	case fandef.AttrWindSupport:
		return uint8(s.cfg.WindSupport), true
	case fandef.AttrWindSetting:
		return uint8(st.WindSetting & s.cfg.WindSupport), true
	default: // AttrAirflowDirection, the last one description Attributes can list
		return s.admitted(fandef.AttrAirflowDirection, uint8(st.AirflowDirection), &s.airflow), true
	}
}

// logger is the server's logger: Config.Logger, the process default when
// nil.
func (s *Server) logger() *slog.Logger {
	if s.cfg.Logger != nil {
		return s.cfg.Logger
	}
	return slog.Default()
}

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
//
// It names the attributes it changed — the written
// one when it reached the host, and each sibling the coupling rules hand
// the host with it (PercentSetting, SpeedSetting, FanMode) whose value
// differs from the one the host's state held before the write; none for
// the held value. The version advances once for the whole list. Mirrors
// matter.js: a commit names a property only when its value differs and
// advances once (packages/node/src/behavior/state/managed/Datasource.ts:1692-1697,
// :1672-1673, the list handed on at :1527, at 2fc8945be); the sibling
// movement itself is connectedhomeip's (percentSettings, speedSettings).
func (s *Server) MatterWrite(ctx context.Context, attrID datatype.AttributeID, value any) ([]datatype.AttributeID, error) {
	patch, stored, err := s.resolveWrite(attrID, value)
	if err != nil {
		return nil, err
	}
	moved := changes(patch, s.cfg.Source.FanState(ctx))
	if !slices.Contains(moved, attrID) {
		return nil, nil // the held value, or a null
	}
	// The host's veto hears a change only ([specserver.WriteVeto.Check]).
	if err := s.veto.Check(ctx, attrID, stored); err != nil {
		return nil, err
	}
	if err := s.cfg.Source.ApplyFanSettings(ctx, patch); err != nil {
		return nil, fmt.Errorf("fan: %s write: %w", fandef.Definition(s.profile).Attribute(attrID).Name, err)
	}
	s.version.Bump()
	siblings := slices.DeleteFunc(moved, func(id datatype.AttributeID) bool { return id == attrID })
	return append([]datatype.AttributeID{attrID}, siblings...), nil
}

// resolveWrite checks a write and resolves it, under the coupling rules, to
// what the host is asked to apply, with the written value in its stored form.
// A null PercentSetting or SpeedSetting leaves the value as it is
// (fan-control.resource.ts:86-87) and resolves to nothing.
func (s *Server) resolveWrite(attrID datatype.AttributeID, value any) (patch fandef.Patch, stored any, err error) {
	if attrID == fandef.AttrFanMode {
		m, err := s.resolveFanMode(value)
		if err != nil {
			return patch, nil, err
		}
		return s.fanModeSettings(m), s.storedForm(attrID, m), nil
	}
	v, err := s.inst.ValidateWrite(attrID, value, s.peer)
	if err != nil {
		return patch, nil, err
	}
	n, isNum := v.(uint64) // per ValidateWrite: nil only for a nullable null
	if !isNum {
		return patch, nil, nil
	}
	switch attrID {
	case fandef.AttrPercentSetting:
		patch = s.percentSettings(uint8(n)) //nolint:gosec // ≤ 100 per ValidateWrite
	case fandef.AttrSpeedSetting:
		patch = s.speedSettings(uint8(n)) //nolint:gosec // ≤ SpeedMax per ValidateWrite
	case fandef.AttrRockSetting:
		rock := fandef.RockBitmap(n) //nolint:gosec // a map8 per ValidateWrite
		patch, err = fandef.Patch{RockSetting: &rock}, s.supported(attrID, uint8(rock), uint8(s.cfg.RockSupport))
	case fandef.AttrWindSetting:
		wind := fandef.WindBitmap(n) //nolint:gosec // a map8 per ValidateWrite
		patch, err = fandef.Patch{WindSetting: &wind}, s.supported(attrID, uint8(wind), uint8(s.cfg.WindSupport))
	default: // AttrAirflowDirection, the last writable attribute
		dir := fandef.AirflowDirectionEnum(n) //nolint:gosec // an enum8 per ValidateWrite
		patch.AirflowDirection = &dir
	}
	return patch, s.storedForm(attrID, v), err
}

func (s *Server) storedForm(attrID datatype.AttributeID, v any) any {
	return spec.Stored(fandef.Definition(s.profile).Attribute(attrID).Type, v)
}

// supported refuses a RockSetting or WindSetting its Support bitmap does not
// cover with CONSTRAINT_ERROR (RockSupport, fan-control.resource.ts:162-164;
// WindSupport, :186-188), as
// chip's SetRockSetting (FanControlCluster.cpp:484-491 at 043d5633) and
// SetWindSetting (:501-508) do; matter.js's server does not check it.
// Picking the lowest bit of a combination the device cannot run
// (RockSetting, fan-control.resource.ts:166-168) needs to know which it runs,
// so the host does that.
func (s *Server) supported(attrID datatype.AttributeID, setting, support uint8) error {
	if setting&^support == 0 {
		return nil
	}
	return spec.Errorf(contract.StatusConstraintError, "fan: %s 0x%02X outside the supported 0x%02X",
		fandef.Definition(s.profile).Attribute(attrID).Name, setting, support)
}

// changes names the attributes of patch whose value differs from the one
// the fan holds.
func changes(patch fandef.Patch, held fandef.State) []datatype.AttributeID {
	var ids []datatype.AttributeID
	add := func(id datatype.AttributeID, differs bool) {
		if differs {
			ids = append(ids, id)
		}
	}
	add(fandef.AttrFanMode, patch.FanMode != nil && *patch.FanMode != held.FanMode)
	add(fandef.AttrPercentSetting, patch.PercentSetting != nil && *patch.PercentSetting != nullable(held.PercentSetting))
	add(fandef.AttrSpeedSetting, patch.SpeedSetting != nil && *patch.SpeedSetting != nullable(held.SpeedSetting))
	add(fandef.AttrRockSetting, patch.RockSetting != nil && *patch.RockSetting != held.RockSetting)
	add(fandef.AttrWindSetting, patch.WindSetting != nil && *patch.WindSetting != held.WindSetting)
	add(fandef.AttrAirflowDirection, patch.AirflowDirection != nil && *patch.AirflowDirection != held.AirflowDirection)
	return ids
}

// nullable is a held setting, nil for null, as a Patch carries one.
func nullable(v *uint8) spec.Nullable[uint8] {
	if v == nil {
		return spec.NullOf[uint8]()
	}
	return spec.ValueOf(*v)
}

// peer resolves the one sibling a FanControl constraint names: SpeedMax,
// for SpeedSetting's "max speedMax".
func (s *Server) peer(datatype.AttributeID) (any, bool) { return s.cfg.SpeedMax, true }

// supports reports whether FanMode m is one the FanModeSequence offers: Off
// and High always, Low with the sequences 0 to 3, Medium with 0 and 2
// (fan-control.resource.ts:48-51), Auto with the three Auto sequences.
func (s *Server) supports(m fandef.FanModeEnum) bool {
	switch m {
	case fandef.FanModeOff, fandef.FanModeHigh:
		return true
	case fandef.FanModeLow:
		return s.cfg.Sequence < fandef.FanModeSequenceOffHighAuto
	case fandef.FanModeMedium:
		return s.cfg.Sequence == fandef.FanModeSequenceOffLowMedHigh || s.cfg.Sequence == fandef.FanModeSequenceOffLowMedHighAuto
	case fandef.FanModeAuto:
		return s.has(fandef.FeatureAuto)
	default:
		return false
	}
}

// resolveFanMode validates a written FanMode and maps the two deprecated
// values the way connectedhomeip does: On becomes High, Smart becomes Auto
// where the sequence offers Auto and High otherwise. Mirrors connectedhomeip
// src/app/clusters/fan-control-server/FanControlCluster.cpp:401-411
// (SetFanMode) at the harness pin 043d5633caf595cf69465d9fe9ae69d58b729ab9;
// matter.js's FanControlServer adds no behaviour to the model
// (packages/node/src/behaviors/fan-control/FanControlServer.ts). A value
// outside the enum, or one the sequence does not offer, is CONSTRAINT_ERROR
// (fan-control.resource.ts:62-63; TC_FAN_3_3 and TC_FAN_3_4 assert it) —
// connectedhomeip answers INVALID_IN_STATE for the second until its cases
// move (FanControlCluster.cpp:394-398, a TODO for CONSTRAINT_ERROR).
func (s *Server) resolveFanMode(value any) (fandef.FanModeEnum, error) {
	n, ok := cluster.AsUintMax(value, uint64(fandef.FanModeSmart))
	if !ok {
		return 0, spec.Errorf(contract.StatusConstraintError, "fan: FanMode %v is not a FanModeEnum value", value)
	}
	m := fandef.FanModeEnum(n) //nolint:gosec // range-checked against FanModeSmart by AsUintMax above
	switch m {
	case fandef.FanModeOn:
		m = fandef.FanModeHigh
	case fandef.FanModeSmart:
		m = fandef.FanModeHigh
		if s.supports(fandef.FanModeAuto) {
			m = fandef.FanModeAuto
		}
	case fandef.FanModeOff, fandef.FanModeLow, fandef.FanModeMedium, fandef.FanModeHigh, fandef.FanModeAuto:
		// Current values pass through to the sequence check.
	}
	if !s.supports(m) {
		return 0, spec.Errorf(contract.StatusConstraintError, "fan: FanMode %d is not offered by FanModeSequence %d", m, s.cfg.Sequence)
	}
	return m, nil
}

// fanModeSettings is what a FanMode resolves to: Off sets PercentSetting and
// SpeedSetting to 0, Auto to null (fan-control.resource.ts:82-84, :120-122).
// The percentage Low, Medium or High means is the manufacturer's, so both
// stay out of the patch: the device's own mapping decides, and the host
// reports the outcome in its next State.
func (s *Server) fanModeSettings(m fandef.FanModeEnum) fandef.Patch {
	patch := fandef.Patch{FanMode: &m}
	var both spec.Nullable[uint8]
	switch m {
	case fandef.FanModeOff:
	case fandef.FanModeAuto:
		both.Null = true
	default:
		return patch
	}
	patch.PercentSetting = new(both)
	if s.has(fandef.FeatureMultiSpeed) {
		patch.SpeedSetting = new(both)
	}
	return patch
}

// percentSettings is what a PercentSetting p resolves to: with
// MultiSpeed, SpeedSetting = ceil(SpeedMax × p / 100); FanMode Off at 0.
// Mirrors connectedhomeip FanControlCluster.cpp:179-202
// (ApplyPercentSettingChanged: `(mSpeedMax * percent + 99) / 100`, Off at
// 0) at the harness pin; the FanMode of a non-zero percentage stays the
// device's (:136-166 is connectedhomeip's own 33/66 split).
func (s *Server) percentSettings(p uint8) fandef.Patch {
	patch := fandef.Patch{PercentSetting: new(spec.ValueOf(p)), FanMode: offAtZero(p)}
	if s.has(fandef.FeatureMultiSpeed) {
		speed := uint8((uint16(s.cfg.SpeedMax)*uint16(p) + 99) / 100) //nolint:gosec // p ≤ 100 and SpeedMax ≤ 100: at most SpeedMax
		patch.SpeedSetting = new(spec.ValueOf(speed))
	}
	return patch
}

// speedSettings is what a SpeedSetting v resolves to: PercentSetting =
// floor(v × 100 / SpeedMax); FanMode Off at 0. Mirrors connectedhomeip
// FanControlCluster.cpp:204-228 (ApplySpeedSettingChanged:
// `(speedSetting * 100) / mSpeedMax`, Off at 0) at the harness pin.
func (s *Server) speedSettings(v uint8) fandef.Patch {
	percent := uint8(uint16(v) * 100 / uint16(s.cfg.SpeedMax)) //nolint:gosec // v ≤ SpeedMax: at most 100
	return fandef.Patch{PercentSetting: new(spec.ValueOf(percent)), SpeedSetting: new(spec.ValueOf(v)), FanMode: offAtZero(v)}
}

// offAtZero is the FanMode a percentage or speed determines: Off at 0, none
// above.
func offAtZero(v uint8) *fandef.FanModeEnum {
	if v == 0 {
		return new(fandef.FanModeOff)
	}
	return nil
}

// MatterInvoke dispatches Step.
//
// A [fandef.Stepper] host decides what a step means. Without one the server
// steps itself, along the axis the fan exposes: with MultiSpeed one unit of
// SpeedSetting (0 or 1 … SpeedMax), resolved as a SpeedSetting write; without
// it one rung of the FanModeSequence's speed modes (Off, Low, Medium, High as
// offered), resolved as a FanMode write — the reading the specification's own
// example gives (fan-control.resource.ts:219-224). Off is a rung only with
// LowestOff; Wrap carries a step past either end round to the other, and
// without it the step stops at the end.
func (s *Server) MatterInvoke(ctx context.Context, cmdID datatype.CommandID, fields any) (any, error) {
	if cmdID != fandef.CmdStep || !s.has(fandef.FeatureStep) {
		return nil, im.UnsupportedCommandf("fan: unknown command 0x%02X", cmdID)
	}
	if resp, handled, err := s.host.Invoke(ctx, cmdID, fields); handled {
		return resp, err
	}
	req, err := stepRequestFrom(fields)
	if err != nil {
		return nil, err
	}
	before := s.cfg.Source.FanState(ctx)
	if s.cfg.Stepper != nil {
		err = s.cfg.Stepper.Step(ctx, req)
	} else {
		err = s.cfg.Source.ApplyFanSettings(ctx, s.step(before, req))
	}
	if err != nil {
		return nil, fmt.Errorf("fan: Step: %w", err)
	}
	s.bumpIfChanged(ctx, before)
	return nil, nil
}

// step is the server's own Step from st.
func (s *Server) step(st fandef.State, req fandef.StepRequest) fandef.Patch {
	if !s.has(fandef.FeatureMultiSpeed) {
		return s.fanModeSettings(s.stepMode(st.FanMode, req))
	}
	current := st.SpeedCurrent
	if st.SpeedSetting != nil {
		current = *st.SpeedSetting
	}
	return s.speedSettings(stepValue(current, req, s.cfg.SpeedMax))
}

// bumpIfChanged advances the DataVersion when the fan the host reports
// differs from before: a Step that left the fan as it was changes no
// attribute. Mirrors matter.js
// packages/node/src/behavior/state/managed/Datasource.ts:1672-1673 and
// :1692-1697 at 2fc8945be (#noteIfChanged returns for an equal value; the
// version advances only when the commit changed something).
func (s *Server) bumpIfChanged(ctx context.Context, before fandef.State) {
	if sameFanState(before, s.cfg.Source.FanState(ctx)) {
		return
	}
	s.version.Bump()
}

// sameFanState reports whether a and b observe the same fan, the nullable
// settings compared by value; the fixed attributes are the Config's.
func sameFanState(a, b fandef.State) bool {
	return a.FanMode == b.FanMode && nullable(a.PercentSetting) == nullable(b.PercentSetting) &&
		a.PercentCurrent == b.PercentCurrent && nullable(a.SpeedSetting) == nullable(b.SpeedSetting) &&
		a.SpeedCurrent == b.SpeedCurrent && a.RockSetting == b.RockSetting &&
		a.WindSetting == b.WindSetting && a.AirflowDirection == b.AirflowDirection
}

// stepValue moves current one unit along [lowest, ceiling]. An Increase from
// below lowest (0 without LowestOff) lands on lowest, the first speed above
// Off, as connectedhomeip's fan delegate steps 0 to 1 whatever LowestOff is
// (LoggingFanDelegate.cpp:116-133 at 043d5633; TC_FAN_3_5_provisional.py:973
// expects it).
func stepValue(current uint8, req fandef.StepRequest, ceiling uint8) uint8 {
	lowest := uint8(1)
	if *req.LowestOff {
		lowest = 0
	}
	if req.Direction == fandef.StepDirectionIncrease && current < lowest {
		return min(lowest, ceiling)
	}
	current = min(max(current, lowest), ceiling)
	if req.Direction == fandef.StepDirectionIncrease {
		if current < ceiling {
			return current + 1
		}
		if *req.Wrap {
			return lowest
		}
		return ceiling
	}
	if current > lowest {
		return current - 1
	}
	if *req.Wrap {
		return ceiling
	}
	return lowest
}

// stepMode moves one rung along the sequence's speed modes. Off below the
// ladder and Auto above it are positions, not rungs, unless LowestOff
// makes Off one.
func (s *Server) stepMode(current fandef.FanModeEnum, req fandef.StepRequest) fandef.FanModeEnum {
	var rungs []fandef.FanModeEnum
	for _, m := range []fandef.FanModeEnum{fandef.FanModeOff, fandef.FanModeLow, fandef.FanModeMedium, fandef.FanModeHigh} {
		if (m != fandef.FanModeOff || *req.LowestOff) && s.supports(m) {
			rungs = append(rungs, m)
		}
	}
	last := len(rungs) - 1
	pos := slices.Index(rungs, current)
	if pos < 0 {
		// Off (not a rung) sits below the first rung; Auto and the
		// deprecated values above the last.
		pos = -1
		if current != fandef.FanModeOff {
			pos = len(rungs)
		}
	}
	if req.Direction == fandef.StepDirectionIncrease {
		switch {
		case pos < last:
			return rungs[pos+1]
		case *req.Wrap:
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
	case *req.Wrap:
		return rungs[last]
	case pos == 0:
		return rungs[0]
	default:
		return current
	}
}

// stepRequestFrom reads the Step request: the generated
// [fandef.StepRequest], by value or by pointer ([specserver.RequestOf]) —
// what the bridge's definition decoder hands over and an in-process
// caller builds. Any other payload is INVALID_COMMAND; Direction must be a
// StepDirectionEnum value. Wrap and LowestOff are always set: an absent one
// takes the element's default, false and true
// (fan-control.element.ts:72-73).
func stepRequestFrom(fields any) (fandef.StepRequest, error) {
	req, ok := specserver.RequestOf[fandef.StepRequest](fields)
	if !ok {
		return req, spec.Errorf(contract.StatusInvalidCommand, "fan: Step payload %T", fields)
	}
	if req.Direction > fandef.StepDirectionDecrease {
		return req, spec.Errorf(contract.StatusConstraintError, "fan: Step Direction %d is not a StepDirectionEnum value", req.Direction)
	}
	wrap, lowestOff := false, true
	if req.Wrap != nil {
		wrap = *req.Wrap
	}
	if req.LowestOff != nil {
		lowestOff = *req.LowestOff
	}
	req.Wrap, req.LowestOff = &wrap, &lowestOff
	return req, nil
}

// SetAttributes implements [specserver.AttributeSetter]. The values are checked
// against the attributes' types and constraints first, all or nothing;
// none is then the server's to set: FanMode, PercentSetting,
// PercentCurrent, SpeedSetting, SpeedCurrent, RockSetting, WindSetting and
// AirflowDirection are the Source's — the host reports a change
// through it — and FanModeSequence, SpeedMax, RockSupport and WindSupport
// are fixed by the [Config]. Each refuses with [specserver.ErrNotHeld]; an
// empty map changes nothing. ctx is unused: the call changes nothing.
func (s *Server) SetAttributes(_ context.Context, patch specserver.Patch) error {
	values := patch.AttributeValues()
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
// handling of Step — its checks, the [fandef.Stepper] and the default step
// included; nil hands it back. Step is accepted with the Step feature
// only; any other command is refused with [specserver.ErrNotAccepted].
func (s *Server) Handle(cmdID datatype.CommandID, fn specserver.CommandHandler) error {
	return s.host.Register(s.inst, cmdID, fn)
}

// EmitEvent implements [specserver.EventEmitting]. FanControl defines no event, so
// every event is refused with [specserver.ErrNotEmitted]. ctx is the
// host's, entered as a host call (internal/hostcall.Enter).
func (s *Server) EmitEvent(ctx context.Context, eventID datatype.EventID, data any) error {
	return s.events.EmitEvent(ctx, s.inst, eventID, data)
}

// SetMatterEventEmitter implements [contract.EventReceiver].
func (s *Server) SetMatterEventEmitter(emitter contract.EventEmitter) { s.events.SetEmitter(emitter) }

// SetBeforeWrite implements [specserver.BeforeWriteSetter]: fn vetoes a
// controller's write after the definition's (and FanMode's) checks and
// before it reaches the Source, with the value in its stored form
// (a uint8, nil for null; FanMode as the resolved [FanMode]).
func (s *Server) SetBeforeWrite(fn func(ctx context.Context, attrID datatype.AttributeID, value any) error) {
	s.veto.Set(fn)
}

// OnMatterValueChanged implements [contract.ChangeNotifier] over the
// source's: a change the host reports there moves the server's data
// version, then cb runs — the bridge hears a pull server's change through
// it. A source that notifies nothing never calls cb. cb gets the context
// the source's notifier handed over.
func (s *Server) OnMatterValueChanged(cb func(ctx context.Context)) (unsubscribe func()) {
	n, ok := s.cfg.Source.(contract.ChangeNotifier)
	if !ok || n == nil {
		return func() {}
	}
	return n.OnMatterValueChanged(func(ctx context.Context) {
		s.version.Bump()
		if cb != nil {
			cb(ctx)
		}
	})
}
