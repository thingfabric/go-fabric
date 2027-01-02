// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package peer

import (
	"testing"
	"testing/synctest"
	"time"
)

// TestConnectWithATimeoutGoesAheadOfTheQueue: a connection process that waits for
// its place behind forty of silent peers gets the next free one when a caller
// with a deadline waits for it, though a caller without one started it.
func TestConnectWithATimeoutGoesAheadOfTheQueue(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, func(c *Context) { c.Networks = NewNetworkProfiles(c.Clock, nil, nil) })
		p, _ := h.set.AddKnownPeer(Descriptor{Address: testAddr, OperationalAddress: udpAddr(addr1)})
		network, _, err := p.connectNetwork(ConnectOptions{})
		if err != nil {
			t.Fatal(err)
		}
		for range 40 {
			obtainAsync(t.Context(), network.Semaphore)
		}
		connectAsync(p, ConnectOptions{ConnectionTimeout: -1})
		synctest.Wait()
		connectAsync(p, ConnectOptions{})
		synctest.Wait()
		for range DefaultTiming().DefaultConnectionTimeout / time.Second {
			h.clock.Advance(time.Second)
			synctest.Wait()
			if p.TimeOffline() > 0 {
				return
			}
		}
		t.Error("the process had no place when the caller's timeout ended")
	})
}

// TestSemaphoreHurry: a request that hurries goes ahead of those that do not, and
// behind those that hurried before.
func TestSemaphoreHurry(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := NewSemaphore(nil, 1, 0, 0)
		held := <-obtainAsync(t.Context(), s)
		var order []string
		ask := func(name string, hurry <-chan struct{}) {
			go func() {
				slot, err := s.obtain(t.Context(), hurry)
				if err != nil {
					t.Error(err)
					return
				}
				order = append(order, name)
				slot.Close()
			}()
			synctest.Wait()
		}
		first, second := make(chan struct{}), make(chan struct{})
		ask("patient", nil)
		ask("second", second)
		ask("first", first)
		close(first)
		synctest.Wait()
		close(second)
		synctest.Wait()
		held.Close()
		synctest.Wait()
		if got := len(order); got != 3 || order[0] != "first" || order[1] != "second" || order[2] != "patient" {
			t.Errorf("granted %v, want first, second, patient", order)
		}
	})
}
