// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package discovery_test

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/client/discovery"
	"thingfabric.dev/go-fabric/mdns"
)

// describe is a watched state in one word per record: the label, the
// record types and values, "gone" once undiscovered.
func describe(st discovery.NameState) string {
	label, _, _ := strings.Cut(st.QName, ".")
	parts := []string{label[:1]}
	for i := range st.Records {
		switch r := &st.Records[i]; r.Type {
		case mdns.DNSTypeSRV:
			parts = append(parts, "srv="+r.SRV.Target)
		case mdns.DNSTypeTXT:
			d, _ := st.Parameters.Get("D")
			parts = append(parts, "D="+d)
		default:
			parts = append(parts, r.Type.String())
		}
	}
	if !st.Discovered {
		parts = append(parts, "gone")
	}
	return strings.Join(parts, " ")
}

func watchEvents(l *lan, who string) (stop func()) {
	return l.names.Watch([]string{"." + chType}, func(st discovery.NameState) { l.event(who + describe(st)) })
}

// TestCharacterization_WatchOncePerNameAndPacket pins the callbacks one
// packet causes: one per name with the state after the whole packet, in
// the order the names first appear in it, each watch in the order it was
// started; all of them before the packet's query leaves.
func TestCharacterization_WatchOncePerNameAndPacket(t *testing.T) {
	t.Parallel()
	characterize(t, func(l *lan) {
		t := l.t
		s := discovery.NewScanner(l.names)
		defer s.Close()
		defer watchEvents(l, "1:")()
		defer watchEvents(l, "2:")()
		l.receive(srv(chInstB, chHostB), srv(chInstA, chHostA), txt(chInstB, `"D=1" "CM=1"`))
		wantEqual(t, "first packet", l.takeEvents(), []string{
			"1:B srv=hostb.local D=1", "2:B srv=hostb.local D=1", "1:A srv=hosta.local", "2:A srv=hosta.local", "send",
		})
		// A known name's refresh is told although nothing moved.
		l.receive(srv(chInstA, chHostA))
		wantEqual(t, "a refresh", l.takeEvents(), []string{"1:A srv=hosta.local", "2:A srv=hosta.local"})
		// The packet both withdraws and renews: the last word counts, and
		// the withdrawal is not told by itself.
		l.receive(goodbye(srv(chInstA, chHostA)), srv(chInstA, chHostA))
		l.advance(10 * time.Second)
		wantEqual(t, "withdrawn and renewed", l.takeEvents(), []string{"1:A srv=hosta.local", "2:A srv=hosta.local"})
	})
}

// TestCharacterization_WatchOrderFollowsThePackets pins the order over
// packets: the callbacks of an earlier packet come before those of a later
// one, and a discovered name is told at once, before Watch returns.
func TestCharacterization_WatchOrderFollowsThePackets(t *testing.T) {
	t.Parallel()
	characterize(t, func(l *lan) {
		t := l.t
		l.receive(srv(chInstB, chHostB))
		l.receive(srv(chInstA, chHostA))
		stop := watchEvents(l, "")
		wantEqual(t, "when Watch returned", l.takeEvents(), []string{"B srv=hostb.local", "A srv=hosta.local"})
		want := make([]string, 0, 20)
		for i := range 20 {
			l.out <- response(t, txt(fmt.Sprintf("%c.%s", 'C'+i, chType), fmt.Sprintf(`"D=%d"`, i)))
			want = append(want, fmt.Sprintf("%c D=%d", 'C'+i, i))
		}
		synctest.Wait()
		wantEqual(t, "packets in a row", l.takeEvents(), want)
		stop()
		stop()
		l.receive(txt(chInstA, `"D=99"`))
		wantEqual(t, "after stop", l.takeEvents(), nil)
	})
}

