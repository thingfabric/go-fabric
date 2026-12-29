// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package filter_test

import (
	"testing"

	"thingfabric.dev/go-fabric/cluster/filter"
	"thingfabric.dev/go-fabric/cluster/spec"
	carbon "thingfabric.dev/go-fabric/cluster/spec/activatedcarbonfiltermonitoring"
	hepa "thingfabric.dev/go-fabric/cluster/spec/hepafiltermonitoring"
	"thingfabric.dev/go-fabric/cluster/spec/spectest"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/paritytest"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/schema"
)

// TestParityMatterJS_FilterServers builds every feature selection and
// optional set of both derivations and holds each server against the
// matter.js conformance of its definition: FeatureMap, ClusterRevision,
// the attribute, command and event lists, the privileges and the
// read-only writes (spectest.CheckServer).
func TestParityMatterJS_FilterServers(t *testing.T) {
	t.Parallel()
	for _, d := range []struct {
		def *spec.Cluster
		new func(filter.Config) (*filter.Server, error)
	}{
		{hepa.Definition(versiontest.Profile()), filter.NewHepaFilterMonitoring},
		{carbon.Definition(versiontest.Profile()), filter.NewActivatedCarbonFilterMonitoring},
	} {
		for features := range hepa.Feature(1 << 3) {
			for mask := range 1 << 3 {
				cfg := filter.Config{Version: versiontest.Profile(), Features: features, Resetter: &host{}}
				if mask&1 != 0 {
					cfg.Attributes = append(cfg.Attributes, hepa.AttrInPlaceIndicator)
				}
				if mask&2 != 0 {
					cfg.Attributes = append(cfg.Attributes, hepa.AttrLastChangedTime)
				}
				if mask&4 != 0 {
					cfg.Commands = []datatype.CommandID{hepa.CmdResetCondition}
				}
				srv, err := d.new(cfg)
				if err != nil {
					t.Fatalf("%s 0b%03b 0b%03b: %v", d.def.Name, features, mask, err)
				}
				spectest.CheckServer(t, srv, d.def, uint32(features))
			}
		}
	}
}

// TestParityMatterJS_FilterSnapshot pins the snapshot facts the server's
// own rules rest on: both derivations inherit ResourceMonitoring
// unchanged, ChangeIndication's Warning value hangs on WRN, the product
// list holds at most five entries of at most 20 characters, ResetCondition
// is answered with a status, and the AirPurifier and ExtractorHood device
// types offer both clusters.
func TestParityMatterJS_FilterSnapshot(t *testing.T) {
	t.Parallel()
	for _, id := range []uint32{uint32(hepa.ClusterID), uint32(carbon.ClusterID)} {
		js := paritytest.ClusterSnapshot(t, datatype.ClusterID(id))
		if js.Base != "ResourceMonitoring" {
			t.Errorf("0x%04X derives from %q", id, js.Base)
		}
		if c := js.Command(t, "ResetCondition"); c.Response != "status" || c.Conformance != "O" {
			t.Errorf("ResetCondition %+v", c)
		}
		if a := js.Attribute(t, "ReplacementProductList"); a.Constraint != "max 5" || a.Conformance != "REP" {
			t.Errorf("ReplacementProductList %+v", a)
		}
		if a := js.Attribute(t, "LastChangedTime"); a.Access != "RW VO" || a.Quality != "X N" {
			t.Errorf("LastChangedTime %+v", a)
		}
		for _, dt := range []uint32{0x002D, 0x007A} { // AirPurifier, ExtractorHood
			if allowed, known := schema.DeviceTypeAllowsServerCluster(datatype.DeviceTypeID(dt), datatype.ClusterID(id)); !allowed || !known {
				t.Errorf("device type 0x%04X does not offer 0x%04X", dt, id)
			}
		}
	}
	warning := hepa.ChangeIndicationEnumDef(versiontest.Profile()).Values[1]
	if warning.Name != "Warning" || warning.Conformance.Text != "WRN" {
		t.Errorf("Warning %+v", warning)
	}
	if c := hepa.ReplacementProductStructDef(versiontest.Profile()).Fields[1].Constraint; c.Text != "max 20" {
		t.Errorf("ProductIdentifierValue %q", c.Text)
	}
}
