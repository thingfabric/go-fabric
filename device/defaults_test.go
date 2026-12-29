// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package device

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"testing"

	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/alarmbase"
	"thingfabric.dev/go-fabric/cluster/appliance"
	"thingfabric.dev/go-fabric/cluster/boolcfg"
	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/cluster/cover"
	"thingfabric.dev/go-fabric/cluster/energy"
	"thingfabric.dev/go-fabric/cluster/filter"
	"thingfabric.dev/go-fabric/cluster/levelcontrol"
	"thingfabric.dev/go-fabric/cluster/light"
	"thingfabric.dev/go-fabric/cluster/lock"
	"thingfabric.dev/go-fabric/cluster/netinfra"
	"thingfabric.dev/go-fabric/cluster/onoff"
	"thingfabric.dev/go-fabric/cluster/spec"
	lockdef "thingfabric.dev/go-fabric/cluster/spec/doorlock"
	eemdef "thingfabric.dev/go-fabric/cluster/spec/electricalenergymeasurement"
	epmdef "thingfabric.dev/go-fabric/cluster/spec/electricalpowermeasurement"
	lwcdef "thingfabric.dev/go-fabric/cluster/spec/laundrywashercontrols"
	levelcontroldef "thingfabric.dev/go-fabric/cluster/spec/levelcontrol"
	pumpdef "thingfabric.dev/go-fabric/cluster/spec/pumpconfigurationandcontrol"
	swdef "thingfabric.dev/go-fabric/cluster/spec/switchcluster"
	tdef "thingfabric.dev/go-fabric/cluster/spec/thermostat"
	wcdef "thingfabric.dev/go-fabric/cluster/spec/windowcovering"
	"thingfabric.dev/go-fabric/cluster/specserver"
	switchserver "thingfabric.dev/go-fabric/cluster/switch"
	"thingfabric.dev/go-fabric/cluster/thermo"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

