// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Package light provides standalone Matter cluster-server implementations
// for light device types (OnOffLight, DimmableLight, ColorTemperatureLight,
// ExtendedColorLight). The servers in this package implement
// [contract.ClusterServer] and the optional lister interfaces so the
// endpoint assembler can attach them without knowing the device-specific
// model types.
//
// The [ColorControlServer] has the behaviour of matter.js ColorControlServer
// (packages/node/src/behaviors/color-control/ColorControlServer.ts) built on
// the generated ColorControl definition (cluster/spec/colorcontrol, ADR
// 0013). The host declares the features it serves at construction
// ([Config.Features]); the attribute and command lists
// follow from them by the element file's conformance, as matter.js's
// ValidatedElements derives them. It serves every feature matter.js
// implements:
//
//   - CT: MoveToColorTemperature, MoveColorTemperature,
//     StepColorTemperature, the coupling to the LevelControl level and
//     StartUpColorTemperatureMireds — what ColorTemperatureLight (0x010C)
//     requires. A configuration without Features is CT only, as this
//     server was before it served the other features.
//   - XY: CurrentX / CurrentY, MoveToColor, MoveColor, StepColor — what
//     ExtendedColorLight (0x010D) requires besides CT (matter.js
//     devices/extended-color-light.ts: ColorControlServer.with("Xy",
//     "ColorTemperature")).
//   - HS: CurrentHue / CurrentSaturation and the seven hue and saturation
//     commands, with matter.js's direction and wrap rules.
//   - EHUE: EnhancedCurrentHue and the four Enhanced* commands.
//   - CL: ColorLoopSet and the colour loop attributes.
//
// StopMoveStep, the Options / ExecuteIfOff gate, the colour mode switching
// with its colour-space conversions (ported in colorconversion.go) and —
// with [Config.ManageTransitions] — gradual transitions on
// the module's transition engine (cluster/transition, matter.js
// behavior/Transitions.ts) with a live RemainingTime apply to every
// feature. endpoint.ValidateDeviceTypes accepts a ColorControlServer with
// XY and CT for ExtendedColorLight and one with CT for
// ColorTemperatureLight.
//
// The server holds the colour state itself and pushes every value it
// applies — at once, or step by step — to the host's optional sinks: the
// colour temperature to a [ccdef.ColorTemperatureWriter], the whole colour, in
// whichever mode, to a [ccdef.ColorWriter]. The reference daemon
// (examples/reference-bridge) mounts it in front of chip-tool; a host whose
// lamp ramps natively and reports its own colour mounts its own
// [contract.ClusterServer] instead.
package light

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/cluster"
	"thingfabric.dev/go-fabric/cluster/onoff"
	"thingfabric.dev/go-fabric/cluster/spec"
	ccdef "thingfabric.dev/go-fabric/cluster/spec/colorcontrol"
	gddef "thingfabric.dev/go-fabric/cluster/spec/generaldiagnostics"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/cluster/transition"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/changetx"
	"thingfabric.dev/go-fabric/internal/versiondef"
	"thingfabric.dev/go-fabric/schema"
)

// EnhancedColorModeEnum values (color-control.element.ts).
const (
	ColorModeHueSaturation         ccdef.EnhancedColorModeEnum = 0
	ColorModeXY                    ccdef.EnhancedColorModeEnum = 1
	ColorModeColorTemperature      ccdef.EnhancedColorModeEnum = 2
	ColorModeEnhancedHueSaturation ccdef.EnhancedColorModeEnum = 3
)

