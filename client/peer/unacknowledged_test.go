// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package peer

import (
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/transport/message"
)

// opcodeTo is the opcode and the destination of a datagram.
type opcodeTo struct {
	opcode uint8
	to     string
}

// unacknowledged sends a request to a peer that does not answer at addr1 and
// returns the channel of the send's outcome.
func unacknowledged(t *testing.T, h *harness, n nodeSide) <-chan error {
	t.Helper()
	h.udp.drain()
	x, err := h.mgr.Initiate(n.s, im.InteractionModelProtocolID, exchange.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(x.Close)
	sent := make(chan error, 1)
	go func() {
		sent <- x.Send(t.Context(), im.OpcodeInvokeRequest, []byte{0x15, 0x18}, exchange.SendOptions{})
	}()
	if d := h.udp.next(t); d.to.String() != addr1 {
		t.Fatalf("the request went to %v, want %s", d.to, addr1)
	}
	return sent
}

// playAt answers at addr as the node, a probe with a report and a request with
// an acknowledgement, until the send ended or rounds quarter seconds passed. It
// returns every datagram seen.
func playAt(t *testing.T, h *harness, n nodeSide, addr string, sent <-chan error, rounds int) (seen []opcodeTo, ended bool, err error) {
	t.Helper()
	for range rounds {
		synctest.Wait()
		for drained := false; !drained; {
			select {
			case d := <-h.udp.ch:
				hdr, proto, _ := n.read(t, d)
				seen = append(seen, opcodeTo{proto.Opcode, d.to.String()})
				if d.to.String() != addr {
					continue
				}
				switch proto.Opcode {
				case im.OpcodeReadRequest:
					n.answer(t, d)
				case im.OpcodeInvokeRequest:
					n.send(t, message.ProtocolHeader{HasAck: true, AckCounter: hdr.MessageCounter, Opcode: 0x10, ExchangeID: proto.ExchangeID}, nil)
				}
				synctest.Wait()
			default:
				drained = true
			}
		}
		select {
		case err := <-sent:
			return seen, true, err
		default:
		}
		h.clock.Advance(250 * time.Millisecond)
	}
	return seen, false, nil
}

func count(seen []opcodeTo, opcode uint8, to string) (n int) {
	for _, d := range seen {
		if d.opcode == opcode && d.to == to {
			n++
		}
	}
	return n
}

// TestUnacknowledgedRequestFollowsTheAddress: a device changed its address
// seconds after it was heard. The request that waits for its acknowledgement
// is answered at the new address, whether DNS-SD told the change before the
// request, between its transmissions, or once they are spent.
func TestUnacknowledgedRequestFollowsTheAddress(t *testing.T) {
	t.Parallel()
	for name, quarters := range map[string]int{"before": 0, "between": 5, "spent": 24} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				h, p, n := monitored(t)
				if quarters == 0 {
					h.announceAddrs(t, "fd00::2")
					synctest.Wait()
				}
				sent := unacknowledged(t, h, n)
				before, ended, _ := playAt(t, h, n, "", sent, quarters)
				if ended {
					t.Fatal("the send ended before the change")
				}
				if quarters > 0 {
					h.announceAddrs(t, "fd00::2")
				}
				seen, ended, err := playAt(t, h, n, addr2, sent, 12)
				if !ended || err != nil {
					t.Fatalf("the request ended %t with %v, before %v, then %v", ended, err, before, seen)
				}
				if got := count(seen, im.OpcodeInvokeRequest, addr2); got != 1 {
					t.Errorf("the request went %d times to the new address, want once: %v", got, seen)
				}
				if got := count(seen, im.OpcodeReadRequest, addr1); got != 0 {
					t.Errorf("the old address was probed: %v", seen)
				}
				if n.s.Route().String() != addr2 || n.s.IsPeerLost() || p.NewestSession() != n.s {
					t.Errorf("the session is at %v, lost %t", n.s.Route(), n.s.IsPeerLost())
				}
			})
		})
	}
}

