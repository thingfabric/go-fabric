// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package discovery_test

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/client/discovery"
	"thingfabric.dev/go-fabric/mdns"
)

// TestCharacterization_ReadsAfterClose pins what each reader answers once
// the cache is closed, on handles that had something to tell before: the
// empty value. The calls cannot report that the cache is closed; they
// answer as if nothing had ever been known. That value stays when the
// getters read the state themselves, so Close has to leave nothing in the
// handles it handed out.
func TestCharacterization_ReadsAfterClose(t *testing.T) {
	t.Parallel()
	characterize(t, func(l *lan) {
		t := l.t
		n := l.names
		scanner := discovery.NewScanner(n)
		l.timersLeft = 1 // the open scanner's
		l.receive(srv(chInstA, chHostA), txt(chInstA, `"D=1" "CM=1" "VP=1+2"`), aaaa(chHostA, "fd00::1"))
		name, svc := n.Get(chInstA), discovery.NewService(n, chInstA)
		st := svc.Status()
		attempt := make(chan bool)
		st.Connecting(attempt)
		st.SetLastReceiptAt(l.clk.Now())
		searchable := func() bool { return len(scanner.Discovered(discovery.AnyCommissionable())) > 0 }
		slow := discovery.NewService(n, chInstB)
		slow.Status().Connecting(attempt)
		readers := []struct {
			name string
			told func() bool
		}{
			{"Names.Has", func() bool { return n.Has(chInstA) }},
			{"Names.DiscoveredNames", func() bool { return len(n.DiscoveredNames()) > 0 }},
			{"Name.Records", func() bool { return len(name.Records()) > 0 }},
			{"Name.Parameters", func() bool { return len(name.Parameters()) > 0 }},
			{"Name.IsDiscovered", name.IsDiscovered},
			{"Service.Addresses", func() bool { return len(svc.Addresses()) > 0 }},
			{"Service.Parameters", func() bool { return len(svc.Parameters()) > 0 }},
			{"Service.TXTData", func() bool { return svc.TXTData() != discovery.TXTData{} }},
			{"Service.HasTXTRecord", svc.HasTXTRecord},
			{"Service.Reachable", svc.Reachable},
			{"Status.Reachable", st.Reachable},
			{"Status.IsConnecting", st.IsConnecting},
			{"Status.IsResolving", slow.Status().IsResolving},
			{"Status.ConnectionInitiatedAt", func() bool { return !st.ConnectionInitiatedAt().IsZero() }},
			{"Status.LastReceiptAt", func() bool { return !st.LastReceiptAt().IsZero() }},
			{"Scanner.Discovered", searchable},
			{"Names.Get", func() bool { return n.Get(chInstA).IsDiscovered() }},
		}
		for _, r := range readers {
			if !r.told() {
				t.Errorf("%s has nothing to tell before Close", r.name)
			}
		}
		_ = n.Close()
		for _, r := range readers {
			if r.told() {
				t.Errorf("%s still tells after Close", r.name)
			}
		}
		if name.QName() != chInstA || n.Get(chInstB+".").QName() != chInstB || svc.Name() != name {
			t.Error("a handle lost its name")
		}
	})
}

// TestCharacterization_WritesAfterClose pins that a call that can only
// change something does nothing on a closed cache: it returns, sends
// nothing, arms nothing and starts no callback.
func TestCharacterization_WritesAfterClose(t *testing.T) {
	t.Parallel()
	characterize(t, func(l *lan) {
		t := l.t
		n := l.names
		scanner := discovery.NewScanner(n)
		defer scanner.Close()
		svc := discovery.NewService(n, chInstA)
		stop := n.Watch([]string{chType}, func(discovery.NameState) { t.Error("a callback after Close") })
		sol := ask(n, chInstA, mdns.DNSTypeSRV)
		synctest.Wait()
		scanner.Close()
		_ = n.Close()
		st := svc.Status()
		st.SetReachable(true)
		st.SetLastReceiptAt(l.clk.Now())
		st.Connecting(make(chan bool))
		if st.Reachable() || st.IsConnecting() || !st.LastReceiptAt().IsZero() {
			t.Error("a setter had an effect")
		}
		n.Solicitor().Solicit(sol)
		scanner.Cancel(discovery.AnyCommissionable())
		stop()
		n.Watch([]string{chType}, func(discovery.NameState) { t.Error("a callback on a closed cache") })()
		svc.Close()
		discovery.NewService(n, chInstB).Close()
		discovery.NewScanner(n).Close()
		if err := n.Close(); err != nil {
			t.Errorf("a second Close: %v", err)
		}
		l.advance(24 * time.Hour)
		wantPackets(t, "after Close", l.take())
	})
}