// Config holds the static configuration injected at
// construction time. The colour temperature fields are in mired units and
// apply with the CT feature.
type Config struct {
	// Version is the profile of the Matter version the server is built at;
	// required.
	Version *schema.VersionProfile
	// Features is the FeatureMap. Zero is CT only, which is what every
	// configuration written before the other features meant.
	Features ccdef.Feature
	// MinMireds is the physical lower bound of the CT range expressed in
	// mireds. Corresponds to ColorTempPhysicalMinMireds (0x400B). Higher
	// Kelvin → lower mired value, so MinMireds < MaxMireds.
	MinMireds uint16
	// MaxMireds is the physical upper bound of the CT range in mireds.
	// Corresponds to ColorTempPhysicalMaxMireds (0x400C).
	MaxMireds uint16
	// InitialMireds is the starting value for ColorTemperatureMireds
	// (0x0007), cropped to the physical range. Like an applied
	// StartUpColorTemperatureMireds, the value the server starts with
	// reaches no writer: the host reads it from [ColorControlServer.Color]
	// after construction and applies it to its device.
	InitialMireds uint16
	// CoupleColorTempToLevelMinMireds is CoupleColorTempToLevelMinMireds
	// (0x400D): the colour temperature LevelControl's
	// CoupleColorTempToLevel option couples the maximum level to. Zero is
	// the physical minimum, the value matter.js falls back to when the
	// attribute is unset (ColorControlServer.ts:1690 at 2fc8945be,
	// `coupleColorTempToLevelMinMireds ?? minimumColorTemperatureMireds`).
	CoupleColorTempToLevelMinMireds uint16
	// InitialColorMode is the colour mode at start; nil is the XY mode
	// with the XY feature, else the CT mode with CT, else hue and
	// saturation. matter.js leaves ColorMode without a default for the
	// application to set (ColorControlOverrides.ts); its default
	// EnhancedColorMode is XY.
	InitialColorMode *ccdef.EnhancedColorModeEnum
	// InitialX and InitialY are the starting CurrentX / CurrentY; both zero
	// is matter.js's default, 24939 / 24701 (ColorControlServer.ts State),
	// which is that of the revisions before Matter 1.4.2.
	InitialX, InitialY uint16
	// InitialHue, InitialSaturation and InitialEnhancedHue are the starting
	// CurrentHue, CurrentSaturation and EnhancedCurrentHue (matter.js
	// default 0).
	InitialHue, InitialSaturation uint8
	InitialEnhancedHue            uint16
	// Primaries are the light's primaries, at most six: Primary1X to
	// Primary6Intensity serve them, and NumberOfPrimaries reads their
	// count, null without any — the count connectedhomeip derives from
	// the table the application supplies (ColorControlCluster.cpp:178-191
	// at 043d5633).
	Primaries []Chromaticity
	// WhitePoint is the light's white point (WhitePointX, WhitePointY);
	// nil serves neither.
	WhitePoint *CIEPoint
	// ColorPointR, ColorPointG and ColorPointB are the light's virtual
	// primaries (ColorPointRX … ColorPointBIntensity); nil serves none of
	// that point's attributes.
	ColorPointR, ColorPointG, ColorPointB *Chromaticity
	// ManageTransitions runs the commands as gradual transitions, stepping
	// the values every TransitionStepInterval and reporting RemainingTime
	// (matter.js managedTransitionTimeHandling). Without it every command
	// applies its target at once, as matter.js does by default.
	ManageTransitions bool
	// TransitionStepInterval is the time between two steps; zero is
	// [transition.DefaultStepInterval] (matter.js transitionStepInterval).
	TransitionStepInterval time.Duration
	// OnOff is the On/Off state of the endpoint, read for the ExecuteIfOff
	// gate. Nil means the endpoint has none and every command executes
	// (matter.js #optionsAllowExecution: `!this.agent.has(OnOffServer)`).
	OnOff OnOffState
	// Clock paces the transitions and the quieters; nil is
	// [clock.System].
	Clock clock.Clock
	// Logger receives the server's diagnostics; nil is slog.Default().
	Logger *slog.Logger
	// StartUpColorTemperatureMireds is the StartUpColorTemperatureMireds
	// the server starts with — the host's persisted value (quality N); nil
	// is null. With CT it is applied at start-up unless the server is
	// Bridged or BootReason reports SoftwareUpdateCompleted: cropped to
	// the physical range, a value other than the current colour
	// temperature becomes ColorTemperatureMireds and switches the colour
	// mode to it (matter.js ColorControlServer.ts:425-443
	// initializeColorTemperature at 2fc8945be). It is state only, as matter.js
	// writes the state there and runs no logic method or transition (:436-440):
	// no [ccdef.ColorTemperatureWriter] is driven with it, and the host applies
	// the colour temperature [ColorControlServer.Color] reads after
	// construction to its device.
	StartUpColorTemperatureMireds *uint16
	// BootReason optionally returns the node's GeneralDiagnostics
	// BootReason; StartUpColorTemperatureMireds is not applied after a
	// software update (ColorControlServer.ts:428 at 2fc8945be). nil applies it.
	BootReason func() gddef.BootReasonEnum
	// Bridged marks a server on an endpoint under the Aggregator: matter.js
	// does not apply StartUpColorTemperatureMireds there
	// (ColorControlServer.ts:430 at 2fc8945be, `!this.endpoint.ownerOfType(AggregatorEndpoint)`).
	Bridged bool
}

// CIEPoint is a point in the CIE 1931 colour space, X and Y in the
// attributes' unit (the coordinate × 65536, at most 0xFEFF).
type CIEPoint struct {
	X, Y uint16
}

// Chromaticity is a primary of a light: its [CIEPoint] and its intensity,
// nil for null (the Intensity attributes' quality X).
type Chromaticity struct {
	X, Y      uint16
	Intensity *uint8
}

// maxPrimaries is NumberOfPrimaries' maximum (color-control.element.ts,
// "max 6").
const maxPrimaries = 6

// primaryAttrs are the X, Y and Intensity attributes of Primary1 to
// Primary6.
var primaryAttrs = [maxPrimaries][3]datatype.AttributeID{
	{ccdef.AttrPrimary1X, ccdef.AttrPrimary1Y, ccdef.AttrPrimary1Intensity},
	{ccdef.AttrPrimary2X, ccdef.AttrPrimary2Y, ccdef.AttrPrimary2Intensity},
	{ccdef.AttrPrimary3X, ccdef.AttrPrimary3Y, ccdef.AttrPrimary3Intensity},
	{ccdef.AttrPrimary4X, ccdef.AttrPrimary4Y, ccdef.AttrPrimary4Intensity},
	{ccdef.AttrPrimary5X, ccdef.AttrPrimary5Y, ccdef.AttrPrimary5Intensity},
	{ccdef.AttrPrimary6X, ccdef.AttrPrimary6Y, ccdef.AttrPrimary6Intensity},
}

