// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2024 Project CHIP Authors, Apache-2.0.

package closure

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/cluster"
	"thingfabric.dev/go-fabric/cluster/spec"
	cd "thingfabric.dev/go-fabric/cluster/spec/closuredimension"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/changetx"
	"thingfabric.dev/go-fabric/internal/hostcall"
	"thingfabric.dev/go-fabric/internal/versiondef"
	"thingfabric.dev/go-fabric/schema"
)

// Parts of this file are ported from connectedhomeip:
//   - src/app/clusters/closure-dimension-server/ClosureDimensionCluster.cpp: the commands SetTarget and Step.

// ClosureDimension (0x0105) is built on its generated definition
// (cluster/spec/closuredimension; ADR 0013): the ids, the structs and
// enums with their codecs, the feature selection check, the
// feature-dependent attribute and command lists, the privileges (SetTarget
// and Step are timed) and the write answers come from it. matter.js's
// ClosureDimensionServer (packages/node/src/behaviors/closure-dimension/
// ClosureDimensionServer.ts) is empty, so the rules are those of
// connectedhomeip's server — the authority for a cluster matter.js has no
// server logic for (src/app/clusters/closure-dimension-server/
// ClosureDimensionCluster.cpp at the harness pin
// 043d5633caf595cf69465d9fe9ae69d58b729ab9):
//
//   - SetTarget (HandleSetTargetCommand,
//     ClosureDimensionCluster.cpp:464-567) with no field is INVALID_COMMAND;
//     a field of a feature the server lacks is ignored;
//   - a Position above 100.00 % is CONSTRAINT_ERROR; with LM it is
//     clamped into LimitRange, then rounded to the nearest multiple of
//     Resolution;
//   - a Latch the LatchControlModes do not allow remotely is
//     INVALID_IN_STATE; an unknown Speed is CONSTRAINT_ERROR;
//   - a null CurrentState, or with PS a missing or null current Position,
//     is INVALID_IN_STATE; a Position while latched, unless the same
//     command unlatches, is INVALID_IN_STATE;
//   - Step (HandleStepCommand, :569-669): an unknown Direction or zero
//     NumberOfSteps is CONSTRAINT_ERROR; a null CurrentState or Position,
//     or a latched closure, is INVALID_IN_STATE; the new target is the
//     current Position moved by NumberOfSteps × StepValue, a decrease
//     clamped at 0 (LimitRange.Min with LM) and an increase at 100.00 %
//     (LimitRange.Max with LM) — one bound each, so a Position outside
//     LimitRange can step to a target still outside it — and put on no
//     Resolution grid;
//   - the host's handler runs before TargetState changes, and its error is
//     FAILURE (:562, :663) — here the status it names, if it names one —,
//     as is a target TargetState refuses (:564,
//     :666) — after the handler ran: a SetTarget Position the rounding
//     takes above 100.00 % (a Resolution that does not divide 10000) and
//     a Step target off the Resolution grid (a StepValue, a current
//     Position or a ceiling that is not a multiple of Resolution) move the
//     device and answer FAILURE with TargetState unchanged;
//   - TargetState: a Position above 100.00 % or off the Resolution grid,
//     or a field of a feature the server lacks, is refused (SetTargetState,
//     :333-385);
//   - CurrentState (quality Q) is reported when it turns null or stops being
//     null, when its Position does, when Position reaches the target's, when
//     Latch or Speed changes, and otherwise at most once every 5 s
//     (SetCurrentState, :217-331);
//   - UnitRange: Min ≤ Max; with Millimeter both in 0..32767, with Degree
//     both in -360..360 and Max - Min ≤ 360 (SetUnitRange, :387-434);
//     LimitRange: Min ≤ Max ≤ 100.00 %, both multiples of Resolution
//     (SetLimitRange, :436-462).
//
// chip's constructor checks the feature selection
// (ClosureDimensionCluster.cpp:53-85); the definition's check is matter.js's
// and is stricter in one place: with PS it requires exactly one of
// Translation, Rotation and Modulation ("[PS].b"), where chip requires at
// most one.

// DeviceTypeClosurePanel is the ClosurePanel device type
// (closure-panel-device.element.ts:13 at 2fc8945be, id 0x231), which
// mandates ClosureDimension.
const DeviceTypeClosurePanel datatype.DeviceTypeID = 0x0231

// Percent100thsMax is 100.00 % (chip kPercents100thsMaxValue,
// ClosureDimensionCluster.cpp:41).
const Percent100thsMax uint16 = 10000

// positionQuietInterval is how often a Position change between two non-null
// values is reported at most (chip kPositionQuietReportingInterval,
// ClosureDimensionCluster.cpp:42).
const positionQuietInterval = 5 * time.Second

