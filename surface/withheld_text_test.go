// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package surface_test

import (
	"errors"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/surface"
)

// TestWithheldErrorNamesBothCauses: a feature the module withholds in the
// version is told with its reason, alone as the version's doing and beside an
// element the level does not know as the last of the list.
func TestWithheldErrorNamesBothCauses(t *testing.T) {
	t.Parallel()
	feature := surface.Element{Endpoint: "tv", Cluster: 0x050A, Kind: surface.KindFeature, ID: 0x4}
	cluster := surface.Element{Endpoint: "tv", Cluster: 0x0099, Kind: surface.KindCluster, ID: 0x0099}
	held := surface.WithheldAtVersion(feature, "no host port")
	if held.Verdict != surface.Keep || held.Element != feature || held.Reason.Code != surface.ReasonWithheldAtVersion || held.Reason.String() != "withheld: no host port" {
		t.Errorf("the decision %+v", held)
	}
	for _, c := range []struct {
		name     string
		elements []surface.Element
		level    string
		want     string
	}{
		{"the version alone", []surface.Element{feature}, "", "surface: device withheld by the Matter version: endpoint \"tv\": 1.7 does not serve " + feature.String() + ": no host port"},
		{"with one of a level", []surface.Element{feature, cluster}, "1.4.2", surface.ErrWithheld.Error() + ": endpoint \"tv\": level 1.4.2 does not know " + cluster.String() + ", " + feature.String() + ": no host port"},
	} {
		e := &surface.WithheldError{Endpoint: "tv", Elements: c.elements, Report: surface.Report{Version: surface.Matter17, Decisions: []surface.Decision{held}}}
		if c.level != "" {
			e.Report.Level = "1.4.2"
		}
		if got := e.Error(); got != c.want {
			t.Errorf("%s:\n%s\nwant\n%s", c.name, got, c.want)
		}
		if !errors.Is(e, surface.ErrWithheld) || strings.Contains(e.Error(), "%!") {
			t.Errorf("%s: %v", c.name, e)
		}
	}
}
