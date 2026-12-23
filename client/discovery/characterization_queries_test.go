// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package discovery_test

import (
	"context"
	"errors"
	"math"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/client/discovery"
	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/mdns"
)

func ask(n *discovery.Names, qname string, types ...mdns.DNSType) discovery.Solicitation {
	return discovery.Solicitation{Name: n.Get(qname), RecordTypes: types}
}

// TestCharacterization_EachCallSendsItsOwnPacket pins the batch: a query
// is out when Solicit returns, and two calls in a row are two packets, not
// one, also for the same name.
func TestCharacterization_EachCallSendsItsOwnPacket(t *testing.T) {
	t.Parallel()
	characterize(t, func(l *lan) {
		t := l.t
		s := l.names.Solicitor()
		s.Solicit(ask(l.names, chInstA, mdns.DNSTypeSRV, mdns.DNSTypeSRV, mdns.DNSTypeTXT))
		if got := len(l.takeEvents()); got != 1 {
			t.Fatalf("%d packets when Solicit returned, want 1", got)
		}
		s.Solicit(ask(l.names, chInstA, mdns.DNSTypeSRV))
		s.Solicit(ask(l.names, chInstB))
		wantPackets(t, "three calls, the last without a record type", l.take(),
			[]string{chInstA + " SRV", chInstA + " TXT"}, []string{chInstA + " SRV"})
	})
}

// TestCharacterization_OneResponseCausesOneQuery pins the coalescing over
// one received packet: everything it leaves open is asked for in one
// packet, in the order the names appeared, with the asked names' records
// as known answers; a name that two reactions ask for is asked once.
func TestCharacterization_OneResponseCausesOneQuery(t *testing.T) {
	t.Parallel()
	characterize(t, func(l *lan) {
		t := l.t
		s := discovery.NewScanner(l.names)
		defer s.Close()
		// The pointer lets the scanner ask for B whole; A is pointed to and
		// discovered by the same packet, so two reactions want its TXT.
		l.receive(ptr(chType, chInstA), ptr(chType, chInstB), srv(chInstA, chHostA))
		got := l.take()
		wantPackets(t, "pointers and one SRV", got, []string{chInstA + " TXT", chInstB + " SRV", chInstB + " TXT"})
		wantEqual(t, "known answers", got[0].answers, []string{chInstA + " SRV"})
		// Both instances complete, no address: one packet for both hosts.
		// B, discovered by this packet, is taken up before the change to
		// A's records is told.
		l.receive(txt(chInstA, `"D=1" "CM=1"`), srv(chInstB, chHostB), txt(chInstB, `"D=2" "CM=1"`))
		wantPackets(t, "devices without an address", l.take(),
			[]string{chHostB + " A", chHostB + " AAAA", chHostA + " A", chHostA + " AAAA"})
		// Nothing open: no packet at all, now or later.
		l.receive(chHostA+" 120 A 192.0.2.1", chHostB+" 120 A 192.0.2.2")
		l.advance(time.Minute)
		wantPackets(t, "nothing open", l.take())
	})
}

// TestCharacterization_ViewChangeAsksInTheSamePacket pins that a response
// causes one packet also where a view's change leads to a further question:
// what the records themselves leave open is asked for first, the host a
// resolution now needs behind it. It pinned two packets until matter.js was
// measured (TestParityDiscovery_OneQueryPerResponse).
func TestCharacterization_ViewChangeAsksInTheSamePacket(t *testing.T) {
	t.Parallel()
	characterize(t, func(l *lan) {
		t := l.t
		s := discovery.NewScanner(l.names)
		defer s.Close()
		svc := l.names.Service(chCFID, chNode)
		defer svc.Close()
		q := svc.Name().QName()
		ctx, cancel := context.WithCancel(t.Context())
		wait := background(func() error { _, err := svc.Resolve(ctx); return err })
		l.take()
		l.receive(srv(q, chHostA), txt(q, `"SII=500"`), ptr(chType, chInstB))
		wantPackets(t, "a pointer and a new target", l.take(),
			[]string{chInstB + " SRV", chInstB + " TXT", chHostA + " A", chHostA + " AAAA"})
		cancel()
		if err := wait(); !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	})
}

