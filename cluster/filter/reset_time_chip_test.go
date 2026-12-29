// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2023-2025 Project CHIP Authors, Apache-2.0.

package filter_test

import (
	"context"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/cluster/filter"
	hepa "thingfabric.dev/go-fabric/cluster/spec/hepafiltermonitoring"
)

// TestResetConditionStampsLastChangedTime: ResetCondition sets a served
// LastChangedTime to the time of the reset, as connectedhomeip's
// OnResetCondition does (ResourceMonitoringCluster.cpp:372-382 at 043d5633)
// — in seconds since the Matter epoch, where chip stores Unix seconds; a
// server without the attribute keeps none.
func TestResetConditionStampsLastChangedTime(t *testing.T) {
	t.Parallel()
	clk := clocktest.New(time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC))
	srv, err := filter.NewHepaFilterMonitoring(filter.Config{
		Version:  versiontest.Profile(),
		Features: hepa.FeatureCondition, Attributes: []datatype.AttributeID{hepa.AttrLastChangedTime}, Commands: []datatype.CommandID{hepa.CmdResetCondition},
		Resetter: &host{}, Clock: clk, Initial: filter.State{LastChangedTime: u32(5)},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), hepa.CmdResetCondition, nil); err != nil {
		t.Fatal(err)
	}
	want := uint32(clk.Now().Unix() - 946684800)
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), hepa.AttrLastChangedTime); v != want {
		t.Errorf("LastChangedTime %v after the reset, want %d", v, want)
	}
	if st := srv.State(); st.LastChangedTime == nil || *st.LastChangedTime != want {
		t.Errorf("State().LastChangedTime %v, want %d", st.LastChangedTime, want)
	}
}
