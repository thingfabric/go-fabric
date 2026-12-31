// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2023-2026 Project CHIP Authors, Apache-2.0.

// Package appliance contains the servers of the appliance control
// clusters a device of the laundry, kitchen or oven families carries
// beside its OperationalState and ModeBase servers: MicrowaveOvenControl
// (0x005F), LaundryWasherControls (0x0053) and LaundryDryerControls
// (0x004A).
//
// Each is built on its generated definition
// (cluster/spec/microwaveovencontrol, cluster/spec/laundrywashercontrols,
// cluster/spec/laundrydryercontrols; ADR 0013): ids, enums, the
// feature-dependent attribute and command lists, FeatureMap,
// ClusterRevision, the privileges and the write checks come from it, and
// the generated server ([specserver.Server]) stores the values, answers reads
// and writes and reports changes. matter.js adds no logic to the generated
// behaviors — MicrowaveOvenControlServer, LaundryWasherControlsServer and
// LaundryDryerControlsServer (packages/node/src/behaviors/<name>/
// <Name>Server.ts) are empty subclasses — so the rules these servers add
// are connectedhomeip's, at the harness pin
// 043d5633caf595cf69465d9fe9ae69d58b729ab9 (src/app/clusters/
// microwave-oven-control-server/, laundry-washer-controls-server/,
// laundry-dryer-controls-server/). Each rule cites its line.
package appliance

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"

	"thingfabric.dev/go-fabric/cluster/spec"
	mwo "thingfabric.dev/go-fabric/cluster/spec/microwaveovencontrol"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/specbase"
	"thingfabric.dev/go-fabric/internal/versiondef"
	"thingfabric.dev/go-fabric/schema"
	"thingfabric.dev/go-fabric/tlv"
)

// chip's defaults (MicrowaveOvenControlCluster.cpp:37-41): the CookTime a
// server starts with and a SetCookingParameters without CookTime asks for,
// and the power range of a PWRNUM server without PWRLMTS.
const (
	DefaultCookTime     uint32 = 30
	DefaultMinPower     uint8  = 10
	DefaultMaxPower     uint8  = 100
	DefaultPowerStep    uint8  = 10
	operationalStopped  uint8  = 0 // OperationalStateEnum Stopped
	operationalStateErr uint8  = 3 // OperationalStateEnum Error
)

// MicrowaveConfig carries the construction parameters.
type MicrowaveConfig struct {
	// Version is the profile of the Matter version the server is built at;
	// required.
	Version *schema.VersionProfile
	// Features: [mwo.FeaturePowerAsNumber] (optionally with
	// [mwo.FeaturePowerNumberLimits]) or [mwo.FeaturePowerInWatts].
	Features mwo.Feature
	// Oven is the host port; required.
	Oven mwo.Oven
	// Commands lists the optional commands the server accepts:
	// AddMoreTime. A command the cluster does not define is refused.
	Commands []datatype.CommandID

	// MaxCookTime (fixed) bounds CookTime, 1 to 86400 s.
	MaxCookTime uint32
	// CookTime is the initial CookTime; zero starts at DefaultCookTime.
	CookTime uint32
	// PowerSetting (PWRNUM) is the initial power setting; zero starts at
	// the maximum power (MaxPower with PWRLMTS, [DefaultMaxPower] without).
	PowerSetting uint8
	// MinPower, MaxPower and PowerStep (PWRLMTS, fixed) bound PowerSetting.
	MinPower, MaxPower, PowerStep uint8
	// SupportedWatts (WATTS, fixed) lists the power levels in W, 1 to 10.
	SupportedWatts []uint16
	// SelectedWattIndex (WATTS) is the initial index into SupportedWatts.
	SelectedWattIndex uint8
	// WattRating, when set, serves the optional WattRating (fixed).
	WattRating *uint16
}

// MicrowaveOvenControl configuration errors.
var (
	ErrNoOven         = errors.New("appliance: an Oven is required")
	ErrMicrowaveValue = errors.New("appliance: value outside the cluster's model")
)

// MicrowaveServer implements [contract.ClusterServer] for
// MicrowaveOvenControl.
type MicrowaveServer struct {
	*specserver.Elements
	specserver.SelfHeld

	srv  *specserver.Server
	oven mwo.Oven
	// op serialises a command's checks and its CookTime update. The
	// update is stored under op through a [specserver.Tx] and told when
	// the Tx commits, after op is released (reentry): an observer may call
	// the server back from the change — a host setter, or a command that
	// takes op again. The store stays in op's order; only the telling may
	// not be, and a [contract.Change] names attributes, not values.
	op sync.Mutex
}

