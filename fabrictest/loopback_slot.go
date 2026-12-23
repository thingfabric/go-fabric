// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package fabrictest

import (
	"strings"
	"sync"
)

// loopbackSlot runs the process's loopback sites on a fake clock one test
// tree at a time. Such a site cannot see its sockets' work, so it judges
// quiet by the process's goroutines (busyHolds): a working goroutine holds
// each clock step for up to holdBudget. Two of them in parallel read each
// other's work as their own and hold every step for it — the clock crawls
// (a subscription's 60 s keep-alive not reached within a two-minute wait)
// — and past holdBudget either one moves on and may overtake a handshake
// of its own a sibling starved (a 35 s CASE timeout fired). One at a time,
// with no other loopback site's work in the process, the check reads this
// site's work. The slot belongs to the test that opened the first site and
// to its subtests: a test that builds several sites, or a parent whose
// subtests build their own, takes it once — as the node package's test
// helper holdSite serialises that package's sites, for the same reason.
var loopbackSlot = struct {
	mu     sync.Mutex
	free   *sync.Cond
	holder string // the holder's slotKey; "" while the slot is free
}{}

func init() { loopbackSlot.free = sync.NewCond(&loopbackSlot.mu) }

// holdLoopbackSlot takes the slot until tb ends, waiting while a test
// outside tb's tree holds it; a test inside the holder's tree goes ahead.
// The caller registers its site's Close after this, so the slot is
// released only once the site closed (cleanups run last-registered first).
func holdLoopbackSlot(tb TB) {
	tb.Helper()
	name := slotKey(tb)
	inTree := func() bool {
		h := loopbackSlot.holder
		return name == h || strings.HasPrefix(name, h+"/")
	}
	loopbackSlot.mu.Lock()
	defer loopbackSlot.mu.Unlock()
	if loopbackSlot.holder != "" && !inTree() {
		tb.Logf("fabrictest: this loopback site waits for %s's: a loopback site on a fake clock runs alone among the process's loopback sites", strings.TrimPrefix(loopbackSlot.holder, "\x00"))
	}
	for loopbackSlot.holder != "" && !inTree() {
		loopbackSlot.free.Wait()
	}
	if loopbackSlot.holder != "" {
		return
	}
	loopbackSlot.holder = name
	tb.Cleanup(func() {
		loopbackSlot.mu.Lock()
		loopbackSlot.holder = ""
		loopbackSlot.mu.Unlock()
		loopbackSlot.free.Broadcast()
	})
}

// slotKey is tb's owner key in the slot. A test's is its name, whose
// subtests' names extend it with "/" (the tree inTree reads). A
// [Program]'s is a key of its own, unique in the process and starting
// with a NUL byte, which no test name does: a program's name says nothing
// about a tree, and two programs of one name are two owners.
func slotKey(tb TB) string {
	if p, ok := tb.(*Program); ok {
		return p.slot
	}
	return tb.Name()
}