// colorPoints maps the primaries, the white point and the colour points
// cfg supplies onto their attributes, a null intensity onto nil.
func colorPoints(cfg Config) (map[datatype.AttributeID]any, error) {
	if len(cfg.Primaries) > maxPrimaries {
		return nil, fmt.Errorf("%w: colorcontrol: %d primaries, at most %d", specserver.ErrInvalidValue, len(cfg.Primaries), maxPrimaries)
	}
	points := map[datatype.AttributeID]any{}
	add := func(ids [3]datatype.AttributeID, c Chromaticity) {
		points[ids[0]], points[ids[1]] = c.X, c.Y
		if c.Intensity != nil {
			points[ids[2]] = *c.Intensity
		} else {
			points[ids[2]] = nil
		}
	}
	for i, p := range cfg.Primaries {
		add(primaryAttrs[i], p)
	}
	if wp := cfg.WhitePoint; wp != nil {
		points[ccdef.AttrWhitePointX], points[ccdef.AttrWhitePointY] = wp.X, wp.Y
	}
	for ids, c := range map[[3]datatype.AttributeID]*Chromaticity{
		{ccdef.AttrColorPointRx, ccdef.AttrColorPointRy, ccdef.AttrColorPointRIntensity}: cfg.ColorPointR,
		{ccdef.AttrColorPointGx, ccdef.AttrColorPointGy, ccdef.AttrColorPointGIntensity}: cfg.ColorPointG,
		{ccdef.AttrColorPointBx, ccdef.AttrColorPointBy, ccdef.AttrColorPointBIntensity}: cfg.ColorPointB,
	} {
		if c != nil {
			add(ids, *c)
		}
	}
	return points, nil
}

// OnOffState is the On/Off state of the endpoint a [ColorControlServer]
// gates its commands on.
type OnOffState interface {
	OnOff() bool
}

// DefaultConfig returns a sensible default at version: warm-cool
// LED range (153–500 mireds, corresponding to ~6535 K–2000 K), CT only.
// Device profiles that expose narrower Kelvin ranges should compute their
// own config from their Min/MaxKelvin fields before calling
// [New].
func DefaultConfig(version *schema.VersionProfile) Config {
	return Config{
		Version:       version,
		MinMireds:     153, // ≈ 6535 K
		MaxMireds:     500, // ≈ 2000 K
		InitialMireds: 370, // ≈ 2700 K, warm white default
	}
}

// colorState is the server's colour state (matter.js ColorControlServer
// State, the attributes the commands change).
type colorState struct {
	mode         ccdef.EnhancedColorModeEnum // ColorMode: 0..2
	enhancedMode ccdef.EnhancedColorModeEnum // EnhancedColorMode: 0..3
	hue          uint8
	saturation   uint8
	enhancedHue  uint16
	x, y         uint16
	mireds       uint16

	loopActive    uint8
	loopDirection uint8
	loopTime      uint16
	loopStart     uint16
	loopStored    uint16
}

func (st colorState) color() ccdef.Color {
	return ccdef.Color{
		Mode: st.enhancedMode, X: st.x, Y: st.y, Hue: st.hue, EnhancedHue: st.enhancedHue,
		Saturation: st.saturation, ColorTemperatureMireds: st.mireds,
	}
}

// colorAttributes are the attributes the colour state holds, ascending.
var colorAttributes = []datatype.AttributeID{
	ccdef.AttrCurrentHue, ccdef.AttrCurrentSaturation, ccdef.AttrCurrentX, ccdef.AttrCurrentY,
	ccdef.AttrColorTemperatureMireds, ccdef.AttrColorMode, ccdef.AttrEnhancedCurrentHue, ccdef.AttrEnhancedColorMode,
	ccdef.AttrColorLoopActive, ccdef.AttrColorLoopDirection, ccdef.AttrColorLoopTime,
	ccdef.AttrColorLoopStartEnhancedHue, ccdef.AttrColorLoopStoredEnhancedHue,
}

// attribute is the value a read answers for one of colorAttributes, nil for any
// other.
func (st *colorState) attribute(attrID datatype.AttributeID) any {
	switch attrID {
	case ccdef.AttrCurrentHue:
		return st.hue
	case ccdef.AttrCurrentSaturation:
		return st.saturation
	case ccdef.AttrCurrentX:
		return st.x
	case ccdef.AttrCurrentY:
		return st.y
	case ccdef.AttrColorTemperatureMireds:
		return st.mireds
	case ccdef.AttrColorMode:
		return uint8(st.mode)
	case ccdef.AttrEnhancedCurrentHue:
		return st.enhancedHue
	case ccdef.AttrEnhancedColorMode:
		return uint8(st.enhancedMode)
	case ccdef.AttrColorLoopActive:
		return st.loopActive
	case ccdef.AttrColorLoopDirection:
		return st.loopDirection
	case ccdef.AttrColorLoopTime:
		return st.loopTime
	case ccdef.AttrColorLoopStartEnhancedHue:
		return st.loopStart
	case ccdef.AttrColorLoopStoredEnhancedHue:
		return st.loopStored
	}
	return nil
}

