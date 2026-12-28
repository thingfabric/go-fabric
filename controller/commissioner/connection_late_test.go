// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package commissioner

import (
	"context"
	"errors"
	"net/netip"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/client/discovery"
	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/client/handshake"
)

// learnedAt is the change that adds fd00::1 at port, the address device builds.
func learnedAt(port uint16) discovery.AddressChange {
	return discovery.AddressChange{Kind: discovery.AddressAdded, Address: discovery.Address{IP: netip.MustParseAddr("fd00::1"), Port: port}}
}

// TestConnectionLateAddress: an address the device gets a second after it
// was found with a dead one is tried by the queue's rules, 10 s after the
// first attempt began, and wins within the budget (go-fabric#888; by_design
// BD-Matter-Commissioner-LateAddresses).
func TestConnectionLateAddress(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newConnectionHarness(t)
		h.changes = make(chan discovery.AddressChange)
		h.start(context.Background(), DefaultPASETimeout, device("dev", 1))
		dead := h.next(t)
		h.changes <- learnedAt(1) // the stream begins with the known ones
		h.clock.Advance(time.Second)
		h.changes <- learnedAt(2)
		h.armed(t)
		h.clock.Advance(DelayBeforeNextAddress - 2*time.Second)
		h.none(t)
		h.clock.Advance(time.Second)
		late := h.next(t)
		if want := "[fd00::1]:2"; late.addr != want || late.device != "dev" {
			t.Fatalf("attempt on %s of %s, want %s", late.addr, late.device, want)
		}
		s := h.session(t)
		late.result <- attemptResult{s: s}
		if res, err := h.wait(t); err != nil || res.session != s {
			t.Fatalf("result %+v, %v", res, err)
		}
		cancelled(t, dead)
	})
}

// TestConnectionLateAddressOnce: an address learned twice is tried once, one
// that is deleted or out of the controller's reach not at all, and the run
// ends when the last attempt has failed and the stream is closed.
func TestConnectionLateAddressOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newConnectionHarness(t)
		h.changes = make(chan discovery.AddressChange)
		h.dialable = func(ip netip.Addr) bool { return ip.Is6() }
		h.start(context.Background(), DefaultPASETimeout, device("dev", 1))
		first := h.next(t)
		h.changes <- learnedAt(2)
		h.changes <- discovery.AddressChange{Kind: discovery.AddressDeleted, Address: learnedAt(3).Address}
		h.changes <- learnedAt(2)
		h.changes <- discovery.AddressChange{Kind: discovery.AddressAdded, Address: discovery.Address{IP: netip.MustParseAddr("192.0.2.1"), Port: 4}}
		synctest.Wait()
		first.result <- attemptResult{err: exchange.ErrRetransmissionLimit}
		second := h.next(t)
		if want := "[fd00::1]:2"; second.addr != want {
			t.Fatalf("attempt on %s, want %s", second.addr, want)
		}
		second.result <- attemptResult{err: exchange.ErrRetransmissionLimit}
		h.none(t)
		close(h.changes)
		if _, err := h.wait(t); err == nil {
			t.Fatal("a run without a winner succeeded")
		}
		h.none(t)
	})
}

// TestConnectionLateAddressAfterTheWinner: an address learned once the race
// is won starts nothing, also while the run still waits for a loser.
func TestConnectionLateAddressAfterTheWinner(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newConnectionHarness(t)
		h.changes = make(chan discovery.AddressChange, 1)
		h.start(context.Background(), DefaultPASETimeout, device("dev", 1))
		first := h.next(t)
		first.result <- attemptResult{s: h.session(t)}
		if _, err := h.wait(t); err != nil {
			t.Fatal(err)
		}
		h.changes <- learnedAt(2)
		h.clock.Advance(DelayBeforeNextAddress)
		h.none(t)
	})
}

// TestConnectionLateAddressBound: a sender that keeps changing the device's
// addresses adds at most maxLateAddresses attempts to a run.
func TestConnectionLateAddressBound(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newConnectionHarness(t)
		h.changes = make(chan discovery.AddressChange)
		h.start(context.Background(), DefaultPASETimeout, device("dev", 1))
		call := h.next(t)
		for port := range uint16(2 * maxLateAddresses) {
			h.changes <- learnedAt(port + 2)
		}
		synctest.Wait()
		attempts := 1
		for {
			call.result <- attemptResult{err: exchange.ErrRetransmissionLimit}
			synctest.Wait()
			select {
			case call = <-h.calls:
				attempts++
				continue
			default:
			}
			break
		}
		if want := 1 + maxLateAddresses; attempts != want {
			t.Fatalf("%d attempts, want %d", attempts, want)
		}
		if _, err := h.wait(t); err == nil {
			t.Fatal("a run without a winner succeeded")
		}
	})
}

// TestConnectionWaitsForALateAddress: a run whose only address failed at once,
// as one without a route does, takes up the address that comes a second later,
// and without one ends with its budget.
func TestConnectionWaitsForALateAddress(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newConnectionHarness(t)
		h.changes = make(chan discovery.AddressChange)
		h.start(context.Background(), DefaultPASETimeout, device("dev", 1))
		h.next(t).result <- attemptResult{err: exchange.ErrNetwork}
		h.none(t)
		h.clock.Advance(time.Second)
		h.changes <- learnedAt(2)
		s := h.session(t)
		h.next(t).result <- attemptResult{s: s}
		if res, err := h.wait(t); err != nil || res.session != s {
			t.Fatalf("result %+v, %v", res, err)
		}

		h = newConnectionHarness(t)
		h.changes = make(chan discovery.AddressChange)
		h.start(context.Background(), DefaultPASETimeout, device("dev", 1))
		h.next(t).result <- attemptResult{err: exchange.ErrNetwork}
		h.none(t)
		h.clock.Advance(DefaultPASETimeout)
		var limit *PairRetransmissionLimitReachedError
		if _, err := h.wait(t); !errors.As(err, &limit) || !errors.Is(err, exchange.ErrNetwork) {
			t.Fatalf("after the budget: %v", err)
		}
	})
}

// TestConnectionAnsweredRunDoesNotWait: a device that answered and then failed
// is reported at once, so an attempt the race may no longer end for a later
// candidate does not keep its place for the rest of the budget.
func TestConnectionAnsweredRunDoesNotWait(t *testing.T) {
	t.Parallel()
	for name, failure := range map[string]error{"wrong passcode": handshake.ErrPasscodeMismatch, "silent after the answer": exchange.ErrRetransmissionLimit} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				h := newConnectionHarness(t)
				h.changes = make(chan discovery.AddressChange)
				h.start(context.Background(), DefaultPASETimeout, device("dev", 1))
				first := h.next(t)
				first.onPBKDF()
				first.result <- attemptResult{err: failure}
				if _, err := h.wait(t); !errors.Is(err, failure) {
					t.Fatalf("result %v, want %v", err, failure)
				}
			})
		})
	}
}