// TestUnacknowledgedRequestLimits: no address is probed while DNS-SD still
// names the session's, and one that does not answer is probed once in a
// stabilisation delay, not at every retransmission; the session stays.
func TestUnacknowledgedRequestLimits(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		addrs  []string
		probes int
	}{
		"the address is still named": {[]string{"fd00::1", "fd00::2"}, 0},
		"no address answers":         {[]string{"fd00::2"}, probeMaxRetransmissions},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				h, _, n := monitored(t)
				h.announceAddrs(t, tc.addrs...)
				synctest.Wait()
				sent := unacknowledged(t, h, n)
				seen, ended, _ := playAt(t, h, n, "", sent, 36) // nine seconds
				if ended {
					t.Fatal("the send ended")
				}
				if got := count(seen, im.OpcodeReadRequest, addr2); got != tc.probes {
					t.Errorf("%d probes, want %d: %v", got, tc.probes, seen)
				}
				if n.s.Route().String() != addr1 || n.s.IsPeerLost() {
					t.Errorf("the session is at %v, lost %t", n.s.Route(), n.s.IsPeerLost())
				}
			})
		})
	}
}

// TestUnacknowledgedRequestAsksForTheAddress: DNS-SD names no address of an
// idle peer. A missing acknowledgement asks for its name, once in a
// stabilisation delay, and the request is answered where the answer says.
func TestUnacknowledgedRequestAsksForTheAddress(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h, p, n := monitored(t)
		h.mdns.mu.Lock()
		h.mdns.record = true
		h.mdns.mu.Unlock()
		asked := func() int {
			h.mdns.mu.Lock()
			defer h.mdns.mu.Unlock()
			return len(h.mdns.sent)
		}
		sent := unacknowledged(t, h, n)
		synctest.Wait()
		if got := asked(); got != 0 {
			t.Fatalf("%d questions before a retransmission", got)
		}
		if _, ended, _ := playAt(t, h, n, "", sent, 8); ended || asked() == 0 {
			t.Fatalf("ended %t with %d questions, want one at the second retransmission", ended, asked())
		}
		m := p.addressMonitor()
		m.mu.Lock()
		first := m.askedAt
		m.mu.Unlock()
		if _, ended, _ := playAt(t, h, n, "", sent, 12); ended {
			t.Fatal("the send ended")
		}
		m.mu.Lock()
		again := m.askedAt
		m.mu.Unlock()
		if !again.Equal(first) {
			t.Errorf("asked anew after %s", again.Sub(first))
		}
		h.announceAddrs(t, "fd00::2")
		if seen, ended, err := playAt(t, h, n, addr2, sent, 4); !ended || err != nil {
			t.Fatalf("the request ended %t with %v: %v", ended, err, seen)
		}
	})
}

// TestUnacknowledgedRequestAnsweredAfterAll: the session's address answers
// while the probe of another one is under way. The session stays, and later
// changes of the service start no run: no message waits any more.
func TestUnacknowledgedRequestAnsweredAfterAll(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h, _, n := monitored(t)
		h.announceAddrs(t, "fd00::2")
		synctest.Wait()
		sent := unacknowledged(t, h, n)
		var request, probe *datagram
		for range 40 {
			synctest.Wait()
			for drained := false; !drained && probe == nil; {
				select {
				case d := <-h.udp.ch:
					if d.to.String() == addr2 {
						probe = &d
					} else {
						request = &d
					}
				default:
					drained = true
				}
			}
			if probe != nil {
				break
			}
			h.clock.Advance(100 * time.Millisecond)
		}
		if probe == nil || request == nil {
			t.Fatal("no probe while the request waits")
		}
		hdr, proto, _ := n.read(t, *request)
		n.send(t, message.ProtocolHeader{HasAck: true, AckCounter: hdr.MessageCounter, Opcode: 0x10, ExchangeID: proto.ExchangeID}, nil)
		synctest.Wait()
		if err := <-sent; err != nil {
			t.Fatal(err)
		}
		n.answer(t, *probe)
		synctest.Wait()
		if got := n.s.Route().String(); got != addr1 {
			t.Errorf("the session moved to %s", got)
		}
		h.udp.drain()
		for range 3 {
			h.clock.Advance(11 * time.Second)
			h.announceAddrs(t, "fd00::2")
			synctest.Wait()
		}
		select {
		case d := <-h.udp.ch:
			t.Errorf("a datagram to %v with no message waiting", d.to)
		default:
		}
	})
}
