// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"
	"log/slog"
	"maps"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/groups"
)

// groupMembership is the multicast-membership reconciler, a state
// component of the Bridge (ADR 0005, amendment of 2026-12-11): it keeps
// the socket's group memberships in line with the groups that have member
// endpoints. Its fields are touched only in this file and its test-access
// file (TestBridgeComponentStateIsPrivate).
//
// mu guards every field below. It is a leaf lock: it is never held across
// a call into the host (the GroupMessaging port, the clock, the logger) or
// the socket, and the Bridge's mu is never taken under it.
type groupMembership struct {
	// ports counts the GroupMessaging ports attached so far: a callback of
	// a port compares it to tell whether another took its place, as two
	// ports of a non-comparable type cannot be compared.
	ports atomic.Uint64

	mu sync.Mutex
	// member is the started socket; joined the addresses joined.
	member multicastMember
	joined map[string]net.IP
	// reconcileRequested asks the run in progress, or the next, to
	// reconcile again; reconciling is closed when the run in progress
	// returns, nil while none runs.
	reconcileRequested bool
	reconciling        chan struct{}
	// settledHook, when set (tests only), runs after a reconcile run has
	// settled and given up its claim — the gap in which a request once
	// got lost.
	settledHook func()
	// joinFailed are the wanted addresses whose last join failed: a
	// failure streak logs at info once, its repeats at debug. joinRetry
	// is the pending retry after a failed join.
	joinFailed map[string]struct{}
	joinRetry  clock.Timer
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
	// groupContext is the context a reconcile run reads the port under:
	// the bridge's run ([Bridge.handlerContext]). A run reads only while
	// a socket is attached, which start does after the run began and
	// stop undoes before Stop cancels it.
	groupContext() context.Context
	clk() clock.Clock
	groupLogger() *slog.Logger
}

// multicastMember is the socket side of a group membership —
// *udp.Listener in production.
type multicastMember interface {
	JoinGroup(group net.IP) error
	LeaveGroup(group net.IP) error
}

// groupJoinRetryInterval is how long a failed join waits before the next
// attempt. Mirrors matter.js ServerGroupNetworking JOIN_RETRY_INTERVAL.
const groupJoinRetryInterval = 30 * time.Second

// reconcileGroupMemberships brings the socket's multicast memberships in
// line with the groups that have member endpoints: it leaves addresses no
// group uses any more and joins the missing ones, and schedules a retry
// when a join failed. An address stays joined while any fabric's group
// uses it.
//
// Runs serialized, and holds the component lock only to take its snapshot and to
// commit what the network did — never across the port
// (GroupMessaging.Memberships) or the socket (JoinGroup, LeaveGroup;
// ADR 0026 principle 6, review #112). A request while a run is active
// marks the run to repeat and returns at once, so a port that calls back
// into the bridge during Memberships — whose change fires
// OnMembershipChanged, which lands here — does not deadlock, and its
// change is applied by the run in progress before that run returns.
// The run decides "settled" and gives up its claim (reconciling)
// in one critical section, so a request after that decision starts a
// run of its own instead of trusting one that is about to return.
// Mirrors matter.js packages/node/src/behavior/system/network/
// ServerGroupNetworking.ts:105-158 at effbe2151 (#reconcile sets
// #reconcileRequested and starts one run; #reconcileUntilSettled repeats
// while it is set). Two differences: matter.js's #reconcile returns the
// run's promise, so an observer can await it (:113, :210, :214), while a
// Go caller that finds a run in progress returns at once — a caller
// re-entering from the port must not wait for the run it is part of;
// and a run that stop overtakes finishes its pass on the detached socket
// and then returns, where matter.js stops joining once it is closed
// (:148) — stop waits for that run and leaves every address it joined.
//
// A failed join logs at info the first time and at debug while the same
// address keeps failing; the streak ends when the join succeeds or the
// address is no longer wanted, so the next failure logs at info again.
// Mirrors matter.js ServerGroupNetworking.ts:40-41 (#failedJoins),
// :137-141 (an address no longer wanted leaves the set) and :160-177
// (#join: info on the first failure, debug on its repeats, the set
// cleared on success).
func (g *groupMembership) reconcile(h groupHost) {
	g.mu.Lock()
	g.reconcileRequested = true
	if g.reconciling != nil {
		g.mu.Unlock()
		return // the run in progress repeats
	}
	done := make(chan struct{})
	g.reconciling = done
	g.mu.Unlock()
	settled := false
	defer func() {
		if settled {
			return
		}
		// A panic in the port or the socket: give up the claim so the
		// next request and stop do not wait for this run.
		g.mu.Lock()
		g.reconciling = nil
		g.mu.Unlock()
		close(done)
	}()
	failed := false
	for {
		g.mu.Lock()
		member := g.member
		if !g.reconcileRequested || member == nil {
			// Settled, or not started (Start reconciles once the socket
			// exists) or stopped.
			if failed && member != nil && g.joinRetry == nil {
				g.joinRetry = h.clk().AfterFunc(groupJoinRetryInterval, func() {
					g.mu.Lock()
					g.joinRetry = nil
					g.mu.Unlock()
					g.reconcile(h)
				})
			}
			// Settled and unclaimed in the same critical section: a
			// request after the check starts its own run (review B-2).
			g.reconciling = nil
			settled = true
			hook := g.settledHook
			g.mu.Unlock()
			close(done)
			if hook != nil {
				hook()
			}
			return
		}
		g.reconcileRequested = false
		joined := maps.Clone(g.joined)
		g.mu.Unlock()
		failed = g.reconcileOnce(h, member, joined)
	}
}

