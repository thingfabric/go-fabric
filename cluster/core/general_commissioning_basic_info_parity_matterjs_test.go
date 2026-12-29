// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package core_test

import (
	"context"
	"testing"

	gencommdef "thingfabric.dev/go-fabric/cluster/spec/generalcommissioning"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/contract"
)

// TestGencommBasicCommissioningInfoParityMatterJS pins BasicCommissioningInfo
// to matter.js GeneralCommissioningServer.ts:40-43, :45-48 at 2fc8945be
// (initialize): FailSafeExpiryLengthSeconds is 60 and
// MaxCumulativeFailsafeSeconds 900 where the configuration leaves them
// unset, and every other value is served as set — no floor, no raise.
func TestGencommBasicCommissioningInfoParityMatterJS(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                  string
		expiry, cumulative    uint16
		wantExpiry, wantCumul uint16
	}{
		{"unset", 0, 0, 60, 900},
		{"expiry below the old floor", 30, 0, 30, 900},
		{"expiry set, cumulative unset", 300, 0, 300, 900},
		{"both set", 120, 600, 120, 600},
		{"equal", 900, 900, 900, 900},
	} {
		gc := newGencomm(t, core.GeneralCommissioningConfig{
			Version:                      versiontest.Profile(),
			LocationCapability:           gencommdef.RegulatoryLocationTypeIndoor,
			FailSafeExpiryLengthSeconds:  tc.expiry,
			MaxCumulativeFailsafeSeconds: tc.cumulative,
		})
		v, ok := gc.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0001) // BasicCommissioningInfo
		if !ok {
			t.Fatalf("%s: BasicCommissioningInfo: ok=false", tc.name)
		}
		info := v.(gencommdef.BasicCommissioningInfo)
		if info.FailSafeExpiryLengthSeconds != tc.wantExpiry || info.MaxCumulativeFailsafeSeconds != tc.wantCumul {
			t.Errorf("%s: BasicCommissioningInfo = %d/%d, want %d/%d", tc.name,
				info.FailSafeExpiryLengthSeconds, info.MaxCumulativeFailsafeSeconds, tc.wantExpiry, tc.wantCumul)
		}
	}
}
