// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package discovery_test

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/client/discovery"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/mdns"
)

// reader takes the elements an address stream has ready.
type reader struct {
	t  *testing.T
	ch <-chan discovery.AddressChange
}

func (r reader) next() string {
	r.t.Helper()
	synctest.Wait()
	select {
	case c, ok := <-r.ch:
		synctest.Wait() // the stream is at its next element or idle
		if !ok {
			return "closed"
		}
		if c.Kind == discovery.AddressDeleted {
			return "-" + c.Address.IP.String()
		}
		return "+" + c.Address.IP.String()
	default:
		return "nothing"
	}
}

func (r reader) want(what string, want ...string) {
	r.t.Helper()
	got := make([]string, 0, len(want))
	for range want {
		got = append(got, r.next())
	}
	wantEqual(r.t, what, got, want)
}

func a(host, ip string) string { return host + " 120 A " + ip }

func aaaa(host, ip string) string { return host + " 120 AAAA " + ip }

// TestCharacterization_AddressStreamOrder pins what a reader of the stream
// gets: the known addresses, then per round the deletions before the
// additions, each most desirable first whatever the order in the packet.
func TestCharacterization_AddressStreamOrder(t *testing.T) {
	t.Parallel()
	characterize(t, func(l *lan) {
		t := l.t
		l.receive(srv(chInstA, chHostA), a(chHostA, "192.0.2.1"), aaaa(chHostA, "fd00::1"))
		svc := discovery.NewService(l.names, chInstA)
		defer svc.Close()
		r := reader{t, svc.AddressChanges(t.Context())}
		r.want("known addresses", "+fd00::1", "+192.0.2.1", "nothing")
		l.receive(a(chHostA, "192.0.2.2"), aaaa(chHostA, "fd00::2"))
		r.want("one packet", "+fd00::2", "+192.0.2.2", "nothing")
		// The reader falls behind: one element waits for it while two old
		// addresses leave and a new one comes; the next round has all three.
		l.receive(aaaa(chHostA, "fd00::3"))
		l.receive(chHostA+" 0 A 192.0.2.1", chHostA+" 0 AAAA fd00::1")
		l.advance(time.Second)
		l.receive(aaaa(chHostA, "fd00::4"))
		r.want("a reader that fell behind", "+fd00::3", "-fd00::1", "-192.0.2.1", "+fd00::4", "nothing")
	})
}

// TestCharacterization_AddressStreamRestart pins the round a change
// interrupts: the set is read again, nothing is delivered twice, and what
// the interrupted round had not handed over comes in the next, an addition
// and a deletion alike (ahead of matter.js, by_design
// BD-Matter-Discovery-InterruptedRound).
func TestCharacterization_AddressStreamRestart(t *testing.T) {
	t.Parallel()
	characterize(t, func(l *lan) {
		t := l.t
		l.receive(srv(chInstA, chHostA), aaaa(chHostA, "fd00::1"), aaaa(chHostA, "fd00::2"), aaaa(chHostA, "fd00::3"))
		svc := discovery.NewService(l.names, chInstA)
		defer svc.Close()
		r := reader{t, svc.AddressChanges(t.Context())}
		r.want("before the change", "+fd00::1")
		// fd00::2 waits for the reader when fd00::4 arrives; fd00::3 was
		// next in that round.
		l.receive(aaaa(chHostA, "fd00::4"))
		r.want("after the change", "+fd00::2", "+fd00::3", "+fd00::4", "nothing")
		if got := len(svc.Addresses()); got != 4 {
			t.Fatalf("%d addresses known, want 4", got)
		}
		// fd00::1's deletion waits for the reader when fd00::5 arrives;
		// fd00::2's was next in that round.
		l.receive(chHostA+" 0 AAAA fd00::1", chHostA+" 0 AAAA fd00::2")
		l.advance(time.Second)
		l.receive(aaaa(chHostA, "fd00::5"))
		r.want("an interrupted round of deletions", "-fd00::1", "-fd00::2", "+fd00::5", "nothing")
	})
}

