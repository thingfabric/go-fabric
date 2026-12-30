// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package client_test

import (
	"context"
	"testing"
	"time"

	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/surface"
)

// TestInvokeBatch: Node.InvokeBatch sends On to two lights and Toggle to
// an endpoint the device does not have; the results are in request
// order, the third an UnsupportedEndpoint status and no error, and the
// lights are on. Against a device of MaxPathsPerInvoke 1 the same batch
// is split into one exchange per command with the same results.
func TestInvokeBatch(t *testing.T) {
	t.Parallel()
	for _, maxPaths := range []uint16{0, 1} {
		t.Run("MaxPathsPerInvoke "+map[uint16]string{0: "default", 1: "1"}[maxPaths], func(t *testing.T) {
			t.Parallel()
			lights := make([]*device.OnOffLight, 2)
			eps := make([]node.Endpoint, 2)
			for i := range lights {
				l, err := device.NewOnOffLight(context.Background(), device.Options{Surface: surface.Policies{Version: surface.Matter16}, StableKey: device.StringKey("light" + string(rune('a'+i))), Name: "light"})
				if err != nil {
					t.Fatal(err)
				}
				lights[i], eps[i] = l, l
			}
			site := fabrictest.NewSite(t, fabrictest.Options{})
			pair := site.UncommissionedPair(fabrictest.PairOptions{Device: fabrictest.Topology{
				Bridged:   eps,
				Configure: func(cfg *node.Config) { cfg.Limits.MaxPathsPerInvoke = maxPaths },
			}})
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			n, err := pair.Controller.CommissionNode(ctx, pair.Device, client.CommissionOptions{OnAttestationFailure: unjudged})
			if err != nil {
				t.Fatal(err)
			}
			want := int(maxPaths)
			if want == 0 {
				want = im.DefaultMaxPathsPerInvoke
			}
			if got := n.MaxPathsPerInvoke(); got != want {
				t.Fatalf("MaxPathsPerInvoke %d, want %d", got, want)
			}
			ep0, _ := lights[0].EndpointNumber()
			ep1, _ := lights[1].EndpointNumber()
			cmds := []client.CommandRequest{
				{Endpoint: ep0, Request: onoffdef.OnRequest{}},
				{Endpoint: ep1, Request: onoffdef.OnRequest{}},
				{Endpoint: 0xFFF0, Request: onoffdef.ToggleRequest{}},
			}
			var res []client.Result
			if err := site.Run(ctx, func(ctx context.Context) (err error) {
				res, err = n.InvokeBatch(ctx, cmds, client.InvokeOptions{})
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if len(res) != 3 || res[0].Status != contract.StatusSuccess || res[1].Status != contract.StatusSuccess || res[2].Status != contract.StatusUnsupportedEndpoint {
				t.Fatalf("results %+v, want Success, Success, UnsupportedEndpoint", res)
			}
			for i, l := range lights {
				if !l.OnOff().Get(context.Background()).OnOff {
					t.Errorf("light %d is off", i)
				}
			}
		})
	}
}
