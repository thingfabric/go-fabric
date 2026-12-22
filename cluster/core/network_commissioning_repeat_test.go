// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core

import (
	"testing"

	netcommdef "thingfabric.dev/go-fabric/cluster/spec/networkcommissioning"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/changetest"
)

// TestNetcommRepeatTellsNothing: a scan, a connect or a link report that
// ends as the one before reports nothing.
func TestNetcommRepeatTellsNothing(t *testing.T) {
	t.Parallel()
	for _, f := range netcommFlavors() {
		t.Run(f.name, func(t *testing.T) {
			t.Parallel()
			u := f.make(t)
			u.arm(true)
			if got := u.call(t, f.add, f.good); got != "status 0" {
				t.Fatalf("add: %s", got)
			}
			changetest.Repeat(t, u.netcommServer, func() { u.call(t, netcommdef.CmdScanNetworks, netcommdef.ScanNetworksRequest{}) })
			changetest.Repeat(t, u.netcommServer, func() {
				u.call(t, netcommdef.CmdConnectNetwork, netcommdef.ConnectNetworkRequest{NetworkId: f.id})
			})
			if w, ok := u.netcommServer.(*WiFiNetworkCommissioning); ok {
				lost := int32(-3)
				changetest.Repeat(t, w, func() {
					w.linkChanged(contract.WiFiLinkChange{SSID: f.id, Status: uint8(netcommdef.NetworkCommissioningStatusOtherConnectionFailure), ErrorValue: &lost})
				})
			}
		})
	}
}