// TestCharacterization_AddressStreamEnds pins the ends of a stream: with
// its context and with its view while an element waits for its reader, and
// with the cache while none does. Each closes the channel.
func TestCharacterization_AddressStreamEnds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		take bool
		end  func(t *testing.T, l *lan, svc *discovery.Service, cancel func())
	}{
		{"context, element waiting", false, func(_ *testing.T, _ *lan, _ *discovery.Service, cancel func()) { cancel() }},
		{"context, idle", true, func(_ *testing.T, _ *lan, _ *discovery.Service, cancel func()) { cancel() }},
		{"view, element waiting", false, func(_ *testing.T, _ *lan, svc *discovery.Service, _ func()) { svc.Close() }},
		{"view, idle", true, func(_ *testing.T, _ *lan, svc *discovery.Service, _ func()) { svc.Close() }},
		{"cache, idle", true, func(_ *testing.T, l *lan, _ *discovery.Service, _ func()) { _ = l.names.Close() }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			characterize(t, func(l *lan) {
				t := l.t
				l.receive(srv(chInstA, chHostA), aaaa(chHostA, "fd00::1"))
				svc := discovery.NewService(l.names, chInstA)
				defer svc.Close()
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				r := reader{t, svc.AddressChanges(ctx)}
				if tc.take {
					r.want("the known address", "+fd00::1", "nothing")
				}
				tc.end(t, l, svc, cancel)
				r.want("after the end", "closed")
			})
		})
	}
}

// TestCharacterization_ServiceChangesEnds pins the ends of the change
// signal: with its context or the cache, not with the view.
func TestCharacterization_ServiceChangesEnds(t *testing.T) {
	t.Parallel()
	characterize(t, func(l *lan) {
		t := l.t
		svc := discovery.NewService(l.names, chInstA)
		ctx, cancel := context.WithCancel(t.Context())
		byCtx, byCache := svc.Changes(ctx), svc.Changes(t.Context())
		state := func(ch <-chan struct{}) string {
			synctest.Wait()
			select {
			case _, ok := <-ch:
				if ok {
					return "signal"
				}
				return "closed"
			default:
				return "open"
			}
		}
		svc.Close()
		wantEqual(t, "after the view", []string{state(byCtx), state(byCache)}, []string{"open", "open"})
		cancel()
		wantEqual(t, "after the context", []string{state(byCtx), state(byCache)}, []string{"closed", "open"})
		_ = l.names.Close()
		wantEqual(t, "after the cache", []string{state(byCache)}, []string{"closed"})
	})
}

var chCFID = [8]byte{1, 2, 3, 4, 5, 6, 7, 8}

const chNode = datatype.NodeID(0x42)

type resolved struct {
	addrs int
	err   error
}

// TestCharacterization_ResolutionPackets pins a resolution on the wire:
// SRV and TXT at once, a second resolution of the same view adding no
// packet, the target's addresses asked for in the packet a change of the
// view causes, and both resolutions ending with the packet that brings
// addresses, with all of them; the queries stop there. An SRV without an
// address is no change of the view: its host is asked for only once a new
// TXT or an address change comes.
func TestCharacterization_ResolutionPackets(t *testing.T) {
	t.Parallel()
	characterize(t, func(l *lan) {
		t := l.t
		svc := l.names.Service(chCFID, chNode)
		defer svc.Close()
		q := svc.Name().QName()
		resolve := func(ctx context.Context) func() resolved {
			return background(func() resolved {
				addrs, err := svc.Resolve(ctx)
				return resolved{len(addrs), err}
			})
		}
		first := resolve(t.Context())
		wantPackets(t, "the start", l.take(), []string{q + " SRV", q + " TXT"})
		ctx, cancel := context.WithCancel(t.Context())
		second, third := resolve(ctx), resolve(t.Context())
		wantPackets(t, "more callers", l.take())
		cancel()
		if got := second(); !errors.Is(got.err, context.Canceled) || got.addrs != 0 {
			t.Fatalf("a cancelled resolution returned %+v", got)
		}
		l.receive(srv(q, chHostA))
		wantPackets(t, "after the SRV alone", l.take())
		l.receive(txt(q, `"SII=500"`))
		wantPackets(t, "after the TXT", l.take(), []string{chHostA + " A", chHostA + " AAAA"})
		l.clk.Advance(time.Millisecond)
		l.receive(txt(q, `"SAI=300"`))
		wantPackets(t, "after a further change", l.take())
		l.advance(time.Second)
		got := l.take()
		// Two names, two retry timers at one instant: one packet, with the
		// service's records as known answers.
		wantPackets(t, "the retry", got, []string{q + " SRV", q + " TXT", chHostA + " A", chHostA + " AAAA"})
		wantEqual(t, "known answers", got[0].answers, []string{q + " SRV", q + " TXT", q + " TXT"})
		l.receive(aaaa(chHostA, "fd00::1"), a(chHostA, "192.0.2.1"))
		for _, wait := range []func() resolved{first, third} {
			if got := wait(); got.err != nil || got.addrs != 2 {
				t.Fatalf("the resolution returned %+v, want both addresses", got)
			}
		}
		l.advance(time.Minute)
		wantPackets(t, "after the end", l.take())
	})
}