// quietAttribute is the throttle of one "Q" attribute and the
// contract.Origin of the attribute's last change, for the throttle's report.
type quietAttribute struct {
	cluster.Quieter
	origin atomic.Uint32
}

// ColorControlServer is the ColorControl cluster server (cluster 0x0300),
// with the behaviour of matter.js ColorControlServer for the features it is configured
// with. It holds the colour state in-process and, when sinks are wired
// ([ColorControlServer.SetWriter], [ColorControlServer.SetColorWriter]),
// pushes every value it applies down to the device. Without a sink the
// server updates in-process state only and answers Success — the
// chip-tool conformance / test path that needs no live device.
type ColorControlServer struct {
	// profile is the Matter version the server is built at.
	profile *schema.VersionProfile

	cfg    Config
	inst   *specserver.Elements
	engine *transition.Engine
	// stepCtx is the context the engine's steps write under
	// ([ColorControlServer.stepContext]).
	stepCtx atomic.Pointer[armedContext]
	// served are the colorAttributes the feature selection serves.
	served []datatype.AttributeID
	// points are the primaries, white point and colour points the
	// configuration supplies, by attribute; fixed after construction.
	points map[datatype.AttributeID]any
	onOff  OnOffState
	// scenes is the endpoint's ScenesManagement ([ColorControlServer.SetScenes]);
	// nil leaves the scene invalidation to the endpoint layer.
	scenes atomic.Pointer[scenesRef]
	// host, events and veto are the typed server's command handlers,
	// event path and write veto (colorcontrol_typed.go).
	host   specserver.HostHandlers
	events specserver.Events
	veto   specserver.WriteVeto
	// cmd serialises the commands.
	cmd sync.Mutex
	// endsScene is set by a command, under cmd, that ends the current
	// scene when it succeeds ([ColorControlServer.endScene]).
	endsScene bool
	// commit serialises the changes of the colour state, which reach it
	// from commands and from transition steps.
	commit sync.Mutex
	// changes and quiet report the attributes the server changes; quiet
	// holds the throttle of each "Q" attribute.
	changes cluster.AttributeChanges
	quiet   map[datatype.AttributeID]*quietAttribute

	// mu guards everything below: commands, the transition's steps and
	// subscription reports reach the server from different goroutines.
	mu          sync.Mutex
	st          colorState
	writer      ccdef.ColorTemperatureWriter
	colorWriter ccdef.ColorWriter
	// startUpMireds is StartUpColorTemperatureMireds (0x4010); nil is
	// null, "keep the previous colour temperature at start-up" (the
	// attribute's quality X, matter.js ColorControlServer.ts:432 at 2fc8945be,
	// `startUpColorTemperatureMireds ?? null`).
	startUpMireds *uint16
	// options is the Options bitmap (0x000F, "RW VO"): bit 0
	// ExecuteIfOff is the only defined bit.
	options uint8
	// setGen counts the device's colours [ColorControlServer.Set] stored;
	// an update whose writers ran while it moved does not store its own
	// colour over the device's.
	setGen uint64
	// inflight is the colour an update is pushing to the writers, nil
	// outside one: a Set of that colour is the device confirming it.
	inflight *colorState
	// following counts the operations of the LevelControl server that run
	// ([ColorControlServer.FollowLevel]).
	following atomic.Int32
	// loopEngaged is matter.js's internal colorLoopEngaged
	// (ColorControlServer.ts:2093 at 2fc8945be): a colour loop moves the
	// enhanced hue — set once ColorLoopSet started it, cleared when a hue
	// command, a colour mode switch, a scene recall or Deactivate ended
	// that movement. Not part of the rolled-back state, as matter.js's
	// internal is not.
	loopEngaged atomic.Bool
}

// Compile-time assertions.
var (
	_ contract.ClusterServer           = (*ColorControlServer)(nil)
	_ contract.AttributeChangeNotifier = (*ColorControlServer)(nil)
	_ contract.AttributeReportNotifier = (*ColorControlServer)(nil)
	_ contract.Lifecycle               = (*ColorControlServer)(nil)
)

// ErrColorFeatures reports a feature selection the ColorControl
// conformance does not allow: EHUE without HS, CL without EHUE, or an
// initial colour mode of a feature the server does not have.
var ErrColorFeatures = errors.New("light: feature selection")

// The defaults matter.js's ColorControlServer State carries for the
// attributes whose specification default went away in Matter 1.4.2.
const (
	defaultCurrentX         = 24939
	defaultCurrentY         = 24701
	defaultColorLoopTime    = 25
	defaultColorLoopStart   = 8960
	colorLoopDecrement      = 0
	colorLoopActiveInactive = 0
	colorLoopActiveActive   = 1
)