// DimensionConfig carries the construction parameters.
type DimensionConfig struct {
	// Version is the profile of the Matter version the server is built at;
	// required.
	Version *schema.VersionProfile
	// Features is the FeatureMap: PS, LT or both, the rest with PS.
	Features cd.Feature
	// Handler carries out SetTarget and Step; required.
	Handler cd.DimensionHandler

	// Resolution and StepValue (PS, fixed) are in 0.01 %, 1 to 10000. A
	// Resolution that does not divide 10000, or a StepValue that is not a
	// multiple of it, is admitted, and a command can then move the device
	// and answer FAILURE ([cd.DimensionHandler]); so can a Step from a
	// CurrentState Position off the Resolution grid, which the server
	// takes, whatever the Resolution and StepValue, unless the clamp to 0,
	// 100.00 % or LimitRange puts the target on a bound that is on the
	// grid.
	Resolution, StepValue uint16
	// Unit (UT, fixed) and UnitRange (UT, nullable: nil is null).
	Unit      cd.ClosureUnitEnum
	UnitRange *cd.UnitRangeStruct
	// LimitRange (LM).
	LimitRange cd.RangePercent100thsStruct
	// TranslationDirection (TR), RotationAxis and Overflow (RO),
	// ModulationType (MD), all fixed.
	TranslationDirection cd.TranslationDirectionEnum
	RotationAxis         cd.RotationAxisEnum
	Overflow             cd.OverflowEnum
	ModulationType       cd.ModulationTypeEnum
	// LatchControlModes (LT, fixed) says which latch changes a controller
	// may request.
	LatchControlModes cd.LatchControlModesBitmap

	// CurrentState and TargetState are the initial states; nil is null.
	CurrentState, TargetState *cd.DimensionStateStruct

	// Clock is the server's time source. Nil is [clock.System].
	Clock clock.Clock
}

// ClosureDimension errors.
var (
	ErrNoDimensionHandler = errors.New("closure: a DimensionHandler is required")
	// ErrDimensionValue: a value chip's setters refuse (CHIP_ERROR_
	// INVALID_ARGUMENT or CHIP_ERROR_UNSUPPORTED_CHIP_FEATURE).
	ErrDimensionValue = errors.New("closure: value outside the cluster's rules")
)

// DimensionServer implements [contract.ClusterServer] for
// ClosureDimension. The lists, globals and privileges are the embedded
// [specserver.Elements]'s.
type DimensionServer struct {
	// profile is the Matter version the server is built at.
	profile *schema.VersionProfile

	*specserver.Elements
	changes cluster.AttributeChanges
	// held routes MatterInvoke through [specserver.InvokeHeld] — the request
	// admitted and the response checked with the server's attributes, a
	// host handler ([DimensionServer.Handle]) ahead of the server's own
	// logic; events and veto are the server's.
	held     specserver.SelfHeld
	events   specserver.Events
	veto     specserver.WriteVeto
	embedded contract.DataVersionTracker
	cfg      DimensionConfig

	// mu guards current, lastPosDirt, limit, target and unitRange.
	mu          sync.Mutex
	current     *cd.DimensionStateStruct
	target      *cd.DimensionStateStruct
	unitRange   *cd.UnitRangeStruct
	limit       cd.RangePercent100thsStruct
	lastPosDirt time.Time // the last reported Position change
}

// OnAttributeChange implements [contract.AttributeChangeNotifier]
// (cluster.AttributeChanges.OnAttributeChange).
func (s *DimensionServer) OnAttributeChange(cb func(ctx context.Context, change contract.Change)) (unsubscribe func()) {
	return s.changes.OnAttributeChange(cb)
}

// OnAttributeReport implements [contract.AttributeReportNotifier].
func (s *DimensionServer) OnAttributeReport(cb func(ctx context.Context, change contract.Change)) (unsubscribe func()) {
	return s.changes.OnAttributeReport(cb)
}

// SettleChanges implements [contract.ChangeSettler].
func (s *DimensionServer) SettleChanges(ctx context.Context) { s.changes.SettleChanges(ctx) }

// Compile-time assertions.
var (
	_ contract.ClusterServer           = (*DimensionServer)(nil)
	_ contract.ClusterDataVersion      = (*DimensionServer)(nil)
	_ contract.AttributeChangeNotifier = (*DimensionServer)(nil)
)

