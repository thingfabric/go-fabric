// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package specserver_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/cluster/spec/powersource"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestTxMarkQuietChanged: a quieter attribute's computed change made
// through a Tx reaches the change listeners when the Tx commits, not
// before, and its throttle runs after them — the first change is
// reported at once. An attribute without the Q quality is refused.
func TestTxMarkQuietChanged(t *testing.T) {
	t.Parallel()
	clk := clocktest.New(time.Unix(1_700_000_000, 0))
	srv, err := specserver.New(powersource.Definition(versiontest.Profile()), specserver.Selection{Features: uint32(powersource.FeatureBattery), Attributes: []datatype.AttributeID{powersource.AttrBatPercentRemaining}}, specserver.Config{Clock: clk})
	if err != nil {
		t.Fatal(err)
	}
	var changes, reports int
	defer srv.OnAttributeChange(func(context.Context, contract.Change) { changes++ })()
	defer srv.OnAttributeReport(func(context.Context, contract.Change) { reports++ })()
	tx := srv.Begin(context.Background())
	if err := tx.MarkQuietChanged(powersource.AttrBatPercentRemaining); err != nil {
		t.Fatal(err)
	}
	if changes != 0 || reports != 0 {
		t.Fatalf("before the commit: %d changes, %d reports; want none", changes, reports)
	}
	if err := tx.MarkQuietChanged(powersource.AttrBatChargeLevel); !errors.Is(err, specserver.ErrNotReportable) {
		t.Errorf("Tx.MarkQuietChanged of an attribute without Q: %v", err)
	}
	tx.Commit()
	if changes != 1 || reports != 1 {
		t.Fatalf("after the commit: %d changes, %d reports; want 1, 1", changes, reports)
	}
}
