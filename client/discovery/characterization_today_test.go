// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package discovery_test

import (
	"testing"
	"testing/synctest"

	"thingfabric.dev/go-fabric/client/discovery"
	"thingfabric.dev/go-fabric/mdns"
)

// heldUp starts call while the cache is held up and reports whether it
// returned before and after release.
func heldUp(call, release func()) (during, after bool) {
	done := make(chan struct{})
	go func() { defer close(done); call() }()
	returned := func() bool {
		synctest.Wait()
		select {
		case <-done:
			return true
		default:
			return false
		}
	}
	during = returned()
	release()
	return during, returned()
}

// TestCharacterizationToday_CallsWaitForAWatchCallback pins that a call
// made while a watch's callback runs returns only after it — so a call
// from the callback itself never does. This goes on purpose: a callback
// will run after the cache is released, may call the cache, and calls from
// elsewhere will not wait for it. The order and the number of callbacks
// stay ([TestCharacterization_WatchOncePerNameAndPacket]).
func TestCharacterizationToday_CallsWaitForAWatchCallback(t *testing.T) {
	t.Parallel()
	characterize(t, func(l *lan) {
		t := l.t
		release := make(chan struct{})
		stop := l.names.Watch([]string{chType}, func(discovery.NameState) { <-release })
		defer stop()
		l.out <- response(t, srv(chInstA, chHostA))
		during, after := heldUp(func() { l.names.Has(chInstA) }, func() { close(release) })
		if during || !after {
			t.Fatalf("returned during the callback: %v, after it: %v", during, after)
		}
	})
}

// TestCharacterizationToday_CallsWaitForAssociatedNames pins the same for
// a solicitation's associated names, which are read while the query is
// built. It goes with the callback rule above.
func TestCharacterizationToday_CallsWaitForAssociatedNames(t *testing.T) {
	t.Parallel()
	characterize(t, func(l *lan) {
		t := l.t
		release := make(chan struct{})
		sol := ask(l.names, chInstA, mdns.DNSTypeSRV)
		sol.AssociatedNames = func() []*discovery.Name { <-release; return nil }
		go l.names.Solicitor().Solicit(sol)
		synctest.Wait()
		during, after := heldUp(func() { l.names.Has(chInstA) }, func() { close(release) })
		if during || !after {
			t.Fatalf("returned during the read: %v, after it: %v", during, after)
		}
	})
}

// TestCharacterizationToday_CallsWaitForASend pins that every call waits
// while the connection takes a query. This goes on purpose: a query will
// leave after the cache is released, so a slow send holds up only the
// sends and callbacks behind it.
func TestCharacterizationToday_CallsWaitForASend(t *testing.T) {
	t.Parallel()
	characterize(t, func(l *lan) {
		t := l.t
		sol := ask(l.names, chInstA, mdns.DNSTypeSRV)
		release := make(chan struct{})
		l.onSend = func(int) error { <-release; return nil }
		go l.names.Solicitor().Solicit(sol)
		synctest.Wait()
		during, after := heldUp(func() { l.names.Has(chInstA) }, func() { close(release) })
		if during || !after {
			t.Fatalf("returned during the send: %v, after it: %v", during, after)
		}
	})
}
