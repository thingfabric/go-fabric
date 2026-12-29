// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2025-2026 Project CHIP Authors, Apache-2.0.

// ZoneManagement: a port of connectedhomeip
// src/app/clusters/zone-management-server/tests/TestZoneManagementCluster.cpp,
// by meaning, beside zone_parity_matterjs_test.go, the port of matter.js's
// ZoneManagementServerTest.ts, whose polygon table contains the polygons of
// TestZonePolygon.cpp's TestValidZones and TestSelfIntersectingZones.
// chip's ClusterTester reads, writes and invokes the cluster directly; here
// the server's MatterRead, MatterWrite and MatterInvoke do, the MockDelegate
// is mockZones, chip's attribute storage is the host's (the change
// notification and ZonesConfig). Not in this file: the RemoteZones cases —
// matter.js's model has no such feature —, the Privacy zone's trigger and
// the Focus zone without FOCUSZONES, which zone_rules_test.go holds, and
// UpdateTriggeredMotionZoneToPrivacyRejectedWithInvalidInState
// (TestZoneManagementCluster.cpp:658-713), a check matter.js's
// updateTwoDCartesianZone (ZoneManagementServer.ts:109-121) does not make
// (notes/upstream/uc-18-zone-update-leaves-trigger.md).
// TestZoneManagementClusterBackwardsCompatibility.cpp tests the setters of
// chip's older ZoneMgmtServer class and is left out.
package camera_test

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/cluster/camera"
	zmdef "thingfabric.dev/go-fabric/cluster/spec/zonemanagement"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// The fixture's limits (TestZoneManagementCluster.cpp:43-46).
const (
	zoneMaxUserDefined = 5
	zoneMaxZones       = 8
	zoneSensitivityMax = 4
)

var zoneTwoDMax = zmdef.TwoDCartesianVertexStruct{X: 640, Y: 480}

// mockZones is chip's MockDelegate (TestZoneManagementCluster.cpp:48-168):
// the calls counted, the zone IDs the server assigned kept (chip's delegate
// assigns them, from 1; here the server does), the triggers kept.
type mockZones struct {
	mu                         sync.Mutex
	ids                        []uint16
	created, updated, removed  int
	triggers                   []zmdef.ZoneTriggerControlStruct
	createErr, createTriggerEr error
}

func (m *mockZones) CreateTwoDCartesianZone(_ context.Context, id uint16, _ zmdef.TwoDCartesianZoneStruct) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.createErr != nil {
		return m.createErr
	}
	m.ids = append(m.ids, id)
	m.created++
	return nil
}

func (m *mockZones) UpdateTwoDCartesianZone(context.Context, uint16, zmdef.TwoDCartesianZoneStruct) error {
	m.mu.Lock()
	m.updated++
	m.mu.Unlock()
	return nil
}

func (m *mockZones) RemoveZone(context.Context, uint16) error {
	m.mu.Lock()
	m.removed++
	m.mu.Unlock()
	return nil
}

func (m *mockZones) CreateTrigger(_ context.Context, t zmdef.ZoneTriggerControlStruct) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.createTriggerEr != nil {
		return m.createTriggerEr
	}
	m.triggers = append(m.triggers, t)
	return nil
}

func (m *mockZones) UpdateTrigger(_ context.Context, t zmdef.ZoneTriggerControlStruct) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.triggers {
		if m.triggers[i].ZoneId == t.ZoneId {
			m.triggers[i] = t
		}
	}
	return nil
}

func (m *mockZones) RemoveTrigger(_ context.Context, id uint16) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.triggers = slices.DeleteFunc(m.triggers, func(t zmdef.ZoneTriggerControlStruct) bool { return t.ZoneId == id })
	return nil
}

