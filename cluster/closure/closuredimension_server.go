// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package closure

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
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
)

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
// 6170af8461b10b1766044122ac83332c6d00ab20; line numbers below are that
// file's):
//
//   - SetTarget with no field is INVALID_COMMAND (:461); a field of a
//     feature the server lacks is ignored (:476, :510, :524);
//   - a Position above 100.00 % is CONSTRAINT_ERROR (:478); with LM it is
//     clamped into LimitRange (:482-494), then rounded to the nearest
//     multiple of Resolution (:496-505);
//   - a Latch the LatchControlModes do not allow remotely is
//     INVALID_IN_STATE (:514-518); an unknown Speed is CONSTRAINT_ERROR
//     (:526);
//   - a null CurrentState, or with PS a missing or null current Position,
//     is INVALID_IN_STATE (:531-537); a Position while latched, unless the
//     same command unlatches, is INVALID_IN_STATE (:541-552);
//   - Step: an unknown Direction or zero NumberOfSteps is CONSTRAINT_ERROR
//     (:566-567); a null CurrentState or Position, or a latched closure,
//     is INVALID_IN_STATE (:589-605); the new target is the current
//     Position moved by NumberOfSteps × StepValue, a decrease clamped at 0
//     (LimitRange.Min with LM) and an increase at 100.00 % (LimitRange.Max
//     with LM) — one bound each, so a Position outside LimitRange can step
//     to a target still outside it (:607-653, :632-646; R2-P6-fsm-1587) —
//     and put on no Resolution grid;
//   - the host's handler runs before TargetState changes, and its error is
//     FAILURE (:555, :656), as is a target TargetState refuses (:557,
//     :659) — after the handler ran: a SetTarget Position the rounding
//     takes above 100.00 % (a Resolution that does not divide 10000) and
//     a Step target off the Resolution grid (a StepValue, a current
//     Position or a ceiling that is not a multiple of Resolution) move the
//     device and answer FAILURE with TargetState unchanged (R2-P6-fsm-1581,
//     -1582);
//   - TargetState: a Position above 100.00 % or off the Resolution grid,
//     or a field of a feature the server lacks, is refused (:326-378);
//   - CurrentState (quality Q) is reported when it changes to or from
//     null, when Position changes to or from null, when Position reaches
//     the target's, when Latch or Speed changes, and otherwise at most once
//     every 5 s (:210-324);
//   - UnitRange: Min ≤ Max; with Millimeter both in 0..32767, with Degree
//     both in -360..360 and Max - Min ≤ 360 (:380-427); LimitRange: Min ≤
//     Max ≤ 100.00 %, both multiples of Resolution (:429-455).
//
// chip's constructor checks the feature selection (:53-78); the
// definition's check is matter.js's and is stricter in one place: with
// PS it requires exactly one of Translation, Rotation and Modulation
// ("[PS].b"), where chip requires at most one.

// ClusterIDClosureDimension is the ClosureDimension cluster id.
const ClusterIDClosureDimension = cd.ClusterID

// DeviceTypeClosurePanel is the ClosurePanel device type
// (closure-panel-device.element.ts:13 at db91886c, id 0x231), which
// mandates ClosureDimension.
const DeviceTypeClosurePanel datatype.DeviceTypeID = 0x0231

// The ClosureDimension datatypes, from the generated definition.
type (
	// DimensionFeature is a ClosureDimension FeatureMap bit.
	DimensionFeature = cd.Feature
	// DimensionState is the DimensionStateStruct of CurrentState and
	// TargetState.
	DimensionState = cd.DimensionStateStruct
	// UnitRange is the UnitRangeStruct.
	UnitRange = cd.UnitRangeStruct
	// LimitRange is the RangePercent100thsStruct of LimitRange.
	LimitRange = cd.RangePercent100thsStruct
	// ThreeLevelAuto is the ThreeLevelAutoEnum of a Speed.
	ThreeLevelAuto = cd.ThreeLevelAutoEnum
	// StepDirection is the StepDirectionEnum.
	StepDirection = cd.StepDirectionEnum
	// LatchControlModes is the LatchControlModesBitmap.
	LatchControlModes = cd.LatchControlModesBitmap
)

