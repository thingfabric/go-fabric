// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/node/src/behavior/system/network/ServerGroupNetworking.ts (matter.js) — pin lifts are followed function by function.

package bridge

import (
	"context"
	"log/slog"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/groups"
	"thingfabric.dev/go-fabric/internal/netwatch"
	"thingfabric.dev/go-fabric/internal/outbox"
)

// groupMembership keeps the started socket's multicast memberships in line with
// the groups that have member endpoints, a state component of the Bridge (ADR
// 0005, amendment of 2026-12-11). Its fields are touched only in this file and
// its test-access file (TestBridgeComponentStateIsPrivate).
type groupMembership struct {
	// ports counts the GroupMessaging ports attached so far: a callback of
	// a port compares it to tell whether another took its place, as two
	// ports of a non-comparable type cannot be compared.
	ports atomic.Uint64

	// mu guards socket. It is a leaf lock, as [groupSocket]'s is.
	mu sync.Mutex
	// socket is the started socket with what it joined, nil while none is.
	socket *groupSocket
}

// attachPort counts a port attached and returns whether it is still the
// last one, for its callbacks.
func (g *groupMembership) attachPort() (current func() bool) {
	n := g.ports.Add(1)
	return func() bool { return g.ports.Load() == n }
}

// groupHost is what the reconciler calls back into; the Bridge implements
// it. The reconciler calls it without holding its own lock.
type groupHost interface {
	// groupMemberships lists the groups with member endpoints, from the
	// GroupMessaging port attached at the time of the call.
	groupMemberships(ctx context.Context) ([]groups.Membership, error)
	// groupContext is the context the port is read under: the bridge's run
	// ([Bridge.handlerContext]). It is read only while a socket is attached,
	// which start does after the run began and stop undoes before Stop
	// cancels it.
	groupContext() context.Context
	clk() clock.Clock
	groupLogger() *slog.Logger
	// groupInterfaces describes the host's interfaces that take a group
	// membership, for the comparison [netwatch.New] makes of them.
	groupInterfaces() map[string]string
}

// multicastMember is the socket side of a group membership —
// *udp.Listener in production.
type multicastMember interface {
	JoinGroup(group net.IP) error
	LeaveGroup(group net.IP) error
	// RejoinGroups extends the memberships to the interfaces there are now.
	RejoinGroups()
}

// groupJoinRetryInterval is how long a failed join waits before the next
// attempt. Mirrors matter.js ServerGroupNetworking JOIN_RETRY_INTERVAL.
const groupJoinRetryInterval = 30 * time.Second

// groupSocket is one started socket and the addresses it joined.
//
// Its passes run one at a time, on the goroutine that asked for the first of
// them ([outbox.Queue]). A request while one runs is left to that goroutine and
// returns at once: a port that calls back into the bridge from Memberships must
// not wait for the pass it is part of, and its change is applied before that
// pass's caller returns. matter.js serializes its runs the same way and has one
// follow every request that came meanwhile
// (packages/node/src/behavior/system/network/ServerGroupNetworking.ts:105-158 at
// 2fc8945be); there a caller can await the run.
type groupSocket struct {
	host   groupHost
	member multicastMember
	passes outbox.Queue
	// watch looks for interfaces that come and go while a group is wanted: a
	// membership holds on the interfaces there were when it was joined.
	watch *netwatch.Watcher

	// mu guards the fields below. It is held neither across a call into the
	// host (the GroupMessaging port, the clock, the logger) or the socket nor
	// with the Bridge's mu taken under it (ADR 0026 principle 6).
	mu sync.Mutex
	// asked says that a pass is queued which has not begun: it sees every
	// change made until it begins.
	asked   bool
	stopped bool
	// joined are the addresses joined, by their text; a pass alone writes it.
	joined map[string]net.IP
	// failing are the wanted addresses whose last join failed: a streak logs
	// at info once, its repeats at debug
	// (ServerGroupNetworking.ts:40-41, :137-141, :160-177). A pass alone uses it.
	failing map[string]bool
	// retry is the pass scheduled after a failed one, nil without one.
	retry clock.Timer
}

// reconcile has the started socket join the addresses of the groups with member
// endpoints and leave the others; without a socket it does nothing.
func (g *groupMembership) reconcile() {
	g.mu.Lock()
	s := g.socket
	g.mu.Unlock()
	if s != nil {
		s.reconcile()
	}
}

// start hands the reconciler the started socket, which joins the current
// memberships.
func (g *groupMembership) start(h groupHost, member multicastMember) {
	s := &groupSocket{host: h, member: member, joined: map[string]net.IP{}, failing: map[string]bool{}}
	s.watch = netwatch.New(h.clk, h.groupInterfaces, s.interfacesChanged)
	g.mu.Lock()
	g.socket = s
	g.mu.Unlock()
	s.reconcile()
}

