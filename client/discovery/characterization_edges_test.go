// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package discovery_test

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/client/discovery"
)

// TestCharacterization_LaterExpiryKeepsTheEarlierOne pins the one timer
// that serves every expiry: an address kept for a host nobody has named
// yet, which lives longer than a cached record, does not put the record's
// end off.
func TestCharacterization_LaterExpiryKeepsTheEarlierOne(t *testing.T) {
	t.Parallel()
	characterize(t, func(l *lan) {
		t := l.t
		l.receive("!" + chInstA + ` 60 TXT "D=1"`)
		l.receive(txt(chInstB, `"D=2"`), aaaa("unnamed.local", "fd00::9"))
		l.advance(59 * time.Second)
		if !l.names.Has(chInstA) {
			t.Fatal("the record left early")
		}
		l.advance(10 * time.Second)
		if l.names.Has(chInstA) {
			t.Fatal("the record outlived its time")
		}
	})
}

// TestCharacterization_AddressOfTwoTargetsLeavesOnce pins the change
// signal where two targets of a service have one address: the address goes
// with the first target that withdraws it, and the second, which takes
// nothing away any more, signals nothing.
func TestCharacterization_AddressOfTwoTargetsLeavesOnce(t *testing.T) {
	t.Parallel()
	characterize(t, func(l *lan) {
		t := l.t
		l.receive(srv(chInstA, chHostA), srv(chInstA, chHostB), a(chHostA, "192.0.2.1"), a(chHostB, "192.0.2.1"))
		svc := discovery.NewService(l.names, chInstA)
		defer svc.Close()
		changes := svc.Changes(t.Context())
		withdraw := func(host string) (signals int) {
			l.receive(goodbye(a(host, "192.0.2.1")))
			l.advance(2 * time.Second)
			for {
				select {
				case <-changes:
					signals++
					synctest.Wait()
				default:
					return signals
				}
			}
		}
		if got := len(svc.Addresses()); got != 1 {
			t.Fatalf("%d addresses, want the shared one", got)
		}
		wantEqual(t, "signals per withdrawal", []int{withdraw(chHostA), withdraw(chHostB)}, []int{1, 0})
		if got := len(svc.Addresses()); got != 0 {
			t.Fatalf("%d addresses left", got)
		}
	})
}

// TestCharacterization_ReachabilitySetTwiceChangesNothing pins that the
// status acts on a change of the reachability only: a service set
// reachable while an attempt is outstanding goes on resolving, and the
// attempt's success, which sets it again, does not stop that; losing the
// reachability and gaining it with no attempt left does.
func TestCharacterization_ReachabilitySetTwiceChangesNothing(t *testing.T) {
	t.Parallel()
	characterize(t, func(l *lan) {
		t := l.t
		svc := l.names.Service(chCFID, chNode)
		defer svc.Close()
		st := svc.Status()
		attempt := make(chan bool, 1)
		st.Connecting(attempt)
		st.SetReachable(true)
		attempt <- true
		synctest.Wait()
		if st.IsConnecting() || !st.Reachable() || !st.IsResolving() {
			t.Fatalf("connecting %v, reachable %v, resolving %v; want only the last two", st.IsConnecting(), st.Reachable(), st.IsResolving())
		}
		st.SetReachable(false)
		st.SetReachable(true)
		synctest.Wait()
		if st.IsResolving() {
			t.Fatal("still resolving")
		}
	})
}

// TestCharacterization_ResolvedIsLoggedOnSuccess pins the log of the
// status's own resolution, whose result nobody else gets to see: one line
// with the number of addresses when it found some, none when it was
// stopped.
func TestCharacterization_ResolvedIsLoggedOnSuccess(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		end  func(l *lan, attempt chan<- bool, q string)
		want int
	}{
		{"an address", func(l *lan, _ chan<- bool, q string) { l.receive(srv(q, chHostA), aaaa(chHostA, "fd00::1")) }, 1},
		{"stopped", func(_ *lan, attempt chan<- bool, _ string) { attempt <- true }, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			characterizeWith(t, 0, slog.LevelDebug, func(l *lan) {
				svc := l.names.Service(chCFID, chNode)
				st := svc.Status()
				attempt := make(chan bool, 1)
				st.Connecting(attempt)
				synctest.Wait() // the resolution runs; one begun later waits for a further address
				tc.end(l, attempt, svc.Name().QName())
				synctest.Wait()
				if st.IsResolving() {
					l.t.Fatal("still resolving")
				}
				svc.Close()
				if got := strings.Count(l.log.String(), "matter.discovery.status.resolved "); got != tc.want {
					l.t.Errorf("%d lines tell of a found address, want %d", got, tc.want)
				}
			})
		})
	}
}

// TestCharacterization_StreamOnAnEndedContext pins that a stream looks at
// its context after each element: one begun on an ended context hands over
// one address at most, however eager its reader.
func TestCharacterization_StreamOnAnEndedContext(t *testing.T) {
	t.Parallel()
	characterize(t, func(l *lan) {
		t := l.t
		l.receive(srv(chInstA, chHostA), aaaa(chHostA, "fd00::1"), aaaa(chHostA, "fd00::2"), aaaa(chHostA, "fd00::3"))
		svc := discovery.NewService(l.names, chInstA)
		defer svc.Close()
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		for range 200 { // the first element and the end are both ready: either may win
			stream := svc.AddressChanges(ctx)
			var delivered atomic.Int64
			var readers sync.WaitGroup
			for range 3 { // a reader is ready for each address
				readers.Go(func() {
					for range stream {
						delivered.Add(1)
					}
				})
			}
			readers.Wait()
			if n := delivered.Load(); n > 1 {
				t.Fatalf("%d addresses delivered after the context ended", n)
			}
		}
	})
}

// TestCharacterization_CloseTellsNoDeletion pins that the end of the cache
// is no change of the addresses: a stream whose update is under way when
// the cache closes ends, and does not report the addresses the cache no
// longer answers for as deleted.
func TestCharacterization_CloseTellsNoDeletion(t *testing.T) {
	t.Parallel()
	for range 200 { // the update and Close meet in a different place each time
		characterize(t, func(l *lan) {
			t := l.t
			l.receive(srv(chInstA, chHostA), aaaa(chHostA, "fd00::1"))
			svc := discovery.NewService(l.names, chInstA)
			defer svc.Close()
			stream := svc.AddressChanges(t.Context())
			<-stream
			read := background(func() (deleted int) {
				for c := range stream {
					if c.Kind == discovery.AddressDeleted {
						deleted++
					}
				}
				return deleted
			})
			synctest.Wait()
			l.out <- response(t, aaaa(chHostA, "fd00::2"))
			_ = l.names.Close()
			if n := read(); n != 0 {
				t.Fatalf("%d deletions reported at the end of the cache", n)
			}
		})
	}
}
