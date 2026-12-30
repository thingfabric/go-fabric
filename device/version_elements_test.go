// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package device

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	cccdef "thingfabric.dev/go-fabric/cluster/spec/closurecontrol"
	demdef "thingfabric.dev/go-fabric/cluster/spec/deviceenergymanagement"
	pm25def "thingfabric.dev/go-fabric/cluster/spec/pm25concentrationmeasurement"
	thermostatdef "thingfabric.dev/go-fabric/cluster/spec/thermostat"
	thermostatmodedef "thingfabric.dev/go-fabric/cluster/spec/thermostatmode"
	uidef "thingfabric.dev/go-fabric/cluster/spec/thermostatuserinterfaceconfiguration"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/surface"
)

// nextElement is one device a host writes with an element of the next Matter
// version.
type nextElement struct {
	device string
	// base are the declarations without the element, with those with it.
	base, with []Declaration
	// atNext are those the next version needs, with itself unless set.
	atNext []Declaration
	// decided are the elements the current version's report decides, in order.
	decided []surface.Element
	// next is the refusal of the device at the next version, where the kit's
	// server does not carry the element yet; empty where it is served.
	next string
	// refused calls the device's server for the element at the current version.
	refused func(t *testing.T, d *Device)
}

func nextElements(t *testing.T) map[string]nextElement {
	t.Helper()
	never := func(what string) { t.Errorf("the handler of %s was called", what) }
	modes := []thermostatmodedef.ModeOptionStruct{
		{Label: "Off", ModeTags: []thermostatmodedef.ModeTagStruct{{Value: thermostatmodedef.ModeTagOff}}},
		{Label: "Heat", Mode: 1, ModeTags: []thermostatmodedef.ModeTagStruct{{Value: thermostatmodedef.ModeTagHeat}}},
	}
	el := func(cluster datatype.ClusterID, kind surface.Kind, id uint32) surface.Element {
		return surface.Element{Cluster: cluster, Kind: kind, ID: id}
	}
	heating := thermostatdef.Declare{Features: thermostatdef.FeatureHeating}
	protected := heating
	protected.Initial.CriticalFreezeProtection = new(true)
	forecasting := demdef.Declare{Features: demdef.FeaturePowerForecastReporting}
	ranged := demdef.Declare{
		Features: demdef.FeaturePowerForecastReporting | demdef.FeaturePowerRangeAdjustment,
		Initial: demdef.Patch{
			PowerRangeAdjustment: &spec.Nullable[demdef.PowerRangeAdjustStruct]{},
		},
		Events: demdef.Events{PowerRangeAdjustStart: true, PowerRangeAdjustEnd: true},
		HandlePowerRangeAdjustRequest: func(context.Context, demdef.PowerRangeAdjustRequestRequest) (struct{}, error) {
			never("PowerRangeAdjustRequest")
			return struct{}{}, nil
		},
		HandleCancelPowerRangeAdjustRequest: func(context.Context, demdef.CancelPowerRangeAdjustRequestRequest) (struct{}, error) {
			never("CancelPowerRangeAdjustRequest")
			return struct{}{}, nil
		},
	}
	position := cccdef.Declare{Features: cccdef.FeaturePositioning}
	// The current version disallows OptOutState without a feature that adjusts;
	// the next one demands it with this one.
	optedOut := ranged
	optedOut.Initial.OptOutState = new(demdef.OptOutStateNoOptOut)
	accessed := cccdef.Declare{Features: cccdef.FeaturePositioning | cccdef.FeatureAccess}
	grouped := cccdef.Declare{
		Features: cccdef.FeaturePositioning,
		HandleGroupedMoveTo: func(context.Context, cccdef.GroupedMoveToRequest) (struct{}, error) {
			never("GroupedMoveTo")
			return struct{}{}, nil
		},
	}
	return map[string]nextElement{
		"cluster of the next version": {
			device: "WaterHeater", base: []Declaration{heating},
			with:    []Declaration{heating, thermostatmodedef.Declare{Initial: thermostatmodedef.Patch{SupportedModes: &modes, CurrentMode: new(uint8(1))}}},
			decided: []surface.Element{el(thermostatmodedef.ClusterID, surface.KindCluster, uint32(thermostatmodedef.ClusterID))},
			refused: func(t *testing.T, d *Device) {
				t.Helper()
				if d.Server(thermostatmodedef.ClusterID) != nil {
					t.Error("ThermostatMode is mounted")
				}
			},
		},
		"cluster the next version's device type lists": {
			device: "WaterHeater", base: []Declaration{heating},
			with:    []Declaration{heating, uidef.Declare{}},
			decided: []surface.Element{el(uidef.ClusterID, surface.KindCluster, uint32(uidef.ClusterID))},
		},
		"attribute": {
			device: "WaterHeater", base: []Declaration{heating}, with: []Declaration{protected},
			decided: []surface.Element{el(thermostatdef.ClusterID, surface.KindAttribute, uint32(thermostatdef.AttrCriticalFreezeProtection))},
			next:    "the server does not serve attributes [87]",
			refused: func(t *testing.T, d *Device) {
				t.Helper()
				srv := d.Server(thermostatdef.ClusterID)
				if err := specserver.SetPatch(t.Context(), srv, thermostatdef.Patch{CriticalFreezeProtection: new(false)}); !errors.Is(err, specserver.ErrNotServed) {
					t.Errorf("Set: %v, want ErrNotServed", err)
				}
			},
		},
		"feature": {
			device: "Closure", base: []Declaration{position}, with: []Declaration{accessed},
			decided: []surface.Element{el(cccdef.ClusterID, surface.KindFeature, uint32(cccdef.FeatureAccess))},
		},
		"command": {
			device: "Closure", base: []Declaration{position}, with: []Declaration{grouped},
			decided: []surface.Element{el(cccdef.ClusterID, surface.KindCommand, uint32(cccdef.CmdGroupedMoveTo))},
			refused: func(t *testing.T, d *Device) {
				t.Helper()
				srv := d.Server(cccdef.ClusterID)
				reg := srv.(specserver.CommandRegistrar)
				if err := reg.Handle(cccdef.CmdGroupedMoveTo, nil); !errors.Is(err, specserver.ErrNotAccepted) {
					t.Errorf("Handle: %v, want ErrNotAccepted", err)
				}
				if _, err := srv.MatterInvoke(t.Context(), cccdef.CmdGroupedMoveTo, cccdef.GroupedMoveToRequest{}); specserver.StatusOf(err) != contract.StatusUnsupportedCommand {
					t.Errorf("the command: %v, want UNSUPPORTED_COMMAND", err)
				}
			},
		},
		"events and all behind their feature": {
			device: "DeviceEnergyManagement", base: []Declaration{forecasting}, with: []Declaration{ranged}, atNext: []Declaration{optedOut},
			decided: []surface.Element{
				el(demdef.ClusterID, surface.KindFeature, uint32(demdef.FeaturePowerRangeAdjustment)),
				el(demdef.ClusterID, surface.KindAttribute, uint32(demdef.AttrPowerRangeAdjustment)),
				el(demdef.ClusterID, surface.KindCommand, uint32(demdef.CmdPowerRangeAdjustRequest)),
				el(demdef.ClusterID, surface.KindCommand, uint32(demdef.CmdCancelPowerRangeAdjustRequest)),
				el(demdef.ClusterID, surface.KindEvent, uint32(demdef.EventPowerRangeAdjustStart)),
				el(demdef.ClusterID, surface.KindEvent, uint32(demdef.EventPowerRangeAdjustEnd)),
			},
			refused: func(t *testing.T, d *Device) {
				t.Helper()
				srv := d.Server(demdef.ClusterID).(specserver.EventEmitting)
				if err := srv.EmitEvent(t.Context(), demdef.EventPowerRangeAdjustStart, nil); !errors.Is(err, specserver.ErrNotEmitted) {
					t.Errorf("EmitEvent: %v, want ErrNotEmitted", err)
				}
			},
		},
	}
}

