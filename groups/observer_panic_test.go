// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package groups

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/datatype"
)

// TestAPanickingObserverStopsNobody: a panic of one observer of a change is
// logged; the change stands, the mutation returns and the others are told —
// under the change's context, which a request's end no longer cancels.
func TestAPanickingObserverStopsNobody(t *testing.T) {
	t.Parallel()
	var logged bytes.Buffer
	m, _ := newTestManager(t)
	m.logger = slog.New(slog.NewTextHandler(&logged, nil))
	var memberships, tables, groupcast int
	m.OnMembershipChanged(func() { panic("a host's observer") })
	m.OnMembershipChanged(func() { memberships++ })
	m.OnGroupTableChanged(func(datatype.FabricIndex) { panic("a host's observer") })
	m.OnGroupTableChanged(func(datatype.FabricIndex) { tables++ })
	ctx, cancel := context.WithCancel(t.Context())
	m.OnGroupcastChanged(func(context.Context, datatype.FabricIndex) { cancel(); panic("a host's observer") })
	m.OnGroupcastChanged(func(ctx context.Context, _ datatype.FabricIndex) {
		if ctx.Err() == nil {
			groupcast++
		}
	})
	if err := m.AddEndpointForGroup(ctx, 1, 0x0101, 1, nil); err != nil {
		t.Fatal(err)
	}
	if memberships != 1 || tables != 1 || groupcast != 1 {
		t.Errorf("told %d, %d, %d times, want once each", memberships, tables, groupcast)
	}
	if n := strings.Count(logged.String(), "groups.observer_panic"); n != 3 {
		t.Errorf("%d panics logged, want 3", n)
	}
}
