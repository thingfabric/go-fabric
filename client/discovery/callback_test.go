// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package discovery_test

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/client/discovery"
	"thingfabric.dev/go-fabric/mdns"
)

// The tests below hold the rule for callbacks and queries: they leave the
// cache after its lock is released, one at a time and in the order they
// were decided, and the cache goes on answering meanwhile.

// TestCallsGoOnWhileAnOutputWaits: a watch's callback, a solicitation's
// associated names and the connection's Send may each take their time; a
// call from elsewhere does not wait for them.
func TestCallsGoOnWhileAnOutputWaits(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		start func(l *lan, wait func())
	}{
		{"a watch's callback", func(l *lan, wait func()) {
			l.names.Watch([]string{chInstB}, func(discovery.NameState) { wait() })
			l.out <- response(l.t, srv(chInstB, chHostB))
		}},
		{"associated names", func(l *lan, wait func()) {
			sol := ask(l.names, chInstB, mdns.DNSTypeSRV)
			sol.AssociatedNames = func() []*discovery.Name { wait(); return nil }
			go l.names.Solicitor().Solicit(sol)
		}},
		{"a send", func(l *lan, wait func()) {
			l.onSend = func(int) error { wait(); return nil }
			sol := ask(l.names, chInstB, mdns.DNSTypeSRV)
			go l.names.Solicitor().Solicit(sol)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			characterize(t, func(l *lan) {
				t := l.t
				l.receive(srv(chInstA, chHostA))
				entered, release := make(chan struct{}, 10), make(chan struct{})
				tc.start(l, func() { entered <- struct{}{}; <-release })
				<-entered
				// Neither the reads nor a call with an output of its own.
				if !l.names.Has(chInstA) || !l.names.Get(chInstA).IsDiscovered() {
					t.Error("the cached name is not told")
				}
				l.names.Solicitor().Solicit(ask(l.names, chInstA, mdns.DNSTypeTXT))
				close(release)
				got := l.take()
				if len(got) == 0 || got[len(got)-1].questions[0] != chInstA+" TXT" {
					t.Fatalf("packets %v, want the later question's last", got)
				}
			})
		})
	}
}

// TestCallbackMayUseTheCache: a watch's callback reads the cache, asks for
// more and stops its own watch. What the calls lead to comes after the
// callback returned, in order.
func TestCallbackMayUseTheCache(t *testing.T) {
	t.Parallel()
	characterize(t, func(l *lan) {
		t := l.t
		var stop func()
		stopped := false
		stop = l.names.Watch([]string{chType}, func(st discovery.NameState) {
			l.event("first " + describe(st))
			if stopped {
				t.Error("told after its own stop returned")
			}
			svc := discovery.NewService(l.names, st.QName)
			if got := len(svc.Addresses()); got != 1 || !l.names.Get(st.QName).IsDiscovered() || len(l.names.DiscoveredNames()) == 0 {
				t.Errorf("the callback reads %d addresses", got)
			}
			svc.Close()
			l.names.Solicitor().Solicit(ask(l.names, st.QName, mdns.DNSTypeTXT))
			l.names.Watch([]string{chType}, func(st discovery.NameState) { l.event("second " + describe(st)) })
			stop()
			stopped = true
			l.event("first ends")
		})
		l.receive(srv(chInstA, chHostA), srv(chInstB, chHostB), aaaa(chHostA, "fd00::1"), aaaa(chHostB, "fd00::2"))
		wantEqual(t, "in the callback's turn", l.takeEvents(), []string{
			"first A srv=hosta.local", "first ends", "send", "second A srv=hosta.local", "second B srv=hostb.local",
		})
		l.receive(txt(chInstA, `"D=1"`))
		wantEqual(t, "afterwards", l.takeEvents(), []string{"second A srv=hosta.local D=1"})
	})
}

