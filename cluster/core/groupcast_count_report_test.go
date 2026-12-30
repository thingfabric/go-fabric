// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core_test

import (
	"context"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/cluster/core"
	groupcastdef "thingfabric.dev/go-fabric/cluster/spec/groupcast"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestGroupcastReportsTheAddressCount: a membership change is told with
// UsedMcastAddrCount among the attributes a subscription compares, at Matter
// 1.7 too, whose definition no longer calls the count fixed.
func TestGroupcastReportsTheAddressCount(t *testing.T) {
	t.Parallel()
	for _, line := range []string{versiontest.Current, "1.7"} {
		f := newGCFixtureWith(t, 1, func(c *core.GroupcastConfig) { c.Version = versiontest.Of(line) })
		if !slices.Contains(f.gc.MatterDescribe().Reportable, datatype.AttributeID(groupcastdef.AttrUsedMcastAddrCount)) {
			t.Errorf("Matter %s: UsedMcastAddrCount is not reported", line)
		}
		count := func() uint16 {
			t.Helper()
			v, _ := f.gc.MatterRead(contract.WithSubject(t.Context(), contract.InternalSubject()), groupcastdef.AttrUsedMcastAddrCount)
			n, ok := v.(uint16)
			if !ok {
				t.Fatalf("Matter %s: UsedMcastAddrCount = %v", line, v)
			}
			return n
		}
		var told []uint16
		f.gc.OnMatterValueChanged(func(context.Context) { told = append(told, count()) })
		f.join(as(1, 5), t, groupcastdef.JoinGroupRequest{GroupId: 1, Endpoints: []datatype.EndpointNumber{3}, KeySetId: 1, Key: &testKey})
		if count() != 1 || !slices.Contains(told, 1) {
			t.Errorf("Matter %s: after a join the count is %d, told %v, want 1", line, count(), told)
		}
	}
}