// New constructs a ColorControlServer, refusing a feature
// selection the cluster's conformance does not allow with
// [ErrColorFeatures].
func New(cfg Config) (*ColorControlServer, error) {
	if err := versiondef.Check(cfg.Version, "light.Config"); err != nil {
		return nil, err
	}
	if cfg.Features == 0 {
		cfg.Features = ccdef.FeatureColorTemperature
	}
	points, err := colorPoints(cfg)
	if err != nil {
		return nil, err
	}
	inst, err := specserver.NewElements(ccdef.Definition(cfg.Version), specserver.Selection{
		Features: uint32(cfg.Features),
		// RemainingTime is "O"; ColorTemperatureLight and
		// ExtendedColorLight make it mandatory, and the server keeps it
		// live (matter.js extended-color-light.ts alters remainingTime to
		// not optional). The supplied colour points are served, as
		// connectedhomeip lists a descriptor only when the application
		// supplies it (ColorControlCluster.cpp:1780-1806 at 043d5633).
		Attributes: append([]datatype.AttributeID{ccdef.AttrRemainingTime}, slices.Sorted(maps.Keys(points))...),
	})
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrColorFeatures, err)
	}
	s := &ColorControlServer{profile: cfg.Version, cfg: cfg, inst: inst, onOff: cfg.OnOff, points: points}
	for _, id := range slices.Sorted(maps.Keys(points)) {
		if _, err := inst.CheckSet(id, points[id], specserver.LocalRead(s)); err != nil {
			return nil, fmt.Errorf("colorcontrol: attribute 0x%04X: %w", id, err)
		}
	}
	s.st = colorState{
		// Cropped to the range the server works in, an unset physical
		// bound read as matter.js reads it (#cropColorTemperature,
		// ColorControlServer.ts:1930-1936 at 2fc8945be).
		mireds:      min(max(cfg.InitialMireds, s.minimumMireds()), s.maximumMireds()),
		x:           cfg.InitialX,
		y:           cfg.InitialY,
		hue:         min(cfg.InitialHue, maxHueValue),
		saturation:  min(cfg.InitialSaturation, maxSaturationValue),
		enhancedHue: cfg.InitialEnhancedHue,
		loopActive:  colorLoopActiveInactive,
		// matter.js's default (ColorControlServer.ts:2126 at 2fc8945be).
		loopDirection: colorLoopDecrement,
		loopTime:      defaultColorLoopTime,
		loopStart:     defaultColorLoopStart,
	}
	if cfg.InitialX == 0 && cfg.InitialY == 0 {
		s.st.x, s.st.y = defaultCurrentX, defaultCurrentY
	}
	s.st.x, s.st.y = min(s.st.x, maxCIEXYValue), min(s.st.y, maxCIEXYValue)
	mode, err := s.initialMode()
	if err != nil {
		return nil, err
	}
	s.st.enhancedMode = mode
	s.st.mode = colorModeOf(mode)
	if cfg.StartUpColorTemperatureMireds != nil {
		m := *cfg.StartUpColorTemperatureMireds
		s.startUpMireds = &m
	}
	if s.has(ccdef.FeatureColorTemperature) {
		s.initializeColorTemperature()
	}

	for _, id := range colorAttributes {
		if inst.Serves(id) {
			s.served = append(s.served, id)
		}
	}
	s.quiet = map[datatype.AttributeID]*quietAttribute{}
	for _, id := range quietAttributes {
		q := &quietAttribute{}
		q.Quieter = cluster.Quieter{Report: func(ctx context.Context) { s.changes.ReportFrom(ctx, contract.Origin(q.origin.Load()), id) }, Clock: cfg.Clock} //nolint:gosec // only an Origin is stored
		s.quiet[id] = q
	}
	s.engine = transition.New(transition.Config{
		Manage:       cfg.ManageTransitions,
		StepInterval: cfg.TransitionStepInterval,
		Clock:        tellingClock{clock.Or(cfg.Clock), s.tellQueued},
		Properties: []transition.Property{
			{Attribute: ccdef.AttrCurrentHue, Min: minHueValue, Max: maxHueValue, Cyclic: true},
			{Attribute: ccdef.AttrEnhancedCurrentHue, Min: minHueValue, Max: maxEnhancedHueValue, Cyclic: true},
			{Attribute: ccdef.AttrCurrentSaturation, Min: minSaturationValue, Max: maxSaturationValue},
			{Attribute: ccdef.AttrColorTemperatureMireds, Min: float64(s.minimumMireds()), Max: float64(s.maximumMireds())},
			{Attribute: ccdef.AttrCurrentX, Min: minCIEXYValue, Max: maxCIEXYValue},
			{Attribute: ccdef.AttrCurrentY, Min: minCIEXYValue, Max: maxCIEXYValue},
		},
		Read: func(attr datatype.AttributeID) (float64, bool) {
			s.mu.Lock()
			defer s.mu.Unlock()
			return s.st.property(attr)
		},
		Apply: s.applyChanges,
		RemainingTimeChanged: func() {
			ctx := s.stepContext()
			// A call, so that the reports queued before it, calls as well, go
			// out first.
			s.queue(func() { s.changes.NotifyUnstated(ctx, contract.OriginCommand, ccdef.AttrRemainingTime) })
		},
		Settled: func(attr datatype.AttributeID) {
			// Behind the change it reports, which waits in the queue.
			if q := s.quiet[attr]; q != nil {
				s.queue(q.EmitNow)
			}
		},
	})
	return s, nil
}