// TestCallbackMayStartADiscovery: a discovery a callback starts in a
// goroutine of its own queries after the callback returned, and goes on.
func TestCallbackMayStartADiscovery(t *testing.T) {
	t.Parallel()
	characterize(t, func(l *lan) {
		t := l.t
		ctx, cancel := context.WithCancel(t.Context())
		ended := make(chan error, 1)
		defer l.names.Watch([]string{chType}, func(st discovery.NameState) {
			d := discovery.Discovery{Solicitation: ask(l.names, st.QName, mdns.DNSTypeTXT)}
			go func() { ended <- l.names.Solicitor().Discover(ctx, d) }()
			l.event("callback ends")
		})()
		l.receive(srv(chInstA, chHostA))
		wantEqual(t, "the callback", l.takeEvents(), []string{"callback ends", "send"})
		l.advance(time.Second)
		wantEqual(t, "the retry", l.takeEvents(), []string{"send"})
		cancel()
		if err := <-ended; err != nil {
			t.Fatal(err)
		}
	})
}

// TestStopHoldsBackWhatWaits: a callback that was due behind another one
// does not run once its watch has been stopped.
func TestStopHoldsBackWhatWaits(t *testing.T) {
	t.Parallel()
	characterize(t, func(l *lan) {
		t := l.t
		entered, release := make(chan struct{}, 1), make(chan struct{})
		defer l.names.Watch([]string{chType}, func(discovery.NameState) {
			entered <- struct{}{}
			<-release
		})()
		stop := l.names.Watch([]string{chType}, func(discovery.NameState) { t.Error("told after stop returned") })
		l.out <- response(t, srv(chInstA, chHostA))
		<-entered
		stop()
		close(release)
		synctest.Wait()
	})
}

// TestCloseHoldsBackWhatWaits: what is still due when the cache closes
// does not happen: neither the query nor the callback behind the one in
// progress.
func TestCloseHoldsBackWhatWaits(t *testing.T) {
	t.Parallel()
	characterize(t, func(l *lan) {
		t := l.t
		entered, release := make(chan struct{}, 1), make(chan struct{})
		l.names.Watch([]string{chType}, func(discovery.NameState) {
			entered <- struct{}{}
			<-release
			l.event("callback ends")
		})
		l.names.Watch([]string{chType}, func(discovery.NameState) { t.Error("a callback began after Close") })
		l.out <- response(t, srv(chInstA, chHostA))
		<-entered
		l.names.Solicitor().Solicit(ask(l.names, chInstA, mdns.DNSTypeTXT))
		closed := background(func() error { return l.names.Close() })
		synctest.Wait()
		close(release)
		if err := closed(); err != nil {
			t.Fatal(err)
		}
		wantEqual(t, "the end", l.takeEvents(), []string{"callback ends"})
	})
}

// TestCloseDuringTheAssociatedNames: a query whose associated names are
// being asked for when the cache closes is not sent.
func TestCloseDuringTheAssociatedNames(t *testing.T) {
	t.Parallel()
	characterize(t, func(l *lan) {
		entered, release := make(chan struct{}), make(chan struct{})
		sol := ask(l.names, chInstA, mdns.DNSTypeSRV)
		sol.AssociatedNames = func() []*discovery.Name { close(entered); <-release; return nil }
		go l.names.Solicitor().Solicit(sol)
		<-entered
		closed := background(func() error { return l.names.Close() })
		synctest.Wait()
		close(release)
		if err := closed(); err != nil {
			l.t.Fatal(err)
		}
		wantPackets(l.t, "after Close", l.take())
	})
}