// NewDimension builds a ClosureDimension server.
func NewDimension(cfg DimensionConfig) (*DimensionServer, error) {
	if err := versiondef.Check(cfg.Version, "closure.DimensionConfig"); err != nil {
		return nil, err
	}
	if cfg.Handler == nil {
		return nil, ErrNoDimensionHandler
	}
	cfg.Clock = clock.Or(cfg.Clock)
	s := &DimensionServer{profile: cfg.Version, cfg: cfg}
	srv, err := newHeld(cd.Definition(cfg.Version), specserver.Selection{Features: uint32(cfg.Features)}, specserver.LocalRead(s), s.invoke)
	if err != nil {
		return nil, fmt.Errorf("closure: %w", err)
	}
	s.Elements, s.held = srv.Elements, specserver.NewSelfHeld(srv)
	if err := s.checkFixed(); err != nil {
		return nil, err
	}
	if s.has(cd.FeatureUnit) {
		if err := s.checkUnitRange(cfg.UnitRange); err != nil {
			return nil, err
		}
		s.unitRange = clone(cfg.UnitRange)
	}
	if s.has(cd.FeatureLimitation) {
		if err := s.checkLimitRange(cfg.LimitRange); err != nil {
			return nil, err
		}
		s.limit = cfg.LimitRange
	}
	if cfg.CurrentState != nil {
		if err := s.checkState(*cfg.CurrentState, false); err != nil {
			return nil, err
		}
		s.current = cloneState(cfg.CurrentState)
	}
	if cfg.TargetState != nil {
		if err := s.checkState(*cfg.TargetState, true); err != nil {
			return nil, err
		}
		s.target = cloneState(cfg.TargetState)
	}
	return s, nil
}

func (s *DimensionServer) has(f cd.Feature) bool { return s.FeatureMap()&uint32(f) != 0 }

func clone[T any](p *T) *T {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

// cloneState is a deep copy of a DimensionState, nil for nil: the
// generated Clone, so a state handed in or out shares no field with the
// one the server holds.
func cloneState(p *cd.DimensionStateStruct) *cd.DimensionStateStruct {
	if p == nil {
		return nil
	}
	v := p.Clone()
	return &v
}

func dimInvalid(format string, args ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{ErrDimensionValue}, args...)...)
}

// checkFixed holds the fixed attributes to the definition: Resolution and
// StepValue "0.01% to 10000" (1 to 10000 in 0.01 %), the enums defined.
func (s *DimensionServer) checkFixed() error {
	c := s.cfg
	if s.has(cd.FeaturePositioning) {
		for name, v := range map[string]uint16{"Resolution": c.Resolution, "StepValue": c.StepValue} {
			if v < 1 || v > Percent100thsMax {
				return dimInvalid("%s %d outside 1..%d", name, v, Percent100thsMax)
			}
		}
	}
	enums := []struct {
		feature cd.Feature
		def     *spec.Enum
		v       uint8
	}{
		{cd.FeatureUnit, cd.ClosureUnitEnumDef(s.profile), uint8(c.Unit)},
		{cd.FeatureTranslation, cd.TranslationDirectionEnumDef(s.profile), uint8(c.TranslationDirection)},
		{cd.FeatureRotation, cd.RotationAxisEnumDef(s.profile), uint8(c.RotationAxis)},
		{cd.FeatureRotation, cd.OverflowEnumDef(s.profile), uint8(c.Overflow)},
		{cd.FeatureModulation, cd.ModulationTypeEnumDef(s.profile), uint8(c.ModulationType)},
	}
	for _, e := range enums {
		if s.has(e.feature) && !s.EnumSupported(e.def, uint64(e.v)) {
			return dimInvalid("%s %d", e.def.Name, e.v)
		}
	}
	if s.has(cd.FeatureMotionLatching) && c.LatchControlModes&^(cd.LatchControlModesRemoteLatching|cd.LatchControlModesRemoteUnlatching) != 0 {
		return dimInvalid("LatchControlModes 0x%02X", uint8(c.LatchControlModes))
	}
	return nil
}

// checkUnitRange is chip's SetUnitRange
// (ClosureDimensionCluster.cpp:387-434).
func (s *DimensionServer) checkUnitRange(r *cd.UnitRangeStruct) error {
	if r == nil {
		return nil
	}
	if r.Min > r.Max {
		return dimInvalid("UnitRange %d > %d", r.Min, r.Max)
	}
	switch s.cfg.Unit {
	case cd.ClosureUnitMillimeter:
		if r.Min < 0 || r.Max < 0 { // the upper bound 32767 is the int16's own
			return dimInvalid("UnitRange %d..%d is not 0..32767 mm", r.Min, r.Max)
		}
	case cd.ClosureUnitDegree:
		if r.Min < -360 || r.Max > 360 || int32(r.Max)-int32(r.Min) > 360 {
			return dimInvalid("UnitRange %d..%d is not a span within -360..360°", r.Min, r.Max)
		}
	}
	return nil
}

