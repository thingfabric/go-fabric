// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package servicearea_test

import (
	"testing"

	"thingfabric.dev/go-fabric/cluster/servicearea"
	"thingfabric.dev/go-fabric/cluster/spec"
	sa "thingfabric.dev/go-fabric/cluster/spec/servicearea"
	"thingfabric.dev/go-fabric/cluster/spec/spectest"
	"thingfabric.dev/go-fabric/internal/paritytest"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/schema"
)

// TestParityMatterJS_ServiceAreaServer builds every feature selection with
// every optional element set and holds each server against the matter.js
// conformance of the definition (spectest.CheckServer): FeatureMap,
// ClusterRevision, the attribute and command lists, the privileges and
// the read-only writes.
func TestParityMatterJS_ServiceAreaServer(t *testing.T) {
	t.Parallel()
	for features := range sa.Feature(1 << 3) {
		for optional := range 1 << 3 {
			cfg := servicearea.Config{
				Version:        versiontest.Profile(),
				Features:       features,
				Selector:       &device{},
				SupportedAreas: []sa.AreaStruct{area(1, nil, "Kitchen")},
			}
			if features&sa.FeatureMaps != 0 {
				cfg.SupportedMaps = []sa.MapStruct{{MapId: 0, Name: "Ground"}}
				cfg.SupportedAreas = []sa.AreaStruct{area(1, ptr[uint32](0), "Kitchen")}
			}
			cfg.CurrentArea = optional&1 != 0
			cfg.EstimatedEndTime = optional&3 == 3
			if optional&4 != 0 && (cfg.CurrentArea || features&sa.FeatureProgressReporting != 0) {
				cfg.Skipper = &device{}
			}
			srv, err := servicearea.New(cfg)
			if err != nil {
				t.Fatalf("features 0b%03b optional 0b%03b: %v", features, optional, err)
			}
			spectest.CheckServer(t, srv, sa.Definition(versiontest.Profile()), uint32(features))
		}
	}
}

// TestParityMatterJS_ServiceAreaSnapshot pins the snapshot facts the
// server's own rules rest on: the conformance of the optional elements it
// gates (CurrentArea "desc", EstimatedEndTime "[CurrentArea]", SkipArea
// "[CurrentArea | Progress]", SupportedMaps MAPS, Progress PROG), the
// response each command answers with, and the RoboticVacuumCleaner device
// type offering the cluster.
func TestParityMatterJS_ServiceAreaSnapshot(t *testing.T) {
	t.Parallel()
	spectest.CheckDefinition(t, versiontest.Profile(), sa.Definition(versiontest.Profile()))
	js := paritytest.ClusterSnapshot(t, sa.ClusterID)
	for name, conf := range map[string]string{
		"SupportedMaps":    "MAPS",
		"CurrentArea":      "desc",
		"EstimatedEndTime": "[CurrentArea]",
		"Progress":         "PROG",
	} {
		if a := js.Attribute(t, name); a.Conformance != conf {
			t.Errorf("%s conformance %q, want %q", name, a.Conformance, conf)
		}
	}
	if a := js.Attribute(t, "EstimatedEndTime"); a.Quality != "X Q" {
		t.Errorf("EstimatedEndTime quality %q", a.Quality)
	}
	if c := js.Command(t, "SelectAreas"); c.Conformance != "M" || c.Response != "SelectAreasResponse" {
		t.Errorf("SelectAreas %+v", c)
	}
	if c := js.Command(t, "SkipArea"); c.Conformance != "[CurrentArea | Progress]" || c.Response != "SkipAreaResponse" {
		t.Errorf("SkipArea %+v", c)
	}
	if allowed, known := schema.DeviceTypeAllowsServerCluster(servicearea.DeviceTypeRoboticVacuumCleaner, sa.ClusterID); !allowed || !known {
		t.Error("RoboticVacuumCleaner does not offer ServiceArea")
	}
}

// TestParityMatterJS_ServiceAreaPayloads round-trips the command payloads
// and the struct attributes through the generated codecs.
func TestParityMatterJS_ServiceAreaPayloads(t *testing.T) {
	t.Parallel()
	spectest.RoundTripCommand(t, sa.Definition(versiontest.Profile()), sa.CmdSelectAreas, spec.Request, sa.SelectAreasRequest{NewAreas: []uint32{1, 2}})
	spectest.RoundTripCommand(t, sa.Definition(versiontest.Profile()), sa.CmdSkipArea, spec.Request, sa.SkipAreaRequest{SkippedArea: 7})
	spectest.RoundTripCommand(t, sa.Definition(versiontest.Profile()), sa.CmdSelectAreasResponse, spec.Response, sa.SelectAreasResponse{Status: sa.SelectAreasStatusInvalidInMode, StatusText: "busy"})
	spectest.RoundTripCommand(t, sa.Definition(versiontest.Profile()), sa.CmdSkipAreaResponse, spec.Response, sa.SkipAreaResponse{Status: sa.SkipAreaStatusInvalidSkippedArea})
	spectest.RoundTripAttribute(t, sa.Definition(versiontest.Profile()), sa.AttrSupportedAreas, spec.List[sa.AreaStruct]{area(1, ptr[uint32](0), "Kitchen"), landmark(2)})
	spectest.RoundTripAttribute(t, sa.Definition(versiontest.Profile()), sa.AttrSupportedMaps, spec.List[sa.MapStruct]{{MapId: 0, Name: "Ground"}})
	spectest.RoundTripAttribute(t, sa.Definition(versiontest.Profile()), sa.AttrProgress, spec.List[sa.ProgressStruct]{{AreaId: 1, Status: sa.OperationalStatusOperating}})
}