// TestSelfHeldDefaults: every cluster of the kit's list of self-held
// defaults mounts its self-held server on a device type that mandates it
// (with the feature selection its server serves), and the server lists the
// commands the selection makes mandatory, which a generated server lists
// only once the host handles them.
func TestSelfHeldDefaults(t *testing.T) {
	t.Parallel()
	cases := []struct {
		cluster datatype.ClusterID
		build   func() (*Device, error)
		want    any
	}{
		{0x0006, func() (*Device, error) { return newWith(OnOffLightType(versiontest.Profile()), testOptions("oo")) }, (*onoff.Server)(nil)},
		{0x0008, func() (*Device, error) { return newWith(DimmableLightType(versiontest.Profile()), testOptions("lvl")) }, (*levelcontrol.Server)(nil)},
		{0x0300, func() (*Device, error) {
			return newWith(ColorTemperatureLightType(versiontest.Profile()), testOptions("cc"))
		}, (*light.ColorControlServer)(nil)},
		{0x001E, func() (*Device, error) {
			return newWith(OnOffLightSwitchType(versiontest.Profile()), testOptions("bind"))
		}, (*core.Binding)(nil)},
		{0x0750, func() (*Device, error) {
			return newWith(BridgedNodeType(versiontest.Profile()), testOptions("eco"), withOptional(0x0750))
		}, (*core.EcosystemInformation)(nil)},
		// The Base device type's optional clusters, on a type that does not
		// list them (base.go).
		{0x0040, func() (*Device, error) {
			return newWith(OnOffLightType(versiontest.Profile()), testOptions("fl"), withOptional(0x0040))
		}, (*specserver.Server)(nil)},
		{0x0041, func() (*Device, error) {
			return newWith(OnOffLightType(versiontest.Profile()), testOptions("ul"), withOptional(0x0041))
		}, (*specserver.Server)(nil)},
		{0x003B, func() (*Device, error) {
			return newWith(GenericSwitchType(versiontest.Profile()), testOptions("sw"), withFeatures(0x003B, uint32(swdef.FeatureMomentarySwitch)))
		}, (*switchserver.Server)(nil)},
		{0x0101, func() (*Device, error) {
			return newWith(DoorLockType(versiontest.Profile()), testOptions("dl"), withFeatures(0x0101, uint32(lockdef.FeatureUnbolting)))
		}, (*lock.DoorLockServer)(nil)},
		{0x0102, func() (*Device, error) {
			return newWith(WindowCoveringType(versiontest.Profile()), testOptions("wc"), withFeatures(0x0102, uint32(cover.ServedFeatures)))
		}, (*cover.WindowCoveringServer)(nil)},
		{0x0201, func() (*Device, error) {
			return newWith(ThermostatType(versiontest.Profile()), testOptions("th"), withFeatures(0x0201, uint32(tdef.FeatureHeating)))
		}, (*thermo.ThermostatServer)(nil)},
		{0x0053, func() (*Device, error) {
			return newWith(LaundryWasherType(versiontest.Profile()), testOptions("lw"), withOptional(0x0053), withFeatures(0x0053, uint32(lwcdef.FeatureSpin)))
		}, (*appliance.WasherServer)(nil)},
		{0x0057, optIn(RefrigeratorType(versiontest.Profile()), 0x0057), (*alarmbase.Server)(nil)},
		{0x005D, optIn(DishwasherType(versiontest.Profile()), 0x005D), (*alarmbase.Server)(nil)},
		{0x0071, optIn(AirPurifierType(versiontest.Profile()), 0x0071), (*filter.Server)(nil)},
		{0x0072, optIn(AirPurifierType(versiontest.Profile()), 0x0072), (*filter.Server)(nil)},
		{0x0080, optIn(ContactSensorType(versiontest.Profile()), 0x0080), (*boolcfg.Server)(nil)},
		{0x0095, optIn(ElectricalEnergyTariffType(versiontest.Profile()), 0x0095), (*energy.CommodityPriceServer)(nil)},
		{0x0099, func() (*Device, error) { return newWith(EnergyEvseType(versiontest.Profile()), testOptions("evse")) }, (*energy.EvseServer)(nil)},
		{0x00A0, optIn(ElectricalEnergyTariffType(versiontest.Profile()), 0x00A0), (*energy.GridConditionsServer)(nil)},
		{0x0204, func() (*Device, error) {
			return newWith(ThermostatType(versiontest.Profile()), testOptions("tui"), withFeatures(0x0201, uint32(tdef.FeatureHeating)), withOptional(0x0204))
		}, (*thermo.ThermostatUIServer)(nil)},
		{0x0B07, func() (*Device, error) {
			return newWith(ElectricalMeterType(versiontest.Profile()), testOptions("meter"), withOptional(0x0B07), withFeatures(0x0090, uint32(epmdef.FeatureAlternatingCurrent)),
				withFeatures(0x0091, uint32(eemdef.FeatureImportedEnergy|eemdef.FeatureCumulativeEnergy)))
		}, (*energy.CommodityMeteringServer)(nil)},
		{0x0451, func() (*Device, error) {
			return newWith(NetworkInfrastructureManagerType(versiontest.Profile()), testOptions("nim"))
		}, (*netinfra.WiFiManagementServer)(nil)},
		{0x0453, func() (*Device, error) {
			return newWith(NetworkInfrastructureManagerType(versiontest.Profile()), testOptions("nim-tnd"))
		}, (*netinfra.ThreadDirectoryServer)(nil)},
	}
	covered := map[uint32]bool{}
	for _, tc := range slices.Concat(cases, portCases(), declaredCases(), mediaCases(), cameraCases(), threadbrCases(), sensingCases(), jointFabricCases()) {
		t.Run(fmt.Sprintf("0x%04X", tc.cluster), func(t *testing.T) {
			t.Parallel()
			d, err := tc.build()
			if err != nil {
				t.Fatal(err)
			}
			srv := d.Server(tc.cluster)
			if reflect.TypeOf(srv) != reflect.TypeOf(tc.want) {
				t.Fatalf("mounts %T, want the self-held %T", srv, tc.want)
			}
			def := spec.DefinitionsOf(versiontest.Profile()).Cluster(tc.cluster)
			if req, listed := d.Type().Server(tc.cluster); listed {
				def = req.Definition
			}
			fm, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), spec.AttrFeatureMap)
			features, _ := fm.(uint32)
			inst, err := specserver.NewElements(def, specserver.Selection{Features: features})
			if err != nil {
				t.Fatal(err)
			}
			got := srv.MatterDescribe().AcceptedCommands
			for _, id := range inst.MatterDescribe().AcceptedCommands {
				if !slices.Contains(got, id) {
					t.Errorf("AcceptedCommandList %v lacks command 0x%02X the selection 0x%X accepts", got, id, features)
				}
			}
		})
		covered[uint32(tc.cluster)] = true
	}
	for id := range selfHeldDefaults {
		if !covered[uint32(id)] {
			t.Errorf("self-held default 0x%04X has no case", id)
		}
	}
}

