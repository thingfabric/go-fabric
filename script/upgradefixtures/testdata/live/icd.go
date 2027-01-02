// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// releases: v0.12.0 v0.22.2 v0.23.0 v0.24.0 v0.39.0 v0.45.0 v0.51.0

package main

import (
	"context"

	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/store"
)

type storePort = store.Port

func endpointKey(key string) device.SourceKey { return device.StringKey(key) }

func writeICD(ctx context.Context, st storePort, exp *expectation, sec *secrets) {
	key := bytesOf(0xF0)
	must(st.ReplaceICDRegistrations(ctx, 1, []store.ICDRegistration{{FabricIndex: 1, CheckInNodeID: 0x5005, MonitoredSubject: 0x6006, Key: key, ClientType: 1}}))
	must(st.SaveICDCounter(ctx, 4711))
	exp.ICD = []icdRegistration{{Fabric: 1, CheckIn: 0x5005, Subject: 0x6006, Type: 1}}
	sec.ICDKeys = map[uint64][]byte{0x5005: key}
}