// Compile-time assertions.
var (
	_ contract.ClusterServer           = (*MicrowaveServer)(nil)
	_ contract.ClusterDataVersion      = (*MicrowaveServer)(nil)
	_ contract.AttributeChangeNotifier = (*MicrowaveServer)(nil)
)

// NewMicrowaveOvenControl builds a MicrowaveOvenControl server.
func NewMicrowaveOvenControl(cfg MicrowaveConfig) (*MicrowaveServer, error) {
	if err := versiondef.Check(cfg.Version, "appliance.MicrowaveConfig"); err != nil {
		return nil, err
	}
	if cfg.Oven == nil {
		return nil, ErrNoOven
	}
	opts := specserver.Selection{Features: uint32(cfg.Features), Commands: slices.Clone(cfg.Commands)}
	if cfg.WattRating != nil {
		opts.Attributes = []datatype.AttributeID{mwo.AttrWattRating}
	}
	if cfg.Features&mwo.FeaturePowerInWatts != 0 {
		// SupportedWatts and SelectedWattIndex are "P, WATTS": provisional,
		// so optional to the conformance even with WATTS; chip serves both
		// with the feature (MicrowaveOvenControlCluster.cpp:153-154).
		opts.Attributes = append(opts.Attributes, mwo.AttrSupportedWatts, mwo.AttrSelectedWattIndex)
	}
	s := &MicrowaveServer{oven: cfg.Oven}
	handlers := map[datatype.CommandID]specserver.CommandHandler{
		mwo.CmdSetCookingParameters: s.setCookingParameters,
		mwo.CmdAddMoreTime:          s.addMoreTime,
	}
	srv, err := specserver.New(mwo.Definition(cfg.Version), opts, specserver.Config{Handlers: handlers})
	if err != nil {
		return nil, fmt.Errorf("appliance: %w", err)
	}
	s.Elements, s.srv, s.SelfHeld = srv.Elements, srv, specserver.NewSelfHeld(srv)
	cookTime := cfg.CookTime
	if cookTime == 0 {
		// mCookTimeSec(kDefaultCookTimeSec) (MicrowaveOvenControlCluster.cpp:58).
		cookTime = DefaultCookTime
	}
	if cookTime > cfg.MaxCookTime {
		return nil, fmt.Errorf("%w: CookTime %d above MaxCookTime %d", ErrMicrowaveValue, cookTime, cfg.MaxCookTime)
	}
	values := map[datatype.AttributeID]any{mwo.AttrMaxCookTime: cfg.MaxCookTime, mwo.AttrCookTime: cookTime}
	if s.HasFeature(mwo.FeaturePowerNumberLimits) {
		values[mwo.AttrMinPower], values[mwo.AttrMaxPower], values[mwo.AttrPowerStep] = cfg.MinPower, cfg.MaxPower, cfg.PowerStep
	}
	if s.HasFeature(mwo.FeaturePowerInWatts) {
		// Startup refuses an empty list (MicrowaveOvenControlCluster.cpp:67-72).
		if len(cfg.SupportedWatts) == 0 || int(cfg.SelectedWattIndex) >= len(cfg.SupportedWatts) {
			return nil, fmt.Errorf("%w: %d supported watts, index %d", ErrMicrowaveValue, len(cfg.SupportedWatts), cfg.SelectedWattIndex)
		}
		values[mwo.AttrSupportedWatts] = uintList[uint16](append([]uint16(nil), cfg.SupportedWatts...))
		values[mwo.AttrSelectedWattIndex] = cfg.SelectedWattIndex
	}
	if cfg.WattRating != nil {
		values[mwo.AttrWattRating] = *cfg.WattRating
	}
	// no request: the constructor's initial store, before any observer.
	if err := srv.SetAttributes(context.Background(), specbase.Values(values)); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrMicrowaveValue, err)
	}
	if s.HasFeature(mwo.FeaturePowerAsNumber) {
		power := cfg.PowerSetting
		if power == 0 {
			// The cluster holds no start value: PowerSetting is the
			// delegate's (connectedhomeip MicrowaveOvenControlCluster.cpp:109
			// at 043d5633), and its example delegates start at kMaxPowerNum
			// (chef-microwave-oven-control.h:96-98, microwave-oven-device.h:234,
			// :248) — the start a zero takes here, as a zero CookTime takes
			// DefaultCookTime.
			_, power, _ = s.powerLimits()
		}
		if err := s.checkPower(power); err != nil {
			return nil, fmt.Errorf("%w: PowerSetting: %w", ErrMicrowaveValue, err)
		}
		if err := srv.Set(context.Background(), mwo.AttrPowerSetting, power); err != nil { // no request: the constructor's
			return nil, fmt.Errorf("%w: %w", ErrMicrowaveValue, err)
		}
	}
	return s, nil
}