// initializeColorTemperature applies StartUpColorTemperatureMireds at
// construction. Mirrors matter.js
// packages/node/src/behaviors/color-control/ColorControlServer.ts:425-443
// at 2fc8945be (initializeColorTemperature, run with the CT feature,
// :413-415): not after a software update, not on an endpoint an
// Aggregator owns; a non-null value, cropped to the physical range
// (#cropColorTemperature), that differs from the cropped current value sets
// ColorMode and EnhancedColorMode to ColorTemperatureMireds and
// ColorTemperatureMireds to it. The server is being built: nothing is
// reported.
func (s *ColorControlServer) initializeColorTemperature() {
	if s.cfg.Bridged || s.startUpMireds == nil {
		return
	}
	if s.cfg.BootReason != nil && s.cfg.BootReason() == bootReasonSoftwareUpdateCompleted {
		return
	}
	current := s.cropMireds(float64(s.st.mireds))
	target := s.cropMireds(float64(*s.startUpMireds))
	if target == current {
		return
	}
	s.st.enhancedMode = ColorModeColorTemperature
	s.st.mode = colorModeOf(ColorModeColorTemperature)
	s.st.mireds = uint16(target) //nolint:gosec // cropped to the physical range, at most 0xFEFF
}

// RestoreAttributes implements [specserver.Restorer]: the values a store
// kept across a restart, set as [ColorControlServer.SetAttributes] sets
// them, and then StartUpColorTemperatureMireds applied again where New
// applies it ([ColorControlServer.initializeColorTemperature]), so the
// server starts as New would have started it with the kept values. The
// server is not served yet: nothing more is reported. ctx is the
// restoring caller's, entered as a host call by
// [ColorControlServer.SetAttributes].
func (s *ColorControlServer) RestoreAttributes(ctx context.Context, patch specserver.Patch) error {
	if err := s.SetAttributes(ctx, patch); err != nil {
		return err
	}
	if s.has(ccdef.FeatureColorTemperature) {
		s.commit.Lock()
		s.mu.Lock()
		s.initializeColorTemperature()
		s.mu.Unlock()
		s.commit.Unlock()
	}
	return nil
}

// bootReasonSoftwareUpdateCompleted is GeneralDiagnostics
// BootReasonEnum.SoftwareUpdateCompleted.
const bootReasonSoftwareUpdateCompleted = gddef.BootReasonSoftwareUpdateCompleted

// initialMode resolves cfg.InitialColorMode against the features.
func (s *ColorControlServer) initialMode() (ccdef.EnhancedColorModeEnum, error) {
	if m := s.cfg.InitialColorMode; m != nil {
		if !s.supportsColorMode(*m) {
			return 0, fmt.Errorf("%w: initial colour mode %d needs a feature the server does not have", ErrColorFeatures, *m)
		}
		return *m, nil
	}
	switch {
	case s.has(ccdef.FeatureXy):
		return ColorModeXY, nil
	case s.has(ccdef.FeatureColorTemperature):
		return ColorModeColorTemperature, nil
	default:
		return ColorModeHueSaturation, nil
	}
}

// colorModeOf is the ColorMode an EnhancedColorMode reads as: the enhanced
// hue mode is hue and saturation, every other mode itself (matter.js
// setEnhancedColorMode).
func colorModeOf(m ccdef.EnhancedColorModeEnum) ccdef.EnhancedColorModeEnum {
	if m == ColorModeEnhancedHueSaturation {
		return ColorModeHueSaturation
	}
	return m
}

// has reports whether the server has feature f.
func (s *ColorControlServer) has(f ccdef.Feature) bool { return s.cfg.Features&f != 0 }

// supportsColorMode is matter.js #supportsColorMode.
func (s *ColorControlServer) supportsColorMode(m ccdef.EnhancedColorModeEnum) bool {
	switch m {
	case ColorModeEnhancedHueSaturation:
		return s.has(ccdef.FeatureEnhancedHue)
	case ColorModeHueSaturation:
		return s.has(ccdef.FeatureHueSaturation)
	case ColorModeXY:
		return s.has(ccdef.FeatureXy)
	case ColorModeColorTemperature:
		return s.has(ccdef.FeatureColorTemperature)
	}
	return false
}

// SetWriter wires the optional colour temperature sink. Pass nil to detach.
func (s *ColorControlServer) SetWriter(w ccdef.ColorTemperatureWriter) {
	s.mu.Lock()
	s.writer = w
	s.mu.Unlock()
}

// SetColorWriter wires the optional colour sink. Pass nil to detach.
func (s *ColorControlServer) SetColorWriter(w ccdef.ColorWriter) {
	s.mu.Lock()
	s.colorWriter = w
	s.mu.Unlock()
}

// Color returns the current colour state.
func (s *ColorControlServer) Color() ccdef.Color {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.st.color()
}

