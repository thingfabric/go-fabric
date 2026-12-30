// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package core_test

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/cluster/core"
	identifydef "thingfabric.dev/go-fabric/cluster/spec/identify"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestIdentifyTypeIsTheConfiguredOne: matter.js's IdentifyServer sets
// IdentifyType to None only when the state carries none, so the value is
// the behavior's configuration
// (packages/node/src/behaviors/identify/IdentifyServer.ts:36-39 at
// 2fc8945be). The server serves IdentifyConfig.Type, None by default, and
// a controller's write stays refused whatever the type; a value outside
// IdentifyTypeEnum is refused at construction.
func TestIdentifyTypeIsTheConfiguredOne(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	for _, tc := range []struct {
		name string
		cfg  core.IdentifyConfig
		want identifydef.IdentifyTypeEnum
	}{
		{"default None", core.IdentifyConfig{Version: versiontest.Profile()}, identifydef.IdentifyTypeNone},
		{"LightOutput", core.IdentifyConfig{Version: versiontest.Profile(), Type: identifydef.IdentifyTypeLightOutput}, identifydef.IdentifyTypeLightOutput},
		{"Actuator", core.IdentifyConfig{Version: versiontest.Profile(), Type: identifydef.IdentifyTypeActuator}, identifydef.IdentifyTypeActuator},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			id, err := core.NewIdentify(tc.cfg)
			if err != nil {
				t.Fatalf("NewIdentify: %v", err)
			}
			v, ok := id.MatterRead(ctx, identifydef.AttrIdentifyType)
			if !ok || v != uint8(tc.want) {
				t.Fatalf("IdentifyType = %v (ok %v), want %d", v, ok, tc.want)
			}
			if _, err := id.MatterWrite(ctx, identifydef.AttrIdentifyType, uint8(identifydef.IdentifyTypeDisplay)); specserver.StatusOf(err) != contract.StatusUnsupportedWrite {
				t.Fatalf("IdentifyType write: status %v (%v), want %v", specserver.StatusOf(err), err, contract.StatusUnsupportedWrite)
			}
			if v, _ := id.MatterRead(ctx, identifydef.AttrIdentifyType); v != uint8(tc.want) {
				t.Fatalf("IdentifyType after the refused write = %v, want %d", v, tc.want)
			}
		})
	}
	if _, err := core.NewIdentify(core.IdentifyConfig{Version: versiontest.Profile(), Type: identifydef.IdentifyTypeActuator + 1}); err == nil {
		t.Fatal("NewIdentify built IdentifyType 6, outside IdentifyTypeEnum")
	}
}