// MatterDataVersion implements [contract.ClusterDataVersion].
func (s *MicrowaveServer) MatterDataVersion() datatype.DataVersion { return s.srv.MatterDataVersion() }

// OnAttributeChange implements [contract.AttributeChangeNotifier]: cb gets
// the change's context without its cancellation.
func (s *MicrowaveServer) OnAttributeChange(cb func(ctx context.Context, change contract.Change)) (unsubscribe func()) {
	return s.srv.OnAttributeChange(cb)
}

// SettleChanges implements [contract.ChangeSettler].
func (s *MicrowaveServer) SettleChanges(ctx context.Context) { s.srv.SettleChanges(ctx) }

// MatterRead resolves an attribute.
func (s *MicrowaveServer) MatterRead(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	return s.srv.MatterRead(ctx, attrID)
}

// MatterWrite answers every write: every attribute is read-only.
//
// It names the attributes the generated server's write changed.
func (s *MicrowaveServer) MatterWrite(ctx context.Context, attrID datatype.AttributeID, value any) ([]datatype.AttributeID, error) {
	return s.srv.MatterWrite(ctx, attrID, value)
}

// MatterInvoke dispatches an accepted command: the host's handler where
// it registered one ([specserver.SelfHeld]), the server's own otherwise.
func (s *MicrowaveServer) MatterInvoke(ctx context.Context, cmdID datatype.CommandID, fields any) (any, error) {
	return specserver.InvokeHeld(ctx, &s.SelfHeld, cmdID, fields)
}

// CookTime returns the current CookTime.
func (s *MicrowaveServer) CookTime() uint32 { return s.uint32Value(mwo.AttrCookTime) }

// MaxCookTime returns the fixed MaxCookTime.
func (s *MicrowaveServer) MaxCookTime() uint32 { return s.uint32Value(mwo.AttrMaxCookTime) }

func (s *MicrowaveServer) uint32Value(id datatype.AttributeID) uint32 {
	v, _ := s.srv.Value(id)
	n, _ := v.(uint32)
	return n
}

func (s *MicrowaveServer) uint8Value(id datatype.AttributeID) uint8 {
	v, _ := s.srv.Value(id)
	n, _ := v.(uint8)
	return n
}

// SetCookTime records a CookTime the device changed: 1 to MaxCookTime,
// or CONSTRAINT_ERROR (SetCookTimeSec, MicrowaveOvenControlCluster.cpp:88-95).
//
// ctx is the host's: entered (internal/hostcall.Enter), the change's
// observers see it, and the call is not abortable.
func (s *MicrowaveServer) SetCookTime(ctx context.Context, seconds uint32) error {
	if seconds < 1 || seconds > s.MaxCookTime() {
		return spec.Errorf(contract.StatusConstraintError, "appliance: CookTime %d outside 1..%d", seconds, s.MaxCookTime())
	}
	return s.srv.Set(ctx, mwo.AttrCookTime, seconds)
}

// SetPowerSetting records a PowerSetting the device changed (PWRNUM),
// checked as SetCookingParameters checks a requested one. ctx is the
// host's, entered as [MicrowaveServer.SetCookTime] enters it.
func (s *MicrowaveServer) SetPowerSetting(ctx context.Context, power uint8) error {
	if !s.HasFeature(mwo.FeaturePowerAsNumber) {
		return fmt.Errorf("%w: PowerSetting needs PWRNUM", ErrMicrowaveValue)
	}
	if err := s.checkPower(power); err != nil {
		return err
	}
	return s.srv.Set(ctx, mwo.AttrPowerSetting, power)
}

// SetSelectedWattIndex records a SelectedWattIndex the device changed
// (WATTS), an index into SupportedWatts. ctx is the host's, entered as
// [MicrowaveServer.SetCookTime] enters it.
func (s *MicrowaveServer) SetSelectedWattIndex(ctx context.Context, index uint8) error {
	if !s.HasFeature(mwo.FeaturePowerInWatts) {
		return fmt.Errorf("%w: SelectedWattIndex needs WATTS", ErrMicrowaveValue)
	}
	if index > s.maxWattIndex() {
		return spec.Errorf(contract.StatusConstraintError, "appliance: watt index %d above %d", index, s.maxWattIndex())
	}
	return s.srv.Set(ctx, mwo.AttrSelectedWattIndex, index)
}