// MatterRead returns the value of a served attribute. Returns (nil, false)
// for an attribute the feature selection does not serve, so the IM
// dispatcher can fall back to the global attribute path.
func (s *ColorControlServer) MatterRead(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	switch attrID {
	case spec.AttrFeatureMap:
		return uint32(s.cfg.Features), true
	case spec.AttrClusterRevision:
		return ccdef.Definition(s.profile).Revision, true
	}
	if !s.inst.Serves(attrID) {
		return nil, false
	}
	if v, ok := s.readColorPoint(attrID); ok {
		return v, true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.valueLocked(attrID)
}

// valueLocked is what [ColorControlServer.MatterRead] answers for a served
// attribute that is not a colour point. The caller holds mu.
func (s *ColorControlServer) valueLocked(attrID datatype.AttributeID) (any, bool) {
	if v := s.st.attribute(attrID); v != nil {
		return v, true
	}
	switch attrID {
	case ccdef.AttrRemainingTime:
		// The time left in the running transition, 0 outside one and
		// whenever transitions are not managed (matter.js
		// ColorControlServer State remainingTime →
		// Transitions.remainingTime).
		return uint16(min(s.engine.RemainingTime(), math.MaxUint16)), true //nolint:gosec // bounded by MaxUint16
	case ccdef.AttrOptions:
		return s.options, true
	case ccdef.AttrColorCapabilities:
		// matter.js initialize: `this.state.colorCapabilities = this.features`.
		return uint16(s.cfg.Features), true //nolint:gosec // five feature bits, checked by specserver.New
	case ccdef.AttrColorTempPhysicalMinMireds:
		return s.cfg.MinMireds, true
	case ccdef.AttrColorTempPhysicalMaxMireds:
		return s.cfg.MaxMireds, true
	case ccdef.AttrCoupleColorTempToLevelMinMireds:
		// The configured coupling floor, else the value matter.js falls
		// back to: the physical minimum (ColorControlServer.ts:1690 at 2fc8945be,
		// `coupleColorTempToLevelMinMireds ?? minimumColorTemperatureMireds`).
		if s.cfg.CoupleColorTempToLevelMinMireds != 0 {
			return s.cfg.CoupleColorTempToLevelMinMireds, true
		}
		return s.cfg.MinMireds, true
	case ccdef.AttrStartUpColorTemperatureMireds:
		if s.startUpMireds == nil {
			return nil, true
		}
		return *s.startUpMireds, true
	}
	return nil, false
}

// presentLocked is [ColorControlServer.valueLocked] without its verdict.
func (s *ColorControlServer) presentLocked(attrID datatype.AttributeID) any {
	v, _ := s.valueLocked(attrID)
	return v
}

// readColorPoint reads NumberOfPrimaries and the supplied colour points,
// which are the configuration's. NumberOfPrimaries is mandatory with
// quality X (nullable): the count of the supplied primaries, null without
// any (connectedhomeip ColorControlCluster.cpp:178-191 counts the
// supplied table; matter.js leaves the value to the application).
func (s *ColorControlServer) readColorPoint(attrID datatype.AttributeID) (any, bool) {
	if attrID == ccdef.AttrNumberOfPrimaries {
		if n := len(s.cfg.Primaries); n > 0 {
			return uint8(n), true //nolint:gosec // at most maxPrimaries
		}
		return nil, true
	}
	v, ok := s.points[attrID]
	return v, ok
}

// writeChanged applies the write, changed when it moved the
// attribute — the comparison, made under the server's lock, that decides
// the change report.
func (s *ColorControlServer) writeChanged(ctx context.Context, attrID datatype.AttributeID, value any) (bool, error) {
	v, err := s.inst.ValidateWrite(attrID, value, nil)
	if err != nil {
		return false, err
	}
	// The write veto ([ColorControlServer.SetBeforeWrite]) sees the value
	// in its stored form.
	var vetoed any
	if n, ok := v.(uint64); ok {
		vetoed = uint16(n) //nolint:gosec // within "1 to 65279" per ValidateWrite
		if attrID == ccdef.AttrOptions {
			vetoed = uint8(n) //nolint:gosec // a bitmap8 ValidateWrite bounded
		}
	}
	var (
		options uint8
		next    *uint16
	)
	if n, ok := v.(uint64); ok {
		options = uint8(n) //nolint:gosec // a bitmap8 ValidateWrite bounded
		m := uint16(n)     //nolint:gosec // within "1 to 65279" per ValidateWrite
		next = &m
	}
	// holds reports whether the server holds the written value; under
	// s.mu.
	holds := func() bool {
		if attrID == ccdef.AttrOptions {
			return options == s.options
		}
		return equalMireds(s.startUpMireds, next)
	}
	// A write of the held value calls no veto and changes nothing; the
	// host's veto is consulted behind the comparison, for a change only
	// ([specserver.WriteVeto.Check]).
	s.mu.Lock()
	held := holds()
	s.mu.Unlock()
	if held {
		return false, nil
	}
	if err := s.veto.Check(ctx, attrID, vetoed); err != nil {
		return false, err
	}
	st := s.changes.Lock(&s.mu)
	defer st.Unlock()
	before := changetx.Snapshot([]datatype.AttributeID{attrID}, s.presentLocked)
	if attrID == ccdef.AttrOptions {
		s.options = options
	} else {
		s.startUpMireds = next
	}
	// A change is reported to the server's listeners, as matter.js emits
	// <attribute>$Changed when the write commits (#noteIfChanged queues it,
	// Datasource.ts:1702-1708, and postCommit emits it, :1510-1525, at
	// 2fc8945be).
	changed := changetx.Changed(before, s.presentLocked)
	st.NotifyValues(ctx, contract.OriginFrom(ctx), changed)
	return len(changed) > 0, nil
}

// MatterWrite accepts the writable attributes: Options ("RW VO") and, with
// CT, StartUpColorTemperatureMireds ("RW VM", constraint "1 to 65279",
// nullable — color-control.element.ts). The generated definition answers
// every other write and every refused value with matter.js's status
// (UNSUPPORTED_ATTRIBUTE, UNSUPPORTED_WRITE, CONSTRAINT_ERROR — an Options
// value with an undefined bit included, TC-CC-6.5 step 0a).
//
// A written StartUpColorTemperatureMireds takes effect at the next
// start-up, where [Config.StartUpColorTemperatureMireds]
// carries it back — not on a Bridged endpoint, where matter.js does not
// apply it (ColorControlServer.ts:425-443 initializeColorTemperature at
// 2fc8945be:
// `!this.endpoint.ownerOfType(AggregatorEndpoint)`).
//
// It names the written attribute when [ColorControlServer.writeChanged] reports a change.
func (s *ColorControlServer) MatterWrite(ctx context.Context, attrID datatype.AttributeID, value any) ([]datatype.AttributeID, error) {
	changed, err := s.writeChanged(ctx, attrID, value)
	if err != nil || !changed {
		return nil, err
	}
	return []datatype.AttributeID{attrID}, nil
}

// MatterDescribe implements [contract.ClusterServer].
//
// The description's ID returns the ColorControl cluster ID (0x0300).
//
// The description's GeneratedCommands returns nil; ColorControl commands carry no
// response payload.
//
// The description's Reportable implements [contract.ClusterServer]. It is empty: the
// server reports every attribute it changes itself
// ([ColorControlServer.OnAttributeChange]), the "Q" ones by their
// quieter rules, so a change notification of the endpoint's source must
// not report them as well.
//
// The description's SelfReported implements
// [contract.ClusterDescription]: every attribute the server
// changes is reported by the server — the "Q" ones, RemainingTime, the
// colour modes where the server has more than one, and the colour loop's.
func (s *ColorControlServer) MatterDescribe() contract.ClusterDescription {
	d := s.inst.MatterDescribe()
	d.ID = ccdef.ClusterID
	d.GeneratedCommands = nil
	d.Reportable = []datatype.AttributeID{}
	d.SelfReported = s.describeSelfReported()
	return d
}

// logger is the ColorControlServer's logger; a value built without its constructor
// logs through slog.Default().
func (s *ColorControlServer) logger() *slog.Logger {
	if s.cfg.Logger != nil {
		return s.cfg.Logger
	}
	return slog.Default()
}

// scenesRef boxes the scenes port for the atomic pointer.
type scenesRef struct{ sc onoff.Scenes }

// SetScenes sets the endpoint's ScenesManagement port; nil removes it. The
// endpoint layer calls it, as for the OnOff server, wherever the endpoint
// mounts ScenesManagement.
func (s *ColorControlServer) SetScenes(sc onoff.Scenes) {
	if sc == nil {
		s.scenes.Store(nil)
		return
	}
	s.scenes.Store(&scenesRef{sc})
}

// MatterInvalidatesScenes implements cluster/core's SceneInvalidator: with
// a scenes port the server invalidates the current scene itself, from the
// five commands matter.js invalidates it from and only after the
// ExecuteIfOff gate.
func (s *ColorControlServer) MatterInvalidatesScenes() bool { return s.scenes.Load() != nil }

// invalidateScenes is matter.js #invalidateScenes
// (packages/node/src/behaviors/color-control/ColorControlServer.ts:2069-2071
// at 2fc8945be), called by MoveToSaturation (:664), MoveToHueAndSaturation
// (:792), MoveToColor (:839), EnhancedMoveToHueAndSaturation (:1110) and
// ColorLoopSet (:1175), each after #optionsAllowExecution.
func (s *ColorControlServer) invalidateScenes() {
	if r := s.scenes.Load(); r != nil {
		r.sc.MakeAllFabricSceneInfoEntriesInvalid()
	}
}

// endScene marks the running command as one that ends the current scene
// once it succeeds ([ColorControlServer.MatterInvoke]). The caller holds
// cmd. A scene recall that runs ColorLoopSet directly
// (MatterApplySceneValues) marks too; nothing reads that mark, and the
// next MatterInvoke resets it — the recall does not end the scene it
// applies.
func (s *ColorControlServer) endScene() { s.endsScene = true }