// checkLimitRange is chip's SetLimitRange
// (ClosureDimensionCluster.cpp:436-462).
func (s *DimensionServer) checkLimitRange(r cd.RangePercent100thsStruct) error {
	switch {
	case r.Min > r.Max || r.Max > Percent100thsMax:
		return dimInvalid("LimitRange %d..%d", r.Min, r.Max)
	case s.cfg.Resolution > 0 && (r.Min%s.cfg.Resolution != 0 || r.Max%s.cfg.Resolution != 0):
		return dimInvalid("LimitRange %d..%d is not on Resolution %d", r.Min, r.Max, s.cfg.Resolution)
	}
	return nil
}

// checkState is chip's validation in SetCurrentState
// (ClosureDimensionCluster.cpp:238-310) and SetTargetState (:339-380): each
// field needs its feature, a Position is at most 100.00 % (and for a target
// on the Resolution grid), a Speed is a known value.
func (s *DimensionServer) checkState(st cd.DimensionStateStruct, target bool) error {
	if st.Position != nil {
		if !s.has(cd.FeaturePositioning) {
			return dimInvalid("Position without Positioning")
		}
		if p := st.Position; !p.Null {
			if p.Value > Percent100thsMax {
				return dimInvalid("Position %d", p.Value)
			}
			if target && p.Value%s.cfg.Resolution != 0 {
				return dimInvalid("target Position %d is not on Resolution %d", p.Value, s.cfg.Resolution)
			}
		}
	}
	if st.Latch != nil && !s.has(cd.FeatureMotionLatching) {
		return dimInvalid("Latch without MotionLatching")
	}
	if st.Speed != nil {
		if !s.has(cd.FeatureSpeed) {
			return dimInvalid("Speed without Speed")
		}
		if !s.EnumSupported(cd.ThreeLevelAutoEnumDef(s.profile), uint64(*st.Speed)) {
			return dimInvalid("Speed %d", *st.Speed)
		}
	}
	return nil
}

func (s *DimensionServer) tracker() *contract.DataVersionTracker {
	return &s.embedded
}

// dimensionState are the attributes that change; the others are the
// configuration's.
var dimensionState = []datatype.AttributeID{cd.AttrCurrentState, cd.AttrTargetState, cd.AttrUnitRange, cd.AttrLimitRange}

// store runs change under s.mu and tells what it moved as one change of origin:
// the data version advances once. A CurrentState that change calls quiet goes to
// the change listeners alone. A change that fails has stored nothing. The
// listeners are told under ctx, without the command it may have been handed out
// for.
func (s *DimensionServer) store(ctx context.Context, origin contract.Origin, change func() (quiet bool, err error)) error {
	st := s.changes.Lock(&s.mu)
	defer st.Unlock()
	before := changetx.Snapshot(dimensionState, s.valueLocked)
	quiet, err := change()
	if err != nil {
		return err
	}
	changed := changetx.Changed(before, s.valueLocked)
	if len(changed) == 0 {
		return nil
	}
	s.tracker().Bump()
	ctx = hostcall.PastCommand(ctx)
	st.ChangedValues(ctx, origin, changed)
	var reported []datatype.AttributeID
	for _, c := range changed {
		if !quiet || c.ID != cd.AttrCurrentState {
			reported = append(reported, c.ID)
		}
	}
	st.ReportFrom(ctx, origin, reported...)
	return nil
}

// Handle implements [specserver.CommandRegistrar] ([specserver.SelfHeld.Handle]).
func (s *DimensionServer) Handle(cmdID datatype.CommandID, fn specserver.CommandHandler) error {
	return s.held.Handle(cmdID, fn)
}

// EmitEvent implements [specserver.EventEmitting]. ClosureDimension defines no event, so
// every event is refused with [specserver.ErrNotEmitted].
//
// ctx is the host's, entered by the emit as [specserver.Events.EmitEvent]
// enters it.
func (s *DimensionServer) EmitEvent(ctx context.Context, eventID datatype.EventID, data any) error {
	return s.events.EmitEvent(ctx, s.Elements, eventID, data)
}

// SetBeforeWrite implements [specserver.BeforeWriteSetter] ([specserver.WriteVeto]).
func (s *DimensionServer) SetBeforeWrite(fn func(ctx context.Context, attrID datatype.AttributeID, value any) error) {
	s.veto.Set(fn)
}

// MatterDataVersion implements [contract.ClusterDataVersion].
func (s *DimensionServer) MatterDataVersion() datatype.DataVersion { return s.tracker().Current() }

// The description's Reportable lists the attributes whose change is reported at once:
// every served one but CurrentState, whose quality is Q and whose reports
// follow chip's rules (see [DimensionServer.SetCurrentState]).
func (s *DimensionServer) describeReportable() []datatype.AttributeID {
	out := make([]datatype.AttributeID, 0, 8)
	for _, id := range s.Elements.MatterDescribe().Attributes {
		if id != cd.AttrCurrentState {
			out = append(out, id)
		}
	}
	return out
}

