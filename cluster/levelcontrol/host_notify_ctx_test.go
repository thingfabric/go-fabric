// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package levelcontrol_test

import (
	"context"
	"slices"
	"testing"
	"testing/synctest"
	"time"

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

// TestCancelledDeviceNotificationPaysTheOwedOff: the device's notification
// is a host call too — a NativeSource that owes a switch-off pays it when
// the device reports the minimum under a cancelled ctx, not only at the
// ramp's deadline (review #811 HIGH-1, Fable's second site).
func TestCancelledDeviceNotificationPaysTheOwedOff(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
		srv, d := nativeServer(200, true, true, levelcontrol.NativeConfig{})
		d.mu.Lock()
		d.honourCtx = true
		d.mu.Unlock()
		if _, err := srv.MatterInvoke(ctx, lvldef.CmdMoveToLevelWithOnOff,
			lvldef.MoveToLevelWithOnOffRequest{Level: 1, TransitionTime: nullable(u16(100))}); err != nil {
			t.Fatal(err)
		}
		wantLog(t, d, "ramp 1 10s false")
		sleep(time.Second)
		d.mu.Lock()
		d.level, d.known = 1, true // the device got there early
		cbs := slices.Clone(d.raw)
		d.mu.Unlock()
		cancelled, cancel := context.WithCancel(context.Background())
		cancel()
		for _, cb := range cbs {
			cb(cancelled)
		}
		synctest.Wait()
		if d.OnOff() {
			t.Error("a cancelled device notification at the minimum left the owed switch-off unpaid")
		}
	})
}
