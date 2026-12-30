// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package device

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/cluster/fan"
	"thingfabric.dev/go-fabric/cluster/modebase"
	"thingfabric.dev/go-fabric/cluster/opstate"
	demdef "thingfabric.dev/go-fabric/cluster/spec/deviceenergymanagement"
	demmdef "thingfabric.dev/go-fabric/cluster/spec/deviceenergymanagementmode"
	dwmdef "thingfabric.dev/go-fabric/cluster/spec/dishwashermode"
	evsemdef "thingfabric.dev/go-fabric/cluster/spec/energyevsemode"
	fandef "thingfabric.dev/go-fabric/cluster/spec/fancontrol"
	lwmdef "thingfabric.dev/go-fabric/cluster/spec/laundrywashermode"
	opdef "thingfabric.dev/go-fabric/cluster/spec/operationalstate"
	ovendef "thingfabric.dev/go-fabric/cluster/spec/ovencavityoperationalstate"
	ovenmdef "thingfabric.dev/go-fabric/cluster/spec/ovenmode"
	rtccdef "thingfabric.dev/go-fabric/cluster/spec/refrigeratorandtemperaturecontrolledcabinetmode"
	rvccdef "thingfabric.dev/go-fabric/cluster/spec/rvccleanmode"
	rvcopdef "thingfabric.dev/go-fabric/cluster/spec/rvcoperationalstate"
	rvcrdef "thingfabric.dev/go-fabric/cluster/spec/rvcrunmode"
	tmdef "thingfabric.dev/go-fabric/cluster/spec/thermostatmode"
	whmdef "thingfabric.dev/go-fabric/cluster/spec/waterheatermode"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// fakeFan is a fan host port in the generated types.
type fakeFan struct{ applied []fandef.Patch }

func (f *fakeFan) FanState(context.Context) fandef.State { return fandef.State{} }

func (f *fakeFan) ApplyFanSettings(_ context.Context, p fandef.Patch) error {
	f.applied = append(f.applied, p)
	return nil
}

// fakeModes is a mode changer of a ModeBase derivation whose
// ModeChangeStatus is S: every change succeeds.
type fakeModes[S ~uint8] struct{ changed []uint8 }

func (f *fakeModes[S]) ChangeToMode(_ context.Context, mode uint8) (status S, text string, err error) {
	f.changed = append(f.changed, mode)
	return 0, "", nil
}

// fakeOps is an OperationalState derivation's CommandHandler answering
// NoError with its generated ErrorStateStruct E: it has the commands of
// every derivation, a superset of each one's.
type fakeOps[E any] struct{}

func (fakeOps[E]) ok() (E, error) {
	var e E
	return e, nil
}

func (f fakeOps[E]) Pause(context.Context) (E, error)  { return f.ok() }
func (f fakeOps[E]) Stop(context.Context) (E, error)   { return f.ok() }
func (f fakeOps[E]) Start(context.Context) (E, error)  { return f.ok() }
func (f fakeOps[E]) Resume(context.Context) (E, error) { return f.ok() }
func (f fakeOps[E]) GoHome(context.Context) (E, error) { return f.ok() }

// opStates is an OperationalStateList of a derivation with the given ids.
func opStates[S any](mk func(id uint8) S, ids ...uint8) *[]S {
	out := make([]S, 0, len(ids))
	for _, id := range ids {
		out = append(out, mk(id))
	}
	return &out
}

// modeOf builds one SupportedModes entry of a derivation with one tag.
type modeOf[O any] func(label string, mode uint8, tag uint16) O

func modes[O any](mk modeOf[O], tags ...uint16) *[]O {
	out := make([]O, 0, len(tags))
	for i, tag := range tags {
		out = append(out, mk(string(rune('A'+i)), uint8(i), tag))
	}
	return &out
}