// MatterDescribe implements [contract.ClusterServer].
//
// The description's Reportable lists the attributes whose change is reported at once:
// every served one but CurrentState, whose quality is Q and whose reports
// follow chip's rules (see [DimensionServer.SetCurrentState]).
func (s *DimensionServer) MatterDescribe() contract.ClusterDescription {
	d := s.Elements.MatterDescribe()
	d.Reportable = s.describeReportable()
	return d
}

// MatterRead resolves an attribute.
func (s *DimensionServer) MatterRead(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	if v, ok := s.ReadGlobal(attrID); ok {
		return v, true
	}
	if !s.Serves(attrID) {
		return nil, false
	}
	if slices.Contains(dimensionState, attrID) {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.valueLocked(attrID), true
	}
	// Enums and bitmaps read as their uint8, the form the bridge's value
	// writer encodes.
	c := s.cfg
	switch attrID {
	case cd.AttrResolution:
		return c.Resolution, true
	case cd.AttrStepValue:
		return c.StepValue, true
	case cd.AttrUnit:
		return uint8(c.Unit), true
	case cd.AttrTranslationDirection:
		return uint8(c.TranslationDirection), true
	case cd.AttrRotationAxis:
		return uint8(c.RotationAxis), true
	case cd.AttrOverflow:
		return uint8(c.Overflow), true
	case cd.AttrModulationType:
		return uint8(c.ModulationType), true
	}
	// LatchControlModes, the last attribute Serves admits.
	return uint8(c.LatchControlModes), true
}

// valueLocked is what a read answers for attrID, one of [dimensionState]. The
// caller holds s.mu.
func (s *DimensionServer) valueLocked(attrID datatype.AttributeID) any {
	switch attrID {
	case cd.AttrCurrentState:
		return stateValue(s.current)
	case cd.AttrTargetState:
		return stateValue(s.target)
	case cd.AttrUnitRange:
		if s.unitRange == nil {
			return nil
		}
		return *s.unitRange
	}
	return s.limit
}

// stateValue is a nullable DimensionState in its read form: nil for null.
func stateValue(p *cd.DimensionStateStruct) any {
	if p == nil {
		return nil
	}
	return *p
}

// MatterWrite refuses every write: every attribute is read-only, and the
// definition answers each with its status.
func (s *DimensionServer) MatterWrite(ctx context.Context, attrID datatype.AttributeID, value any) ([]datatype.AttributeID, error) {
	v, err := s.ValidateWrite(attrID, value, nil)
	if err != nil {
		return nil, err
	}
	if err := s.veto.Check(ctx, attrID, spec.Stored(cd.Definition(s.profile).Attribute(attrID).Type, v)); err != nil {
		return nil, err
	}
	return nil, nil
}

// MatterInvoke carries out SetTarget and Step; both answer with a status
// only.
func (s *DimensionServer) MatterInvoke(ctx context.Context, cmdID datatype.CommandID, fields any) (any, error) {
	if !s.Accepts(cmdID) {
		return nil, im.UnsupportedCommandf("closure: command 0x%02X is not supported", cmdID)
	}
	ctx, end := hostcall.ForCommand(ctx, s)
	defer end()
	return specserver.InvokeHeld(ctx, &s.held, cmdID, fields)
}

// invoke is the server's own SetTarget and Step, which [specserver.InvokeHeld]
// runs when the host registered no handler.
//
// GroupedSetTarget and GroupedStep, which a version that has them demands
// without Access, are SetTarget and Step under another id, a host's handler of
// those included. Mirrors connectedhomeip
// src/app/clusters/closure-dimension-server/ClosureDimensionCluster.cpp:202-211
// (GroupedSetTarget, GroupedStep) at 043d5633.
func (s *DimensionServer) invoke(ctx context.Context, cmdID datatype.CommandID, fields any) (any, error) {
	switch cmdID {
	case cd.CmdSetTarget:
		req, ok := dimRequest[cd.SetTargetRequest](fields)
		if !ok {
			return nil, spec.Errorf(contract.StatusInvalidCommand, "closure: SetTarget fields %T", fields)
		}
		return nil, s.setTarget(ctx, req)
	case cd.CmdGroupedSetTarget:
		req, ok := dimRequest[cd.GroupedSetTargetRequest](fields)
		if !ok {
			return nil, spec.Errorf(contract.StatusInvalidCommand, "closure: GroupedSetTarget fields %T", fields)
		}
		return specserver.InvokeHeld(ctx, &s.held, cd.CmdSetTarget, cd.SetTargetRequest(req))
	case cd.CmdGroupedStep:
		req, ok := dimRequest[cd.GroupedStepRequest](fields)
		if !ok {
			return nil, spec.Errorf(contract.StatusInvalidCommand, "closure: GroupedStep fields %T", fields)
		}
		return specserver.InvokeHeld(ctx, &s.held, cd.CmdStep, cd.StepRequest(req))
	}
	// Step, the last command Accepts admits.
	req, ok := dimRequest[cd.StepRequest](fields)
	if !ok {
		return nil, spec.Errorf(contract.StatusInvalidCommand, "closure: Step fields %T", fields)
	}
	return nil, s.step(ctx, req)
}