// powerLimits are chip's: the defaults, or the PWRLMTS attributes
// (MicrowaveOvenControlCluster.cpp:235-249).
func (s *MicrowaveServer) powerLimits() (minPower, maxPower, step uint8) {
	if !s.HasFeature(mwo.FeaturePowerNumberLimits) {
		return DefaultMinPower, DefaultMaxPower, DefaultPowerStep
	}
	return s.uint8Value(mwo.AttrMinPower), s.uint8Value(mwo.AttrMaxPower), s.uint8Value(mwo.AttrPowerStep)
}

// checkPower is chip's power rule: within the limits and on a step from the
// minimum, CONSTRAINT_ERROR otherwise
// (MicrowaveOvenControlCluster.cpp:251-260).
func (s *MicrowaveServer) checkPower(p uint8) error {
	minPower, maxPower, step := s.powerLimits()
	if p < minPower || p > maxPower {
		return spec.Errorf(contract.StatusConstraintError, "appliance: PowerSetting %d outside %d..%d", p, minPower, maxPower)
	}
	if step == 0 || (p-minPower)%step != 0 {
		return spec.Errorf(contract.StatusConstraintError, "appliance: PowerSetting %d not on a step of %d from %d", p, step, minPower)
	}
	return nil
}

func (s *MicrowaveServer) maxWattIndex() uint8 {
	v, _ := s.srv.Value(mwo.AttrSupportedWatts)
	l, _ := v.(uintList[uint16])
	return uint8(len(l) - 1) //nolint:gosec // at most 10 entries, at least one (constructor)
}

// setCookingParameters is chip's HandleSetCookingParameters
// (MicrowaveOvenControlCluster.cpp:195-318).
func (s *MicrowaveServer) setCookingParameters(ctx context.Context, fields any) (any, error) {
	req, ok := specserver.RequestOf[mwo.SetCookingParametersRequest](fields)
	if !ok {
		return nil, spec.Errorf(contract.StatusInvalidCommand, "appliance: SetCookingParameters fields %T", fields)
	}
	tx := s.srv.Begin(ctx)
	defer tx.Commit() // after op's release: see op
	s.op.Lock()
	defer s.op.Unlock()
	// Only in Stopped (MicrowaveOvenControlCluster.cpp:206-207).
	if st := s.oven.OperationalState(ctx); st != operationalStopped {
		return nil, spec.Errorf(contract.StatusInvalidInState, "appliance: OperationalState %d is not Stopped", st)
	}
	// StartAfterSetting needs OperationalState's Start
	// (MicrowaveOvenControlCluster.cpp:209-217).
	if req.StartAfterSetting != nil && !s.oven.StartSupported(ctx) {
		return nil, spec.Errorf(contract.StatusInvalidCommand, "appliance: StartAfterSetting without OperationalState Start")
	}
	start := req.StartAfterSetting != nil && *req.StartAfterSetting
	// CookMode defaults to the Normal mode, which must exist
	// (MicrowaveOvenControlCluster.cpp:220-226).
	normal, ok := s.oven.NormalMode(ctx)
	if !ok {
		return nil, spec.Errorf(contract.StatusInvalidCommand, "appliance: no Normal mode")
	}
	mode := normal
	if req.CookMode != nil {
		mode = *req.CookMode
	}
	if !s.oven.SupportedMode(ctx, mode) {
		return nil, spec.Errorf(contract.StatusConstraintError, "appliance: CookMode %d not supported", mode)
	}
	// CookTime defaults to 30 s and lies within 1..MaxCookTime
	// (MicrowaveOvenControlCluster.cpp:228-230).
	cookTime := DefaultCookTime
	if req.CookTime != nil {
		cookTime = *req.CookTime
	}
	if cookTime < 1 || cookTime > s.MaxCookTime() {
		return nil, spec.Errorf(contract.StatusConstraintError, "appliance: CookTime %d outside 1..%d", cookTime, s.MaxCookTime())
	}
	var power, watt *uint8
	values := map[datatype.AttributeID]any{mwo.AttrCookTime: cookTime}
	if s.HasFeature(mwo.FeaturePowerAsNumber) {
		// No WattSettingIndex (MicrowaveOvenControlCluster.cpp:239-242);
		// PowerSetting defaults to the maximum and is checked against the
		// limits (:251-260).
		if req.WattSettingIndex != nil {
			return nil, spec.Errorf(contract.StatusInvalidCommand, "appliance: WattSettingIndex with PWRNUM")
		}
		_, maxPower, _ := s.powerLimits()
		p := maxPower
		if req.PowerSetting != nil {
			p = *req.PowerSetting
		}
		if err := s.checkPower(p); err != nil {
			return nil, err
		}
		power = &p
		values[mwo.AttrPowerSetting] = p
	} else {
		// No PowerSetting (MicrowaveOvenControlCluster.cpp:278-280);
		// WattSettingIndex defaults to the last index and must not exceed it
		// (:283-291).
		if req.PowerSetting != nil {
			return nil, spec.Errorf(contract.StatusInvalidCommand, "appliance: PowerSetting with WATTS")
		}
		limit := s.maxWattIndex()
		w := limit
		if req.WattSettingIndex != nil {
			w = *req.WattSettingIndex
		}
		if w > limit {
			return nil, spec.Errorf(contract.StatusConstraintError, "appliance: WattSettingIndex %d above %d", w, limit)
		}
		watt = &w
		values[mwo.AttrSelectedWattIndex] = w
	}
	if err := s.oven.SetCookingParameters(ctx, mode, cookTime, start, power, watt); err != nil {
		return nil, hostError("SetCookingParameters", err)
	}
	// On success CookTime becomes the requested one
	// (MicrowaveOvenControlCluster.cpp:312-315).
	return nil, tx.SetAttributes(contract.OriginCommand, specbase.Values(values))
}

