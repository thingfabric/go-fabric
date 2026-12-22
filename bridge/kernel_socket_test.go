// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"net"
	"net/netip"
	"testing"
	"time"
)

// The kernel-socket tests (#654, decision 6). A test whose socket is the
// subject — a TCP connection, the port the bridge binds, real multicast —
// stays on kernel sockets, where no bubble holds its reads and its clock
// is the machine's. Three rules keep such a test from failing for the
// environment's sake:
//
//   - It reads only what its expected peer sent: a datagram from another
//     source is cross-talk on a reused loopback port (stage 0 proved it,
//     group_messaging_e2e_test.go:435 at c934f50a5), skipped and logged,
//     never a failure ([readFromPeer]).
//   - It waits on an event — a channel the code under test sends on or
//     closes ([recvWall]) — wherever one exists, and checks a state the
//     code under test reaches synchronously right after the call that
//     reaches it, without waiting at all.
//   - Every wall-clock wait left is bounded by the one budget
//     [wallBudget]; [pollWall] is the wait for a state no event marks.

// wallBudget bounds every wall-clock wait of the kernel-socket tests. It
// only names a failure — a passing wait ends at its event — so it is
// generous enough for -race under `make stress` at -p 12 and more.
const wallBudget = 30 * time.Second

// pollInterval is how often [pollWall] checks its condition.
const pollInterval = 5 * time.Millisecond

// recvWall is the next value of ch; it fails the test with what when
// nothing arrives within [wallBudget].
func recvWall[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(wallBudget):
		t.Fatalf("%s: nothing within %v", what, wallBudget)
		var zero T
		return zero
	}
}

// pollWall waits until cond holds, for up to [wallBudget]: the wait for a
// state no event marks, such as a counter the code under test moves after
// the reply the test saw.
func pollWall(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(wallBudget)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("%s: not within %v", what, wallBudget)
		}
		time.Sleep(pollInterval)
	}
}

// readFromPeer reads the next datagram c receives from peer into buf and
// returns its length. A datagram from any other source is skipped and
// logged; the read fails the test only when nothing from peer arrives
// within [wallBudget].
func readFromPeer(t *testing.T, c *net.UDPConn, peer *net.UDPAddr, buf []byte, what string) int {
	t.Helper()
	if err := c.SetReadDeadline(time.Now().Add(wallBudget)); err != nil {
		t.Fatal(err)
	}
	for {
		n, from, err := c.ReadFromUDP(buf)
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		if unmapped(from) == unmapped(peer) {
			return n
		}
		t.Logf("%s: skipped %d bytes from %v, not from %v (cross-talk)", what, n, from, peer)
	}
}

// unmapped is a's address and port with an IPv4-mapped address unmapped,
// so the two spellings of one IPv4 sender compare equal.
func unmapped(a *net.UDPAddr) netip.AddrPort {
	ap := a.AddrPort()
	return netip.AddrPortFrom(ap.Addr().Unmap(), ap.Port())
}