// newChipZones is CreateCluster (TestZoneManagementCluster.cpp:177-196) with
// the fixture's limits.
func newChipZones(t *testing.T, features zmdef.Feature, edit ...func(*camera.ZonesConfig)) (*camera.Zones, *mockZones) {
	t.Helper()
	m := &mockZones{}
	cfg := camera.ZonesConfig{
		Version:  versiontest.Profile(),
		Features: features, MaxUserDefinedZones: zoneMaxUserDefined, MaxZones: zoneMaxZones,
		SensitivityMax: zoneSensitivityMax, TwoDCartesianMax: zoneTwoDMax, Port: m,
	}
	for _, e := range edit {
		e(&cfg)
	}
	z, err := camera.NewZones(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return z, m
}

// triangle is MakeTriangle (TestZoneManagementCluster.cpp:203-208).
func triangle(offset uint16) []zmdef.TwoDCartesianVertexStruct {
	return []zmdef.TwoDCartesianVertexStruct{{X: 10 + offset, Y: 20 + offset}, {X: 30 + offset, Y: 20 + offset}, {X: 20 + offset, Y: 40 + offset}}
}

// createZoneRequest is MakeCreateZoneRequest
// (TestZoneManagementCluster.cpp:210-219).
func createZoneRequest(name string, vertices []zmdef.TwoDCartesianVertexStruct) zmdef.CreateTwoDCartesianZoneRequest {
	return zmdef.CreateTwoDCartesianZoneRequest{Zone: zmdef.TwoDCartesianZoneStruct{Name: name, Use: zmdef.ZoneUseMotion, Vertices: vertices}}
}

func invokeZones(z *camera.Zones, cmdID datatype.CommandID, req any) (any, contract.Status) {
	resp, err := z.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), cmdID, req)
	return resp, statusOf(err)
}

func sortedEqual[T ~uint32](got, want []T) bool {
	got, want = slices.Clone(got), slices.Clone(want)
	slices.Sort(got)
	slices.Sort(want)
	return slices.Equal(got, want)
}

const twoDUser = zmdef.FeatureUserDefined | zmdef.FeatureTwoDimensionalCartesianZone