// TestCharacterization_RetryTimes pins when a discovery's packets leave:
// the first at once, then doubling from one second; the jitter is added to
// each interval, and the longest is the default hour.
func TestCharacterization_RetryTimes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		random uint32
		want   []time.Duration
	}{
		{"no jitter", 0, []time.Duration{0, time.Second, 3 * time.Second, 7 * time.Second, 15 * time.Second}},
		{"most jitter", math.MaxUint32, []time.Duration{0, 1199 * time.Millisecond, 3598 * time.Millisecond, 8397 * time.Millisecond, 17996 * time.Millisecond}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			characterizeJitter(t, tc.random, func(l *lan) {
				t := l.t
				ctx, cancel := context.WithCancel(t.Context())
				wait := background(func() error {
					return l.names.Solicitor().Discover(ctx, discovery.Discovery{Solicitation: ask(l.names, chInstA, mdns.DNSTypeSRV)})
				})
				l.advance(20 * time.Second)
				wantEqual(t, "packets at", times(l.take()), tc.want)
				l.advance(5 * time.Hour)
				got := times(l.take())
				for i := len(got) - 2; i < len(got); i++ {
					if gap := got[i] - got[i-1]; gap != time.Hour {
						t.Fatalf("interval %v at the end of the schedule, want an hour", gap)
					}
				}
				cancel()
				if err := wait(); err != nil {
					t.Fatal(err)
				}
				l.advance(5 * time.Hour)
				wantPackets(t, "after the caller left", l.take())
			})
		})
	}
}

// TestCharacterization_SearchPackets pins a commissionable search's
// packets: the two names share the first one and, as their timers stay due
// together, every retry, at most half a minute apart. It pinned a packet
// for each name until matter.js was measured
// (TestParityDiscovery_RetriesDueTogether).
func TestCharacterization_SearchPackets(t *testing.T) {
	t.Parallel()
	characterize(t, func(l *lan) {
		t := l.t
		s := discovery.NewScanner(l.names)
		defer s.Close()
		ctx, cancel := context.WithCancel(t.Context())
		wait := background(func() error {
			_, err := s.FindCommissionable(ctx, discovery.ByLongDiscriminator(3840), nil)
			return err
		})
		sub := "_L3840._sub." + chType
		wantPackets(t, "the first packet", l.take(), []string{chType + " PTR", sub + " PTR"})
		l.advance(time.Second)
		wantPackets(t, "the first retry", l.take(), []string{chType + " PTR", sub + " PTR"})
		l.advance(90 * time.Second)
		got := times(l.take())
		want := []time.Duration{3, 7, 15, 31, 61, 91}
		for i := range want {
			want[i] *= time.Second
		}
		wantEqual(t, "retries at", got, want)
		cancel()
		if err := wait(); err != nil {
			t.Fatalf("a search ended by its context: %v", err)
		}
		l.advance(time.Hour)
		wantPackets(t, "after the search", l.take())
	})
}

