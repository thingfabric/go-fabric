// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// releases: v0.8.4 v0.12.0 v0.22.2 v0.23.0 v0.24.0

package main

import (
	"context"

	"thingfabric.dev/go-fabric/cluster/lock"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/secure/sigma"
	"thingfabric.dev/go-fabric/store"
)

type (
	endpointNumber = uint16
)

const wifiNetworks = "netcomm.wifi.networks"

func newLamp(_ context.Context, key string) node.Endpoint {
	return must1(device.NewOnOffLight(device.Options{StableKey: endpointKey(key), Name: key}))
}

func newSwitch(_ context.Context, key string) node.Endpoint {
	return must1(device.NewOnOffLightSwitch(device.Options{StableKey: endpointKey(key), Name: key}))
}

func commandPresent(p *im.ConcreteCommandPath) {
	p.HasEndpoint, p.HasCluster, p.HasCommand = true, true, true
}

func privateKey(id sigma.Identity) []byte { return must1(id.PrivateKey.Bytes()) }

// makeCredentialKey has a lock server create the node's credential key.
func makeCredentialKey(_ context.Context, st storePort) {
	must1(lock.New(lock.DoorLockConfig{
		Features: lockFeatures, NumberOfTotalUsersSupported: 5, NumberOfPinUsersSupported: 5, MinPinCodeLength: 4, MaxPinCodeLength: 8,
		NumberOfCredentialsSupportedPerUser: 1, WrongCodeEntryLimit: 5, UserCodeTemporaryDisableTime: 10, Auth: lockStore(st), AuthKey: lockKey,
	}))
}

func lockStore(st any) *store.Store { return st.(*store.Store) }

func adoptSecret(context.Context, storePort) {}

// writeTLS: the TLS servers' tables are in the fixtures from v0.39.0 on.
func writeTLS(context.Context, storePort, *expectation) {}
