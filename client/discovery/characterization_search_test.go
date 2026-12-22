// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package discovery_test

import (
	"context"
	"fmt"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/client/discovery"
)

// device is the records of a commissionable instance with an address.
func device(inst, host, ip string, d int) []string {
	return []string{srv(inst, host), txt(inst, fmt.Sprintf(`"D=%d" "CM=1"`, d)), aaaa(host, ip)}
}

func label(d discovery.Device) string {
	return fmt.Sprintf("%s:%d", d.InstanceID[:1], len(d.Addresses))
}

// TestCharacterization_SearchDeliveryOrder pins the order a search tells
// devices in and what it has sent by then: the cached ones before the
// first query, the others in the order they are complete, each once, with
// all addresses of the packet that completed it.
func TestCharacterization_SearchDeliveryOrder(t *testing.T) {
	t.Parallel()
	characterize(t, func(l *lan) {
		t := l.t
		s := discovery.NewScanner(l.names)
		defer s.Close()
		l.receive(device(chInstB, chHostB, "fd00::b", 2)...)
		l.receive(device(chInstA, chHostA, "fd00::a", 1)...)
		ctx, cancel := context.WithCancel(t.Context())
		wait := background(func() []discovery.Device {
			got, err := s.FindCommissionable(ctx, discovery.AnyCommissionable(), func(_ context.Context, d discovery.Device) { l.event(label(d)) })
			if err != nil {
				t.Errorf("FindCommissionable: %v", err)
			}
			return got
		})
		synctest.Wait()
		wantEqual(t, "cached devices", l.takeEvents(), []string{"B:1", "A:1", "send"})
		c, d := "C."+chType, "D."+chType
		l.receive(srv(c, "c.local"), txt(c, `"D=3" "CM=1"`))
		l.receive(device(d, "d.local", "fd00::d", 4)...)
		l.receive(aaaa("c.local", "fd00::c"), a("c.local", "192.0.2.3"))
		l.receive(device(chInstA, chHostA, "fd00::aa", 1)...)
		wantEqual(t, "found devices", l.takeEvents(), []string{"send", "D:1", "C:2"})
		cancel()
		devices := wait()
		got := make([]string, 0, len(devices))
		for _, d := range devices {
			got = append(got, label(d))
		}
		wantEqual(t, "returned devices", got, []string{"B:1", "A:1", "D:1", "C:2"})
	})
}

// TestCharacterization_SearchOnEndedContext pins a search whose context
// has ended: a cached device is returned without a query; without one the
// first query leaves, once. Neither is an error.
func TestCharacterization_SearchOnEndedContext(t *testing.T) {
	t.Parallel()
	characterize(t, func(l *lan) {
		t := l.t
		s := discovery.NewScanner(l.names)
		defer s.Close()
		l.receive(device(chInstA, chHostA, "fd00::a", 1)...)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		got, err := s.FindCommissionable(ctx, discovery.ByLongDiscriminator(1), nil)
		if err != nil || len(got) != 1 {
			t.Fatalf("with a cached device: %v, %v", got, err)
		}
		wantPackets(t, "with a cached device", l.take())
		got, err = s.FindCommissionable(ctx, discovery.ByLongDiscriminator(2), nil)
		if err != nil || got == nil || len(got) != 0 {
			t.Fatalf("without one: %v, %v; want an empty list", got, err)
		}
		l.advance(time.Hour)
		wantPackets(t, "without one", l.take(), []string{chType + " PTR", "_L2._sub." + chType + " PTR"})
	})
}

// TestCharacterization_FoundMayUseTheCache pins that a search's callback
// may call the cache, the scanner and a view, start a search of its own
// and end the one it belongs to; what was found with that device is still
// delivered.
func TestCharacterization_FoundMayUseTheCache(t *testing.T) {
	t.Parallel()
	characterize(t, func(l *lan) {
		t := l.t
		s := discovery.NewScanner(l.names)
		defer s.Close()
		records := append(device(chInstA, chHostA, "fd00::a", 1), device(chInstB, chHostB, "fd00::b", 2)...)
		wait := background(func() []discovery.Device {
			got, err := s.FindCommissionable(t.Context(), discovery.AnyCommissionable(), func(ctx context.Context, d discovery.Device) {
				l.event(label(d))
				q := d.InstanceID + "." + chType
				svc := discovery.NewService(l.names, q)
				defer svc.Close()
				if !l.names.Has(q) || len(svc.Addresses()) != 1 || len(s.Discovered(discovery.ByInstanceID(d.InstanceID))) != 1 {
					t.Errorf("%s is not complete in the cache", q)
				}
				ended, cancel := context.WithCancel(ctx)
				cancel()
				if nested, err := s.FindCommissionable(ended, discovery.ByInstanceID(d.InstanceID), nil); err != nil || len(nested) != 1 {
					t.Errorf("the nested search: %v, %v", nested, err)
				}
				s.Cancel(discovery.AnyCommissionable())
			})
			if err != nil {
				t.Errorf("FindCommissionable: %v", err)
			}
			return got
		})
		l.take()
		l.takeEvents()
		l.receive(records...)
		if got := wait(); len(got) != 2 {
			t.Fatalf("%d devices, want both of the packet", len(got))
		}
		wantEqual(t, "callbacks", l.takeEvents(), []string{"A:1", "B:1"})
	})
}

