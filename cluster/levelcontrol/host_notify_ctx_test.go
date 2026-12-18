// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package levelcontrol_test

import (
	"context"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/cluster/levelcontrol"
	lvldef "thingfabric.dev/go-fabric/cluster/spec/levelcontrol"
	"thingfabric.dev/go-fabric/contract"
)

// cancelAwareHost is a level source that honours its caller's ctx, as a
// per-read provider may, and hands its notifications the ctx the test
// names.
type cancelAwareHost struct {
	*fakeHost
	cb func(context.Context)
}

func (h *cancelAwareHost) CurrentLevel(ctx context.Context) (uint8, bool) {
	if ctx.Err() != nil {
		return 0, false
	}
	return h.fakeHost.CurrentLevel(ctx)
}

func (h *cancelAwareHost) OnMatterValueChanged(cb func(context.Context)) func() {
	h.cb = cb
	return func() { h.cb = nil }
}

// TestCancelledHostNotificationKeepsCurrentLevel: a host notification is a
// host call (concept v15 invariant I) — its cancellation does not reach
// the server's read of CurrentLevel, so a notification under a cancelled
// ctx does not store CurrentLevel as unknown (review #811 HIGH-1).
func TestCancelledHostNotificationKeepsCurrentLevel(t *testing.T) {
	t.Parallel()
	host := &cancelAwareHost{fakeHost: observedHost()}
	srv := mustServer(levelcontrol.New(levelcontrol.PortConfig{Source: host}))
	var told int
	defer srv.OnAttributeChange(func(_ context.Context, c contract.Change) {
		if slices.Contains(c.Attributes, lvldef.AttrCurrentLevel) {
			told++
		}
	})()
	if host.cb == nil {
		t.Fatal("the server did not subscribe to the host's notifier")
	}
	if got := currentLevel(srv); got != uint8(128) {
		t.Fatalf("CurrentLevel %v before the notification, want 128", got)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	host.cb(ctx)
	if told != 0 {
		t.Errorf("a cancelled host notification reported %d CurrentLevel changes, want none", told)
	}
	if got := currentLevel(srv); got != uint8(128) {
		t.Errorf("a cancelled host notification moved CurrentLevel 128 -> %v", got)
	}
}