// dimRequest takes a generated request by value or by pointer.
func dimRequest[T any](fields any) (T, bool) {
	switch f := fields.(type) {
	case *T:
		if f != nil {
			return *f, true
		}
	case T:
		return f, true
	}
	var zero T
	return zero, false
}

// setTarget is chip's HandleSetTargetCommand
// (ClosureDimensionCluster.cpp:464-567).
func (s *DimensionServer) setTarget(ctx context.Context, req cd.SetTargetRequest) error {
	if req.Position == nil && req.Latch == nil && req.Speed == nil {
		return spec.Errorf(contract.StatusInvalidCommand, "closure: SetTarget without a field")
	}
	s.mu.Lock()
	current := cloneState(s.current)
	s.mu.Unlock()

	// The fields the command sets; they are merged into the target as it
	// is after the handler ran (mergeTarget).
	var target cd.DimensionStateStruct
	position := clone(req.Position)
	if position != nil && s.has(cd.FeaturePositioning) {
		if *position > Percent100thsMax {
			return spec.Errorf(contract.StatusConstraintError, "closure: Position %d", *position)
		}
		if s.has(cd.FeatureLimitation) {
			s.mu.Lock()
			limit := s.limit
			s.mu.Unlock()
			*position = min(max(*position, limit.Min), limit.Max)
		}
		if res := s.cfg.Resolution; *position%res != 0 {
			*position = (*position + res/2) / res * res
		}
		target.Position = &spec.Nullable[uint16]{Value: *position}
	}
	if req.Latch != nil && s.has(cd.FeatureMotionLatching) {
		modes := s.cfg.LatchControlModes
		if (*req.Latch && modes&cd.LatchControlModesRemoteLatching == 0) || (!*req.Latch && modes&cd.LatchControlModesRemoteUnlatching == 0) {
			return spec.Errorf(contract.StatusInvalidInState, "closure: Latch %v is not remotely controllable", *req.Latch)
		}
		target.Latch = &spec.Nullable[bool]{Value: *req.Latch}
	}
	if req.Speed != nil && s.has(cd.FeatureSpeed) {
		if !s.EnumSupported(cd.ThreeLevelAutoEnumDef(s.profile), uint64(*req.Speed)) {
			return spec.Errorf(contract.StatusConstraintError, "closure: Speed %d", *req.Speed)
		}
		target.Speed = clone(req.Speed)
	}
	if current == nil {
		return spec.Errorf(contract.StatusInvalidInState, "closure: CurrentState is null")
	}
	if s.has(cd.FeaturePositioning) && (current.Position == nil || current.Position.Null) {
		return spec.Errorf(contract.StatusInvalidInState, "closure: the current Position is unknown")
	}
	// A position change while latched needs the same command to unlatch
	// (ClosureDimensionCluster.cpp:548-559); chip asks for the request's
	// Position, whatever the feature selection.
	if s.has(cd.FeatureMotionLatching) && req.Position != nil && latched(current) && (req.Latch == nil || *req.Latch) {
		return spec.Errorf(contract.StatusInvalidInState, "closure: latched; a position change must unlatch")
	}
	if err := s.cfg.Handler.SetTarget(ctx, position, req.Latch, req.Speed); err != nil {
		return handlerRefusal("SetTarget", err)
	}
	if err := s.mergeTarget(ctx, target); err != nil {
		return spec.Errorf(contract.StatusFailure, "closure: SetTarget: %w", err)
	}
	return nil
}

// mergeTarget stores the fields set gives — Position, Latch, Speed, each
// when not nil — into TargetState as it is when the command stores it, so a
// field the host's SetTargetState changed while the handler ran, and the
// command did not set, survives. The merged state is checked as
// SetTargetState checks one.
func (s *DimensionServer) mergeTarget(ctx context.Context, set cd.DimensionStateStruct) error {
	return s.store(ctx, contract.OriginCommand, func() (bool, error) {
		next := cd.DimensionStateStruct{}
		if target := cloneState(s.target); target != nil {
			next = *target
		}
		if set.Position != nil {
			next.Position = set.Position
		}
		if set.Latch != nil {
			next.Latch = set.Latch
		}
		if set.Speed != nil {
			next.Speed = set.Speed
		}
		return false, s.setTargetStateLocked(&next)
	})
}

