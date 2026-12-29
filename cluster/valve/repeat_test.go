// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package valve_test

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	valvedef "thingfabric.dev/go-fabric/cluster/spec/valveconfigurationandcontrol"
	"thingfabric.dev/go-fabric/cluster/valve"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/changetest"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestValveRepeatKeepsTheDataVersion: a Matter time that did not move leaves
// the AutoCloseTime, and with it the DataVersion.
func TestValveRepeatKeepsTheDataVersion(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	srv := mustServer(valve.New(valve.Config{Version: versiontest.Profile(), Source: fullyObservedHost(), Features: valvedef.FeatureTimeSync}))
	srv.AttachMatterTime(func() (uint32, bool) { return 1000, true })
	if _, err := srv.MatterInvoke(ctx, valvedef.CmdOpen, valvedef.OpenRequest{OpenDuration: &spec.Nullable[uint32]{Value: 600}}); err != nil {
		t.Fatal(err)
	}
	changetest.Repeat(t, srv, srv.MatterTimeChanged)
}