// ClosureDimension features.
const (
	DimensionFeaturePositioning    = cd.FeaturePositioning    // PS
	DimensionFeatureMotionLatching = cd.FeatureMotionLatching // LT
	DimensionFeatureUnit           = cd.FeatureUnit           // UT, with PS
	DimensionFeatureLimitation     = cd.FeatureLimitation     // LM, with PS
	DimensionFeatureSpeed          = cd.FeatureSpeed          // SP, with PS
	DimensionFeatureTranslation    = cd.FeatureTranslation    // TR, with PS
	DimensionFeatureRotation       = cd.FeatureRotation       // RO, with PS
	DimensionFeatureModulation     = cd.FeatureModulation     // MD, with PS
)

// Percent100thsMax is 100.00 % (chip kPercents100thsMaxValue, :41).
const Percent100thsMax uint16 = 10000

// positionQuietInterval is how often a Position change between two
// non-null values is reported at most (chip
// kPositionQuietReportingInterval, :42).
const positionQuietInterval = 5 * time.Second

// DimensionHandler carries out the commands on the device. It is called
// after the server's checks and before TargetState changes; an error
// answers FAILURE and leaves TargetState as it was. Its success does not
// make the command succeed: a target TargetState refuses after it — a
// SetTarget Position rounded above 100.00 %, a Step target off the
// Resolution grid — answers FAILURE with TargetState unchanged though the
// device acted, as connectedhomeip's server does
// (ClosureDimensionCluster.cpp:496-505, :555, :557, :607-659 at 6170af84;
// R2-P6-fsm-1581, -1582). A Resolution that divides 10000 and a StepValue
// on its grid avoid both while the reported CurrentState Position stays
// on the grid: the server takes an off-grid current Position, as chip's
// SetCurrentState does not check Resolution (ClosureDimensionCluster.cpp
// :223-324; SetTargetState does, :346-350), and a Step from it lands off
// the grid unless the clamp to 0, 100.00 % or LimitRange puts it on a
// bound that is on the grid.
type DimensionHandler = cd.DimensionHandler

// DimensionConfig carries the construction parameters.
type DimensionConfig struct {
	// Features is the FeatureMap: PS, LT or both, the rest with PS.
	Features DimensionFeature
	// Handler carries out SetTarget and Step; required.
	Handler DimensionHandler

	// Resolution and StepValue (PS, fixed) are in 0.01 %, 1 to 10000. A
	// Resolution that does not divide 10000, or a StepValue that is not a
	// multiple of it, is admitted, and a command can then move the device
	// and answer FAILURE ([DimensionHandler]); so can a Step from a
	// CurrentState Position off the Resolution grid, which the server
	// takes, whatever the Resolution and StepValue, unless the clamp to 0,
	// 100.00 % or LimitRange puts the target on a bound that is on the
	// grid.
	Resolution, StepValue uint16
	// Unit (UT, fixed) and UnitRange (UT, nullable: nil is null).
	Unit      cd.ClosureUnitEnum
	UnitRange *UnitRange
	// LimitRange (LM).
	LimitRange LimitRange
	// TranslationDirection (TR), RotationAxis and Overflow (RO),
	// ModulationType (MD), all fixed.
	TranslationDirection cd.TranslationDirectionEnum
	RotationAxis         cd.RotationAxisEnum
	Overflow             cd.OverflowEnum
	ModulationType       cd.ModulationTypeEnum
	// LatchControlModes (LT, fixed) says which latch changes a controller
	// may request.
	LatchControlModes LatchControlModes

	// CurrentState and TargetState are the initial states; nil is null.
	CurrentState, TargetState *DimensionState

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
	*specserver.Elements
	cluster.AttributeChanges
	// held routes MatterInvoke through [specserver.InvokeHeld] — the request
	// admitted and the response checked with the server's attributes, a
	// host handler ([DimensionServer.Handle]) ahead of the server's own
	// logic (decision 154); events and veto are the server's.
	held   specserver.SelfHeld
	events specserver.Events
	veto   specserver.WriteVeto
	// commands counts the commands whose handlers run: the changes made
	// meanwhile are OriginCommand — the handler moves the state through
	// the host setters, which take no context. A count, not a flag, so a
	// command that ends does not clear another's (R2-P6-conc-1509); a host
	// setter on another goroutine while a command runs is still counted
	// as the command's.
	commands atomic.Int32

	embedded cluster.DataVersionTracker
	cfg      DimensionConfig

	// mu guards current, lastPosDirt, limit, target and unitRange.
	mu          sync.Mutex
	current     *DimensionState
	target      *DimensionState
	unitRange   *UnitRange
	limit       LimitRange
	lastPosDirt time.Time // the last reported Position change
}