func optionsAt(name, line string) Options {
	o := testOptions(name)
	o.Surface = surface.Policies{Version: surface.Version(line)}
	return o
}

// TestAHostsNextElementIsLeftOutAndReported: a device declared with an element
// of the next Matter version serves at the current one what it serves without
// it, and its report decides each such element, naming the version. At the
// next version the element is served.
func TestAHostsNextElementIsLeftOutAndReported(t *testing.T) {
	t.Parallel()
	versiontest.NextProfile()
	for name, c := range nextElements(t) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tried := func(line string, decls []Declaration) (*Device, error) {
				typ := typesAt(versiontest.Of(line)).byName[c.device]
				return New(t.Context(), typ, optionsAt(c.device, line), req(c.device, decls...)...)
			}
			build := func(line string, decls []Declaration) *Device {
				t.Helper()
				d, err := tried(line, decls)
				if err != nil {
					t.Fatalf("Matter %s: %v", line, err)
				}
				return d
			}
			plain, now := build(versiontest.Current, c.base), build(versiontest.Current, c.with)
			if got, want := now.Surface().Effective, plain.Surface().Effective; !reflect.DeepEqual(got, want) {
				t.Errorf("the device serves %+v, without the element %+v", got, want)
			}
			var decided []surface.Element
			for _, d := range now.Surface().Decisions {
				if d.Reason.Code != surface.ReasonAbsentAtVersion {
					continue
				}
				if d.Verdict != surface.Remove || d.Reason.String() != "not in Matter "+versiontest.Current || d.Endpoint != plain.Surface().Effective.Endpoints[0].Key {
					t.Errorf("the decision %+v", d)
				}
				decided = append(decided, surface.Element{Cluster: d.Cluster, Kind: d.Kind, ID: d.ID})
			}
			if !slices.Equal(decided, c.decided) {
				t.Errorf("decided %+v, want %+v", decided, c.decided)
			}
			if c.refused != nil {
				c.refused(t, now)
			}
			if c.next != "" {
				if _, err := tried(versiontest.Next, c.with); err == nil || !strings.Contains(err.Error(), c.next) {
					t.Errorf("Matter %s: %v, want %q", versiontest.Next, err, c.next)
				}
				return
			}
			if c.atNext == nil {
				c.atNext = c.with
			}
			next := build(versiontest.Next, c.atNext)
			for _, d := range next.Surface().Decisions {
				if d.Reason.Code == surface.ReasonAbsentAtVersion {
					t.Errorf("Matter %s decides %+v", versiontest.Next, d)
				}
			}
			for _, el := range c.decided {
				if !serves(next, el) {
					t.Errorf("Matter %s does not serve %+v", versiontest.Next, el)
				}
			}
		})
	}
}