// TestADeclaredSelectionTheServerDoesNotServeIsRefused: a host that
// declares a cluster's features asks for the self-held server. Two
// selections at the edge are served by it: Lift without PositionAware, as
// matter.js serves it, and a DoorLock without features, whose empty
// selection lock.New reads as none. A selection a self-held factory does
// not serve is refused with ErrSelectionNotServed
// (TestSelfHeldFactoriesRefuseASelectionTheyDoNotServe).
func TestADeclaredSelectionTheServerDoesNotServeIsRefused(t *testing.T) {
	t.Parallel()
	wc, err := newWith(WindowCoveringType(versiontest.Profile()), testOptions("wc2"), wcdef.Declare{Features: wcdef.FeatureLift})
	if err != nil {
		t.Fatalf("WindowCovering Lift alone: %v", err)
	}
	if _, ok := wc.Server(wcdef.ClusterID).(*cover.WindowCoveringServer); !ok {
		t.Errorf("WindowCovering Lift alone: %T, want the self-held cover", wc.Server(wcdef.ClusterID))
	}
	dl, err := newWith(DoorLockType(versiontest.Profile()), testOptions("dl"))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := dl.Server(0x0101).(*lock.DoorLockServer); !ok {
		t.Errorf("DoorLock without features mounts %T, want the self-held lock", dl.Server(0x0101))
	}
}

// TestADefaultSelectionKeepsTheGeneratedServer: the device type's default
// selection the self-held server does not serve — a Pump with the feature
// its type needs and no StateSource, so the kit's server is not asked
// for — keeps the generated server (by_design
// BD-Matter-SelfHeldDefault-SelectionNotServed), and the kit logs one Info
// line naming the cluster, the selection and the reason.
func TestADefaultSelectionKeepsTheGeneratedServer(t *testing.T) {
	t.Parallel()
	var logs bytes.Buffer
	opts := testOptions("pump")
	opts.Logger = slog.New(slog.NewTextHandler(&logs, nil))
	d, err := newWith(PumpType(versiontest.Profile()), opts, pumpdef.Declare{Features: pumpdef.FeatureConstantSpeed})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := d.Server(pumpdef.ClusterID).(*specserver.Server); !ok {
		t.Errorf("a Pump without its port mounts %T, want the generated server", d.Server(pumpdef.ClusterID))
	}
	out := logs.String()
	if !strings.Contains(out, "device.default_server.generated") || !strings.Contains(out, "cluster=PumpConfigurationAndControl") ||
		!strings.Contains(out, "features=") || !strings.Contains(out, "reason=") {
		t.Errorf("log %q, want one device.default_server.generated line with cluster, features and reason", out)
	}
}

