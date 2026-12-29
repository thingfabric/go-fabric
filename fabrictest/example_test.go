// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package fabrictest_test

import (
	"context"
	"fmt"
	"time"

	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/surface"
)

// Example commissions an on/off plug in process with the module's own
// controller — PASE, the commissioning commands, CASE — and toggles it over
// the wire, as the first test of docs/guides/testing-in-process.md does.
//
// A site needs a [fabrictest.TB]. A test passes its *testing.T
// (fabrictest's own TestPlugToggles runs this body as a test); an Example
// has no test, so it passes a [fabrictest.Program], which holds the
// site's temporary directory and cleanups until Close and panics on a
// fatal error.
func Example() {
	p := fabrictest.NewProgram("example")
	defer p.Close()

	site := fabrictest.NewSite(p, fabrictest.Options{})
	plug, err := device.NewOnOffPlugInUnit(context.Background(), device.Options{
		Surface:   surface.Policies{Version: surface.Matter16},
		StableKey: device.StringKey("plug:1"), Name: "plug",
	})
	if err != nil {
		p.Fatal(err)
	}
	pair := site.CommissionedPair(fabrictest.PairOptions{
		Device: fabrictest.Topology{Bridged: []node.Endpoint{plug}},
	})
	ep, _ := plug.EndpointNumber()
	// A deadline of the program's own: a wait without one ends after the
	// site's (Options.Wait, 30 s on the wall clock) with ErrWaited.
	ctx, cancel := context.WithTimeout(p.Context(), 30*time.Second)
	defer cancel()

	onOff := func() bool {
		values, err := fabrictest.ReadCluster(ctx, pair, ep, onoffdef.ClusterID)
		if err != nil {
			p.Fatal(err)
		}
		state, _ := onoffdef.StateFrom(values)
		return state.OnOff
	}
	fmt.Println("OnOff before:", onOff())
	if _, err := fabrictest.Invoke(ctx, pair, ep, onoffdef.ToggleRequest{}); err != nil {
		p.Fatal(err)
	}
	fmt.Println("OnOff after:", onOff())
	// Output:
	// OnOff before: false
	// OnOff after: true
}