// reconcileGroupMembershipsOnce is one run of
// [groupMembership.reconcile] against member, the socket, and
// joined, the addresses joined when the run began. It reads the wanted
// addresses from the port and calls the socket with the component lock released,
// and commits each outcome under it. It reports whether the read or a
// join failed, which the caller retries.
func (g *groupMembership) reconcileOnce(h groupHost, member multicastMember, joined map[string]net.IP) bool {
	ctx, cancel := clock.WithTimeout(h.groupContext(), h.clk(), 5*time.Second)
	defer cancel()
	memberships, err := h.groupMemberships(ctx)
	if err != nil {
		h.groupLogger().WarnContext(ctx, "matter.groups.memberships", slog.Any("err", err))
		return true // retried as a failed join is
	}
	wanted := make(map[string]net.IP, len(memberships))
	for _, m := range memberships {
		wanted[m.Address.String()] = m.Address
	}
	g.mu.Lock()
	for key := range g.joinFailed {
		if _, ok := wanted[key]; !ok {
			delete(g.joinFailed, key)
		}
	}
	g.mu.Unlock()
	for key, addr := range joined {
		if _, ok := wanted[key]; ok {
			continue
		}
		if err := member.LeaveGroup(addr); err != nil {
			h.groupLogger().WarnContext(ctx, "matter.groups.leave", slog.String("address", key), slog.Any("err", err))
			continue
		}
		g.mu.Lock()
		delete(g.joined, key)
		g.mu.Unlock()
		h.groupLogger().DebugContext(ctx, "matter.groups.left", slog.String("address", key))
	}
	failed := false
	for key, addr := range wanted {
		if _, ok := joined[key]; ok {
			continue
		}
		if err := member.JoinGroup(addr); err != nil {
			failed = true
			level := slog.LevelInfo
			g.mu.Lock()
			if _, streak := g.joinFailed[key]; streak {
				level = slog.LevelDebug
			}
			if g.joinFailed == nil {
				g.joinFailed = make(map[string]struct{})
			}
			g.joinFailed[key] = struct{}{}
			g.mu.Unlock()
			h.groupLogger().Log(ctx, level, "matter.groups.join_failed",
				slog.String("address", key), slog.Any("err", err),
				slog.Duration("retry_in", groupJoinRetryInterval))
			continue
		}
		g.mu.Lock()
		delete(g.joinFailed, key)
		if g.joined == nil {
			g.joined = make(map[string]net.IP)
		}
		g.joined[key] = addr
		g.mu.Unlock()
		h.groupLogger().DebugContext(ctx, "matter.groups.joined", slog.String("address", key))
	}
	return failed
}

// startGroupNetworking hands the started socket to the reconciler and
// joins the current memberships.
func (g *groupMembership) start(h groupHost, member multicastMember) {
	g.mu.Lock()
	g.member = member
	g.mu.Unlock()
	g.reconcile(h)
}

// stopGroupNetworking leaves every joined address and detaches the
// socket. Mirrors ServerGroupNetworking.close (:233-247): a socket left
// with active memberships can hang on close. The socket is detached, then
// a run in progress is waited for (`await this.#reconciling`), and the
// joined set is taken under the component lock; the leaves — calls on the network
// — run after it is released (ADR 0026 P6: snapshot, release, call).
func (g *groupMembership) stop(h groupHost) {
	g.mu.Lock()
	if g.joinRetry != nil {
		g.joinRetry.Stop()
		g.joinRetry = nil
	}
	member, running := g.member, g.reconciling
	g.member = nil
	g.mu.Unlock()
	if running != nil {
		<-running
	}
	g.mu.Lock()
	joined := g.joined
	g.joined = nil
	g.joinFailed = nil
	g.mu.Unlock()
	if member == nil {
		return
	}
	for key, addr := range joined {
		if err := member.LeaveGroup(addr); err != nil {
			h.groupLogger().Debug("matter.groups.leave_on_stop", slog.String("address", key), slog.Any("err", err))
		}
	}
}

// joinedGroupAddresses returns the addresses currently joined (tests).
func (g *groupMembership) joinedAddresses() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := make([]string, 0, len(g.joined))
	for k := range g.joined {
		out = append(out, k)
	}
	return out
}
