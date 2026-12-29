// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package filter_test

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/contract"

	"thingfabric.dev/go-fabric/cluster/filter"
	hepa "thingfabric.dev/go-fabric/cluster/spec/hepafiltermonitoring"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/paritytest"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestSetAttributesIsOneCommit: one host set of Condition and
// ChangeIndication is one commit.
func TestSetAttributesIsOneCommit(t *testing.T) {
	t.Parallel()
	srv, err := filter.NewHepaFilterMonitoring(filter.Config{
		Version:  versiontest.Profile(),
		Features: hepa.FeatureCondition | hepa.FeatureWarning, DegradationDirection: hepa.DegradationDirectionDown,
	})
	if err != nil {
		t.Fatal(err)
	}
	cond, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), hepa.AttrCondition)
	next := uint8(50)
	if cond == next {
		next = 40
	}
	paritytest.SetIsOneCommit(t, "*filter.Server", srv, map[datatype.AttributeID]any{
		hepa.AttrCondition: next, hepa.AttrChangeIndication: uint8(hepa.ChangeIndicationWarning),
	})
}
