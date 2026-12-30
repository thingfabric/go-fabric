// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package device

import (
	"context"
	"errors"
	"fmt"
	"math"
	"reflect"
	"slices"

	"thingfabric.dev/go-fabric/cluster/fan"
	"thingfabric.dev/go-fabric/cluster/levelcontrol"
	"thingfabric.dev/go-fabric/cluster/modebase"
	"thingfabric.dev/go-fabric/cluster/spec"
	ccdef "thingfabric.dev/go-fabric/cluster/spec/colorcontrol"
	demmdef "thingfabric.dev/go-fabric/cluster/spec/deviceenergymanagementmode"
	dwmdef "thingfabric.dev/go-fabric/cluster/spec/dishwashermode"
	evsemdef "thingfabric.dev/go-fabric/cluster/spec/energyevsemode"
	fandef "thingfabric.dev/go-fabric/cluster/spec/fancontrol"
	lwmdef "thingfabric.dev/go-fabric/cluster/spec/laundrywashermode"
	lvldef "thingfabric.dev/go-fabric/cluster/spec/levelcontrol"
	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	ovenmdef "thingfabric.dev/go-fabric/cluster/spec/ovenmode"
	rtccdef "thingfabric.dev/go-fabric/cluster/spec/refrigeratorandtemperaturecontrolledcabinetmode"
	rvccdef "thingfabric.dev/go-fabric/cluster/spec/rvccleanmode"
	rvcrdef "thingfabric.dev/go-fabric/cluster/spec/rvcrunmode"
	tmdef "thingfabric.dev/go-fabric/cluster/spec/thermostatmode"
	whmdef "thingfabric.dev/go-fabric/cluster/spec/waterheatermode"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

// The kit's servers that run on a host port the cluster's declaration
// carries: without the port the cluster keeps the generated server, as
// before; with it the module's server is the default. Their configuration
// attributes (a fan's FanModeSequence, a mode cluster's SupportedModes)
// come from the declaration's Initial.

// errNoPort: the declaration carries no port for a server that needs one.
var errNoPort = errors.New("device: the declaration carries no host port for the cluster's server")

// modeDefaults are the mode servers over a declared ModeChanger ([selfHeldDefaults]).
var modeDefaults = map[datatype.ClusterID]serverFactory{
	lwmdef.ClusterID: modeServer(modebase.NewLaundryWasherMode, func(p any) modebase.ModeChanger {
		d, _ := p.(lwmdef.Declare)
		return modeChangerOf[lwmdef.ModeChangeStatus](d.ModeChanger)
	}),
	dwmdef.ClusterID: modeServer(modebase.NewDishwasherMode, func(p any) modebase.ModeChanger {
		d, _ := p.(dwmdef.Declare)
		return modeChangerOf[dwmdef.ModeChangeStatus](d.ModeChanger)
	}),
	rvcrdef.ClusterID: modeServer(modebase.NewRvcRunMode, func(p any) modebase.ModeChanger {
		d, _ := p.(rvcrdef.Declare)
		return modeChangerOf[rvcrdef.ModeChangeStatus](d.ModeChanger)
	}),
	rvccdef.ClusterID: modeServer(modebase.NewRvcCleanMode, func(p any) modebase.ModeChanger {
		d, _ := p.(rvccdef.Declare)
		return modeChangerOf[rvccdef.ModeChangeStatus](d.ModeChanger)
	}),
	ovenmdef.ClusterID: modeServer(modebase.NewOvenMode, func(p any) modebase.ModeChanger {
		d, _ := p.(ovenmdef.Declare)
		return modeChangerOf[ovenmdef.ModeChangeStatus](d.ModeChanger)
	}),
	rtccdef.ClusterID: modeServer(modebase.NewRefrigeratorAndTemperatureControlledCabinetMode,
		func(p any) modebase.ModeChanger {
			d, _ := p.(rtccdef.Declare)
			return modeChangerOf[rtccdef.ModeChangeStatus](d.ModeChanger)
		}),
	evsemdef.ClusterID: modeServer(modebase.NewEnergyEvseMode, func(p any) modebase.ModeChanger {
		d, _ := p.(evsemdef.Declare)
		return modeChangerOf[evsemdef.ModeChangeStatus](d.ModeChanger)
	}),
	whmdef.ClusterID: modeServer(modebase.NewWaterHeaterMode, func(p any) modebase.ModeChanger {
		d, _ := p.(whmdef.Declare)
		return modeChangerOf[whmdef.ModeChangeStatus](d.ModeChanger)
	}),
	demmdef.ClusterID: modeServer(modebase.NewDeviceEnergyManagementMode, func(p any) modebase.ModeChanger {
		d, _ := p.(demmdef.Declare)
		return modeChangerOf[demmdef.ModeChangeStatus](d.ModeChanger)
	}),
	tmdef.ClusterID: modeServer(modebase.NewThermostatMode, func(p any) modebase.ModeChanger {
		d, _ := p.(tmdef.Declare)
		return modeChangerOf[tmdef.ModeChangeStatus](d.ModeChanger)
	}),
}

// newFanControlServer is the module's FanControl server ([fan.New])
// on the declared StateSource and Stepper (fancontroldef.Declare), with
// FanModeSequence, SpeedMax, RockSupport and WindSupport from the
// declaration's Initial — matter.js's FanControlServer, whose state the
// host's device drives.
func newFanControlServer(b defaultBuild) (contract.ClusterServer, error) {
	d, _ := b.ports.(fandef.Declare)
	if d.StateSource == nil {
		return nil, notServed(fmt.Errorf("fancontrol: %w", errNoPort))
	}
	cfg := fan.Config{
		Version: b.version,
		Source:  d.StateSource, Stepper: d.Stepper,
		Features: fandef.Feature(b.opts.Features), DeviceType: b.deviceType, Logger: b.logger,
	}
	if v, ok := consume8(b.initial, fandef.AttrFanModeSequence); ok {
		cfg.Sequence = fandef.FanModeSequenceEnum(v)
	}
	if v, ok := consume8(b.initial, fandef.AttrSpeedMax); ok {
		cfg.SpeedMax = v
	}
	if v, ok := consume8(b.initial, fandef.AttrRockSupport); ok {
		cfg.RockSupport = fandef.RockBitmap(v)
	}
	if v, ok := consume8(b.initial, fandef.AttrWindSupport); ok {
		cfg.WindSupport = fandef.WindBitmap(v)
	}
	return fan.New(cfg)
}

// newLevelControlPortServer is the module's LevelControl server on the
// declared LevelSource ([levelcontrol.New] with a [levelcontrol.PortConfig]), with
// the Lighting feature of the selection and the declaration's Transitions.
// A transition couples to the endpoint's OnOff and ColorControl as the
// held server does: a "with On/Off" command switches the OnOff server,
// and the colour temperature follows the level (CoupleColorTempToLevel).
func newLevelControlPortServer(b defaultBuild, d lvldef.Declare) (contract.ClusterServer, error) {
	cfg := levelcontrol.PortConfig{Version: b.version, Source: d.LevelSource, Features: lvldef.Feature(b.opts.Features)}
	cfg.OnOffTransitionTime, cfg.DefaultMoveRate = optionalLevelAttributes(b)
	if d.Transitions {
		t := &levelcontrol.Transitions{Clock: b.clock}
		// The gate and the "with On/Off" coupling follow the OnOff
		// server's presence, the reaction to its changes needs OO
		// ([levelcontrol.Transitions]), as the held server does.
		if srv := b.sibling(onoffdef.ClusterID); srv != nil {
			t.OnOff = onOffOf(srv)
		}
		if ct, ok := b.sibling(ccdef.ClusterID).(levelcontrol.ColorTemperatureCoupling); ok {
			t.ColorTemperature = ct
		}
		cfg.Transitions = t
	}
	// A selection the server refuses fails as the held server's does
	// (newLevelControlServer): with [ErrSelectionNotServed], the identity
	// the kit documents for it.
	srv, err := levelcontrol.New(cfg)
	if errors.Is(err, levelcontrol.ErrFeatures) {
		return nil, notServed(err)
	}
	return srv, err
}

// optionalLevelAttributes are OnOffTransitionTime and DefaultMoveRate for a
// LevelControl server: served when the selection has the attribute, which the
// device type or the declaration's Initial puts there, starting at 0 and null;
// applyInitial sets the Initial's value. Nil leaves the attribute out.
func optionalLevelAttributes(b defaultBuild) (transitionTime *uint16, moveRate *spec.Nullable[uint8]) {
	if slices.Contains(b.opts.Attributes, lvldef.AttrOnOffTransitionTime) {
		transitionTime = new(uint16)
	}
	if slices.Contains(b.opts.Attributes, lvldef.AttrDefaultMoveRate) {
		moveRate = new(spec.NullOf[uint8]())
	}
	return transitionTime, moveRate
}

// nativeSource is the kit's [levelcontrol.NativeSource] on a declared
// Ramp (levelcontroldef.Declare.Ramp): coupled to the endpoint's OnOff
// server whenever the endpoint has one, with or without the OO feature,
// as the Transitions path is ([levelcontrol.Transitions]). matter.js gates
// both the "with On/Off" coupling and the ExecuteIfOff gate on the On/Off
// cluster's presence alone (#couplesOnOff `withOnOff &&
// this.agent.has(OnOffServer)`, LevelControlServer.ts:833-835;
// #optionsAllowExecution `!this.agent.has(OnOffServer) || …onOff`,
// :861-863 at 2fc8945be); without an OnOff server the source gets nil, so
// every command passes the gate and none couples — with MinLevel by the Lighting
// feature, Options and OnLevel from the declaration's Initial, and the
// ramp's [lvldef.NativePersister], when it has one, as Persist.
func nativeSource(b defaultBuild, ramp lvldef.NativeRamp) *levelcontrol.NativeSource {
	cfg := levelcontrol.NativeConfig{Lighting: lvldef.Feature(b.opts.Features)&lvldef.FeatureLighting != 0, Clock: b.clock}
	if v, ok := consume8(b.initial, lvldef.AttrOptions); ok {
		cfg.Options = v
	}
	if v, ok := consume8(b.initial, lvldef.AttrOnLevel); ok {
		cfg.OnLevel = &v
	}
	if p, ok := ramp.(lvldef.NativePersister); ok {
		cfg.Persist = func(ctx context.Context, options uint8, onLevel *uint8) error {
			return p.PersistLevel(ctx, lvldef.OptionsBitmap(options), onLevel)
		}
	}
	var onOff levelcontrol.OnOff
	if srv := b.sibling(onoffdef.ClusterID); srv != nil {
		onOff = onOffOf(srv)
	}
	return levelcontrol.NewNativeSource(ramp, onOff, cfg)
}

// modePort is a ModeBase derivation's declared ModeChanger, answering
// with the derivation's own generated ModeChangeStatus S.
type modePort[S ~uint8] interface {
	ChangeToMode(ctx context.Context, newMode uint8) (status S, text string, err error)
}

// modeChanger is a modePort as the [modebase.ModeChanger] the server
// calls.
type modeChanger[S ~uint8] struct{ p modePort[S] }

// ChangeToMode implements [modebase.ModeChanger].
func (c modeChanger[S]) ChangeToMode(ctx context.Context, newMode uint8) (modebase.Status, string, error) {
	status, text, err := c.p.ChangeToMode(ctx, newMode)
	return modebase.Status(status), text, err
}

// modeChangerOf is p as a [modebase.ModeChanger], nil without one.
func modeChangerOf[S ~uint8](p modePort[S]) modebase.ModeChanger {
	if p == nil {
		return nil
	}
	return modeChanger[S]{p}
}

// modeServer is the factory of a ModeBase derivation's server on the
// declared ModeChanger, with SupportedModes, CurrentMode and
// ThermostatMode's CoreModeTags from the
// declaration's Initial — matter.js's ModeBase servers
// (packages/node/src/behaviors/<derivation>-mode/*ModeServer.ts), whose modes
// the device type's application states.
func modeServer(newServer func(modebase.Config) (*modebase.Server, error), port func(any) modebase.ModeChanger) serverFactory {
	return func(b defaultBuild) (contract.ClusterServer, error) {
		p := port(b.ports)
		if p == nil {
			return nil, notServed(fmt.Errorf("%s: %w", b.def.Name, errNoPort))
		}
		cfg := modebase.Config{Version: b.version, Changer: p, Features: modebase.Feature(b.opts.Features), Logger: b.logger}
		if v, ok := b.initial[modeAttrSupportedModes]; ok {
			delete(b.initial, modeAttrSupportedModes)
			cfg.SupportedModes = modeOptionsOf(v)
		}
		if v, ok := consume8(b.initial, modeAttrCurrentMode); ok {
			cfg.CurrentMode = v
		}
		if v, ok := b.initial[tmdef.AttrCoreModeTags].([]uint16); ok {
			delete(b.initial, tmdef.AttrCoreModeTags)
			cfg.CoreModeTags = v
		}
		return newServer(cfg)
	}
}

// The ModeBase attributes every derivation shares.
const (
	modeAttrSupportedModes = lwmdef.AttrSupportedModes
	modeAttrCurrentMode    = lwmdef.AttrCurrentMode
)

// modeOptionsOf converts a derivation's generated SupportedModes list —
// each derivation's own ModeOptionStruct, the same fields in every one —
// to the module server's.
func modeOptionsOf(v any) []modebase.ModeOption {
	rv := reflect.ValueOf(v)
	if rv.Kind() != reflect.Slice {
		return nil
	}
	out := make([]modebase.ModeOption, 0, rv.Len())
	for i := range rv.Len() {
		o := rv.Index(i)
		opt := modebase.ModeOption{Label: o.FieldByName("Label").String(), Mode: uint8(o.FieldByName("Mode").Uint())} //nolint:gosec // the generated field is a uint8
		tags := o.FieldByName("ModeTags")
		for j := range tags.Len() {
			t := tags.Index(j)
			tag := modebase.ModeTag{Value: uint16(t.FieldByName("Value").Uint())} //nolint:gosec // the generated ModeTag is a uint16
			if mfg, ok := t.FieldByName("MfgCode").Interface().(*datatype.VendorID); ok {
				tag.MfgCode = mfg
			}
			opt.Tags = append(opt.Tags, tag)
		}
		out = append(out, opt)
	}
	return out
}

// consume8 is [consume] for an attribute of one octet: a value above 255
// is not taken.
func consume8(initial map[datatype.AttributeID]any, attrID datatype.AttributeID) (uint8, bool) {
	v, ok := consumeMax(initial, attrID, math.MaxUint8)
	return uint8(v), ok //nolint:gosec // consumeMax held it to 255
}

// consume removes attrID from initial and returns its value as an
// unsigned integer: a typed value of the declaration's Patch, or the
// uint64 of a device-type default.
func consume(initial map[datatype.AttributeID]any, attrID datatype.AttributeID) (uint64, bool) {
	return consumeMax(initial, attrID, math.MaxUint64)
}

// consumeMax is [consume] for a value at most limit. A value it does not
// take — another kind, a negative one, one above limit — stays in initial,
// so the definition's check (applyInitial, spec SetAttributes) refuses it
// rather than the device dropping it unseen.
func consumeMax(initial map[datatype.AttributeID]any, attrID datatype.AttributeID, limit uint64) (uint64, bool) {
	v, ok := initial[attrID]
	if !ok {
		return 0, false
	}
	var u uint64
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		u = rv.Uint()
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		if rv.Int() < 0 {
			return 0, false
		}
		u = uint64(rv.Int()) //nolint:gosec // not negative
	default:
		return 0, false
	}
	if u > limit {
		return 0, false
	}
	delete(initial, attrID)
	return u, true
}
