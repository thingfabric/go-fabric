// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package modebase_test

import (
	"testing"

	"thingfabric.dev/go-fabric/cluster/modebase"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestServerForwardsTheLifecycle: the server starts and closes the
// specserver.Server it wraps.
func TestServerForwardsTheLifecycle(t *testing.T) {
	t.Parallel()
	srv, err := modebase.NewMicrowaveOvenMode(modebase.Config{Version: versiontest.Profile(), SupportedModes: microwaveModes})
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.MatterStart(t.Context()); err != nil {
		t.Errorf("MatterStart: %v", err)
	}
	if err := srv.MatterClose(t.Context()); err != nil {
		t.Errorf("MatterClose: %v", err)
	}
}
