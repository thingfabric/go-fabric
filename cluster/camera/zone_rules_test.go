// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2025-2026 Project CHIP Authors, Apache-2.0.

// ZoneManagement rules beside the ported cases of zone_chip_test.go, each
// against the function of ZoneManagementCluster.cpp it holds.
package camera_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/specbase"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/camera"
	"thingfabric.dev/go-fabric/cluster/spec"
	zmdef "thingfabric.dev/go-fabric/cluster/spec/zonemanagement"
	"thingfabric.dev/go-fabric/cluster/specserver"
)

// TestZoneConfigRules holds chip's ValidateConfiguration and the check of the
// initial Sensitivity in Startup (ZoneManagementCluster.cpp:62-115 at
// 043d5633).
func TestZoneConfigRules(t *testing.T) {
	if _, err := camera.NewZones(camera.ZonesConfig{Version: versiontest.Profile(), MaxZones: 1, SensitivityMax: 2}); !errors.Is(err, camera.ErrNoZonePort) {
		t.Fatalf("no port: %v", err)
	}
	for name, cfg := range map[string]camera.ZonesConfig{
		"MaxZones 0":                    {Version: versiontest.Profile(), SensitivityMax: 2},
		"SensitivityMax 11":             {Version: versiontest.Profile(), MaxZones: 1, SensitivityMax: 11},
		"MaxZones below MaxUserDefined": {Version: versiontest.Profile(), Features: twoDUser, MaxUserDefinedZones: 6, MaxZones: 5, SensitivityMax: 2},
		"Sensitivity above its max":     {Version: versiontest.Profile(), MaxZones: 1, SensitivityMax: 2, Sensitivity: 3},
	} {
		cfg.Port = &mockZones{}
		if _, err := camera.NewZones(cfg); !errors.Is(err, camera.ErrZonesConfig) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// TestZoneCommandRules holds chip's command handlers with their checks
// (ZoneManagementCluster.cpp:454-743 at 043d5633) and the Sensitivity it
// writes (:216-294).
func TestZoneCommandRules(t *testing.T) { //nolint:funlen // one rule per block
	color := func(s string) *string { return &s }
	t.Run("the zone's checks", func(t *testing.T) {
		z, m := newChipZones(t, twoDUser)
		for _, c := range []struct {
			what string
			zone zmdef.TwoDCartesianZoneStruct
			want contract.Status
		}{
			{"name of 33", zmdef.TwoDCartesianZoneStruct{Name: strings.Repeat("x", 33), Vertices: triangle(0)}, contract.StatusConstraintError},
			{"unknown use", zmdef.TwoDCartesianZoneStruct{Use: 9, Vertices: triangle(0)}, contract.StatusConstraintError},
			{"two vertices", zmdef.TwoDCartesianZoneStruct{Vertices: triangle(0)[:2]}, contract.StatusConstraintError},
			{"colour of 6", zmdef.TwoDCartesianZoneStruct{Vertices: triangle(0), Color: color("#FFFFF")}, contract.StatusConstraintError},
			{"Focus without FOCUSZONES", zmdef.TwoDCartesianZoneStruct{Use: zmdef.ZoneUseFocus, Vertices: triangle(0)}, contract.StatusConstraintError},
			{"a vertex beyond the max", zmdef.TwoDCartesianZoneStruct{Vertices: []zmdef.TwoDCartesianVertexStruct{{X: 0, Y: 0}, {X: 641, Y: 0}, {X: 0, Y: 10}}}, contract.StatusDynamicConstraintError},
			{"collinear", zmdef.TwoDCartesianZoneStruct{Vertices: []zmdef.TwoDCartesianVertexStruct{{X: 0, Y: 0}, {X: 1, Y: 1}, {X: 2, Y: 2}}}, contract.StatusDynamicConstraintError},
		} {
			_, st := invokeZones(z, zmdef.CmdCreateTwoDCartesianZone, zmdef.CreateTwoDCartesianZoneRequest{Zone: c.zone})
			wantCode(t, c.what, st, c.want)
		}
		_, st := invokeZones(z, zmdef.CmdCreateTwoDCartesianZone, zmdef.CreateTwoDCartesianZoneRequest{Zone: zmdef.TwoDCartesianZoneStruct{Vertices: triangle(0), Color: color("#FF00FF")}})
		wantCode(t, "create", st, contract.StatusSuccess)
		_, st = invokeZones(z, zmdef.CmdCreateTwoDCartesianZone, zmdef.CreateTwoDCartesianZoneRequest{Zone: zmdef.TwoDCartesianZoneStruct{Name: "again", Vertices: triangle(0)}})
		wantCode(t, "duplicate", st, contract.StatusAlreadyExists)
		m.createErr = spec.Errorf(contract.StatusResourceExhausted, "full")
		_, st = invokeZones(z, zmdef.CmdCreateTwoDCartesianZone, createZoneRequest("port", triangle(50)))
		wantCode(t, "the port's status", st, contract.StatusResourceExhausted)
	})
	t.Run("the user-defined budget", func(t *testing.T) {
		z, _ := newChipZones(t, twoDUser)
		for i := range zoneMaxUserDefined {
			_, st := invokeZones(z, zmdef.CmdCreateTwoDCartesianZone, createZoneRequest("z", triangle(uint16(i*50)))) //nolint:gosec // a small loop
			wantCode(t, "create", st, contract.StatusSuccess)
		}
		_, st := invokeZones(z, zmdef.CmdCreateTwoDCartesianZone, createZoneRequest("z", triangle(300)))
		wantCode(t, "a sixth", st, contract.StatusResourceExhausted)
		_, st = invokeZones(z, zmdef.CmdRemoveZone, zmdef.RemoveZoneRequest{ZoneId: 1})
		wantCode(t, "remove", st, contract.StatusSuccess)
		_, st = invokeZones(z, zmdef.CmdCreateTwoDCartesianZone, createZoneRequest("z", triangle(300)))
		wantCode(t, "after a removal", st, contract.StatusSuccess)
	})
	t.Run("update and remove of a zone", func(t *testing.T) {
		mfg := zmdef.ZoneInformationStruct{
			ZoneId: 9, ZoneType: zmdef.ZoneTypeTwoDcartZone, ZoneSource: zmdef.ZoneSourceMfg,
			TwoDCartesianZone: &zmdef.TwoDCartesianZoneStruct{Name: "door", Use: zmdef.ZoneUseMotion, Vertices: triangle(200)},
		}
		z, _ := newChipZones(t, twoDUser, func(cfg *camera.ZonesConfig) { cfg.Zones = []zmdef.ZoneInformationStruct{mfg} })
		update := func(id uint16, zone zmdef.TwoDCartesianZoneStruct) contract.Status {
			_, st := invokeZones(z, zmdef.CmdUpdateTwoDCartesianZone, zmdef.UpdateTwoDCartesianZoneRequest{ZoneId: id, Zone: zone})
			return st
		}
		wantCode(t, "update unknown", update(1, zmdef.TwoDCartesianZoneStruct{Vertices: triangle(0)}), contract.StatusNotFound)
		wantCode(t, "update Mfg", update(9, zmdef.TwoDCartesianZoneStruct{Vertices: triangle(0)}), contract.StatusConstraintError)
		wantCode(t, "update invalid", update(9, zmdef.TwoDCartesianZoneStruct{Vertices: triangle(0)[:1]}), contract.StatusConstraintError)
		// The server continues after the manufacturer's zone 9
		// (ZoneManagementServer.ts:243-250 at 2fc8945be).
		resp, st := invokeZones(z, zmdef.CmdCreateTwoDCartesianZone, createZoneRequest("a", triangle(0)))
		wantCode(t, "create", st, contract.StatusSuccess)
		if r, _ := resp.(zmdef.CreateTwoDCartesianZoneResponse); r.ZoneId != 10 {
			t.Fatalf("zone ID %d, want 10", r.ZoneId)
		}
		wantCode(t, "update onto Mfg's", update(10, zmdef.TwoDCartesianZoneStruct{Use: zmdef.ZoneUseMotion, Vertices: triangle(200)}), contract.StatusAlreadyExists)
		wantCode(t, "update onto itself", update(10, zmdef.TwoDCartesianZoneStruct{Name: "b", Use: zmdef.ZoneUseMotion, Vertices: triangle(0)}), contract.StatusSuccess)
		wantCode(t, "update beyond the max", update(10, zmdef.TwoDCartesianZoneStruct{Vertices: []zmdef.TwoDCartesianVertexStruct{{X: 0, Y: 481}, {X: 1, Y: 0}, {X: 0, Y: 1}}}), contract.StatusDynamicConstraintError)
		wantCode(t, "update hourglass", update(10, zmdef.TwoDCartesianZoneStruct{Vertices: []zmdef.TwoDCartesianVertexStruct{{X: 10, Y: 10}, {X: 20, Y: 20}, {X: 20, Y: 10}, {X: 10, Y: 20}}}), contract.StatusDynamicConstraintError)
		remove := func(id uint16) contract.Status {
			_, st := invokeZones(z, zmdef.CmdRemoveZone, zmdef.RemoveZoneRequest{ZoneId: id})
			return st
		}
		wantCode(t, "remove unknown", remove(5), contract.StatusNotFound)
		wantCode(t, "remove Mfg", remove(9), contract.StatusConstraintError)
		_, st = invokeZones(z, zmdef.CmdCreateOrUpdateTrigger, zmdef.CreateOrUpdateTriggerRequest{Trigger: zmdef.ZoneTriggerControlStruct{ZoneId: 10, InitialDuration: 5, MaxDuration: 5}})
		wantCode(t, "trigger", st, contract.StatusSuccess)
		wantCode(t, "remove with a trigger", remove(10), contract.StatusInvalidInState)
	})
	t.Run("the trigger's checks", func(t *testing.T) {
		privacy := zmdef.ZoneInformationStruct{
			ZoneId: 3, ZoneType: zmdef.ZoneTypeTwoDcartZone, ZoneSource: zmdef.ZoneSourceMfg,
			TwoDCartesianZone: &zmdef.TwoDCartesianZoneStruct{Use: zmdef.ZoneUsePrivacy, Vertices: triangle(0)},
		}
		motion := zmdef.ZoneInformationStruct{
			ZoneId: 4, ZoneType: zmdef.ZoneTypeTwoDcartZone, ZoneSource: zmdef.ZoneSourceMfg,
			TwoDCartesianZone: &zmdef.TwoDCartesianZoneStruct{Use: zmdef.ZoneUseMotion, Vertices: triangle(50)},
		}
		z, m := newChipZones(t, zmdef.FeatureTwoDimensionalCartesianZone|zmdef.FeaturePerZoneSensitivity, func(cfg *camera.ZonesConfig) {
			cfg.Zones = []zmdef.ZoneInformationStruct{privacy, motion}
		})
		two := uint8(2)
		set := func(tr zmdef.ZoneTriggerControlStruct) contract.Status {
			_, st := invokeZones(z, zmdef.CmdCreateOrUpdateTrigger, zmdef.CreateOrUpdateTriggerRequest{Trigger: tr})
			return st
		}
		wantCode(t, "initial 0", set(zmdef.ZoneTriggerControlStruct{ZoneId: 4, Sensitivity: &two}), contract.StatusConstraintError)
		wantCode(t, "augmentation above initial", set(zmdef.ZoneTriggerControlStruct{ZoneId: 4, InitialDuration: 5, AugmentationDuration: 6, MaxDuration: 9, Sensitivity: &two}), contract.StatusConstraintError)
		wantCode(t, "max below initial", set(zmdef.ZoneTriggerControlStruct{ZoneId: 4, InitialDuration: 5, MaxDuration: 4, Sensitivity: &two}), contract.StatusConstraintError)
		wantCode(t, "no sensitivity with PERZONESENS", set(zmdef.ZoneTriggerControlStruct{ZoneId: 4, InitialDuration: 5, MaxDuration: 5}), contract.StatusInvalidCommand)
		five := uint8(5)
		wantCode(t, "sensitivity 5 of 4", set(zmdef.ZoneTriggerControlStruct{ZoneId: 4, InitialDuration: 5, MaxDuration: 5, Sensitivity: &five}), contract.StatusConstraintError)
		wantCode(t, "unknown zone", set(zmdef.ZoneTriggerControlStruct{ZoneId: 8, InitialDuration: 5, MaxDuration: 5, Sensitivity: &two}), contract.StatusNotFound)
		wantCode(t, "privacy zone", set(zmdef.ZoneTriggerControlStruct{ZoneId: 3, InitialDuration: 5, MaxDuration: 5, Sensitivity: &two}), contract.StatusConstraintError)
		wantCode(t, "create", set(zmdef.ZoneTriggerControlStruct{ZoneId: 4, InitialDuration: 5, MaxDuration: 5, Sensitivity: &two}), contract.StatusSuccess)
		wantCode(t, "update", set(zmdef.ZoneTriggerControlStruct{ZoneId: 4, InitialDuration: 6, MaxDuration: 9, Sensitivity: &two}), contract.StatusSuccess)
		if tr, ok := z.TriggerFor(4); !ok || tr.MaxDuration != 9 || len(m.triggers) != 1 || m.triggers[0].MaxDuration != 9 {
			t.Fatalf("trigger %+v, port %+v", tr, m.triggers)
		}
		_, st := invokeZones(z, zmdef.CmdRemoveTrigger, zmdef.RemoveTriggerRequest{ZoneId: 3})
		wantCode(t, "remove unknown trigger", st, contract.StatusNotFound)
		_, st = invokeZones(z, zmdef.CmdRemoveTrigger, zmdef.RemoveTriggerRequest{ZoneId: 4})
		wantCode(t, "remove trigger", st, contract.StatusSuccess)
		if len(z.TriggerList()) != 0 || len(m.triggers) != 0 {
			t.Fatal("trigger kept")
		}
		m.createTriggerEr = errors.New("storage full")
		wantCode(t, "the port's refusal", set(zmdef.ZoneTriggerControlStruct{ZoneId: 4, InitialDuration: 5, MaxDuration: 5, Sensitivity: &two}), contract.StatusFailure)
	})
	t.Run("Sensitivity", func(t *testing.T) {
		z, _ := newChipZones(t, 0)
		if _, err := z.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), zmdef.AttrSensitivity, uint64(5)); statusOf(err) != contract.StatusConstraintError {
			t.Fatalf("write 5 of 4: %v", err)
		}
		if err := z.SetSensitivity(context.Background(), 0); !errors.Is(err, specserver.ErrInvalidValue) {
			t.Fatalf("host 0: %v", err)
		}
		if err := z.SetSensitivity(context.Background(), 4); err != nil || z.Sensitivity() != 4 {
			t.Fatalf("host 4: %v, %d", err, z.Sensitivity())
		}
		if err := z.SetAttributes(context.Background(), specbase.Values{zmdef.AttrMaxZones: uint8(2)}); !errors.Is(err, specserver.ErrNotHeld) {
			t.Fatalf("MaxZones set: %v", err)
		}
		pz, _ := newChipZones(t, zmdef.FeatureTwoDimensionalCartesianZone|zmdef.FeaturePerZoneSensitivity)
		if err := pz.SetSensitivity(context.Background(), 2); !errors.Is(err, specserver.ErrNotServed) {
			t.Fatalf("Sensitivity without its attribute: %v, want %v", err, specserver.ErrNotServed)
		}
	})
}