// handlerRefusal is the answer to a handler's refusal of cmd: the status
// a host's contract.StatusError or an im.StatusCodeError names, FAILURE
// for any other error (docs/guides/ports.md).
func handlerRefusal(cmd string, err error) error {
	if specserver.CarriesStatus(err) {
		return err
	}
	return spec.Errorf(contract.StatusFailure, "closure: %s: %w", cmd, err)
}

// latched reports whether st's Latch is a non-null true.
func latched(st *cd.DimensionStateStruct) bool {
	return st.Latch != nil && !st.Latch.Null && st.Latch.Value
}

// step is chip's HandleStepCommand (ClosureDimensionCluster.cpp:569-669).
func (s *DimensionServer) step(ctx context.Context, req cd.StepRequest) error {
	if !s.EnumSupported(cd.StepDirectionEnumDef(s.profile), uint64(req.Direction)) {
		return spec.Errorf(contract.StatusConstraintError, "closure: Direction %d", req.Direction)
	}
	if req.NumberOfSteps == 0 {
		return spec.Errorf(contract.StatusConstraintError, "closure: NumberOfSteps 0")
	}
	s.mu.Lock()
	current := cloneState(s.current)
	limit := s.limit
	s.mu.Unlock()

	var target cd.DimensionStateStruct // the fields Step sets (mergeTarget)

	if req.Speed != nil && s.has(cd.FeatureSpeed) {
		if !s.EnumSupported(cd.ThreeLevelAutoEnumDef(s.profile), uint64(*req.Speed)) {
			return spec.Errorf(contract.StatusConstraintError, "closure: Speed %d", *req.Speed)
		}
		target.Speed = clone(req.Speed)
	}
	if current == nil || current.Position == nil || current.Position.Null {
		return spec.Errorf(contract.StatusInvalidInState, "closure: the current Position is unknown")
	}
	if s.has(cd.FeatureMotionLatching) && latched(current) {
		return spec.Errorf(contract.StatusInvalidInState, "closure: latched; Step cannot move")
	}
	delta := uint32(req.NumberOfSteps) * uint32(s.cfg.StepValue)
	pos := uint32(current.Position.Value)
	lm := s.has(cd.FeatureLimitation)
	if req.Direction == cd.StepDirectionDecrease {
		pos -= min(pos, delta)
		if lm {
			pos = max(pos, uint32(limit.Min))
		}
	} else {
		ceiling := uint32(Percent100thsMax)
		if lm {
			ceiling = uint32(limit.Max)
		}
		pos = min(pos+delta, ceiling)
	}
	if err := s.cfg.Handler.Step(ctx, req.Direction, req.NumberOfSteps, req.Speed); err != nil {
		return handlerRefusal("Step", err)
	}
	target.Position = &spec.Nullable[uint16]{Value: uint16(pos)} //nolint:gosec // at most the ceiling, 10000
	if err := s.mergeTarget(ctx, target); err != nil {
		return spec.Errorf(contract.StatusFailure, "closure: Step: %w", err)
	}
	return nil
}

// CurrentState returns the current state; nil is null.
func (s *DimensionServer) CurrentState() *cd.DimensionStateStruct {
	s.mu.Lock()
	defer s.mu.Unlock()
	return cloneState(s.current)
}

// TargetState returns the target state; nil is null.
func (s *DimensionServer) TargetState() *cd.DimensionStateStruct {
	s.mu.Lock()
	defer s.mu.Unlock()
	return cloneState(s.target)
}

// SetCurrentState records the device's state; nil is null. It is refused as
// chip's SetCurrentState refuses a value
// (ClosureDimensionCluster.cpp:230-331), and reported per its rules
// (:217-229): at once when CurrentState or its Position changes to or from
// null, when the Position reaches the target's, when Latch or Speed changes;
// any other Position change at most once every 5 s. A change held back is
// stored and read, and advances the data version — the change listeners are
// told — but is not reported, then or later: chip's quiet change. Mirrors
// connectedhomeip ClosureDimensionCluster.cpp:327-328 at 043d5633, which
// notifies a held-back Position with kQuiet, and
// DefaultServerCluster.cpp:100-102, which increases the data version for
// every notification type (AttributeChangeListener.h:42-48: kQuiet is visible
// on a read, not reported).
//
// ctx is the host's: entered (internal/hostcall.Enter), the change's
// observers see it, and the call is not abortable.
func (s *DimensionServer) SetCurrentState(ctx context.Context, st *cd.DimensionStateStruct) error {
	ctx, origin := changetx.EnterHost(ctx, s)
	return s.store(ctx, origin, func() (bool, error) { return s.setCurrentStateLocked(st) })
}

