// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package boolcfg_test

import (
	"testing"

	"thingfabric.dev/go-fabric/cluster/boolcfg"
)

// TestServerForwardsTheLifecycle (decision A35): the server starts and
// closes the specserver.Server it wraps.
func TestServerForwardsTheLifecycle(t *testing.T) {
	t.Parallel()
	srv, err := boolcfg.New(boolcfg.Config{})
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