// TestCharacterization_WatchOnExpiry pins what the end of records tells:
// records ending at one instant are one callback, the name's last record
// is told once as gone and never as an empty state before it, and a name
// that returns is told again.
func TestCharacterization_WatchOnExpiry(t *testing.T) {
	t.Parallel()
	characterize(t, func(l *lan) {
		t := l.t
		defer watchEvents(l, "")()
		l.receive(srv(chInstA, chHostA), txt(chInstA, `"D=1"`), "!"+chInstB+" 60 SRV 0 0 5540 "+chHostB, txt(chInstB, `"D=2"`))
		l.takeEvents()
		l.advance(63*time.Second - time.Millisecond)
		wantEqual(t, "before the first end", l.takeEvents(), nil)
		l.advance(time.Millisecond)
		wantEqual(t, "a minute's record with its grace", l.takeEvents(), []string{"B D=2"})
		// B's TXT and A's two records end together; the order between the
		// two names is not defined.
		l.advance(63 * time.Second)
		got := l.takeEvents()
		if len(got) != 2 || got[0] == got[1] || !strings.HasSuffix(got[0], " gone") || !strings.HasSuffix(got[1], " gone") {
			t.Fatalf("at the last end: %q", got)
		}
		if l.names.Has(chInstA) || l.names.Has(chInstB) || l.names.Has(chHostA) || l.names.Has(chHostB) {
			t.Fatal("a name without records and observers stayed")
		}
		l.receive(srv(chInstA, chHostB))
		wantEqual(t, "a return", l.takeEvents(), []string{"A srv=hostb.local"})
	})
}

// TestCharacterization_RefreshOutrunsTheExpiry pins that a record
// refreshed before its end lives on: the end set for the older copy does
// nothing.
func TestCharacterization_RefreshOutrunsTheExpiry(t *testing.T) {
	t.Parallel()
	characterize(t, func(l *lan) {
		t := l.t
		l.receive(srv(chInstA, chHostA))
		l.advance(125 * time.Second)
		l.receive(srv(chInstA, chHostA))
		defer watchEvents(l, "")()
		l.takeEvents()
		l.advance(126*time.Second - time.Millisecond)
		wantEqual(t, "past the older copy's end", l.takeEvents(), nil)
		l.advance(time.Millisecond)
		wantEqual(t, "at the refreshed end", l.takeEvents(), []string{"A gone"})
	})
}

// TestCharacterization_UnusedNameGoesAfterTheBatch pins when a name
// without records leaves: a packet that first leaves it unused and then
// uses it — by a record of its own or as another name's target — keeps
// it, the same one a caller already holds; one that only leaves it unused does not, and a view keeps it until
// it closes.
func TestCharacterization_UnusedNameGoesAfterTheBatch(t *testing.T) {
	t.Parallel()
	notHere := chInstA + " 120 SRV 0 0 0 " + chHostA
	for _, tc := range []struct {
		name    string
		records []string
		kept    bool
	}{
		{"unused", []string{notHere}, false},
		{"then its own record", []string{notHere, txt(chInstA, `"D=1"`)}, true},
		{"then another name's target", []string{notHere, srv(chInstB, chInstA)}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			characterize(t, func(l *lan) {
				t := l.t
				before := l.names.Get(chInstA)
				l.receive(tc.records...)
				if got := l.names.Has(chInstA); got != tc.kept {
					t.Fatalf("cached = %v, want %v", got, tc.kept)
				}
				if same := l.names.Get(chInstA) == before; same != tc.kept {
					t.Fatalf("the name handed out before is the cached one: %v, want %v", same, tc.kept)
				}
			})
		})
	}
	t.Run("a view keeps it", func(t *testing.T) {
		t.Parallel()
		characterize(t, func(l *lan) {
			t := l.t
			l.receive(srv(chInstA, chHostA))
			first, second := discovery.NewService(l.names, chInstA), discovery.NewService(l.names, chInstA)
			name := l.names.Get(chInstA)
			l.advance(5 * time.Minute)
			if name.IsDiscovered() || !l.names.Has(chInstA) {
				t.Fatalf("discovered %v, cached %v: want an empty name kept", name.IsDiscovered(), l.names.Has(chInstA))
			}
			first.Close()
			if !l.names.Has(chInstA) {
				t.Fatal("the name left with the first of two views")
			}
			second.Close()
			if l.names.Has(chInstA) {
				t.Fatal("the name stayed after its last view")
			}
		})
	})
}

