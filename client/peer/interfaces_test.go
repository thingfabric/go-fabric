// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package peer

import (
	"errors"
	"net/netip"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/transport/route"
)

// heldTo holds the harness's set to the interface of index 1, whose name it
// returns: the only one a test knows by an index the DNS-SD cache can name.
func heldTo(t *testing.T) (string, *harness) {
	t.Helper()
	lo := loopback(t)
	return lo, newHarness(t, func(c *Context) { c.Interfaces = []string{lo} })
}

// sentTo are the destinations of what the harness sent since the last call.
func sentTo(h *harness) map[string]bool {
	out := map[string]bool{}
	for {
		select {
		case d := <-h.udp.ch:
			out[d.to.String()] = true
		default:
			return out
		}
	}
}

// TestAddressOfAnotherInterfaceIsNotDialled: of a set held to interfaces no
// link-local address of another one is attempted, whether discovery, the
// stored descriptor or a hint names it, while its own link-local address and
// any other address are. Without the list each is attempted.
func TestAddressOfAnotherInterfaceIsNotDialled(t *testing.T) {
	t.Parallel()
	lo := loopback(t)
	const foreign, global = "[fe80::9%other0]:5540", "[fd00::1]:5540"
	own := "[fe80::1%" + lo + "]:5540"
	for _, tc := range []struct {
		name string
		held bool
	}{{"held", true}, {"every interface", false}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				h := newHarness(t, func(c *Context) {
					if tc.held {
						c.Interfaces = []string{lo}
					}
				})
				p, err := h.set.AddKnownPeer(Descriptor{Address: testAddr, OperationalAddress: udpAddr(foreign)})
				if err != nil {
					t.Fatal(err)
				}
				ctx := t.Context()
				go func() { _, _ = p.Connect(ctx, ConnectOptions{ConnectionTimeout: -1}) }()
				sent := map[string]bool{}
				collect := func() {
					for range 60 { // past the pause between two addresses, several times
						synctest.Wait()
						for a := range sentTo(h) {
							sent[a] = true
						}
						h.clock.Advance(10 * time.Second)
					}
				}
				collect()
				if sent[foreign] == tc.held {
					t.Errorf("the stored address of another interface is dialled: %v, want %v", sent[foreign], !tc.held)
				}
				clear(sent)
				p.HintAddresses(netip.MustParseAddrPort("[fe80::8%other0]:5540"), netip.MustParseAddrPort("[fe80::7%1]:5540"))
				collect()
				if sent["[fe80::8%other0]:5540"] == tc.held {
					t.Errorf("the hinted address of another interface is dialled: %v", sent)
				}
				if !sent["[fe80::7%"+lo+"]:5540"] {
					t.Errorf("the hinted address of the interface is not dialled: %v", sent)
				}
				// The second target's address record arrives on an interface unknown.
				h.mdns.announceOn(t, 1, srvRR(h.qname, h.hostQ, 5540, 120), srvRR(h.qname, "other.local", 5540, 120), aaaaRR(h.hostQ, "fe80::1", 120), aaaaRR(h.hostQ, "fd00::1", 120))
				synctest.Wait() // a change during the delivery of another cuts that short (Service.AddressChanges)
				h.mdns.announce(t, aaaaRR("other.local", "fe80::6", 120))
				collect()
				if !sent[own] || !sent[global] {
					t.Errorf("sent to %v, want %s and %s among them", sent, own, global)
				}
				if sent["[fe80::6]:5540"] == tc.held {
					t.Errorf("the discovered address without an interface is dialled: %v", sent)
				}
			})
		})
	}
}

// TestMonitorSkipsAlternatesOfAnotherInterface: a suspect session is not
// moved to a link-local address of another interface, nor is one probed.
func TestMonitorSkipsAlternatesOfAnotherInterface(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		_, h := heldTo(t)
		s := h.secureSession(t, 0x50, udpAddr("[fd00::1]:5540"))
		p := h.set.Adopt(s)
		h.mdns.announceOn(t, 1, srvRR(h.qname, h.hostQ, 5540, 120), srvRR(h.qname, "other.local", 5540, 120), aaaaRR(h.hostQ, "fd00::1", 120), aaaaRR(h.hostQ, "fd00::2", 120))
		h.mdns.announce(t, aaaaRR("other.local", "fe80::6", 120))
		eventually(t, "the addresses", func() bool { return len(p.Service().Addresses()) == 3 })
		h.udp.drain()
		_, to := failProbes(t, h, verifyAsync(t.Context(), p, ReasonSessionSuspect))
		seen := map[string]bool{}
		for _, a := range to {
			seen[a] = true
		}
		if len(seen) != 2 || !seen["[fd00::1]:5540"] || !seen["[fd00::2]:5540"] {
			t.Errorf("probed %v, want fd00::1 and fd00::2", to)
		}
	})
}

// TestExchangeOverrideOfAnotherInterfaceIsRefused: an exchange named for a
// link-local address of another interface is not opened.
func TestExchangeOverrideOfAnotherInterfaceIsRefused(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		_, h := heldTo(t)
		p := h.set.Adopt(h.secureSession(t, 0x50, udpAddr("[fd00::1]:5540")))
		for to, want := range map[string]error{"[fe80::9%other0]:5540": ErrNotDialable, "[fd00::9]:5540": nil} {
			x, err := p.OpenExchange(t.Context(), 1, ExchangeOptions{RequireExistingSession: true, AddressOverride: route.UDP(netip.MustParseAddrPort(to))})
			if !errors.Is(err, want) {
				t.Errorf("an exchange to %s: %v, want %v", to, err, want)
			}
			if x != nil {
				x.Close()
			}
		}
	})
}