// addMoreTime is chip's HandleAddMoreTime
// (MicrowaveOvenControlCluster.cpp:320-339).
func (s *MicrowaveServer) addMoreTime(ctx context.Context, fields any) (any, error) {
	req, ok := specserver.RequestOf[mwo.AddMoreTimeRequest](fields)
	if !ok {
		return nil, spec.Errorf(contract.StatusInvalidCommand, "appliance: AddMoreTime fields %T", fields)
	}
	tx := s.srv.Begin(ctx)
	defer tx.Commit() // after op's release: see op
	s.op.Lock()
	defer s.op.Unlock()
	// Not in Error (MicrowaveOvenControlCluster.cpp:323-324).
	if st := s.oven.OperationalState(ctx); st == operationalStateErr {
		return nil, spec.Errorf(contract.StatusInvalidInState, "appliance: OperationalState is Error")
	}
	// The sum may not pass MaxCookTime
	// (MicrowaveOvenControlCluster.cpp:327-330).
	limit, current := s.MaxCookTime(), s.CookTime()
	if req.TimeToAdd > limit || current > limit-req.TimeToAdd {
		return nil, spec.Errorf(contract.StatusConstraintError, "appliance: %d + %d above MaxCookTime %d", current, req.TimeToAdd, limit)
	}
	final := current + req.TimeToAdd
	if err := s.oven.ModifyCookTime(ctx, final); err != nil {
		return nil, hostError("AddMoreTime", err)
	}
	return nil, tx.SetAttributes(contract.OriginCommand, specbase.Values{mwo.AttrCookTime: final})
}

// hostError is the answer to the host's refusal of cmd: the status a
// host's contract.StatusError or an im.StatusCodeError names, FAILURE for
// any other error (docs/guides/ports.md).
func hostError(cmd string, err error) error {
	if specserver.CarriesStatus(err) {
		return err
	}
	return spec.Errorf(contract.StatusFailure, "appliance: %s: %w", cmd, err)
}

// uintList is a list of unsigned integers that encodes itself, each entry
// at its smallest width as matter.js's TlvUInt writes it.
type uintList[T spec.Unsigned] []T

// EncodeTLV implements [spec.Encodable].
func (l uintList[T]) EncodeTLV(enc *tlv.Encoder, tag tlv.Tag) {
	spec.PutList(spec.PutUint[T])(enc, tag, []T(l))
}

// MatterStart implements [contract.Lifecycle]: it starts the
// [specserver.Server] MicrowaveServer wraps, whose lifecycle a type assertion on MicrowaveServer
// would not otherwise find.
func (s *MicrowaveServer) MatterStart(ctx context.Context) error { return s.srv.MatterStart(ctx) }

// MatterClose implements [contract.Lifecycle]: it closes the
// [specserver.Server] MicrowaveServer wraps, so its quieter attributes' timers end
// with the server.
func (s *MicrowaveServer) MatterClose(ctx context.Context) error { return s.srv.MatterClose(ctx) }
