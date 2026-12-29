// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package endpoint

import (
	"context"
	"slices"
	"testing"

	descdef "thingfabric.dev/go-fabric/cluster/spec/descriptor"

	"thingfabric.dev/go-fabric/cluster/spec/rvcrunmode"

	pumpdef "thingfabric.dev/go-fabric/cluster/spec/pumpconfigurationandcontrol"

	smokedef "thingfabric.dev/go-fabric/cluster/spec/smokecoalarm"
	"thingfabric.dev/go-fabric/datatype"

	"thingfabric.dev/go-fabric/cluster/alarm"
	mattercore "thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/cluster/fan"
	"thingfabric.dev/go-fabric/cluster/modebase"
	"thingfabric.dev/go-fabric/cluster/opstate"
	"thingfabric.dev/go-fabric/cluster/pump"
	fandef "thingfabric.dev/go-fabric/cluster/spec/fancontrol"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/groups"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// The application device types the cluster/alarm, cluster/fan,
// cluster/pump, cluster/opstate, cluster/modebase and cluster/measurement
// servers exist for, assembled the
// way a host assembles them: the host supplies its device's application
// clusters (or a measurement source), the assembler adds Identify,
// Groups where the device type mandates it, Descriptor and
// BridgedDeviceBasicInformation. Each case must come out carrying every
// server cluster the matter.js Device Library makes mandatory for its
// type (schema.VersionProfile.DeviceTypeMandatoryServerClusters, generated from
// packages/model/src/standard/elements/<device>.element.ts) and a
// Descriptor that says so.

// flowReading is a host's flow meter.
type flowReading struct{}

func (flowReading) MatterMeasurementClass() contract.MeasurementClass {
	return contract.MeasurementFlow
}
func (flowReading) MatterFloatValue(context.Context) (float64, bool) { return 1.5, true }

// applicationDeviceCase is one device type and what the host supplies.
type applicationDeviceCase struct {
	name        string
	deviceType  datatype.DeviceTypeID
	source      contract.EndpointSource
	measurement contract.MeasurementSource
}

// assembleApplicationDevice runs a single device through the assembler
// with the node's group state configured, as a host with groups does.
func assembleApplicationDevice(t *testing.T, tc applicationDeviceCase) *Endpoint {
	t.Helper()
	mgr, err := groups.NewManager(nopGroupStore{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	a, err := New(&oneEndpointStore{}, Config{Version: versiontest.Profile(), VendorID: 1, ProductID: 1, Groups: mgr}, nil)
	if err != nil {
		t.Fatal(err)
	}
	topo, err := a.Assemble(context.Background(), []Snapshot{{Scope: "s", Endpoints: []Spec{{
		StableKey: StringKey(tc.name), DeviceType: tc.deviceType, FriendlyName: tc.name,
		Source: tc.source, Measurement: tc.measurement,
	}}}})
	if err != nil {
		t.Fatal(err)
	}
	bridged := topo.Bridged()
	if len(bridged) != 1 {
		t.Fatalf("assembled %d bridged endpoints, want 1", len(bridged))
	}
	return bridged[0]
}

// assertMandatoryClusterSet checks one assembled endpoint against the
// Device Library.
func assertMandatoryClusterSet(t *testing.T, ep *Endpoint, deviceType datatype.DeviceTypeID) {
	t.Helper()
	servers := ClusterServers(ep)
	mounted := clusterIDs(servers)

	mandatory, known := versiontest.Profile().DeviceTypeMandatoryServerClusters(deviceType)
	if !known {
		t.Fatalf("device type 0x%04X has no mandatory-cluster entry in the snapshot", deviceType)
	}
	for _, id := range mandatory {
		if !slices.Contains(mounted, id) {
			t.Errorf("device type 0x%04X: mandatory server cluster 0x%04X is not mounted; mounted %v", deviceType, id, mounted)
		}
	}
	// Every mounted cluster is one the device type permits as a server,
	// apart from BridgedDeviceBasicInformation, which BridgedNode adds.
	for _, id := range mounted {
		if id == mattercore.BridgedDeviceBasicInformationClusterID {
			continue
		}
		if ok, _ := versiontest.Profile().DeviceTypeAllowsServerCluster(deviceType, id); !ok {
			t.Errorf("device type 0x%04X: cluster 0x%04X is mounted but not a server cluster of the type", deviceType, id)
		}
	}
	// Each cluster appears once.
	seen := map[uint32]bool{}
	for _, id := range mounted {
		if seen[uint32(id)] {
			t.Errorf("cluster 0x%04X mounted twice: %v", id, mounted)
		}
		seen[uint32(id)] = true
	}

	var desc *mattercore.Descriptor
	for _, srv := range servers {
		if d, ok := srv.(*mattercore.Descriptor); ok {
			desc = d
		}
	}
	if desc == nil {
		t.Fatal("no Descriptor mounted")
	}
	v, _ := desc.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0001) // ServerList
	if list, _ := v.([]datatype.ClusterID); !slices.Equal(list, mounted) {
		t.Errorf("ServerList = %v, want the mounted set %v", list, mounted)
	}
	v, _ = desc.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0000) // DeviceTypeList
	types, _ := v.([]descdef.DeviceTypeStruct)
	wantRev, _ := versiontest.Profile().DeviceTypeRevision(deviceType)
	if len(types) == 0 || types[0].DeviceType != deviceType || types[0].Revision != wantRev {
		t.Errorf("DeviceTypeList = %+v, want the primary 0x%04X rev %d first", types, deviceType, wantRev)
	}
}

// smokeReading is a host smoke/CO alarm's state port.
type smokeReading struct{}

func (smokeReading) SmokeCOState(context.Context) smokedef.State { return smokedef.State{} }

// fanReading is a host fan's port.
type fanReading struct{}

func (fanReading) FanState(context.Context) fandef.State                { return fandef.State{} }
func (fanReading) ApplyFanSettings(context.Context, fandef.Patch) error { return nil }

func fanServer(dt uint16) contract.ClusterServer {
	srv, err := fan.New(fan.Config{Version: versiontest.Profile(), Source: fanReading{}, Sequence: fandef.FanModeSequenceOffLowMedHigh, DeviceType: datatype.DeviceTypeID(dt)})
	if err != nil {
		panic(err)
	}
	return srv
}

// pumpReading is a host pump's port.
type pumpReading struct{}

func (pumpReading) PumpState(context.Context) pumpdef.State                           { return pumpdef.State{} }
func (pumpReading) SetOperationMode(context.Context, pumpdef.OperationModeEnum) error { return nil }

// applianceServer is the OperationalState server a washer, dryer or
// dishwasher host builds for its device type.
func applianceServer(dt uint16) contract.ClusterServer {
	srv, err := opstate.NewOperationalState(opstate.Config{
		Version:    versiontest.Profile(),
		States:     []opstate.StateEntry{{ID: opstate.StateStopped}, {ID: opstate.StateError}},
		DeviceType: datatype.DeviceTypeID(dt),
	})
	if err != nil {
		panic(err)
	}
	return srv
}

// modeChanger is a host's mode port.
type modeChanger struct{}

func (modeChanger) ChangeToMode(context.Context, uint8) (modebase.Status, string, error) {
	return modebase.Status(rvcrunmode.ModeChangeStatusSuccess), "", nil
}

// rvcServers is what a robotic vacuum cleaner host supplies: the
// mandatory RvcOperationalState and RvcRunMode, and the optional
// RvcCleanMode.
func rvcServers() []contract.ClusterServer {
	state, err := opstate.NewRvcOperationalState(opstate.Config{
		Version:    versiontest.Profile(),
		States:     []opstate.StateEntry{{ID: opstate.StateStopped}, {ID: opstate.StateError}, {ID: opstate.StateDocked}},
		DeviceType: opstate.DeviceTypeRoboticVacuumCleaner,
	})
	if err != nil {
		panic(err)
	}
	run, err := modebase.NewRvcRunMode(modebase.Config{Version: versiontest.Profile(), Changer: modeChanger{}, SupportedModes: []modebase.ModeOption{
		{Label: "Idle", Mode: 0, Tags: []modebase.ModeTag{{Value: modebase.RvcRunTagIdle}}},
		{Label: "Cleaning", Mode: 1, Tags: []modebase.ModeTag{{Value: modebase.RvcRunTagCleaning}}},
	}})
	if err != nil {
		panic(err)
	}
	clean, err := modebase.NewRvcCleanMode(modebase.Config{Version: versiontest.Profile(), Changer: modeChanger{}, SupportedModes: []modebase.ModeOption{
		{Label: "Vacuum", Mode: 0, Tags: []modebase.ModeTag{{Value: modebase.RvcCleanTagVacuum}}},
		{Label: "Mop", Mode: 1, Tags: []modebase.ModeTag{{Value: modebase.RvcCleanTagMop}}},
	}})
	if err != nil {
		panic(err)
	}
	return []contract.ClusterServer{state, run, clean}
}

func applicationDeviceCases() []applicationDeviceCase {
	smoke, err := alarm.New(alarm.Config{Version: versiontest.Profile(), Source: smokeReading{}, Features: smokedef.FeatureSmokeAlarm | smokedef.FeatureCoAlarm})
	if err != nil {
		panic(err)
	}
	pumpServer, err := pump.New(pump.Config{Version: versiontest.Profile(), Source: pumpReading{}, Features: pumpdef.FeatureConstantSpeed})
	if err != nil {
		panic(err)
	}
	return []applicationDeviceCase{
		// Pump mandates OnOff next to PumpConfigurationAndControl; the
		// OnOff server is the host's, as for every device type here.
		{name: "Pump", deviceType: pump.DeviceTypePump, source: deviceTypeSource{
			dt: pump.DeviceTypePump, servers: []contract.ClusterServer{fakeServer{id: 0x0006}, pumpServer},
		}},
		{name: "FlowSensor", deviceType: 0x0306, measurement: flowReading{}},
		{name: "SmokeCoAlarm", deviceType: alarm.DeviceTypeSmokeCoAlarm, source: deviceTypeSource{
			dt: alarm.DeviceTypeSmokeCoAlarm, servers: []contract.ClusterServer{smoke},
		}},
		// Fan mandates Groups, which the assembler mounts from the
		// node's group state; the host supplies FanControl alone.
		{name: "Fan", deviceType: fan.DeviceTypeFan, source: deviceTypeSource{
			dt: fan.DeviceTypeFan, servers: []contract.ClusterServer{fanServer(uint16(fan.DeviceTypeFan))},
		}},
		// AirPurifier's HEPA / activated-carbon filter monitoring and
		// ExtractorHood's are optional and not built here.
		{name: "AirPurifier", deviceType: fan.DeviceTypeAirPurifier, source: deviceTypeSource{
			dt: fan.DeviceTypeAirPurifier, servers: []contract.ClusterServer{fanServer(uint16(fan.DeviceTypeAirPurifier))},
		}},
		{name: "ExtractorHood", deviceType: fan.DeviceTypeExtractorHood, source: deviceTypeSource{
			dt: fan.DeviceTypeExtractorHood, servers: []contract.ClusterServer{fanServer(uint16(fan.DeviceTypeExtractorHood))},
		}},
		// The appliances mandate OperationalState alone; their mode,
		// controls, temperature and OnOff servers are optional.
		{name: "LaundryWasher", deviceType: opstate.DeviceTypeLaundryWasher, source: deviceTypeSource{
			dt: opstate.DeviceTypeLaundryWasher, servers: []contract.ClusterServer{applianceServer(uint16(opstate.DeviceTypeLaundryWasher))},
		}},
		{name: "LaundryDryer", deviceType: opstate.DeviceTypeLaundryDryer, source: deviceTypeSource{
			dt: opstate.DeviceTypeLaundryDryer, servers: []contract.ClusterServer{applianceServer(uint16(opstate.DeviceTypeLaundryDryer))},
		}},
		{name: "Dishwasher", deviceType: opstate.DeviceTypeDishwasher, source: deviceTypeSource{
			dt: opstate.DeviceTypeDishwasher, servers: []contract.ClusterServer{applianceServer(uint16(opstate.DeviceTypeDishwasher))},
		}},
		// RoboticVacuumCleaner mandates Identify (the assembler's),
		// RvcRunMode and RvcOperationalState; RvcCleanMode and ServiceArea
		// are optional, and ServiceArea is not supplied here.
		{name: "RoboticVacuumCleaner", deviceType: opstate.DeviceTypeRoboticVacuumCleaner, source: deviceTypeSource{
			dt: opstate.DeviceTypeRoboticVacuumCleaner, servers: rvcServers(),
		}},
	}
}

// TestApplicationDeviceTypesMountTheirMandatoryClusterSet assembles each
// application device type and checks the mandatory set.
func TestApplicationDeviceTypesMountTheirMandatoryClusterSet(t *testing.T) {
	t.Parallel()
	for _, tc := range applicationDeviceCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ep := assembleApplicationDevice(t, tc)
			if ep.DeviceType != tc.deviceType {
				t.Fatalf("assembled device type 0x%04X, want 0x%04X", ep.DeviceType, tc.deviceType)
			}
			assertMandatoryClusterSet(t, ep, tc.deviceType)
		})
	}
}
