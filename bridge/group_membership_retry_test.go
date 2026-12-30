// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"
	"errors"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/groups"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/mdns"
)

// failFirstReadPort fails its first Memberships read.
type failFirstReadPort struct {
	settableGroupPort
	reads atomic.Int32
}

func (p *failFirstReadPort) Memberships(ctx context.Context) ([]groups.Membership, error) {
	if p.reads.Add(1) == 1 {
		return nil, errors.New("store down")
	}
	return p.settableGroupPort.Memberships(ctx)
}

// TestGroupMembershipReadFailureIsRetried: a reconcile that cannot read the
// memberships runs again after the join's retry interval; the group was not
// received until another membership change before.
func TestGroupMembershipReadFailureIsRetried(t *testing.T) {
	t.Parallel()
	clk := clocktest.New(time.UnixMilli(1_700_000_000_000))
	b, err := New(wbEmptySnapshotter, mdns.NewNoop(), Config{Version: versiontest.Profile(), Listen: "127.0.0.1:0", Clock: clk}, nil)
	if err != nil {
		t.Fatal(err)
	}
	port := &failFirstReadPort{settableGroupPort: settableGroupPort{addresses: []net.IP{net.ParseIP("ff35:40:fd00::100:1")}}}
	b.AttachGroupMessaging(port)
	member := &fakeMulticastMember{joined: map[string]bool{}}
	b.startGroupNetworking(member)
	defer b.stopGroupNetworking()
	if got := len(member.addresses()); got != 0 {
		t.Fatalf("joined %d addresses from a failed read", got)
	}
	clk.Advance(groupJoinRetryInterval)
	if got := len(member.addresses()); got != 1 {
		t.Fatalf("joined %d addresses after the retry interval, want 1", got)
	}
}

// nonComparablePort is a port of a type Go cannot compare.
type nonComparablePort struct {
	noopGroupMessaging
	changed *[]func()
	_       []int
}

func (p nonComparablePort) OnMembershipChanged(fn func()) { *p.changed = append(*p.changed, fn) }

// TestGroupMessagingPortOfANonComparableType: a port held by value whose
// type has no equality is told apart from its successor without panicking.
func TestGroupMessagingPortOfANonComparableType(t *testing.T) {
	t.Parallel()
	b := newUnstartedBridge(t)
	var changed []func()
	b.AttachGroupMessaging(nonComparablePort{changed: &changed})
	b.AttachGroupMessaging(nonComparablePort{changed: &changed})
	for _, fn := range changed {
		fn()
	}
	if len(changed) != 2 {
		t.Fatalf("%d callbacks registered, want 2", len(changed))
	}
}