// serves reports whether d's effective surface has the element.
func serves(d *Device, el surface.Element) bool {
	for _, c := range d.Surface().Effective.Endpoints[0].Clusters {
		if c.ID != el.Cluster {
			continue
		}
		switch el.Kind {
		case surface.KindFeature:
			return c.FeatureMap&el.ID != 0
		case surface.KindAttribute:
			return slices.Contains(c.Attributes, datatype.AttributeID(el.ID))
		case surface.KindCommand:
			return slices.Contains(c.Accepted, datatype.CommandID(el.ID))
		case surface.KindEvent:
			return slices.Contains(d.Server(c.ID).MatterDescribe().Events, datatype.EventID(el.ID))
		default:
			return true
		}
	}
	return false
}

// TestAHostsNextEnumValueIsRefused: an enum value of the next version is
// refused where the host sets it at the current one, by name.
func TestAHostsNextEnumValueIsRefused(t *testing.T) {
	t.Parallel()
	versiontest.NextProfile()
	declared := func(unit pm25def.MeasurementUnitEnum) Declaration {
		return pm25def.Declare{Features: pm25def.FeatureNumericMeasurement, Initial: pm25def.Patch{
			MeasurementUnit: &unit, MeasurementMedium: new(pm25def.MeasurementMediumAir),
		}}
	}
	at := func(line string, unit pm25def.MeasurementUnitEnum) error {
		typ := typesAt(versiontest.Of(line)).byName["AirQualitySensor"]
		_, err := New(t.Context(), typ, optionsAt("AirQualitySensor", line), req("AirQualitySensor", declared(unit))...)
		return err
	}
	if err := at(versiontest.Current, pm25def.MeasurementUnitDbpm); !errors.Is(err, specserver.ErrInvalidValue) || !strings.Contains(err.Error(), "MeasurementUnit") {
		t.Errorf("Matter %s: %v, want ErrInvalidValue that names MeasurementUnit", versiontest.Current, err)
	}
	if err := at(versiontest.Current, pm25def.MeasurementUnitUgm3); err != nil {
		t.Errorf("Matter %s, a value it has: %v", versiontest.Current, err)
	}
	if err := at(versiontest.Next, pm25def.MeasurementUnitDbpm); err != nil {
		t.Errorf("Matter %s: %v", versiontest.Next, err)
	}
}

// nextServer is a host's own server of a cluster, which lists an attribute, a
// command and an event of the next version.
type nextServer struct{ *hostServer }

func (nextServer) MatterDescribe() contract.ClusterDescription {
	return contract.ClusterDescription{
		ID: demdef.ClusterID, Attributes: []datatype.AttributeID{demdef.AttrEsaType, demdef.AttrPowerRangeAdjustment},
		AcceptedCommands: []datatype.CommandID{demdef.CmdPowerRangeAdjustRequest}, Events: []datatype.EventID{demdef.EventPowerRangeAdjustStart},
	}
}

// TestAHostServersNextElementsAreReported: the elements of the next version a
// host's own server lists are decided and absent from the effective surface.
func TestAHostServersNextElementsAreReported(t *testing.T) {
	t.Parallel()
	d, err := New(t.Context(), DeviceEnergyManagementType(versiontest.Profile()), testOptions("DeviceEnergyManagement"),
		withServer(nextServer{&hostServer{id: uint32(demdef.ClusterID)}}))
	if err != nil {
		t.Fatal(err)
	}
	r, decided := d.Surface(), 0
	for _, dec := range r.Decisions {
		if dec.Reason.Code == surface.ReasonAbsentAtVersion {
			decided++
			if dec.Cluster != demdef.ClusterID || serves(d, dec.Element) && dec.Kind != surface.KindEvent {
				t.Errorf("the decision %+v", dec)
			}
		}
	}
	if decided != 3 {
		t.Errorf("%d elements decided, want 3: %+v", decided, r.Decisions)
	}
	if !serves(d, surface.Element{Cluster: demdef.ClusterID, Kind: surface.KindAttribute, ID: uint32(demdef.AttrEsaType)}) {
		t.Error("the server's own attribute is gone")
	}
}
