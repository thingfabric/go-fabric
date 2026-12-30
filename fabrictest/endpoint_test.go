// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package fabrictest_test

import (
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/cluster/onoff"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/node"
)

// TestEndpointServesItsServers: an endpoint of fabrictest.Endpoint is
// found by its key, serves the test's server over the wire, and a command
// the server's feature selection leaves out is answered as such.
func TestEndpointServesItsServers(t *testing.T) {
	srv, err := onoff.New(onoff.Config{Version: versiontest.Profile(), Features: onoffdef.FeatureOffOnly})
	if err != nil {
		t.Fatal(err)
	}
	site := fabrictest.NewSite(t, fabrictest.Options{})
	p := site.CommissionedPair(fabrictest.PairOptions{Device: fabrictest.Topology{
		Bridged: []node.Endpoint{fabrictest.Endpoint("offonly:1", device.OnOffPlugInUnitID, srv)},
	}})
	ep, ok := p.Device.EndpointOf("offonly:1")
	if !ok {
		t.Fatal("the endpoint has no number")
	}
	ctx := testContext(t)
	srv.Set(ctx, true)
	if _, err := fabrictest.Invoke(ctx, p, ep, spec.CustomRequest{Cluster: onoffdef.ClusterID, Command: datatype.CommandID(uint32(onoffdef.CmdOff))}); err != nil {
		t.Fatalf("Off: %v", err)
	}
	if srv.OnOff() {
		t.Fatal("OnOff still true after Off")
	}
	_, err = fabrictest.Invoke(ctx, p, ep, spec.CustomRequest{Cluster: onoffdef.ClusterID, Command: datatype.CommandID(uint32(onoffdef.CmdOn))})
	var se *interaction.StatusError
	if !errors.As(err, &se) || se.Status != contract.StatusUnsupportedCommand {
		t.Fatalf("On on an OffOnly server: %v, want UNSUPPORTED_COMMAND", err)
	}
	got, err := fabrictest.Read(ctx, p, onOffPath(ep))
	if err != nil || got.Value.El.Bool {
		t.Fatalf("OnOff %+v, %v", got, err)
	}
}
