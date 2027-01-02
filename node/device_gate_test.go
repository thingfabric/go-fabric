// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node_test

import (
	"context"
	"testing"

	scenesdef "thingfabric.dev/go-fabric/cluster/spec/scenesmanagement"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/endpoint"
	epmem "thingfabric.dev/go-fabric/endpoint/memstore"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/store/memstore"
	"thingfabric.dev/go-fabric/surface"
)

// TestSetReachableRefusesARecall: what a host says with Device.SetReachable decides over
// a controller's RecallScene, unless the device states a gate of its own.
func TestSetReachableRefusesARecall(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		gate contract.DeviceGate
		want contract.Status
	}{
		"by default":          {nil, contract.StatusFailure},
		"with the host's own": {func(context.Context) error { return nil }, contract.StatusSuccess},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			light, err := device.NewOnOffLight(ctx, device.Options{
				Surface: surface.Policies{Version: surface.Matter16}, StableKey: endpoint.StringKey("light"), DeviceGate: tc.gate,
			})
			if err != nil {
				t.Fatal(err)
			}
			cfg := minimalConfig(nil)
			cfg.Store = node.StorePorts{Credentials: memstore.New(), Endpoints: epmem.New()}
			n, ep := nvRun(t, cfg, nvCase{key: "light", build: func(*testing.T, string) node.Endpoint { return light }})
			subject := contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, FabricFiltered: true}
			invoke := func(cmd datatype.CommandID, fields any) contract.Status {
				return endpoint.NewTopologyDispatcher(n.Bridge().Topology()).Invoke(ctx, subject, im.ConcreteCommandPath{Endpoint: ep, Cluster: scenesdef.ClusterID, Command: cmd}, fields).Status
			}
			if got := invoke(scenesdef.CmdStoreScene, scenesdef.StoreSceneRequest{SceneId: 1}); got != contract.StatusSuccess {
				t.Fatalf("StoreScene: %v", got)
			}
			recall := func() contract.Status {
				return invoke(scenesdef.CmdRecallScene, scenesdef.RecallSceneRequest{SceneId: 1})
			}
			if err := light.SetReachable(ctx, false); err != nil {
				t.Fatal(err)
			}
			if got := recall(); got != tc.want {
				t.Errorf("RecallScene while the device is not reachable: %v, want %v", got, tc.want)
			}
			if err := light.SetReachable(ctx, true); err != nil {
				t.Fatal(err)
			}
			if got := recall(); got != contract.StatusSuccess {
				t.Errorf("RecallScene of the device that is back: %v", got)
			}
		})
	}
}
