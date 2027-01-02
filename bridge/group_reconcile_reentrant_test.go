// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridge

import (
	"context"
	"net"
	"slices"
	"sync"
	"sync/atomic"
	"testing"

	"thingfabric.dev/go-fabric/groups"
)

// reentrantGroupPort is a GroupMessaging whose Memberships calls back into
// the bridge: on its first call it adds a second address and fires the
// membership-changed callback, as a groups.Manager whose change lands
// while the bridge reads it does, and it reads the bridge's joined set.
type reentrantGroupPort struct {
	noopGroupMessaging
	b *Bridge

	mu        sync.Mutex
	addresses []net.IP
	changed   func()
	calls     int
}

func (p *reentrantGroupPort) OnMembershipChanged(fn func()) {
	p.mu.Lock()
	p.changed = fn
	p.mu.Unlock()
}

func (p *reentrantGroupPort) Memberships(context.Context) ([]groups.Membership, error) {
	p.mu.Lock()
	p.calls++
	first := p.calls == 1
	if first {
		p.addresses = append(p.addresses, net.ParseIP("ff35:40:fd00::100:2"))
	}
	out := make([]groups.Membership, 0, len(p.addresses))
	for _, a := range p.addresses {
		out = append(out, groups.Membership{FabricIndex: 1, Address: a})
	}
	changed := p.changed
	p.mu.Unlock()
	_ = p.b.joinedGroupAddresses() // takes the groups lock: must not be held here
	if first && changed != nil {
		changed() // re-enters reconcileGroupMemberships
	}
	return out, nil
}

// lockProbingMember is a multicastMember that takes the bridge's groups
// lock on every call, so a reconcile that held it across the socket
// deadlocks.
type lockProbingMember struct {
	b      *Bridge
	mu     sync.Mutex
	joined []string
}

func (m *lockProbingMember) JoinGroup(group net.IP) error {
	_ = m.b.joinedGroupAddresses()
	m.mu.Lock()
	m.joined = append(m.joined, group.String())
	m.mu.Unlock()
	return nil
}

func (m *lockProbingMember) RejoinGroups() {}

func (m *lockProbingMember) LeaveGroup(net.IP) error {
	_ = m.b.joinedGroupAddresses()
	return nil
}

// TestGroupReconcileReentrantPortDoesNotDeadlock: the reconciler holds the
// groups lock only for its snapshot and its commit — a port that calls back
// into the bridge during Memberships, and a socket whose Join reads the
// bridge's state, do not deadlock — and the change the port announced while
// it was read is applied before the run returns (matter.js
// ServerGroupNetworking.ts:105-158, #reconcileRequested). Concurrent
// requests from several goroutines run serialized; -race checks the state
// they share.
func TestGroupReconcileReentrantPortDoesNotDeadlock(t *testing.T) {
	t.Parallel()
	b := newUnstartedBridge(t)
	port := &reentrantGroupPort{b: b, addresses: []net.IP{net.ParseIP("ff35:40:fd00::100:1")}}
	b.AttachGroupMessaging(port)
	member := &lockProbingMember{b: b}

	// A reconcile that held the groups lock across the port or the socket
	// deadlocks here, and the test fails on the go test timeout.
	b.startGroupNetworking(member)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(b.reconcileGroupMemberships)
	}
	wg.Wait()

	got := b.joinedGroupAddresses()
	slices.Sort(got)
	want := []string{"ff35:40:fd00::100:1", "ff35:40:fd00::100:2"}
	if !slices.Equal(got, want) {
		t.Fatalf("joined %v, want %v (the re-entrant change applied by the run in progress)", got, want)
	}
	member.mu.Lock()
	joins := len(member.joined)
	member.mu.Unlock()
	if joins != 2 {
		t.Errorf("%d joins on the socket, want 2: every address joined once, no two runs at once", joins)
	}
	b.stopGroupNetworking()
	if left := b.joinedGroupAddresses(); len(left) != 0 {
		t.Errorf("joined after stop: %v, want none", left)
	}
}

// settableGroupPort is a GroupMessaging whose wanted addresses the test
// sets.
type settableGroupPort struct {
	noopGroupMessaging
	mu        sync.Mutex
	addresses []net.IP
}

func (p *settableGroupPort) add(a net.IP) {
	p.mu.Lock()
	p.addresses = append(p.addresses, a)
	p.mu.Unlock()
}

func (p *settableGroupPort) Memberships(context.Context) ([]groups.Membership, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]groups.Membership, 0, len(p.addresses))
	for _, a := range p.addresses {
		out = append(out, groups.Membership{FabricIndex: 1, Address: a})
	}
	return out, nil
}

// TestGroupReconcileRequestDuringTheLastJoinIsNotLost: a request that arrives
// when a pass has read the port already is not taken for one that pass covers;
// a pass of its own follows before the first caller returns.
func TestGroupReconcileRequestDuringTheLastJoinIsNotLost(t *testing.T) {
	t.Parallel()
	b := newUnstartedBridge(t)
	port := &settableGroupPort{addresses: []net.IP{net.ParseIP("ff35:40:fd00::100:1")}}
	b.AttachGroupMessaging(port)
	member := &askingMember{lockProbingMember: lockProbingMember{b: b}}
	member.ask = sync.OnceFunc(func() {
		port.add(net.ParseIP("ff35:40:fd00::100:2"))
		var other sync.WaitGroup
		other.Go(b.reconcileGroupMemberships) // returns at once: a pass runs
		other.Wait()
	})
	b.startGroupNetworking(member)

	got := b.joinedGroupAddresses()
	slices.Sort(got)
	want := []string{"ff35:40:fd00::100:1", "ff35:40:fd00::100:2"}
	if !slices.Equal(got, want) {
		t.Fatalf("joined %v, want %v (the request during the pass was lost)", got, want)
	}
	b.stopGroupNetworking()
}

// askingMember is a socket whose joins ask for another pass.
type askingMember struct {
	lockProbingMember
	ask func()
}

func (m *askingMember) JoinGroup(group net.IP) error {
	m.ask()
	return m.lockProbingMember.JoinGroup(group)
}

// panickingPort panics when it is read the first time.
type panickingPort struct {
	settableGroupPort
	reads atomic.Int32
}

func (p *panickingPort) Memberships(ctx context.Context) ([]groups.Membership, error) {
	if p.reads.Add(1) == 1 {
		panic("the host's port")
	}
	return p.settableGroupPort.Memberships(ctx)
}

// TestAPanicInThePortEndsOnePass: the next request runs a pass of its own, and
// stop waits for none.
func TestAPanicInThePortEndsOnePass(t *testing.T) {
	t.Parallel()
	b := newUnstartedBridge(t)
	b.AttachGroupMessaging(&panickingPort{settableGroupPort: settableGroupPort{addresses: []net.IP{net.ParseIP("ff35:40:fd00::100:1")}}})
	func() {
		defer func() { _ = recover() }()
		b.startGroupNetworking(&lockProbingMember{b: b})
	}()
	b.reconcileGroupMemberships()
	if got := b.joinedGroupAddresses(); len(got) != 1 {
		t.Errorf("joined %v after the panic, want the address", got)
	}
	b.stopGroupNetworking()
}
