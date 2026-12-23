// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package core

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/datatype"
)

// panickingConnector fails a query by panicking.
type panickingConnector struct{}

func (panickingConnector) ConnectOTAProvider(context.Context, datatype.FabricIndex, datatype.NodeID) (OTAProviderSession, error) {
	panic("connector panics")
}

// TestOTARequestor_QueryRunningClearedOnPanic: a query that panics still
// clears queryRunning, so the next timer queries again — matter.js clears
// it in a finally block (OtaSoftwareUpdateRequestorServer.ts:585-590 at
// effbe2151).
func TestOTARequestor_QueryRunningClearedOnPanic(t *testing.T) {
	t.Parallel()
	h := newOtaHarness(t, func(c *OTARequestorConfig) { c.Connector = panickingConnector{} })
	h.addActive(t)
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("the query did not panic")
			}
		}()
		h.r.performUpdateQuery(context.Background())
	}()
	h.r.mu.Lock()
	running := h.r.queryRunning
	h.r.mu.Unlock()
	if running {
		t.Fatal("queryRunning is still set after the query panicked")
	}
}