func TestChipZoneManagement(t *testing.T) { //nolint:funlen // one subtest per chip TEST_F
	allCommands := []datatype.CommandID{
		zmdef.CmdCreateTwoDCartesianZone, zmdef.CmdUpdateTwoDCartesianZone, zmdef.CmdRemoveZone,
		zmdef.CmdCreateOrUpdateTrigger, zmdef.CmdRemoveTrigger,
	}
	t.Run("AcceptedCommandsAppendElementsGrowsBeyondInitialCapacity", func(t *testing.T) {
		z, _ := newChipZones(t, twoDUser)
		if !sortedEqual(z.MatterDescribe().AcceptedCommands, allCommands) {
			t.Fatalf("accepted %v", z.MatterDescribe().AcceptedCommands)
		}
	})
	t.Run("AcceptedCommandsFollowFeatureGates", func(t *testing.T) {
		// chip builds USERDEFINED without TWODCART; the definition makes
		// USERDEFINED optional only with TWODCART ([TWODCART]), so the
		// cluster's model refuses that selection — the gate is held on
		// TWODCART alone, which accepts no zone command.
		if _, err := camera.NewZones(camera.ZonesConfig{
			Version:  versiontest.Profile(),
			Features: zmdef.FeatureUserDefined, MaxUserDefinedZones: 5, MaxZones: 8, SensitivityMax: 4, Port: &mockZones{},
		}); !errors.Is(err, camera.ErrZonesConfig) {
			t.Fatalf("USERDEFINED without TWODCART: %v", err)
		}
		z, _ := newChipZones(t, zmdef.FeatureTwoDimensionalCartesianZone)
		if !sortedEqual(z.MatterDescribe().AcceptedCommands, []datatype.CommandID{zmdef.CmdCreateOrUpdateTrigger, zmdef.CmdRemoveTrigger}) {
			t.Fatalf("TWODCART accepted %v", z.MatterDescribe().AcceptedCommands)
		}
		none, _ := newChipZones(t, 0)
		if !sortedEqual(none.MatterDescribe().AcceptedCommands, []datatype.CommandID{zmdef.CmdCreateOrUpdateTrigger, zmdef.CmdRemoveTrigger}) {
			t.Fatalf("no features: accepted %v", none.MatterDescribe().AcceptedCommands)
		}
	})
	t.Run("AttributeListFollowsFeatureGates", func(t *testing.T) {
		z, _ := newChipZones(t, twoDUser)
		var got []datatype.AttributeID
		for _, id := range z.MatterDescribe().Attributes {
			if id < 0xFFF0 {
				got = append(got, id)
			}
		}
		want := []datatype.AttributeID{
			zmdef.AttrMaxUserDefinedZones, zmdef.AttrMaxZones, zmdef.AttrZones, zmdef.AttrTriggers,
			zmdef.AttrSensitivityMax, zmdef.AttrSensitivity, zmdef.AttrTwoDCartesianMax,
		}
		if !sortedEqual(got, want) {
			t.Fatalf("attributes %v", got)
		}
	})
	t.Run("FeatureMapAttributeEncodesConfiguredFeatures", func(t *testing.T) {
		f := zmdef.FeatureTwoDimensionalCartesianZone | zmdef.FeatureUserDefined | zmdef.FeatureFocusZones
		z, _ := newChipZones(t, f)
		if v, _ := z.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0xFFFC); v != uint32(f) {
			t.Fatalf("FeatureMap %v", v)
		}
	})
	t.Run("SensitivityWritePersistsAndReloadsOnStartup", func(t *testing.T) {
		z, _ := newChipZones(t, 0)
		var persisted any
		z.OnAttributeChange(func(_ context.Context, c contract.Change) {
			if slices.Contains(c.Attributes, zmdef.AttrSensitivity) {
				persisted, _ = z.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), zmdef.AttrSensitivity)
			}
		})
		if _, err := z.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), zmdef.AttrSensitivity, uint64(3)); err != nil {
			t.Fatal(err)
		}
		if z.Sensitivity() != 3 || persisted != uint8(3) {
			t.Fatalf("Sensitivity %d, reported %v", z.Sensitivity(), persisted)
		}
		reloaded, _ := newChipZones(t, 0, func(cfg *camera.ZonesConfig) { cfg.Sensitivity = 3 })
		if reloaded.Sensitivity() != 3 {
			t.Fatalf("reloaded Sensitivity %d", reloaded.Sensitivity())
		}
	})
	t.Run("GeneratedCommandsAppendElementsGrowsBeyondInitialCapacity", func(t *testing.T) {
		z, _ := newChipZones(t, twoDUser)
		if !slices.Equal(z.MatterDescribe().GeneratedCommands, []datatype.CommandID{zmdef.CmdCreateTwoDCartesianZoneResponse}) {
			t.Fatalf("generated %v", z.MatterDescribe().GeneratedCommands)
		}
	})
	t.Run("GeneratedCommandsEmptyWhenCreateIsNotSupported", func(t *testing.T) {
		z, _ := newChipZones(t, zmdef.FeatureTwoDimensionalCartesianZone)
		if len(z.MatterDescribe().GeneratedCommands) != 0 {
			t.Fatalf("TWODCART generated %v", z.MatterDescribe().GeneratedCommands)
		}
	})
	t.Run("StartupLoadsPersistedZonesAndTriggersFromDelegate", func(t *testing.T) {
		tri := triangle(0)
		// A 2D Cartesian zone needs TWODCART.
		z, _ := newChipZones(t, zmdef.FeatureTwoDimensionalCartesianZone, func(cfg *camera.ZonesConfig) {
			cfg.Zones = []zmdef.ZoneInformationStruct{{
				ZoneId: 55, ZoneType: zmdef.ZoneTypeTwoDcartZone, ZoneSource: zmdef.ZoneSourceMfg,
				TwoDCartesianZone: &zmdef.TwoDCartesianZoneStruct{Name: "Entry", Use: zmdef.ZoneUseMotion, Vertices: tri},
			}}
			cfg.Triggers = []zmdef.ZoneTriggerControlStruct{{ZoneId: 55, InitialDuration: 10, AugmentationDuration: 5, MaxDuration: 10}}
		})
		if len(z.ZoneList()) != 1 || len(z.TriggerList()) != 1 {
			t.Fatalf("zones %d, triggers %d", len(z.ZoneList()), len(z.TriggerList()))
		}
		if _, ok := z.TriggerFor(55); !ok {
			t.Fatal("no trigger for zone 55")
		}
	})
	t.Run("InvokeCreateUpdateAndRemoveZoneCommands", func(t *testing.T) {
		z, m := newChipZones(t, twoDUser)
		resp, st := invokeZones(z, zmdef.CmdCreateTwoDCartesianZone, createZoneRequest("Zone One", triangle(0)))
		wantCode(t, "create", st, contract.StatusSuccess)
		// chip's delegate answers 1; the server assigns 0 to the first
		// zone (ZoneManagementServer.ts:243-250 at 2fc8945be).
		if r, _ := resp.(zmdef.CreateTwoDCartesianZoneResponse); r.ZoneId != 0 || m.created != 1 || !slices.Equal(m.ids, []uint16{0}) {
			t.Fatalf("response %+v, created %d", resp, m.created)
		}
		zones := z.ZoneList()
		if len(zones) != 1 || zones[0].TwoDCartesianZone == nil || zones[0].TwoDCartesianZone.Name != "Zone One" {
			t.Fatalf("zones %+v", zones)
		}
		_, st = invokeZones(z, zmdef.CmdUpdateTwoDCartesianZone, zmdef.UpdateTwoDCartesianZoneRequest{
			ZoneId: 0, Zone: zmdef.TwoDCartesianZoneStruct{Name: "Zone Two", Use: zmdef.ZoneUseMotion, Vertices: triangle(100)},
		})
		wantCode(t, "update", st, contract.StatusSuccess)
		if zones := z.ZoneList(); m.updated != 1 || len(zones) != 1 || zones[0].TwoDCartesianZone.Name != "Zone Two" {
			t.Fatalf("updated %d, zones %+v", m.updated, zones)
		}
		_, st = invokeZones(z, zmdef.CmdRemoveZone, zmdef.RemoveZoneRequest{ZoneId: 0})
		wantCode(t, "remove", st, contract.StatusSuccess)
		if m.removed != 1 || len(z.ZoneList()) != 0 {
			t.Fatalf("removed %d, zones %d", m.removed, len(z.ZoneList()))
		}
	})
	t.Run("StartupFailsForInvalidConfiguration", func(t *testing.T) {
		for _, cfg := range []camera.ZonesConfig{
			{Version: versiontest.Profile(), MaxUserDefinedZones: zoneMaxUserDefined, MaxZones: zoneMaxZones, SensitivityMax: 1, TwoDCartesianMax: zoneTwoDMax},
			{Version: versiontest.Profile(), Features: zmdef.FeatureUserDefined | zmdef.FeatureTwoDimensionalCartesianZone, MaxUserDefinedZones: 4, MaxZones: zoneMaxZones, SensitivityMax: zoneSensitivityMax, TwoDCartesianMax: zoneTwoDMax},
		} {
			cfg.Port = &mockZones{}
			if _, err := camera.NewZones(cfg); err == nil {
				t.Fatalf("%+v accepted", cfg)
			}
		}
	})
	t.Run("EventGenerationProducesTriggeredAndStoppedEvents", func(t *testing.T) {
		z, _ := newChipZones(t, 0)
		em := &zoneEvents{}
		z.SetMatterEventEmitter(em)
		z.SetEndpoint(0) // mounted, as the bridge mounts it (EmitEvent needs the endpoint)
		if err := z.ZoneTriggered(context.Background(), 7, zmdef.ZoneEventTriggeredReasonMotion); err != nil {
			t.Fatal(err)
		}
		if err := z.ZoneStopped(context.Background(), 7, zmdef.ZoneEventStoppedReasonActionStopped); err != nil {
			t.Fatal(err)
		}
		want := []any{
			zmdef.ZoneTriggeredEvent{Zone: 7, Reason: zmdef.ZoneEventTriggeredReasonMotion},
			zmdef.ZoneStoppedEvent{Zone: 7, Reason: zmdef.ZoneEventStoppedReasonActionStopped},
		}
		if !slices.Equal(em.events, want) {
			t.Fatalf("events %+v", em.events)
		}
	})
}

type zoneEvents struct{ events []any }

func (e *zoneEvents) MatterEmitEvent(_ context.Context, _ datatype.EndpointNumber, _ datatype.ClusterID, _ datatype.EventID, data any, _ contract.EventPriority) {
	e.events = append(e.events, data)
}