// TestCharacterization_ConcurrentUse pins what holds while packets, getters
// and callbacks run side by side: a getter and a callback see a packet
// whole or not at all, callbacks run one at a time, and every packet is
// told.
func TestCharacterization_ConcurrentUse(t *testing.T) {
	t.Parallel()
	characterize(t, func(l *lan) {
		t := l.t
		const senders, perSender = 4, 8
		var running, calls atomic.Int32
		var torn atomic.Int32
		whole := func(records []discovery.Record) {
			srvs, txts := 0, 0
			for i := range records {
				switch records[i].Type {
				case mdns.DNSTypeSRV:
					srvs++
				case mdns.DNSTypeTXT:
					txts++
				default:
				}
			}
			if srvs != txts {
				torn.Add(1)
			}
		}
		stop := l.names.Watch([]string{chType}, func(st discovery.NameState) {
			if running.Add(1) != 1 {
				t.Error("two callbacks at a time")
			}
			whole(st.Records)
			calls.Add(1)
			running.Add(-1)
		})
		defer stop()
		// Each sender announces an instance of its own, whose records stay
		// within what one name holds.
		names := make([]*discovery.Name, senders)
		for s := range senders {
			names[s] = l.names.Get(fmt.Sprintf("%016X.%s", s+1, chType))
		}
		var wg sync.WaitGroup
		for s, name := range names {
			wg.Go(func() {
				for i := range perSender {
					k := s*perSender + i + 1
					l.out <- response(t,
						fmt.Sprintf("%s 120 SRV 0 0 %d %s", name.QName(), k, chHostA),
						fmt.Sprintf(`%s 120 TXT "D=%d"`, name.QName(), k))
				}
			})
			wg.Go(func() {
				had := 0
				for range 50 {
					records := name.Records()
					whole(records)
					if len(records) < had {
						t.Error("a later read saw fewer records")
					}
					had = len(records)
					l.names.DiscoveredNames()
				}
			})
		}
		wg.Wait()
		synctest.Wait()
		if n := torn.Load(); n != 0 {
			t.Fatalf("%d reads saw half a packet", n)
		}
		if got := calls.Load(); got != senders*perSender {
			t.Fatalf("%d callbacks for %d packets", got, senders*perSender)
		}
		for _, name := range names {
			if got := len(name.Records()); got != 2*perSender {
				t.Fatalf("%s has %d records, want %d", name.QName(), got, 2*perSender)
			}
		}
	})
}

// TestCharacterization_GetterSeesThePrecedingCall pins that what a call
// did is visible to the next one, without waiting.
func TestCharacterization_GetterSeesThePrecedingCall(t *testing.T) {
	t.Parallel()
	characterize(t, func(l *lan) {
		t := l.t
		svc := discovery.NewService(l.names, chInstA)
		st := svc.Status()
		for range 100 {
			at := l.clk.Now()
			st.SetReachable(true)
			st.SetLastReceiptAt(at)
			if !st.Reachable() || !svc.Reachable() || !st.LastReceiptAt().Equal(at) {
				t.Fatal("a getter answered from before the setter")
			}
			st.SetReachable(false)
			if st.Reachable() {
				t.Fatal("still reachable")
			}
			l.clk.Advance(time.Millisecond)
		}
		svc.Close()
		if l.names.Has(chInstA) {
			t.Fatal("the view's name outlived Close")
		}
	})
}