// TestCharacterization_SlowFoundHoldsUpOnlyItsSearch pins that a callback
// that does not return holds up neither the cache nor another search; its
// own search delivers the devices that came meanwhile afterwards, in
// their order.
func TestCharacterization_SlowFoundHoldsUpOnlyItsSearch(t *testing.T) {
	t.Parallel()
	characterize(t, func(l *lan) {
		t := l.t
		s := discovery.NewScanner(l.names)
		defer s.Close()
		release := make(chan struct{})
		ctx, cancel := context.WithCancel(t.Context())
		slow := background(func() []discovery.Device {
			got, _ := s.FindCommissionable(ctx, discovery.AnyCommissionable(), func(_ context.Context, d discovery.Device) {
				<-release
				l.event("slow " + label(d))
			})
			return got
		})
		quick := background(func() []discovery.Device {
			got, _ := s.FindCommissionable(ctx, discovery.AnyCommissionable(), func(_ context.Context, d discovery.Device) {
				l.event("quick " + label(d))
			})
			return got
		})
		l.take()
		l.takeEvents()
		l.receive(device(chInstA, chHostA, "fd00::a", 1)...)
		l.receive(device(chInstB, chHostB, "fd00::b", 2)...)
		wantEqual(t, "with the callback held up", l.takeEvents(), []string{"quick A:1", "quick B:1"})
		if got := s.Discovered(discovery.AnyCommissionable()); len(got) != 2 {
			t.Fatalf("%d devices in the cache, want 2", len(got))
		}
		close(release)
		synctest.Wait()
		wantEqual(t, "released", l.takeEvents(), []string{"slow A:1", "slow B:1"})
		cancel()
		if n, m := len(slow()), len(quick()); n != 2 || m != 2 {
			t.Fatalf("returned %d and %d devices", n, m)
		}
	})
}

// TestCharacterization_CancelAndClose pins who ends a search: Cancel every
// one for that identifier and no other, the scanner's Close the rest;
// neither is an error, and no query follows.
func TestCharacterization_CancelAndClose(t *testing.T) {
	t.Parallel()
	characterize(t, func(l *lan) {
		t := l.t
		s := discovery.NewScanner(l.names)
		search := func(id discovery.Identifier, name string) func() error {
			return background(func() error {
				_, err := s.FindCommissionable(t.Context(), id, nil)
				l.event(name)
				return err
			})
		}
		first, second := search(discovery.ByLongDiscriminator(1), "one"), search(discovery.ByLongDiscriminator(1), "one")
		other := search(discovery.ByLongDiscriminator(2), "other")
		l.take()
		l.takeEvents()
		// A pointer to an unknown instance has the scanner ask for it until
		// it is closed.
		l.receive(ptr(chType, chInstA))
		s.Cancel(discovery.ByLongDiscriminator(1))
		synctest.Wait()
		wantEqual(t, "after Cancel", l.takeEvents(), []string{"send", "one", "one"})
		l.take()
		l.advance(time.Second)
		wantPackets(t, "what goes on", l.take(),
			[]string{chType + " PTR"}, []string{"_L2._sub." + chType + " PTR"}, []string{chInstA + " SRV", chInstA + " TXT"})
		s.Close()
		s.Close()
		for _, wait := range []func() error{first, second, other} {
			if err := wait(); err != nil {
				t.Fatalf("a search returned %v", err)
			}
		}
		l.advance(24 * time.Hour)
		wantPackets(t, "after Close", l.take())
	})
}

// TestCharacterization_PointedInstanceIsAskedFor pins the queries a
// pointer to an unknown instance causes: at once, then on the search's
// schedule, until the instance is discovered; then only what it still
// lacks is asked for, once.
func TestCharacterization_PointedInstanceIsAskedFor(t *testing.T) {
	t.Parallel()
	characterize(t, func(l *lan) {
		t := l.t
		s := discovery.NewScanner(l.names)
		defer s.Close()
		l.receive(ptr(chType, chInstA))
		l.advance(3 * time.Second)
		both := []string{chInstA + " SRV", chInstA + " TXT"}
		got := l.take()
		wantPackets(t, "unknown", got, both, both, both)
		wantEqual(t, "asked at", times(got), []time.Duration{0, time.Second, 3 * time.Second})
		l.receive(srv(chInstA, chHostA))
		l.advance(20 * time.Second)
		wantPackets(t, "half known", l.take(), []string{chInstA + " TXT"})
		// The TXT completes the device before its view has taken up the
		// address of the same packet, so the host is asked for once.
		l.receive(txt(chInstA, `"D=1" "CM=1"`), aaaa(chHostA, "fd00::a"))
		l.receive(ptr(chType, chInstA))
		l.advance(20 * time.Second)
		wantPackets(t, "known", l.take(), []string{chHostA + " A", chHostA + " AAAA"})
	})
}

// TestCharacterization_DeviceThatLeavesAndReturns pins a device a search
// waits for: gone before it had an address, it is forgotten, and told once
// it is back with one; told already, its return is not told again.
func TestCharacterization_DeviceThatLeavesAndReturns(t *testing.T) {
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
		l.take()
		gone := func() {
			l.receive(goodbye(srv(chInstA, chHostA)), goodbye(txt(chInstA, `"D=1" "CM=1"`)), chHostA+" 0 AAAA fd00::a")
			l.advance(time.Second)
			if l.names.Has(chInstA) || len(s.Discovered(discovery.AnyCommissionable())) != 0 {
				t.Fatal("the withdrawn device stayed")
			}
			l.takeEvents()
		}
		l.receive(srv(chInstA, chHostA), txt(chInstA, `"D=1" "CM=1"`))
		gone()
		l.receive(device(chInstA, chHostA, "fd00::a", 1)...)
		wantEqual(t, "the return", l.takeEvents(), []string{"A:1"})
		gone()
		l.receive(device(chInstA, chHostA, "fd00::a", 1)...)
		wantEqual(t, "a further return", l.takeEvents(), nil)
		cancel()
		if n := wait(); n != 1 {
			t.Fatalf("the search returned %d devices, want 1", n)
		}
	})
}
