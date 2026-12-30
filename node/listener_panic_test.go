// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node_test

import (
	"context"
	"log/slog"
	"strings"
	"testing"

	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/surface"
)

// TestListenerPanicReachesTheHostsLogger: the panic of a host's OnChanged
// observer is logged to node.Config.Logger, and the observer after it is
// told.
func TestListenerPanicReachesTheHostsLogger(t *testing.T) {
	t.Parallel()
	light, err := device.NewOnOffLight(context.Background(),
		device.Options{Surface: surface.Policies{Version: surface.Matter16}, StableKey: endpoint.StringKey("light"), Name: "Lamp"},
		onoffdef.Declare{Initial: onoffdef.Patch{OnOff: new(false)}},
	)
	if err != nil {
		t.Fatal(err)
	}
	told := 0
	light.OnOff().OnChanged(func(context.Context, onoffdef.State, contract.Change) { panic("the host's observer") })
	light.OnOff().OnChanged(func(context.Context, onoffdef.State, contract.Change) { told++ })
	var log lockedBuffer
	fabrictest.NewSite(t, fabrictest.Options{}).CommissionedPair(fabrictest.PairOptions{Device: fabrictest.Topology{
		Bridged:   []node.Endpoint{light},
		Configure: func(cfg *node.Config) { cfg.Logger = slog.New(slog.NewTextHandler(&log, nil)) },
	}})
	if err := light.OnOff().Set(t.Context(), onoffdef.Patch{OnOff: new(true)}); err != nil {
		t.Fatal(err)
	}
	if told != 1 {
		t.Errorf("the second observer was told %d times, want once", told)
	}
	if text := log.String(); !strings.Contains(text, "cluster.attribute_changes.listener_panic") || !strings.Contains(text, "the host's observer") {
		t.Error("the host's logger has no line of the panic")
	}
}
