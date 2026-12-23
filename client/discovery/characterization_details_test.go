// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package discovery_test

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/client/discovery"
	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/mdns"
)

// The tests of this file pin single decisions a sample of mutants showed
// no other test holds.

// TestCharacterization_ObserversLeaveAlone pins that a watch that stops
// and a scanner that closes take only themselves away.
func TestCharacterization_ObserversLeaveAlone(t *testing.T) {
	t.Parallel()
	characterize(t, func(l *lan) {
		t := l.t
		stay := watchEvents(l, "stays:")
		defer stay()
		leave := watchEvents(l, "leaves:")
		first, second := discovery.NewScanner(l.names), discovery.NewScanner(l.names)
		defer second.Close()
		leave()
		first.Close()
		l.receive(device(chInstA, chHostA, "fd00::a", 1)...)
		wantEqual(t, "callbacks", l.takeEvents(), []string{"stays:A srv=hosta.local D=1"})
		if n := len(second.Discovered(discovery.AnyCommissionable())); n != 1 {
			t.Fatalf("the other scanner knows %d devices, want 1", n)
		}
	})
}

// TestCharacterization_SecondSearchKeepsOneView pins that a further search
// takes a device the scanner knows as it is: once the device is gone,
// nothing keeps its name.
func TestCharacterization_SecondSearchKeepsOneView(t *testing.T) {
	t.Parallel()
	characterize(t, func(l *lan) {
		t := l.t
		s := discovery.NewScanner(l.names)
		defer s.Close()
		l.receive(device(chInstA, chHostA, "fd00::a", 1)...)
		ended, cancel := context.WithCancel(t.Context())
		cancel()
		for range 3 {
			if got, err := s.FindCommissionable(ended, discovery.AnyCommissionable(), nil); err != nil || len(got) != 1 {
				t.Fatalf("a search returned %v, %v", got, err)
			}
		}
		l.advance(5 * time.Minute)
		if l.names.Has(chInstA) || l.names.Has(chHostA) {
			t.Fatal("the name of the device that is gone stayed")
		}
	})
}

// TestCharacterization_ChangedDeviceIsNotAskedFor pins that a new TXT of a
// device with an address reaches a search it now matches without a query,
// and that a pointer to another service type is not followed.
func TestCharacterization_ChangedDeviceIsNotAskedFor(t *testing.T) {
	t.Parallel()
	characterize(t, func(l *lan) {
		t := l.t
		s := discovery.NewScanner(l.names)
		defer s.Close()
		l.receive(device(chInstA, chHostA, "fd00::a", 1)...)
		ctx, cancel := context.WithCancel(t.Context())
		wait := background(func() int {
			got, _ := s.FindCommissionable(ctx, discovery.ByLongDiscriminator(2), nil)
			return len(got)
		})
		l.take()
		l.advance(500 * time.Millisecond)
		l.receive(txt(chInstA, `"D=1" "CM=1"`))
		l.clk.Advance(10 * time.Millisecond)
		l.receive(txt(chInstA, `"D=2" "CM=1"`), ptr(chType, "_other._sub."+chType))
		wantPackets(t, "a new TXT", l.take())
		cancel()
		if n := wait(); n != 1 {
			t.Fatalf("the search returned %d devices, want 1", n)
		}
	})
}

// TestCharacterization_WindowThatOpens pins that a device announced with a
// closed commissioning window reaches a running search once only its
// commissioning mode changes.
func TestCharacterization_WindowThatOpens(t *testing.T) {
	t.Parallel()
	characterize(t, func(l *lan) {
		t := l.t
		s := discovery.NewScanner(l.names)
		defer s.Close()
		ctx, cancel := context.WithCancel(t.Context())
		wait := background(func() int {
			got, _ := s.FindCommissionable(ctx, discovery.AnyCommissionable(), func(_ context.Context, d discovery.Device) { l.event(label(d)) })
			return len(got)
		})
		synctest.Wait()
		l.takeEvents()
		l.receive(srv(chInstA, chHostA), txt(chInstA, `"D=1" "CM=0"`), aaaa(chHostA, "fd00::a"))
		for _, e := range l.takeEvents() {
			if e != "send" {
				t.Fatalf("told with a closed window: %s", e)
			}
		}
		l.clk.Advance(10 * time.Millisecond)
		l.receive(txt(chInstA, `"D=1" "CM=1"`))
		wantEqual(t, "the window opens", l.takeEvents(), []string{"A:1"})
		cancel()
		if n := wait(); n != 1 {
			t.Fatalf("the search returned %d devices, want 1", n)
		}
	})
}