// TestPacketsWaitForASlowCallback: while a callback takes its time, the
// cache takes one packet in and leaves the next ones to the connection, so
// a flood does not pile up callbacks and queries.
func TestPacketsWaitForASlowCallback(t *testing.T) {
	t.Parallel()
	characterize(t, func(l *lan) {
		t := l.t
		l.receive(srv(chInstA, chHostA))
		release := make(chan struct{})
		go l.names.Watch([]string{chType}, func(discovery.NameState) { <-release })
		synctest.Wait()
		var taken atomic.Int32
		sent := background(func() bool {
			for i := range 5 {
				l.out <- response(t, txt(chInstB, fmt.Sprintf(`"D=%d"`, i)))
				taken.Add(1)
			}
			return true
		})
		synctest.Wait()
		if got := taken.Load(); got != 1 || !l.names.Has(chInstB) {
			t.Errorf("%d packets taken behind the callback, want 1", got)
		}
		close(release)
		sent()
	})
}

// TestConnectingAsksAtOnce: an attempt on an unreachable service has asked
// for it when Connecting returns, so an answer that comes at once ends the
// resolution.
func TestConnectingAsksAtOnce(t *testing.T) {
	t.Parallel()
	characterize(t, func(l *lan) {
		t := l.t
		svc := l.names.Service(chCFID, chNode)
		defer svc.Close()
		st, q := svc.Status(), svc.Name().QName()
		settle := st.Connecting()
		wantEqual(t, "when Connecting returned", l.takeEvents(), []string{"send"})
		l.out <- response(t, srv(q, chHostA), aaaa(chHostA, "fd00::1"))
		synctest.Wait()
		if !st.Reachable() || st.IsResolving() {
			t.Fatalf("reachable %v, resolving %v after the answer", st.Reachable(), st.IsResolving())
		}
		settle(false, errLinkDown)
		settle(true, nil)
		if st.Reachable() || st.IsConnecting() {
			t.Fatal("the second outcome of the attempt counted")
		}
		if log := l.log.String(); !strings.Contains(log, "status.connection_error") || !strings.Contains(log, errLinkDown.Error()) {
			t.Fatalf("log = %q", log)
		}
	})
}

// TestPanicInACallback: a panic of a callback reaches the caller whose
// turn it belongs to; if that recovers, the cache goes on, and what waited
// behind the callback goes out without a further turn.
func TestPanicInACallback(t *testing.T) {
	t.Parallel()
	characterize(t, func(l *lan) {
		t := l.t
		l.receive(srv(chInstA, chHostA), srv(chInstB, chHostB))
		entered, release := make(chan struct{}), make(chan struct{})
		recovered := background(func() any {
			var got any
			func() {
				defer func() { got = recover() }()
				l.names.Watch([]string{chType}, func(st discovery.NameState) {
					l.event(describe(st))
					if st.QName == chInstA {
						close(entered)
						<-release
						panic("callback")
					}
				})
			}()
			return got
		})
		<-entered
		// The reader takes this packet and then waits for the callback.
		l.receive(srv("C."+chType, chHostA))
		close(release)
		if got := recovered(); got != "callback" {
			t.Fatalf("Watch's caller recovered %v", got)
		}
		synctest.Wait()
		wantEqual(t, "without a further turn", l.takeEvents(), []string{"A srv=hosta.local", "B srv=hostb.local", "C srv=hosta.local"})
		select {
		case l.out <- response(t, srv("D."+chType, chHostA)):
		default:
			t.Fatal("the reader takes no packet after the panic")
		}
		synctest.Wait()
		wantEqual(t, "the next packet", l.takeEvents(), []string{"D srv=hosta.local"})
	})
}

// TestPanicInACallbackWithNoReaderWaiting is the same where nothing else
// goes on in the cache.
func TestPanicInACallbackWithNoReaderWaiting(t *testing.T) {
	t.Parallel()
	characterize(t, func(l *lan) {
		t := l.t
		l.receive(srv(chInstA, chHostA), srv(chInstB, chHostB))
		func() {
			defer func() { _ = recover() }()
			l.names.Watch([]string{chType}, func(st discovery.NameState) {
				l.event(describe(st))
				if st.QName == chInstA {
					panic("callback")
				}
			})
		}()
		synctest.Wait()
		wantEqual(t, "without a further turn", l.takeEvents(), []string{"A srv=hosta.local", "B srv=hostb.local"})
	})
}