// TestCharacterization_SharedDiscovery pins one schedule per name: a
// second caller neither queries nor restarts it, its own record types and
// retries do not count, the discovery lasts until the last caller leaves,
// and the caller after that starts from the beginning.
func TestCharacterization_SharedDiscovery(t *testing.T) {
	t.Parallel()
	characterize(t, func(l *lan) {
		t := l.t
		discover := func(ctx context.Context, r clock.RetrySchedule, types ...mdns.DNSType) func() error {
			wait := background(func() error {
				return l.names.Solicitor().Discover(ctx, discovery.Discovery{Solicitation: ask(l.names, chInstA, types...), Retries: r})
			})
			synctest.Wait()
			return wait
		}
		ctx1, cancel1 := context.WithCancel(t.Context())
		ctx2, cancel2 := context.WithCancel(t.Context())
		wait1 := discover(ctx1, clock.RetrySchedule{}, mdns.DNSTypeSRV)
		wantPackets(t, "first caller", l.take(), []string{chInstA + " SRV"})
		l.advance(500 * time.Millisecond)
		wait2 := discover(ctx2, clock.RetrySchedule{InitialInterval: time.Millisecond}, mdns.DNSTypeTXT)
		wantPackets(t, "second caller", l.take())
		cancel1()
		if err := wait1(); err != nil {
			t.Fatal(err)
		}
		l.advance(3 * time.Second)
		got := l.take()
		wantPackets(t, "after the first caller left", got, []string{chInstA + " SRV"}, []string{chInstA + " SRV"})
		wantEqual(t, "retries at", times(got), []time.Duration{time.Second, 3 * time.Second})
		cancel2()
		if err := wait2(); err != nil {
			t.Fatal(err)
		}
		l.advance(time.Minute)
		wantPackets(t, "after both left", l.take())

		ctx3, cancel3 := context.WithCancel(t.Context())
		wait3 := discover(ctx3, clock.RetrySchedule{}, mdns.DNSTypeTXT)
		l.advance(time.Second)
		wantPackets(t, "a new caller", l.take(), []string{chInstA + " TXT"}, []string{chInstA + " TXT"})
		cancel3()
		if err := wait3(); err != nil {
			t.Fatal(err)
		}
	})
}

// TestCharacterization_EndedContextStillAsksOnce pins that a discovery
// started on an ended context sends its first query and returns nil, and
// that nothing follows it.
func TestCharacterization_EndedContextStillAsksOnce(t *testing.T) {
	t.Parallel()
	characterize(t, func(l *lan) {
		t := l.t
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if err := l.names.Solicitor().Discover(ctx, discovery.Discovery{Solicitation: ask(l.names, chInstA, mdns.DNSTypeSRV)}); err != nil {
			t.Fatal(err)
		}
		l.advance(time.Hour)
		wantPackets(t, "an ended context", l.take(), []string{chInstA + " SRV"})
	})
}

// TestCharacterization_ScheduleRunsOut pins that a bounded discovery sends
// its last query, waits out the interval after it and returns nil.
func TestCharacterization_ScheduleRunsOut(t *testing.T) {
	t.Parallel()
	characterize(t, func(l *lan) {
		t := l.t
		returned := time.Duration(-1)
		wait := background(func() error {
			err := l.names.Solicitor().Discover(t.Context(), discovery.Discovery{
				Solicitation: ask(l.names, chInstA, mdns.DNSTypeSRV), Retries: clock.RetrySchedule{Timeout: 5 * time.Second},
			})
			returned = l.clk.Now().Sub(l.begin)
			return err
		})
		l.advance(time.Minute)
		if err := wait(); err != nil {
			t.Fatal(err)
		}
		wantEqual(t, "packets at", times(l.take()), []time.Duration{0, time.Second, 3 * time.Second, 5 * time.Second})
		if returned != 5*time.Second {
			t.Fatalf("Discover returned at %v, want 5s", returned)
		}
	})
}

// TestCharacterization_SendFailureIsLoggedOnly pins that a send error
// reaches no caller: it is one warning in the log, and the retries go on.
func TestCharacterization_SendFailureIsLoggedOnly(t *testing.T) {
	t.Parallel()
	characterize(t, func(l *lan) {
		t := l.t
		l.onSend = func(n int) error {
			if n == 0 {
				return errLinkDown
			}
			return nil
		}
		ctx, cancel := context.WithCancel(t.Context())
		wait := background(func() error {
			return l.names.Solicitor().Discover(ctx, discovery.Discovery{Solicitation: ask(l.names, chInstA, mdns.DNSTypeSRV)})
		})
		l.advance(time.Second)
		wantEqual(t, "packets at", times(l.take()), []time.Duration{0, time.Second})
		if log := l.log.String(); strings.Count(log, errLinkDown.Error()) != 1 || !strings.Contains(log, "level=WARN msg=matter.discovery.solicit") {
			t.Fatalf("log = %q", log)
		}
		cancel()
		if err := wait(); err != nil {
			t.Fatal(err)
		}
	})
}