// TestCharacterization_ParametersOfAView pins when a view tells a TXT
// change: a key that only a superseded record still carried goes with it
// and is told; the end of the newest record is not told.
func TestCharacterization_ParametersOfAView(t *testing.T) {
	t.Parallel()
	characterize(t, func(l *lan) {
		t := l.t
		svc := discovery.NewService(l.names, chInstA)
		defer svc.Close()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		changes := svc.Changes(ctx)
		told := func() bool {
			select {
			case <-changes:
				return true
			default:
				return false
			}
		}
		keys := func() string {
			p := svc.Parameters()
			a, _ := p.Get("A")
			b, _ := p.Get("B")
			return a + b
		}
		l.receive(chInstA + " 1000 SRV 0 0 5540 " + chHostA)
		if svc.HasTXTRecord() || told() {
			t.Fatal("an SRV counts as a TXT")
		}
		l.receive(chInstA + ` 60 TXT "A=1" "B=1"`)
		l.clk.Advance(10 * time.Second)
		l.receive(chInstA + ` 200 TXT "A=2"`)
		if !told() || keys() != "21" || !svc.HasTXTRecord() {
			t.Fatalf("two records: %q", keys())
		}
		l.advance(time.Minute)
		if !told() || keys() != "2" {
			t.Fatalf("the older record went: %q", keys())
		}
		l.advance(4 * time.Minute)
		if told() || keys() != "" || svc.HasTXTRecord() {
			t.Fatalf("the newest record went: %q", keys())
		}
	})
}

// TestCharacterization_StreamOfAClosedView pins that a closed view streams
// nothing while its cache lives.
func TestCharacterization_StreamOfAClosedView(t *testing.T) {
	t.Parallel()
	characterize(t, func(l *lan) {
		t := l.t
		l.receive(srv(chInstA, chHostA), aaaa(chHostA, "fd00::a"))
		svc := discovery.NewService(l.names, chInstA)
		svc.Close()
		reader{t, svc.AddressChanges(t.Context())}.want("a closed view", "closed")
	})
}

// TestCharacterization_GetTellsAnEarlyAddress pins that a call that
// creates a name whose addresses arrived earlier has it told as
// discovered, before the call returns.
func TestCharacterization_GetTellsAnEarlyAddress(t *testing.T) {
	t.Parallel()
	characterize(t, func(l *lan) {
		t := l.t
		stop := l.names.Watch([]string{chHostA}, func(st discovery.NameState) { l.event(describe(st)) })
		defer stop()
		l.receive(txt(chInstB, `"D=1"`), a(chHostA, "192.0.2.1"))
		wantEqual(t, "before", l.takeEvents(), nil)
		if !l.names.Get(chHostA).IsDiscovered() {
			t.Fatal("the early address is lost")
		}
		wantEqual(t, "after", l.takeEvents(), []string{"h A"})
	})
}

// TestCharacterization_KnownAnswerHalfLife pins when a record stops being
// a known answer: it is one at exactly half its lifetime and none after.
func TestCharacterization_KnownAnswerHalfLife(t *testing.T) {
	t.Parallel()
	characterize(t, func(l *lan) {
		t := l.t
		l.receive(srv(chInstA, chHostA))
		sol := ask(l.names, chInstA, mdns.DNSTypeTXT)
		l.advance(time.Minute)
		l.names.Solicitor().Solicit(sol)
		l.advance(time.Millisecond)
		l.names.Solicitor().Solicit(sol)
		got := l.take()
		wantEqual(t, "at half", got[0].answers, []string{chInstA + " SRV"})
		wantEqual(t, "past half", got[1].answers, nil)
	})
}

// TestCharacterization_BrowseAsksOncePerHost pins that a browse asks for a
// host once, however many instances name it or repeat it, for none it
// knows the address of, and follows no pointer out of its type.
func TestCharacterization_BrowseAsksOncePerHost(t *testing.T) {
	t.Parallel()
	characterize(t, func(l *lan) {
		t := l.t
		const typ = "_box._tcp.local"
		x, y := "x."+typ, "y."+typ
		ctx, cancel := context.WithCancel(t.Context())
		wait := background(func() int { in, _ := l.names.Browse(ctx, typ); return len(in) })
		l.take()
		l.receive(ptr(typ, x), ptr(typ, "z._crate._tcp.local"), srv(x, chHostA), txt(x, `"k=1"`))
		wantPackets(t, "the first instance", l.take(), []string{chHostA + " A", chHostA + " AAAA"})
		l.receive(ptr(typ, y), srv(y, chHostA), txt(y, `"k=1"`), txt(x, `"k=2"`))
		wantPackets(t, "the same host again", l.take())
		l.receive(srv(x, chHostB), a(chHostB, "192.0.2.2"), chHostB+" 120 TXT \"h=1\"")
		wantPackets(t, "a host with an address", l.take())
		cancel()
		if n := wait(); n != 1 {
			t.Fatalf("%d instances, want the one with an address", n)
		}
	})
}

// TestCharacterization_CacheWithoutAConnection pins that a cache built
// without a connection works on nothing: calls answer, a query goes
// nowhere, Close returns.
func TestCharacterization_CacheWithoutAConnection(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		n := discovery.NewNamesOn(nil, nil, clocktest.New(time.Unix(0, 0)), func() uint32 { return 0 })
		n.Solicitor().Solicit(ask(n, chInstA, mdns.DNSTypeSRV))
		if !n.Has(chInstA) || len(n.DiscoveredNames()) != 0 {
			t.Error("the asked name is not the only thing known")
		}
		if err := n.Close(); err != nil {
			t.Error(err)
		}
	})
}