// TestCharacterization_CloseEndsWhatRuns pins that everything that waits
// on the cache returns at Close, with [discovery.ErrClosed] where it has
// an error to return and with what a search had found.
func TestCharacterization_CloseEndsWhatRuns(t *testing.T) {
	t.Parallel()
	characterize(t, func(l *lan) {
		t := l.t
		n := l.names
		scanner := discovery.NewScanner(n)
		l.timersLeft = 1 // the open scanner's
		l.receive(srv(chInstA, chHostA), txt(chInstA, `"D=1" "CM=1"`), aaaa(chHostA, "fd00::1"))
		svc := discovery.NewService(n, chInstB)
		op := n.Service(chCFID, chNode)
		op.Status().Connecting(make(chan bool))
		found := 0
		running := map[string]func(context.Context) error{
			"Discover": func(ctx context.Context) error {
				return n.Solicitor().Discover(ctx, discovery.Discovery{Solicitation: ask(n, chHostB, mdns.DNSTypeA)})
			},
			"Resolve":            func(ctx context.Context) error { _, err := svc.Resolve(ctx); return err },
			"ResolveOperational": func(ctx context.Context) error { _, err := n.ResolveOperational(ctx, chCFID, chNode); return err },
			"Browse": func(ctx context.Context) error {
				in, err := n.Browse(ctx, chType)
				if in != nil {
					t.Errorf("Browse returned %v beside its error", in)
				}
				return err
			},
			"FindCommissionable": func(ctx context.Context) error {
				got, err := scanner.FindCommissionable(ctx, discovery.AnyCommissionable(), nil)
				found = len(got)
				return err
			},
		}
		waits := map[string]func() error{}
		for name, fn := range running {
			waits[name] = background(func() error { return fn(t.Context()) })
		}
		l.take()
		_ = n.Close()
		for name, wait := range waits {
			if err := wait(); !errors.Is(err, discovery.ErrClosed) {
				t.Errorf("%s returned %v", name, err)
			}
		}
		if found != 1 {
			t.Errorf("the search returned %d devices, want the one it had found", found)
		}
		for name, fn := range running {
			if err := fn(t.Context()); !errors.Is(err, discovery.ErrClosed) {
				t.Errorf("%s on a closed cache returned %v", name, err)
			}
		}
		op.Close()
		wantPackets(t, "after Close", l.take())
	})
}

// TestCharacterization_CloseWaits pins what has ended when Close returns:
// a callback in progress has finished and none follows, and a second Close
// returns no earlier than the first.
func TestCharacterization_CloseWaits(t *testing.T) {
	t.Parallel()
	characterize(t, func(l *lan) {
		t := l.t
		release := make(chan struct{})
		stop := l.names.Watch([]string{chType}, func(discovery.NameState) {
			l.event("callback starts")
			<-release
			l.event("callback ends")
		})
		defer stop()
		l.out <- response(t, srv(chInstA, chHostA))
		synctest.Wait()
		closing := func() func() bool {
			return background(func() bool {
				_ = l.names.Close()
				l.event("Close returned")
				return true
			})
		}
		first := closing()
		synctest.Wait()
		wantEqual(t, "with the callback running", l.takeEvents(), []string{"callback starts"})
		second := closing()
		close(release)
		first()
		second()
		wantEqual(t, "the end", l.takeEvents(), []string{"callback ends", "Close returned", "Close returned"})
	})
}