// setCurrentStateLocked is [DimensionServer.SetCurrentState] in a hold of s.mu,
// with whether the change is quiet: stored, told to the host and not reported.
func (s *DimensionServer) setCurrentStateLocked(st *cd.DimensionStateStruct) (quiet bool, err error) {
	if st != nil {
		if err := s.checkState(*st, false); err != nil {
			return false, err
		}
	}
	old := s.current
	if equalState(old, st) {
		return false, nil
	}
	dirty := (old == nil) != (st == nil)
	if st != nil && old != nil {
		dirty = dirty || !equalNullable(old.Latch, st.Latch) || !equalPtr(old.Speed, st.Speed)
	}
	if st != nil && st.Position != nil {
		var was *spec.Nullable[uint16]
		if old != nil {
			was = old.Position
		}
		if !equalNullable(was, st.Position) {
			now := s.cfg.Clock.Now()
			reached := s.target != nil && s.target.Position != nil && !s.target.Position.Null && equalNullable(s.target.Position, st.Position)
			nullness := was == nil || was.Null != st.Position.Null
			if reached || nullness || s.lastPosDirt.IsZero() || now.Sub(s.lastPosDirt) >= positionQuietInterval {
				s.lastPosDirt = now
				dirty = true
			}
		}
	}
	s.current = cloneState(st)
	return !dirty, nil
}

// SetTargetState records a target the device took on its own; nil is null. It
// is refused as chip's SetTargetState refuses a value
// (ClosureDimensionCluster.cpp:339-380).
//
// ctx is the host's, entered as [DimensionServer.SetCurrentState] enters it.
func (s *DimensionServer) SetTargetState(ctx context.Context, st *cd.DimensionStateStruct) error {
	ctx, origin := changetx.EnterHost(ctx, s)
	return s.store(ctx, origin, func() (bool, error) { return false, s.setTargetStateLocked(st) })
}

// setTargetStateLocked is [DimensionServer.SetTargetState] in a hold of s.mu.
func (s *DimensionServer) setTargetStateLocked(st *cd.DimensionStateStruct) error {
	if st != nil {
		if err := s.checkState(*st, true); err != nil {
			return err
		}
	}
	if !equalState(s.target, st) {
		s.target = cloneState(st)
	}
	return nil
}

// SetUnitRange changes UnitRange (UT); nil is null.
//
// ctx is the host's, entered as [DimensionServer.SetCurrentState] enters it.
func (s *DimensionServer) SetUnitRange(ctx context.Context, r *cd.UnitRangeStruct) error {
	ctx, origin := changetx.EnterHost(ctx, s)
	return s.store(ctx, origin, func() (bool, error) { return false, s.setUnitRangeLocked(r) })
}

// setUnitRangeLocked is [DimensionServer.SetUnitRange] in a hold of s.mu.
func (s *DimensionServer) setUnitRangeLocked(r *cd.UnitRangeStruct) error {
	if !s.has(cd.FeatureUnit) {
		return dimInvalid("UnitRange without Unit")
	}
	if err := s.checkUnitRange(r); err != nil {
		return err
	}
	s.unitRange = clone(r)
	return nil
}

// SetLimitRange changes LimitRange (LM).
//
// ctx is the host's, entered as [DimensionServer.SetCurrentState] enters it.
func (s *DimensionServer) SetLimitRange(ctx context.Context, r cd.RangePercent100thsStruct) error {
	ctx, origin := changetx.EnterHost(ctx, s)
	return s.store(ctx, origin, func() (bool, error) { return false, s.setLimitRangeLocked(r) })
}

// setLimitRangeLocked is [DimensionServer.SetLimitRange] in a hold of s.mu.
func (s *DimensionServer) setLimitRangeLocked(r cd.RangePercent100thsStruct) error {
	if !s.has(cd.FeatureLimitation) {
		return dimInvalid("LimitRange without Limitation")
	}
	if err := s.checkLimitRange(r); err != nil {
		return err
	}
	s.limit = r
	return nil
}

func equalPtr[T comparable](a, b *T) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// equalNullable compares two optional nullable fields: absent equals
// absent, null equals null.
func equalNullable[T comparable](a, b *spec.Nullable[T]) bool {
	if a == nil || b == nil {
		return a == b
	}
	if a.Null || b.Null {
		return a.Null == b.Null
	}
	return a.Value == b.Value
}

func equalState(a, b *cd.DimensionStateStruct) bool {
	if a == nil || b == nil {
		return a == b
	}
	return equalNullable(a.Position, b.Position) && equalNullable(a.Latch, b.Latch) && equalPtr(a.Speed, b.Speed)
}