// TestDimmableLightCouplesItsServers: the held LevelControl of a
// DimmableLight follows its OnOff — MoveToLevelWithOnOff switches it on,
// OnOff turning on moves CurrentLevel to OnLevel — as matter.js's
// DimmableLightDevice's LevelControlServer and OnOffServer do.
func TestDimmableLightCouplesItsServers(t *testing.T) {
	t.Parallel()
	d, err := NewDimmableLight(context.Background(), testOptions("dim"), withInitial(0x0008, map[datatype.AttributeID]any{0x0011: uint8(80)}))
	if err != nil {
		t.Fatal(err)
	}
	ctx := contract.WithSubject(t.Context(), contract.InternalSubject())
	if _, err := d.Server(0x0008).MatterInvoke(ctx, 0x04, levelcontrolMoveWithOnOff(150)); err != nil {
		t.Fatal(err)
	}
	if !d.OnOff().Get(context.Background()).OnOff {
		t.Error("MoveToLevelWithOnOff left the light off")
	}
	if lvl := d.LevelControl().Get(context.Background()).CurrentLevel; lvl == nil || *lvl != 150 {
		t.Errorf("CurrentLevel %v, want 150", lvl)
	}
	if _, err := d.Server(0x0006).MatterInvoke(ctx, 0x00, nil); err != nil { // Off
		t.Fatal(err)
	}
	if _, err := d.Server(0x0006).MatterInvoke(ctx, 0x01, nil); err != nil { // On
		t.Fatal(err)
	}
	if lvl := d.LevelControl().Get(context.Background()).CurrentLevel; lvl == nil || *lvl != 80 {
		t.Errorf("CurrentLevel after On %v, want OnLevel 80", lvl)
	}
}

// TestDimmableLightCouplingIsTheCommands: the switch of the OnOff server a
// LevelControl command such as MoveToLevelWithOnOff makes — on before the
// move, off at the minimum — reaches that server's listeners as
// [contract.OriginCommand], not as the host's Set: matter.js's #turnOnForLevel
// (LevelControlServer.ts:703-716) and #turnOffAtMinLevel
// (LevelControlServer.ts:744-757) switch the coupled server in the
// transaction of the level change. Issue #658.
func TestDimmableLightCouplingIsTheCommands(t *testing.T) {
	t.Parallel()
	d, err := NewDimmableLight(context.Background(), testOptions("dim"))
	if err != nil {
		t.Fatal(err)
	}
	var got []contract.Origin
	defer d.Server(0x0006).(contract.AttributeChangeNotifier).OnAttributeChange(func(_ context.Context, c contract.Change) {
		if slices.Contains(c.Attributes, onoffdef.AttrOnOff) {
			got = append(got, c.Origin)
		}
	})()
	ctx := contract.WithOrigin(t.Context(), contract.OriginCommand)
	for _, level := range []uint8{150, 0} { // on, then off at the minimum
		if _, err := d.Server(0x0008).MatterInvoke(ctx, 0x04, levelcontrolMoveWithOnOff(level)); err != nil {
			t.Fatal(err)
		}
	}
	if want := []contract.Origin{contract.OriginCommand, contract.OriginCommand}; !slices.Equal(got, want) {
		t.Errorf("OnOff origins %v, want %v", got, want)
	}
	if d.OnOff().Get(context.Background()).OnOff {
		t.Error("MoveToLevelWithOnOff 0 left the light on")
	}
}

// levelcontrolMoveWithOnOff is a MoveToLevelWithOnOff request to level,
// at once.
func levelcontrolMoveWithOnOff(level uint8) levelcontroldef.MoveToLevelWithOnOffRequest {
	return levelcontroldef.MoveToLevelWithOnOffRequest{Level: level, TransitionTime: spec.NullOf[uint16]()}
}

// optIn builds a device of type t with the optional cluster id opted in.
func optIn(t *Type, id uint32) func() (*Device, error) {
	return func() (*Device, error) { return newWith(t, testOptions("opt"), withOptional(datatype.ClusterID(id))) }
}