// Compile-time assertions.
var (
	_ contract.ClusterServer                  = (*DimensionServer)(nil)
	_ contract.ClusterDataVersion             = (*DimensionServer)(nil)
	_ contract.ClusterAttributeLister         = (*DimensionServer)(nil)
	_ contract.ClusterCommandLister           = (*DimensionServer)(nil)
	_ contract.ClusterEventLister             = (*DimensionServer)(nil)
	_ contract.ClusterAttributeWritePrivilege = (*DimensionServer)(nil)
	_ contract.ClusterCommandInvokePrivilege  = (*DimensionServer)(nil)
	_ contract.AttributeChangeNotifier        = (*DimensionServer)(nil)
)

// NewDimension builds a ClosureDimension server.
func NewDimension(cfg DimensionConfig) (*DimensionServer, error) {
	if cfg.Handler == nil {
		return nil, ErrNoDimensionHandler
	}
	cfg.Clock = clock.Or(cfg.Clock)
	s := &DimensionServer{cfg: cfg}
	srv, err := newHeld(cd.Definition, specserver.Selection{Features: uint32(cfg.Features)}, s.MatterRead, s.invoke)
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

func (s *DimensionServer) has(f DimensionFeature) bool { return s.FeatureMap()&uint32(f) != 0 }

func clone[T any](p *T) *T {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

// cloneState is a deep copy of a DimensionState, nil for nil: the
// generated Clone, so a state handed in or out shares no field with the
// one the server holds (decision 142).
func cloneState(p *DimensionState) *DimensionState {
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
		feature DimensionFeature
		def     *spec.Enum
		v       uint8
	}{
		{cd.FeatureUnit, cd.ClosureUnitEnumDef, uint8(c.Unit)},
		{cd.FeatureTranslation, cd.TranslationDirectionEnumDef, uint8(c.TranslationDirection)},
		{cd.FeatureRotation, cd.RotationAxisEnumDef, uint8(c.RotationAxis)},
		{cd.FeatureRotation, cd.OverflowEnumDef, uint8(c.Overflow)},
		{cd.FeatureModulation, cd.ModulationTypeEnumDef, uint8(c.ModulationType)},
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

// checkUnitRange is chip's SetUnitRange (:380-427).
func (s *DimensionServer) checkUnitRange(r *UnitRange) error {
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

// checkLimitRange is chip's SetLimitRange (:429-455).
func (s *DimensionServer) checkLimitRange(r LimitRange) error {
	switch {
	case r.Min > r.Max || r.Max > Percent100thsMax:
		return dimInvalid("LimitRange %d..%d", r.Min, r.Max)
	case s.cfg.Resolution > 0 && (r.Min%s.cfg.Resolution != 0 || r.Max%s.cfg.Resolution != 0):
		return dimInvalid("LimitRange %d..%d is not on Resolution %d", r.Min, r.Max, s.cfg.Resolution)
	}
	return nil
}

// checkState is chip's validation in SetCurrentState (:231-310) and
// SetTargetState (:332-373): each field needs its feature, a Position is
// at most 100.00 % (and for a target on the Resolution grid), a Speed is
// a known value.
func (s *DimensionServer) checkState(st DimensionState, target bool) error {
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
		if !s.EnumSupported(cd.ThreeLevelAutoEnumDef, uint64(*st.Speed)) {
			return dimInvalid("Speed %d", *st.Speed)
		}
	}
	return nil
}

func (s *DimensionServer) tracker() *cluster.DataVersionTracker {
	return &s.embedded
}

// changed advances the data version and reports attrIDs: a change a
// command makes is the command's, any other the device's own report.
// Inside a host set (tx collects, internal/changetx) the version advances
// once, and the listeners are told once, when the set closes tx; nil
// outside one.
func (s *DimensionServer) changed(tx *changetx.Tx, attrIDs ...datatype.AttributeID) {
	tx = changetx.Or(tx, &s.AttributeChanges)
	tx.Before(s, s.bump)
	tx.NotifyFrom(s.origin(), attrIDs...)
}

// bump advances the data version once.
func (s *DimensionServer) bump() { s.tracker().Bump() }

// origin is where a change comes from: a command's while one runs, the
// device's own otherwise.
func (s *DimensionServer) origin() contract.Origin {
	if s.commands.Load() > 0 {
		return contract.OriginCommand
	}
	return contract.OriginHostSet
}

// Handle implements [specserver.CommandRegistrar] ([specserver.SelfHeld.Handle]).
func (s *DimensionServer) Handle(cmdID datatype.CommandID, fn specserver.CommandHandler) error {
	return s.held.Handle(cmdID, fn)
}

// EmitEvent implements [specserver.EventEmitting]. ClosureDimension defines no event, so
// every event is refused with [specserver.ErrNotEmitted].
func (s *DimensionServer) EmitEvent(eventID datatype.EventID, data any) error {
	return s.events.EmitEvent(s.Elements, eventID, data)
}

// SetBeforeWrite implements [specserver.BeforeWriteSetter] ([specserver.WriteVeto]).
func (s *DimensionServer) SetBeforeWrite(fn func(ctx context.Context, attrID datatype.AttributeID, value any) error) {
	s.veto.Set(fn)
}

// MatterDataVersion implements [contract.ClusterDataVersion].
func (s *DimensionServer) MatterDataVersion() datatype.DataVersion { return s.tracker().Current() }

// MatterReportable lists the attributes whose change is reported at once:
// every served one but CurrentState, whose quality is Q and whose reports
// follow chip's rules (see [DimensionServer.SetCurrentState]).
func (s *DimensionServer) MatterReportable() []datatype.AttributeID {
	out := make([]datatype.AttributeID, 0, 8)
	for _, id := range s.MatterAttributes() {
		if id != cd.AttrCurrentState {
			out = append(out, id)
		}
	}
	return out
}

// MatterRead resolves an attribute.
func (s *DimensionServer) MatterRead(attrID datatype.AttributeID) (any, bool) {
	if v, ok := s.ReadGlobal(attrID); ok {
		return v, true
	}
	if !s.Serves(attrID) {
		return nil, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	// Enums and bitmaps read as their uint8, the form the bridge's value
	// writer encodes.
	c := s.cfg
	switch attrID {
	case cd.AttrCurrentState:
		return stateValue(s.current), true
	case cd.AttrTargetState:
		return stateValue(s.target), true
	case cd.AttrResolution:
		return c.Resolution, true
	case cd.AttrStepValue:
		return c.StepValue, true
	case cd.AttrUnit:
		return uint8(c.Unit), true
	case cd.AttrUnitRange:
		if s.unitRange == nil {
			return nil, true
		}
		return *s.unitRange, true
	case cd.AttrLimitRange:
		return s.limit, true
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

// stateValue is a nullable DimensionState in its read form: nil for null.
func stateValue(p *DimensionState) any {
	if p == nil {
		return nil
	}
	return *p
}

// MatterWrite refuses every write: every attribute is read-only, and the
// definition answers each with its status.
func (s *DimensionServer) MatterWrite(ctx context.Context, attrID datatype.AttributeID, value any) error {
	v, err := s.ValidateWrite(attrID, value, nil)
	if err != nil {
		return err
	}
	return s.veto.Check(ctx, attrID, spec.Stored(cd.Definition.Attribute(attrID).Type, v))
}

// MatterWriteChanged implements [contract.ChangeReportingWriter]: every
// attribute is read-only, so no write changes the server.
func (s *DimensionServer) MatterWriteChanged(ctx context.Context, attrID datatype.AttributeID, value any) (bool, error) {
	return false, s.MatterWrite(ctx, attrID, value)
}

// MatterInvoke carries out SetTarget and Step; both answer with a status
// only.
func (s *DimensionServer) MatterInvoke(ctx context.Context, cmdID datatype.CommandID, fields any) (any, error) {
	if !s.Accepts(cmdID) {
		return nil, im.UnsupportedCommandf("closure: command 0x%02X is not supported", cmdID)
	}
	return specserver.InvokeHeld(ctx, &s.held, cmdID, fields)
}

// invoke is the server's own SetTarget and Step, which [specserver.InvokeHeld]
// runs when the host registered no handler.
func (s *DimensionServer) invoke(ctx context.Context, cmdID datatype.CommandID, fields any) (any, error) {
	s.commands.Add(1)
	defer s.commands.Add(-1)
	if cmdID == cd.CmdSetTarget {
		req, ok := dimRequest[cd.SetTargetRequest](fields)
		if !ok {
			return nil, spec.Errorf(im.StatusInvalidCommand, "closure: SetTarget fields %T", fields)
		}
		return nil, s.setTarget(ctx, req)
	}
	// Step, the other command Accepts admits.
	req, ok := dimRequest[cd.StepRequest](fields)
	if !ok {
		return nil, spec.Errorf(im.StatusInvalidCommand, "closure: Step fields %T", fields)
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

// setTarget is chip's HandleSetTargetCommand (:457-560).
func (s *DimensionServer) setTarget(ctx context.Context, req cd.SetTargetRequest) error {
	if req.Position == nil && req.Latch == nil && req.Speed == nil {
		return spec.Errorf(im.StatusInvalidCommand, "closure: SetTarget without a field")
	}
	s.mu.Lock()
	current := cloneState(s.current)
	s.mu.Unlock()

	// The fields the command sets; they are merged into the target as it
	// is after the handler ran (mergeTarget).
	var target DimensionState
	position := clone(req.Position)
	if position != nil && s.has(cd.FeaturePositioning) {
		if *position > Percent100thsMax {
			return spec.Errorf(im.StatusConstraintError, "closure: Position %d", *position)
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
			return spec.Errorf(im.StatusInvalidInState, "closure: Latch %v is not remotely controllable", *req.Latch)
		}
		target.Latch = &spec.Nullable[bool]{Value: *req.Latch}
	}
	if req.Speed != nil && s.has(cd.FeatureSpeed) {
		if !s.EnumSupported(cd.ThreeLevelAutoEnumDef, uint64(*req.Speed)) {
			return spec.Errorf(im.StatusConstraintError, "closure: Speed %d", *req.Speed)
		}
		target.Speed = clone(req.Speed)
	}
	if current == nil {
		return spec.Errorf(im.StatusInvalidInState, "closure: CurrentState is null")
	}
	if s.has(cd.FeaturePositioning) && (current.Position == nil || current.Position.Null) {
		return spec.Errorf(im.StatusInvalidInState, "closure: the current Position is unknown")
	}
	// A position change while latched needs the same command to unlatch
	// (:541-552); chip asks for the request's Position, whatever the
	// feature selection.
	if s.has(cd.FeatureMotionLatching) && req.Position != nil && latched(current) && (req.Latch == nil || *req.Latch) {
		return spec.Errorf(im.StatusInvalidInState, "closure: latched; a position change must unlatch")
	}
	if err := s.cfg.Handler.SetTarget(ctx, position, req.Latch, req.Speed); err != nil {
		return handlerRefusal("SetTarget", err)
	}
	if err := s.mergeTarget(target); err != nil {
		return spec.Errorf(im.StatusFailure, "closure: SetTarget: %v", err)
	}
	return nil
}

// mergeTarget stores the fields set gives — Position, Latch, Speed, each
// when not nil — into TargetState as it is when the command stores it, so a
// field the host's SetTargetState changed while the handler ran, and the
// command did not set, survives (R2-P6-conc-1585). The merged state is
// checked as SetTargetState checks one; a target that moved again between
// the read and the store is merged again.
func (s *DimensionServer) mergeTarget(set DimensionState) error {
	for {
		s.mu.Lock()
		before := cloneState(s.target)
		s.mu.Unlock()
		next := DimensionState{}
		if before != nil {
			next = *before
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
		if err := s.checkState(next, true); err != nil {
			return err
		}
		s.mu.Lock()
		if !equalState(s.target, before) {
			s.mu.Unlock()
			continue
		}
		if equalState(s.target, &next) {
			s.mu.Unlock()
			return nil
		}
		s.target = cloneState(&next)
		s.mu.Unlock()
		s.changed(nil, cd.AttrTargetState)
		return nil
	}
}

// handlerRefusal is the answer to a handler's refusal of cmd: the status
// a host's contract.StatusError or an im.StatusCodeError names, FAILURE
// for any other error (docs/guides/ports.md).
func handlerRefusal(cmd string, err error) error {
	if specserver.CarriesStatus(err) {
		return err
	}
	return spec.Errorf(im.StatusFailure, "closure: %s: %v", cmd, err)
}

// latched reports whether st's Latch is a non-null true.
func latched(st *DimensionState) bool {
	return st.Latch != nil && !st.Latch.Null && st.Latch.Value
}

// step is chip's HandleStepCommand (:562-662).
func (s *DimensionServer) step(ctx context.Context, req cd.StepRequest) error {
	if !s.EnumSupported(cd.StepDirectionEnumDef, uint64(req.Direction)) {
		return spec.Errorf(im.StatusConstraintError, "closure: Direction %d", req.Direction)
	}
	if req.NumberOfSteps == 0 {
		return spec.Errorf(im.StatusConstraintError, "closure: NumberOfSteps 0")
	}
	s.mu.Lock()
	current := cloneState(s.current)
	limit := s.limit
	s.mu.Unlock()

	var target DimensionState // the fields Step sets (mergeTarget)

	if req.Speed != nil && s.has(cd.FeatureSpeed) {
		if !s.EnumSupported(cd.ThreeLevelAutoEnumDef, uint64(*req.Speed)) {
			return spec.Errorf(im.StatusConstraintError, "closure: Speed %d", *req.Speed)
		}
		target.Speed = clone(req.Speed)
	}
	if current == nil || current.Position == nil || current.Position.Null {
		return spec.Errorf(im.StatusInvalidInState, "closure: the current Position is unknown")
	}
	if s.has(cd.FeatureMotionLatching) && latched(current) {
		return spec.Errorf(im.StatusInvalidInState, "closure: latched; Step cannot move")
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
	if err := s.mergeTarget(target); err != nil {
		return spec.Errorf(im.StatusFailure, "closure: Step: %v", err)
	}
	return nil
}

// CurrentState returns the current state; nil is null.
func (s *DimensionServer) CurrentState() *DimensionState {
	s.mu.Lock()
	defer s.mu.Unlock()
	return cloneState(s.current)
}

// TargetState returns the target state; nil is null.
func (s *DimensionServer) TargetState() *DimensionState {
	s.mu.Lock()
	defer s.mu.Unlock()
	return cloneState(s.target)
}

// SetCurrentState records the device's state; nil is null. It is refused
// as chip's SetCurrentState refuses a value (:231-310), and reported per
// its rules (:210-222, :247-316): at once when CurrentState or its
// Position changes to or from null, when the Position reaches the
// target's, when Latch or Speed changes; any other Position change at
// most once every 5 s. A change held back is stored and read, and advances
// the data version — the change listeners are told — but is not reported,
// then or later: chip's quiet change (R2-P6-wire-1583). Mirrors
// connectedhomeip ClosureDimensionCluster.cpp:320-321 at 6170af84, which
// notifies a held-back Position with kQuiet, and DefaultServerCluster.cpp:100-102,
// which increases the data version for every notification type
// (AttributeChangeListener.h:42-48: kQuiet is visible on a read, not
// reported).
func (s *DimensionServer) SetCurrentState(st *DimensionState) error {
	return s.setCurrentState(nil, st)
}

// setCurrentState is [DimensionServer.SetCurrentState] as a part of the
// host set tx collects (internal/changetx); nil outside one.
func (s *DimensionServer) setCurrentState(tx *changetx.Tx, st *DimensionState) error {
	if st != nil {
		if err := s.checkState(*st, false); err != nil {
			return err
		}
	}
	s.mu.Lock()
	old := s.current
	if equalState(old, st) {
		s.mu.Unlock()
		return nil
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
	s.mu.Unlock()
	if dirty {
		s.changed(tx, cd.AttrCurrentState)
	} else {
		tx = changetx.Or(tx, &s.AttributeChanges)
		tx.Before(s, s.bump)
		tx.ChangedFrom(s.origin(), cd.AttrCurrentState)
	}
	return nil
}

// SetTargetState records a target the device took on its own; nil is
// null. It is refused as chip's SetTargetState refuses a value
// (:332-373).
func (s *DimensionServer) SetTargetState(st *DimensionState) error {
	return s.setTargetState(nil, st)
}

// setTargetState is [DimensionServer.SetTargetState] as a part of the host
// set tx collects (internal/changetx); nil outside one.
func (s *DimensionServer) setTargetState(tx *changetx.Tx, st *DimensionState) error {
	if st != nil {
		if err := s.checkState(*st, true); err != nil {
			return err
		}
	}
	s.mu.Lock()
	if equalState(s.target, st) {
		s.mu.Unlock()
		return nil
	}
	s.target = cloneState(st)
	s.mu.Unlock()
	s.changed(tx, cd.AttrTargetState)
	return nil
}

// SetUnitRange changes UnitRange (UT); nil is null.
func (s *DimensionServer) SetUnitRange(r *UnitRange) error {
	return s.setUnitRange(nil, r)
}

// setUnitRange is [DimensionServer.SetUnitRange] as a part of the host set
// tx collects (internal/changetx); nil outside one.
func (s *DimensionServer) setUnitRange(tx *changetx.Tx, r *UnitRange) error {
	if !s.has(cd.FeatureUnit) {
		return dimInvalid("UnitRange without Unit")
	}
	if err := s.checkUnitRange(r); err != nil {
		return err
	}
	s.mu.Lock()
	same := equalPtr(s.unitRange, r)
	s.unitRange = clone(r)
	s.mu.Unlock()
	if !same {
		s.changed(tx, cd.AttrUnitRange)
	}
	return nil
}

// SetLimitRange changes LimitRange (LM).
func (s *DimensionServer) SetLimitRange(r LimitRange) error {
	return s.setLimitRange(nil, r)
}

// setLimitRange is [DimensionServer.SetLimitRange] as a part of the host
// set tx collects (internal/changetx); nil outside one.
func (s *DimensionServer) setLimitRange(tx *changetx.Tx, r LimitRange) error {
	if !s.has(cd.FeatureLimitation) {
		return dimInvalid("LimitRange without Limitation")
	}
	if err := s.checkLimitRange(r); err != nil {
		return err
	}
	s.mu.Lock()
	same := s.limit == r
	s.limit = r
	s.mu.Unlock()
	if !same {
		s.changed(tx, cd.AttrLimitRange)
	}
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

func equalState(a, b *DimensionState) bool {
	if a == nil || b == nil {
		return a == b
	}
	return equalNullable(a.Position, b.Position) && equalNullable(a.Latch, b.Latch) && equalPtr(a.Speed, b.Speed)
}