// TestCharacterization_AssociatedNamesAreReadPerPacket pins that a
// discovery's associated names are asked for once per packet, when it is
// built, and that their records follow the asked name's own.
func TestCharacterization_AssociatedNamesAreReadPerPacket(t *testing.T) {
	t.Parallel()
	characterize(t, func(l *lan) {
		t := l.t
		l.receive(srv(chInstA, chHostA), srv(chInstB, chHostB), chHostA+" 120 A 192.0.2.1", chHostB+" 120 A 192.0.2.2")
		hosts := []*discovery.Name{l.names.Get(chHostA), l.names.Get(chHostB)}
		calls := 0
		sol := ask(l.names, chInstA, mdns.DNSTypeSRV)
		sol.AssociatedNames = func() []*discovery.Name {
			calls++
			return hosts[:calls]
		}
		ctx, cancel := context.WithCancel(t.Context())
		wait := background(func() error { return l.names.Solicitor().Discover(ctx, discovery.Discovery{Solicitation: sol}) })
		l.advance(time.Second)
		cancel()
		if err := wait(); err != nil {
			t.Fatal(err)
		}
		got := l.take()
		if len(got) != 2 || calls != 2 {
			t.Fatalf("%d packets, %d reads, want 2 and 2", len(got), calls)
		}
		wantEqual(t, "first packet", got[0].answers, []string{chInstA + " SRV", chHostA + " A"})
		wantEqual(t, "second packet", got[1].answers, []string{chInstA + " SRV", chHostA + " A", chHostB + " A"})
	})
}

// TestCharacterization_RetryTimerAfterItsDiscoveryEnded pins that a retry
// timer that has fired sends nothing once its discovery has ended, whether
// it fires before or after the end is processed: a send that hangs holds
// the cache while the last caller leaves and the timer comes due.
func TestCharacterization_RetryTimerAfterItsDiscoveryEnded(t *testing.T) {
	t.Parallel()
	characterize(t, func(l *lan) {
		t := l.t
		ctx, cancel := context.WithCancel(t.Context())
		wait := background(func() error {
			return l.names.Solicitor().Discover(ctx, discovery.Discovery{Solicitation: ask(l.names, chInstA, mdns.DNSTypeSRV)})
		})
		other := ask(l.names, chInstB, mdns.DNSTypeSRV)
		wantPackets(t, "the discovery", l.take(), []string{chInstA + " SRV"})
		release := make(chan struct{})
		l.mu.Lock()
		l.onSend = func(int) error { <-release; return nil }
		l.mu.Unlock()
		go l.names.Solicitor().Solicit(other)
		synctest.Wait()
		cancel()
		synctest.Wait()
		l.clk.Advance(time.Second)
		close(release)
		if err := wait(); err != nil {
			t.Fatal(err)
		}
		l.advance(time.Hour)
		wantPackets(t, "after the end", l.take(), []string{chInstB + " SRV"})
	})
}

// TestCharacterization_ConnectionThatStopsReceiving pins that a cache
// whose connection delivers no more responses keeps asking and answering.
func TestCharacterization_ConnectionThatStopsReceiving(t *testing.T) {
	t.Parallel()
	characterize(t, func(l *lan) {
		t := l.t
		l.receive(srv(chInstA, chHostA))
		close(l.out)
		synctest.Wait()
		if !l.names.Has(chInstA) {
			t.Fatal("the cached name went with the responses")
		}
		l.names.Solicitor().Solicit(ask(l.names, chInstA, mdns.DNSTypeTXT))
		wantPackets(t, "a query", l.take(), []string{chInstA + " TXT"})
		l.advance(126 * time.Second)
		if l.names.Has(chInstA) {
			t.Fatal("the record outlived its lifetime")
		}
	})
}
