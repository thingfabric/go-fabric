// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package controller_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/controller/ca"
	"thingfabric.dev/go-fabric/controller/commissioner"
)

// TestNewFabricIdentityOptions: FabricID, RootNodeID, CATs and
// IntermediateCA shape our fabric on its first run; a second run loads it,
// a named id that differs from the stored one fails New, and the CATs
// reach the NOC's issue (an invalid list fails it).
func TestNewFabricIdentityOptions(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := openDB(t)
	cfg := config(db)
	var log bytes.Buffer
	cfg.Logger = slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelDebug}))
	cfg.FabricID, cfg.RootNodeID, cfg.CATs, cfg.IntermediateCA = 0x42, 0x77, []uint32{0x0001_0001}, true
	c, err := controller.New(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	f := c.Fabric()
	if f.FabricID != 0x42 || f.RootNodeID != 0x77 || len(f.Identity.ICAC) == 0 {
		t.Errorf("fabric %#x node %#x ICAC %d bytes, want 0x42, 0x77 and an ICAC", f.FabricID, f.RootNodeID, len(f.Identity.ICAC))
	}
	if err := c.Close(ctx); err != nil {
		t.Fatal(err)
	}
	// Our own fabric is in the log of a start without a commissioning.
	if want := fmt.Sprintf("level=DEBUG msg=controller.fabric.ready fabric_index=%d fabric_id=66 node_id=119\n", f.FabricIndex); strings.Count(log.String(), want) != 1 {
		t.Errorf("the log of the start has not %q once:\n%s", want, log.String())
	}

	again := config(db)
	again.IntermediateCA = true
	c, err = controller.New(ctx, again)
	if err != nil {
		t.Fatalf("second run: %v", err)
	}
	if f := c.Fabric(); f.FabricID != 0x42 || f.RootNodeID != 0x77 {
		t.Errorf("second run: fabric %#x node %#x, want the stored 0x42, 0x77", f.FabricID, f.RootNodeID)
	}
	if err := c.Close(ctx); err != nil {
		t.Fatal(err)
	}

	other := config(db)
	other.IntermediateCA, other.FabricID = true, 0x43
	if c, err := controller.New(ctx, other); !errors.Is(err, commissioner.ErrFabricMismatch) {
		if c != nil {
			_ = c.Close(ctx)
		}
		t.Errorf("another FabricID on a stored fabric: %v, want ErrFabricMismatch", err)
	}

	bad := config(openDB(t))
	bad.CATs = []uint32{0x0001_0001, 0x0002_0001, 0x0003_0001, 0x0004_0001}
	if c, err := controller.New(ctx, bad); !errors.Is(err, ca.ErrInvalidCATs) {
		if c != nil {
			_ = c.Close(ctx)
		}
		t.Errorf("four CATs: %v, want ca.ErrInvalidCATs", err)
	}
}