// stop detaches the socket and leaves every address it joined, before the
// socket closes, as matter.js does
// (packages/node/src/behavior/system/network/ServerGroupNetworking.ts:233-247 at
// 2fc8945be).
func (g *groupMembership) stop() {
	g.mu.Lock()
	s := g.socket
	g.socket = nil
	g.mu.Unlock()
	if s != nil {
		s.leaveAll()
	}
}

// joinedAddresses returns the addresses currently joined (tests).
func (g *groupMembership) joinedAddresses() []string {
	g.mu.Lock()
	s := g.socket
	g.mu.Unlock()
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, 0, len(s.joined))
	for address := range s.joined {
		out = append(out, address)
	}
	return out
}

func (s *groupSocket) reconcile() {
	s.mu.Lock()
	if !s.asked {
		s.asked = true
		s.passes.Add(s.pass)
	}
	s.mu.Unlock()
	s.passes.Deliver(false)
}

// interfacesChanged has the socket hold its groups on the interfaces there are
// now. It runs in turn with the passes, and not after the last of them.
func (s *groupSocket) interfacesChanged(names []string) {
	s.host.groupLogger().Debug("matter.groups.interfaces_changed", slog.Any("interfaces", names))
	s.passes.Add(s.member.RejoinGroups)
	s.passes.Deliver(false)
}

// pass is one comparison of what is joined with what the port wants, and a retry
// scheduled when the port could not be read or a join failed.
func (s *groupSocket) pass() {
	s.mu.Lock()
	s.asked = false
	s.mu.Unlock()
	if s.applyWanted() {
		return
	}
	retry := s.host.clk().AfterFunc(groupJoinRetryInterval, func() {
		s.mu.Lock()
		s.retry = nil
		s.mu.Unlock()
		s.reconcile()
	})
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped || s.asked || s.retry != nil {
		retry.Stop() // no pass follows a stop; else one is queued or scheduled
		return
	}
	s.retry = retry
}

// applyWanted leaves the addresses no group uses any more, joins the missing
// ones and reports whether nothing is left to retry. Two fabrics whose groups
// share an address join it once.
func (s *groupSocket) applyWanted() (settled bool) {
	ctx, cancel := clock.WithTimeout(s.host.groupContext(), s.host.clk(), 5*time.Second)
	defer cancel()
	log := s.host.groupLogger()
	memberships, err := s.host.groupMemberships(ctx)
	if err != nil {
		log.WarnContext(ctx, "matter.groups.memberships", slog.Any("err", err))
		return false
	}
	wanted := make(map[string]net.IP, len(memberships))
	for _, m := range memberships {
		wanted[m.Address.String()] = m.Address
	}
	// Before the joins: an interface that comes up between them and the first
	// look at the interfaces would count as one that was there.
	if len(wanted) > 0 {
		s.watch.Start()
	} else {
		s.watch.Stop()
	}
	for address := range s.failing {
		if wanted[address] == nil {
			delete(s.failing, address)
		}
	}
	for address, ip := range s.joined {
		if wanted[address] != nil {
			continue
		}
		if err := s.member.LeaveGroup(ip); err != nil {
			log.WarnContext(ctx, "matter.groups.leave", slog.String("address", address), slog.Any("err", err))
			continue
		}
		s.mu.Lock()
		delete(s.joined, address)
		s.mu.Unlock()
		log.DebugContext(ctx, "matter.groups.left", slog.String("address", address))
	}
	settled = true
	for address, ip := range wanted {
		if s.joined[address] != nil {
			continue
		}
		if err := s.member.JoinGroup(ip); err != nil {
			level := slog.LevelInfo
			if s.failing[address] {
				level = slog.LevelDebug
			}
			s.failing[address], settled = true, false
			log.Log(ctx, level, "matter.groups.join_failed",
				slog.String("address", address), slog.Any("err", err),
				slog.Duration("retry_in", groupJoinRetryInterval))
			continue
		}
		delete(s.failing, address)
		s.mu.Lock()
		s.joined[address] = ip
		s.mu.Unlock()
		log.DebugContext(ctx, "matter.groups.joined", slog.String("address", address))
	}
	return settled
}

// leaveAll ends the passes — the one in progress finishes first — and leaves
// every address.
func (s *groupSocket) leaveAll() {
	s.mu.Lock()
	s.stopped = true
	if s.retry != nil {
		s.retry.Stop()
		s.retry = nil
	}
	s.mu.Unlock()
	<-s.passes.Close()
	s.watch.Stop()
	for address, ip := range s.joined {
		if err := s.member.LeaveGroup(ip); err != nil {
			s.host.groupLogger().Debug("matter.groups.leave_on_stop", slog.String("address", address), slog.Any("err", err))
		}
	}
}
