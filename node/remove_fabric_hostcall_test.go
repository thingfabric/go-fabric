// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node_test

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/bridge/bridgetest"
	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/sessionturn"
)

// TestHostRemoveFabricTakesNoShareInARequest: Node.RemoveFabric is a host
// call (concept v15 K1) — a ctx a host got from a request's observer,
// carrying that request's invoking session, after-response hook and
// session turn, does not spare the session, defer the fabric's session
// close to that response or release the turn (review #811 Fable M1).
func TestHostRemoveFabricTakesNoShareInARequest(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	n := newNode(t, minimalConfig(openDB(t, filepath.Join(t.TempDir(), "node.db"))))
	if err := n.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	c := bridgetest.Dial(t, n.Bridge().LocalAddr(), commissionerOptions())
	if _, err := c.Commission(ctx); err != nil {
		t.Fatalf("Commission: %v", err)
	}
	fi := c.FabricIndex()
	var sid datatype.SessionID
	for _, s := range n.Sessions().Sessions() {
		if s.FabricIndex == fi && !s.IsPASE {
			sid = s.SessionID
		}
	}
	if sid == 0 {
		t.Fatal("no CASE session on the commissioned fabric")
	}

	after := &im.AfterResponse{}
	released := false
	reqCtx := im.WithAfterResponse(core.WithInvokeSessionID(ctx, sid), after)
	reqCtx = sessionturn.With(reqCtx, func() { released = true })
	if err := n.RemoveFabric(reqCtx, fi); err != nil {
		t.Fatalf("RemoveFabric: %v", err)
	}
	for _, s := range n.Sessions().Sessions() {
		if s.FabricIndex == fi {
			t.Errorf("session %d of the removed fabric %d is still open: the close waited for the request's response", s.SessionID, fi)
		}
	}
	if released {
		t.Error("the host's RemoveFabric released the request's session turn")
	}
	after.Run()
}
