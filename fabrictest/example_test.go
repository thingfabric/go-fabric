// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package fabrictest_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/node"
)

// Example commissions an on/off plug in process with the module's own
// controller — PASE, the commissioning commands, CASE — and toggles it over
// the wire, as the first test of docs/guides/testing-in-process.md does.
//
// A site is bound to a test: NewSite takes the test's testing.TB, closes
// every host when the test ends and fails the test on a host that does not
// build. An Example has no testing.TB, so this one is compiled and not run;
// its body is a test's, with t the test's *testing.T
// (func TestPlugToggles(t *testing.T)). fabrictest's own TestPlugToggles
// runs it.
func Example() {
	var t *testing.T // the test's own

	site := fabrictest.NewSite(t, fabrictest.Options{})
	plug, err := device.NewOnOffPlugInUnit(context.Background(), device.Options{
		StableKey: device.StringKey("plug:1"), Name: "plug",
	})
	if err != nil {
		t.Fatal(err)
	}
	pair := site.CommissionedPair(fabrictest.PairOptions{
		Device: fabrictest.Topology{Bridged: []node.Endpoint{plug}},
	})
	ep, _ := plug.EndpointNumber()
	// A deadline of the test's own: a wait without one ends after the
	// site's (Options.Wait, 30 s on the wall clock) with ErrWaited.
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	if _, err := fabrictest.Invoke(ctx, pair, ep, onoffdef.ToggleRequest{}); err != nil {
		t.Fatal(err)
	}
	values, err := fabrictest.ReadCluster(ctx, pair, ep, onoffdef.ClusterID)
	if err != nil {
		t.Fatal(err)
	}
	state, _ := onoffdef.StateFrom(values)
	fmt.Println("OnOff:", state.OnOff)
}
