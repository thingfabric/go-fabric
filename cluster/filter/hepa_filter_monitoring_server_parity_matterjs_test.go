// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// A port of matter.js packages/node/test/behaviors/hepa-filter-monitoring/HepaFilterMonitoringServerTest.ts
// at 2fc8945be: "properly types state" and "rejects a condition above 100
// percent"; the construction cases are TestParityMatterJS_FilterServers.
//
// matter.js adds an AirPurifierDevice with
// HepaFilterMonitoringServer.with("Condition") and writes the condition
// inside an act; the Go form is the server built with the Condition
// feature and its host-side SetState. matter.js's refusal is a
// ConstraintError, the cause of the first error in the
// MatterAggregateError that adding the endpoint throws; the Go refusal is
// the construction's ErrInvalidValue (Condition is a percent).
package filter_test

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/filter"
	hepa "thingfabric.dev/go-fabric/cluster/spec/hepafiltermonitoring"
)

func conditionConfig(condition uint8) filter.Config {
	return filter.Config{
		Version:              versiontest.Profile(),
		Features:             hepa.FeatureCondition,
		DegradationDirection: hepa.DegradationDirectionDown,
		Initial:              filter.State{Condition: condition, ChangeIndication: hepa.ChangeIndicationOk},
	}
}

// TestHepaFilterMonitoringServerParityMatterJS ports "properly types
// state" of the describe "HepaFilterMonitoringServer"
// (HepaFilterMonitoringServerTest.ts:15-64) and "rejects a condition above
// 100 percent" of "HepaFilterMonitoringServer condition"
// (HepaFilterMonitoringServerTest.ts:66-94).
func TestHepaFilterMonitoringServerParityMatterJS(t *testing.T) {
	t.Parallel()

	// "properly types state", HepaFilterMonitoringServerTest.ts:47-63.
	t.Run("properly types state", func(t *testing.T) {
		t.Parallel()
		srv, err := filter.NewHepaFilterMonitoring(conditionConfig(100))
		if err != nil {
			t.Fatal(err)
		}
		st := srv.State()
		st.Condition = 50
		if err := srv.SetState(context.Background(), st); err != nil {
			t.Fatal(err)
		}
		if got := srv.State().Condition; got != 50 {
			t.Errorf("condition %d, want 50", got)
		}
		if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), hepa.AttrCondition); v != uint8(50) {
			t.Errorf("Condition reads %v, want 50", v)
		}
	})

	// "rejects a condition above 100 percent", HepaFilterMonitoringServerTest.ts:83-93.
	t.Run("rejects a condition above 100 percent", func(t *testing.T) {
		t.Parallel()
		if _, err := filter.NewHepaFilterMonitoring(conditionConfig(101)); !errors.Is(err, filter.ErrInvalidValue) {
			t.Fatalf("condition 101: %v, want ErrInvalidValue", err)
		}
	})
}