// TestCharacterization_ResolutionOnEndedContext pins that a resolution on
// an ended context asks once, returns the context's error and leaves
// nothing behind.
func TestCharacterization_ResolutionOnEndedContext(t *testing.T) {
	t.Parallel()
	characterize(t, func(l *lan) {
		t := l.t
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if _, err := l.names.ResolveOperational(ctx, chCFID, chNode); !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v", err)
		}
		q := discovery.OperationalQName(chCFID, chNode)
		if l.names.Has(q) {
			t.Fatal("the resolved name stayed")
		}
		l.advance(time.Hour)
		wantPackets(t, "an ended context", l.take(), []string{q + " SRV", q + " TXT"})
	})
}

// TestCharacterization_StatusDrivesOneResolution pins the status on the
// wire: attempts on an unreachable service share one resolution, its end
// is the address or the reachability, a further failure starts the next,
// and the view's Close ends the running one before it returns.
func TestCharacterization_StatusDrivesOneResolution(t *testing.T) {
	t.Parallel()
	characterize(t, func(l *lan) {
		t := l.t
		svc := l.names.Service(chCFID, chNode)
		st := svc.Status()
		q := svc.Name().QName()
		asks := []string{q + " SRV", q + " TXT"}
		one := st.Connecting()
		began := l.clk.Now()
		l.advance(500 * time.Millisecond)
		if !st.ConnectionInitiatedAt().Equal(began) {
			t.Fatal("the attempt's start moved")
		}
		two := st.Connecting()
		if !st.ConnectionInitiatedAt().Equal(l.clk.Now()) {
			t.Fatal("the latest attempt's start is not told")
		}
		wantPackets(t, "two attempts", l.take(), asks)
		one(false, nil)
		l.advance(500 * time.Millisecond)
		wantPackets(t, "one failed", l.take(), asks)
		if !st.IsConnecting() || !st.IsResolving() {
			t.Fatal("the attempt left or its resolution are gone")
		}
		two(true, nil)
		l.advance(time.Hour)
		wantPackets(t, "connected", l.take())
		if st.IsConnecting() || st.IsResolving() || !st.Reachable() || !st.ConnectionInitiatedAt().IsZero() {
			t.Fatal("a connected service is not at rest")
		}
		three := st.Connecting()
		wantPackets(t, "an attempt on a reachable service", l.take())
		st.SetReachable(false)
		wantPackets(t, "unreachable with an attempt left", l.take(), asks)
		svc.Close()
		if st.IsResolving() {
			t.Fatal("Close returned before the resolution ended")
		}
		l.advance(time.Hour)
		wantPackets(t, "after Close", l.take())
		three(false, errLinkDown)
	})
}

// TestCharacterization_BrowsePackets pins a browse on the wire: the type
// at once, then per response one packet with what the new instances lack;
// at its end the instances with an address are returned by name, and what
// only the browse asked for has left the cache's interest.
func TestCharacterization_BrowsePackets(t *testing.T) {
	t.Parallel()
	characterize(t, func(l *lan) {
		t := l.t
		const typ = "_box._tcp.local"
		x, y := "x."+typ, "y."+typ
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		wait := background(func() []discovery.Instance {
			got, err := l.names.Browse(ctx, typ)
			if err != nil {
				t.Errorf("Browse: %v", err)
			}
			return got
		})
		wantPackets(t, "the start", l.take(), []string{typ + " PTR"})
		l.receive(ptr(typ, y), ptr(typ, x), srv(x, chHostA))
		wantPackets(t, "two instances", l.take(),
			[]string{y + " SRV", y + " TXT", x + " TXT", chHostA + " A", chHostA + " AAAA"})
		l.receive(srv(y, chHostA), a(chHostA, "192.0.2.1"))
		wantPackets(t, "the rest", l.take())
		cancel()
		instances := wait()
		got := make([]string, 0, len(instances))
		for _, in := range instances {
			got = append(got, in.Name+" "+in.Addresses[0].String())
		}
		wantEqual(t, "instances", got, []string{"x 192.0.2.1:5540", "y 192.0.2.1:5540"})
		l.receive(txt("z."+typ, `"k=v"`))
		if l.names.Has("z." + typ) {
			t.Fatal("the type is admitted after the browse")
		}
		l.advance(time.Hour)
		wantPackets(t, "after the browse", l.take())
	})
}

var _ mdns.QueryConn = (*lan)(nil)
