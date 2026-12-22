// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"
	"log/slog"
	"net"
	"sync/atomic"
	"testing"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/groups"
)

// lockCheckingGroupHost is the Bridge as [groupHost], asserting on every
// callback that the reconciler does not hold its own lock.
type lockCheckingGroupHost struct {
	*Bridge
	t     *testing.T
	calls atomic.Int32
}

func (h *lockCheckingGroupHost) check(name string) {
	h.calls.Add(1)
	if !h.groups.lockFree() {
		h.t.Errorf("groupHost.%s called with the groups lock held", name)
	}
}

func (h *lockCheckingGroupHost) groupMemberships(ctx context.Context) ([]groups.Membership, error) {
	h.check("groupMemberships")
	return h.Bridge.groupMemberships(ctx)
}

func (h *lockCheckingGroupHost) clk() clock.Clock {
	h.check("clk")
	return h.Bridge.clk()
}

func (h *lockCheckingGroupHost) groupContext() context.Context {
	h.check("groupContext")
	return h.Bridge.groupContext()
}

func (h *lockCheckingGroupHost) groupLogger() *slog.Logger {
	h.check("groupLogger")
	return h.Bridge.groupLogger()
}

// TestGroupMembershipHostCallbacksOutsideItsLock: the reconciler calls
// back into the Bridge without its own lock held, and start, reconcile
// and stop complete while the Bridge's write lock is contended.
func TestGroupMembershipHostCallbacksOutsideItsLock(t *testing.T) {
	t.Parallel()
	b := newUnstartedBridge(t)
	port := &settableGroupPort{addresses: []net.IP{net.ParseIP("ff35:40:fd00::100:1")}}
	b.AttachGroupMessaging(port)
	h := &lockCheckingGroupHost{Bridge: b, t: t}
	member := &fakeMulticastMember{joined: map[string]bool{}}
	underWriterPressure(t, b, func() {
		b.groups.start(h, member)
		port.add(net.ParseIP("ff35:40:fd00::100:2"))
		b.groups.reconcile(h)
		if got := len(member.addresses()); got != 2 {
			t.Errorf("joined %d addresses, want 2", got)
		}
		b.groups.stop(h)
	})
	if got := len(member.addresses()); got != 0 {
		t.Errorf("%d addresses still joined after stop", got)
	}
	if h.calls.Load() == 0 {
		t.Fatal("the reconciler never called its host")
	}
}