// TestCharacterization_ServiceTellsAPacketOnce pins a view's change signal:
// it comes when the whole packet is in, one for any number of changes, also
// for changes nobody has taken up; a refresh that moves nothing gives none.
func TestCharacterization_ServiceTellsAPacketOnce(t *testing.T) {
	t.Parallel()
	characterize(t, func(l *lan) {
		t := l.t
		svc := discovery.NewService(l.names, chInstA)
		defer svc.Close()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		changes := svc.Changes(ctx)
		pending := func() int {
			n := 0
			for {
				select {
				case _, ok := <-changes:
					if !ok {
						t.Fatal("the channel closed")
					}
					n++
				default:
					return n
				}
			}
		}
		if n := pending(); n != 0 {
			t.Fatalf("%d signals before any change", n)
		}
		seen := background(func() int { <-changes; return len(svc.Addresses()) })
		l.receive(srv(chInstA, chHostA), txt(chInstA, `"D=1"`), chHostA+" 120 A 192.0.2.1", chHostA+" 120 A 192.0.2.2", chHostA+" 120 AAAA fd00::1")
		if n := seen(); n != 3 {
			t.Fatalf("the signal came with %d of 3 addresses", n)
		}
		if n := pending(); n != 0 {
			t.Fatalf("%d more signals for the packet", n)
		}
		l.receive(srv(chInstA, chHostA), txt(chInstA, `"D=1"`), chHostA+" 120 A 192.0.2.1")
		if n := pending(); n != 0 {
			t.Fatalf("%d signals for a refresh", n)
		}
		l.receive(txt(chInstA, `"D=2"`))
		l.receive(chHostA + " 120 A 192.0.2.3")
		if n := pending(); n != 1 {
			t.Fatalf("%d signals for two changes nobody took, want 1", n)
		}
	})
}

// TestCharacterization_GoodbyeWithoutARecord pins that a withdrawal of
// something the cache does not hold changes nothing: a known name is not
// told, an unknown one does not stay.
func TestCharacterization_GoodbyeWithoutARecord(t *testing.T) {
	t.Parallel()
	characterize(t, func(l *lan) {
		t := l.t
		l.receive(srv(chInstA, chHostA))
		stop := watchEvents(l, "")
		defer stop()
		l.takeEvents()
		l.receive(goodbye(txt(chInstA, `"D=1"`)), goodbye(srv(chInstB, chHostB)), chHostB+" 0 A 192.0.2.1", chHostA+" 0 A 192.0.2.1")
		l.advance(10 * time.Second)
		wantEqual(t, "callbacks", l.takeEvents(), nil)
		if !l.names.Has(chInstA) || l.names.Has(chInstB) || l.names.Has(chHostB) {
			t.Fatal("the cache's names changed")
		}
	})
}

// TestCharacterization_AddressesAheadOfTheirService pins addresses that
// arrive before a service names their host: each waits for its own
// lifetime, counted from its arrival also once the service has come.
func TestCharacterization_AddressesAheadOfTheirService(t *testing.T) {
	t.Parallel()
	characterize(t, func(l *lan) {
		t := l.t
		l.receive(txt(chInstB, `"D=1"`), chHostA+" 20 A 192.0.2.1", chHostA+" 60 A 192.0.2.2", aaaa(chHostA, "fd00::1"))
		if l.names.Has(chHostA) {
			t.Fatal("a host no service names is in the cache")
		}
		l.advance(30 * time.Second)
		l.receive(srv(chInstA, chHostA))
		svc := discovery.NewService(l.names, chInstA)
		defer svc.Close()
		held := func() []string {
			addrs := svc.Addresses()
			out := make([]string, 0, len(addrs))
			for _, a := range addrs {
				out = append(out, a.IP.String())
			}
			return out
		}
		wantEqual(t, "when the service comes", held(), []string{"fd00::1", "192.0.2.2"})
		l.advance(33*time.Second - time.Millisecond)
		wantEqual(t, "before the second end", held(), []string{"fd00::1", "192.0.2.2"})
		l.advance(time.Millisecond)
		wantEqual(t, "at the second end", held(), []string{"fd00::1"})
	})
}
