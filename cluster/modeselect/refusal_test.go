// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package modeselect_test

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/cluster/modeselect"
	msdef "thingfabric.dev/go-fabric/cluster/spec/modeselect"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestChangeToModeTheDeviceRefuses: the device's refusal of a supported
// mode is the command's error, and CurrentMode stays.
func TestChangeToModeTheDeviceRefuses(t *testing.T) {
	t.Parallel()
	src := coffeeSource()
	refused := errors.New("device busy")
	src.changeErr = refused
	srv := mustServer(modeselect.New(modeselect.Config{Version: versiontest.Profile(), Source: src}))
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	if _, err := srv.MatterInvoke(ctx, msdef.CmdChangeToMode, msdef.ChangeToModeRequest{NewMode: 1}); !errors.Is(err, refused) {
		t.Fatalf("err = %v, want the device's refusal", err)
	}
	if got := currentMode(srv); got != uint8(2) {
		t.Errorf("CurrentMode %v after the refusal, want 2", got)
	}
}