// portCases are TestSelfHeldDefaults' cases of the servers that run on a
// declared host port: the declaration with the port mounts the module's
// server.
func portCases() (cases []struct {
	cluster datatype.ClusterID
	build   func() (*Device, error)
	want    any
},
) {
	return []struct {
		cluster datatype.ClusterID
		build   func() (*Device, error)
		want    any
	}{
		{fandef.ClusterID, func() (*Device, error) {
			return newWith(FanType(versiontest.Profile()), testOptions("fan"), fandef.Declare{StateSource: &fakeFan{}})
		}, (*fan.Server)(nil)},
		{opdef.ClusterID, func() (*Device, error) {
			mk := func(id uint8) opdef.OperationalStateStruct {
				return opdef.OperationalStateStruct{OperationalStateId: opdef.OperationalStateEnum(id)}
			}
			return newWith(LaundryWasherType(versiontest.Profile()), testOptions("ops"), opdef.Declare{
				CommandHandler: fakeOps[opdef.ErrorStateStruct]{},
				Commands:       opdef.Commands{Pause: true, Resume: true},
				Initial:        opdef.Patch{OperationalStateList: opStates(mk, 0, 1, 2, 3)},
			})
		}, (*opstate.Server)(nil)},
		{rvcopdef.ClusterID, func() (*Device, error) {
			mk := func(id uint8) rvcopdef.OperationalStateStruct {
				return rvcopdef.OperationalStateStruct{OperationalStateId: rvcopdef.OperationalStateEnum(id)}
			}
			return newWith(RoboticVacuumCleanerType(versiontest.Profile()), testOptions("rvcops"), rvcopdef.Declare{
				CommandHandler: fakeOps[rvcopdef.ErrorStateStruct]{},
				Initial:        rvcopdef.Patch{OperationalStateList: opStates(mk, 0, 1, 2, 3, 0x40, 0x41, 0x42)},
			})
		}, (*opstate.Server)(nil)},
		{ovendef.ClusterID, func() (*Device, error) {
			mk := func(id uint8) opdef.OperationalStateStruct {
				return opdef.OperationalStateStruct{OperationalStateId: opdef.OperationalStateEnum(id)}
			}
			opts := testOptions("ovenops")
			opts.Conditions = []string{"Heater"}
			return New(context.Background(), TemperatureControlledCabinetType(versiontest.Profile()), opts, ovendef.Declare{
				CommandHandler: fakeOps[opdef.ErrorStateStruct]{},
				Initial:        ovendef.Patch{OperationalStateList: opStates(mk, 0, 1, 3)},
			})
		}, (*opstate.Server)(nil)},
		{lwmdef.ClusterID, func() (*Device, error) {
			mk := func(l string, m uint8, tag uint16) lwmdef.ModeOptionStruct {
				return lwmdef.ModeOptionStruct{Label: l, Mode: m, ModeTags: []lwmdef.ModeTagStruct{{Value: lwmdef.ModeTag(tag)}}}
			}
			return newWith(LaundryWasherType(versiontest.Profile()), testOptions("lwm"), lwmdef.Declare{
				ModeChanger: &fakeModes[lwmdef.ModeChangeStatus]{},
				Initial:     lwmdef.Patch{SupportedModes: modes(mk, modebase.LaundryTagNormal, modebase.LaundryTagHeavy)},
			})
		}, (*modebase.Server)(nil)},
		{dwmdef.ClusterID, func() (*Device, error) {
			mk := func(l string, m uint8, tag uint16) dwmdef.ModeOptionStruct {
				return dwmdef.ModeOptionStruct{Label: l, Mode: m, ModeTags: []dwmdef.ModeTagStruct{{Value: dwmdef.ModeTag(tag)}}}
			}
			return newWith(DishwasherType(versiontest.Profile()), testOptions("dwm"), dwmdef.Declare{
				ModeChanger: &fakeModes[dwmdef.ModeChangeStatus]{},
				Initial:     dwmdef.Patch{SupportedModes: modes(mk, modebase.DishwasherTagNormal, modebase.DishwasherTagHeavy)},
			})
		}, (*modebase.Server)(nil)},
		{rvcrdef.ClusterID, func() (*Device, error) {
			mk := func(l string, m uint8, tag uint16) rvcrdef.ModeOptionStruct {
				return rvcrdef.ModeOptionStruct{Label: l, Mode: m, ModeTags: []rvcrdef.ModeTagStruct{{Value: rvcrdef.ModeTag(tag)}}}
			}
			return newWith(RoboticVacuumCleanerType(versiontest.Profile()), testOptions("rvcr"), rvcrdef.Declare{
				ModeChanger: &fakeModes[rvcrdef.ModeChangeStatus]{},
				Initial:     rvcrdef.Patch{SupportedModes: modes(mk, modebase.RvcRunTagIdle, modebase.RvcRunTagCleaning)},
			})
		}, (*modebase.Server)(nil)},
		{rvccdef.ClusterID, func() (*Device, error) {
			mk := func(l string, m uint8, tag uint16) rvccdef.ModeOptionStruct {
				return rvccdef.ModeOptionStruct{Label: l, Mode: m, ModeTags: []rvccdef.ModeTagStruct{{Value: rvccdef.ModeTag(tag)}}}
			}
			return newWith(RoboticVacuumCleanerType(versiontest.Profile()), testOptions("rvcc"), rvccdef.Declare{
				ModeChanger: &fakeModes[rvccdef.ModeChangeStatus]{},
				Initial:     rvccdef.Patch{SupportedModes: modes(mk, modebase.RvcCleanTagVacuum, modebase.RvcCleanTagMop)},
			})
		}, (*modebase.Server)(nil)},
		{ovenmdef.ClusterID, func() (*Device, error) {
			mk := func(l string, m uint8, tag uint16) ovenmdef.ModeOptionStruct {
				return ovenmdef.ModeOptionStruct{Label: l, Mode: m, ModeTags: []ovenmdef.ModeTagStruct{{Value: ovenmdef.ModeTag(tag)}}}
			}
			opts := testOptions("ovenm")
			opts.Conditions = []string{"Heater"}
			return New(context.Background(), TemperatureControlledCabinetType(versiontest.Profile()), opts, ovenmdef.Declare{
				ModeChanger: &fakeModes[ovenmdef.ModeChangeStatus]{},
				Initial:     ovenmdef.Patch{SupportedModes: modes(mk, modebase.OvenTagBake, modebase.OvenTagGrill)},
			})
		}, (*modebase.Server)(nil)},
		{rtccdef.ClusterID, func() (*Device, error) {
			mk := func(l string, m uint8, tag uint16) rtccdef.ModeOptionStruct {
				return rtccdef.ModeOptionStruct{Label: l, Mode: m, ModeTags: []rtccdef.ModeTagStruct{{Value: rtccdef.ModeTag(tag)}}}
			}
			return New(context.Background(), RefrigeratorType(versiontest.Profile()), testOptions("rtcc"), rtccdef.Declare{
				ModeChanger: &fakeModes[rtccdef.ModeChangeStatus]{},
				Initial:     rtccdef.Patch{SupportedModes: modes(mk, uint16(rtccdef.ModeTagAuto), uint16(rtccdef.ModeTagQuick))},
			})
		}, (*modebase.Server)(nil)},
		{evsemdef.ClusterID, func() (*Device, error) {
			mk := func(l string, m uint8, tag uint16) evsemdef.ModeOptionStruct {
				return evsemdef.ModeOptionStruct{Label: l, Mode: m, ModeTags: []evsemdef.ModeTagStruct{{Value: evsemdef.ModeTag(tag)}}}
			}
			return newWith(EnergyEvseType(versiontest.Profile()), testOptions("evsem"), evsemdef.Declare{
				ModeChanger: &fakeModes[evsemdef.ModeChangeStatus]{},
				Initial:     evsemdef.Patch{SupportedModes: modes(mk, modebase.EvseTagManual, modebase.EvseTagTimeOfUse)},
			})
		}, (*modebase.Server)(nil)},
		{whmdef.ClusterID, func() (*Device, error) {
			mk := func(l string, m uint8, tag uint16) whmdef.ModeOptionStruct {
				return whmdef.ModeOptionStruct{Label: l, Mode: m, ModeTags: []whmdef.ModeTagStruct{{Value: whmdef.ModeTag(tag)}}}
			}
			return newWith(WaterHeaterType(versiontest.Profile()), testOptions("whm"), withFeatures(0x0201, 1), whmdef.Declare{
				ModeChanger: &fakeModes[whmdef.ModeChangeStatus]{},
				Initial:     whmdef.Patch{SupportedModes: modes(mk, modebase.WaterHeaterTagManual, modebase.WaterHeaterTagOff)},
			})
		}, (*modebase.Server)(nil)},
		{demmdef.ClusterID, func() (*Device, error) {
			mk := func(l string, m uint8, tag uint16) demmdef.ModeOptionStruct {
				return demmdef.ModeOptionStruct{Label: l, Mode: m, ModeTags: []demmdef.ModeTagStruct{{Value: demmdef.ModeTag(tag)}}}
			}
			return newWith(DeviceEnergyManagementType(versiontest.Profile()), testOptions("demm"),
				demdef.Declare{Features: demdef.FeaturePowerForecastReporting}, demmdef.Declare{
					ModeChanger: &fakeModes[demmdef.ModeChangeStatus]{},
					Initial:     demmdef.Patch{SupportedModes: modes(mk, modebase.DemTagNoOptimization, modebase.DemTagLocalOptimization, modebase.DemTagGridOptimization)},
				})
		}, (*modebase.Server)(nil)},
		{tmdef.ClusterID, thermostatModeDevice, (*modebase.Server)(nil)},
	}
}

// TestPortServersNeedTheirPort: without the declared port each of these
// clusters keeps the generated server, as before the declaration.
func TestPortServersNeedTheirPort(t *testing.T) {
	t.Parallel()
	d, err := newWith(FanType(versiontest.Profile()), testOptions("fan"))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := d.Server(fandef.ClusterID).(*specserver.Server); !ok {
		t.Errorf("Fan without a StateSource mounts %T, want the generated server", d.Server(fandef.ClusterID))
	}
	_, err = selfHeldDefaults[lwmdef.ClusterID](defaultBuild{def: lwmdef.Definition(versiontest.Profile()), sibling: noSiblings})
	if !errors.Is(err, ErrSelectionNotServed) || !errors.Is(err, errNoPort) {
		t.Errorf("LaundryWasherMode without a ModeChanger: %v, want errNoPort", err)
	}
}
