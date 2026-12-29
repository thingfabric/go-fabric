// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package modeselect_test

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/internal/wrapseam"

	"thingfabric.dev/go-fabric/cluster/modeselect"
	msdef "thingfabric.dev/go-fabric/cluster/spec/modeselect"
	"thingfabric.dev/go-fabric/cluster/specserver"
)

// TestModeSelectOrigins is the origin audit of the pull ModeSelect
// server. The mode lives in the host's ModeSource, so the server holds
// nothing of its own and reports no attribute change itself (it is no
// contract.AttributeChangeNotifier, which spectest.CheckOrigins needs;
// the source's ChangeNotifier is the route a change takes): the host's
// Set is refused (ErrNotHeld) and changes nothing, ChangeToMode reaches
// the source, and the cluster serves no writable attribute — a write of
// CurrentMode is refused.
func TestModeSelectOrigins(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	src := coffeeSource()
	srv := mustServer(modeselect.New(modeselect.Config{Version: versiontest.Profile(), Source: src}))

	mode := uint8(1)
	if err := wrapseam.Wrap[msdef.Server](srv).Set(context.Background(), msdef.Patch{CurrentMode: &mode}); !errors.Is(err, specserver.ErrNotHeld) {
		t.Errorf("host set: %v, want ErrNotHeld", err)
	}
	if _, err := srv.MatterInvoke(ctx, msdef.CmdChangeToMode, msdef.ChangeToModeRequest{NewMode: 1}); err != nil || len(src.changed) != 1 {
		t.Errorf("command: %v, the source saw %v, want one ChangeToMode", err, src.changed)
	}
	if _, err := srv.MatterWrite(ctx, msdef.AttrCurrentMode, uint8(1)); err == nil {
		t.Error("a write of the read-only CurrentMode succeeded")
	}
}
