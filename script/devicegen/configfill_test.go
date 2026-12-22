// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import (
	"strings"
	"testing"
)

// TestConfigFillRefusesWhatNoAttributeNames (review finding #124): a
// configuration field the table lists that names no attribute of its
// cluster, an unknown cluster, a duplicate function and an empty entry
// are generator errors, never a field the device silently leaves alone;
// a field spelled otherwise than its attribute is mapped to it, and an
// entry of several clusters switches on the cluster.
func TestConfigFillRefusesWhatNoAttributeNames(t *testing.T) {
	t.Parallel()
	g := testGenerator(t)
	good := configFill{
		fn: "fillX", typ: "media.AppBasicState", imp: "thingfabric.dev/go-fabric/cluster/media", alias: "media",
		clusters: []string{"ApplicationBasic"}, fields: []string{"VendorID=VendorId", "Status"},
	}
	for name, tc := range map[string]struct {
		table []configFill
		want  string
	}{
		"field without attribute": {[]configFill{{fn: "fillX", typ: "T", clusters: []string{"ApplicationBasic"}, fields: []string{"NoSuchAttribute"}}}, "names no attribute"},
		"unknown cluster":         {[]configFill{{fn: "fillX", typ: "T", clusters: []string{"NoSuchCluster"}, fields: []string{"Status"}}}, "no cluster"},
		"duplicate function":      {[]configFill{good, good}, "twice"},
		"empty entry":             {[]configFill{{fn: "fillX", typ: "T"}}, "no cluster or no field"},
	} {
		if _, err := g.renderConfigFills(tc.table); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", name, err, tc.want)
		}
	}
	out, err := g.renderConfigFills([]configFill{good, {
		fn: "fillY", typ: "alarmInitial", clusters: []string{"DishwasherAlarm", "RefrigeratorAlarm"}, fields: []string{"Mask"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	src := string(out.Source)
	for _, want := range []string{
		"take(initial, applicationbasicdef.AttrVendorId, &cfg.VendorID)",
		"func fillY(cfg *alarmInitial, cluster datatype.ClusterID, initial map[datatype.AttributeID]any) {",
		"case refrigeratoralarmdef.ClusterID:",
	} {
		if !strings.Contains(src, want) {
			t.Errorf("output lacks %q", want)
		}
	}
}
