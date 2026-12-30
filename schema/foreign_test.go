// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package schema_test

import (
	"testing"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/schema"
)

// TestForeign: a cluster and an element another version has are foreign; what
// every version has, a vendor's cluster and a cluster of no version are not.
// That each list is the difference of the definitions is
// TestForeignIsWhatTheDefinitionsDifferBy of controller/client, which links
// them all.
func TestForeign(t *testing.T) {
	t.Parallel()
	const (
		onOff, thermostatMode, vendor, none = 0x0006, 0x0063, 0xFFF1_FC01, 0x0FFF
		waterHeater, thermostatUI           = 0x050F, 0x0204
	)
	now, next := versiontest.Profile(), versiontest.NextProfile()
	if f := now.Foreign(thermostatMode); f == nil || !f.Cluster || len(f.Attributes) == 0 {
		t.Errorf("ThermostatMode at Matter %s: %+v, want the whole cluster", now.Line(), f)
	}
	if f := next.Foreign(thermostatMode); f != nil {
		t.Errorf("ThermostatMode at Matter %s: %+v", next.Line(), f)
	}
	for _, p := range []*schema.VersionProfile{now, next} {
		if p.Foreign(onOff) != nil || p.Foreign(vendor) != nil || p.Foreign(none) != nil {
			t.Errorf("Matter %s: a cluster of both versions, a vendor's or no cluster is foreign", p.Line())
		}
	}
	if versiontest.Preview().Foreign(thermostatMode) != now.Foreign(thermostatMode) {
		t.Error("a made-up version lacks something else than the version whose tables it has")
	}
	for _, c := range []struct {
		p       *schema.VersionProfile
		cluster datatype.ClusterID
		want    bool
	}{{now, thermostatUI, true}, {now, thermostatMode, true}, {next, thermostatUI, false}, {now, 0x0201, false}, {now, onOff, false}} {
		if got := c.p.ForeignServer(waterHeater, c.cluster); got != c.want {
			t.Errorf("Matter %s: the WaterHeater's cluster 0x%04X of another version: %v, want %v", c.p.Line(), c.cluster, got, c.want)
		}
	}
}
