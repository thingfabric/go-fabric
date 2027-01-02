// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package peer

import "testing"

// TestKickAwakeSendsSigma1Again: a peer that said it is awake is sent a new
// Sigma1 at once. An ordinary kick does not restart a try that has only begun,
// nor a second time within the cooldown.
func TestKickAwakeSendsSigma1Again(t *testing.T) {
	t.Parallel()
	h := newHarness(t, nil)
	p, _ := h.set.AddKnownPeer(Descriptor{Address: testAddr, OperationalAddress: udpAddr(addr1)})
	p.KickAwake() // no process runs: nothing to do
	connectAsync(p, ConnectOptions{ConnectionTimeout: -1})
	h.sigma1(t, addr1)
	for range 2 {
		c := process(p)
		var att *attempt
		eventually(t, "the try's handler", func() bool {
			att = attemptAt(c, addr1)
			if att == nil {
				return false
			}
			c.mu.Lock()
			defer c.mu.Unlock()
			return c.kicks.Has(att) && att.exchange.Load() != nil
		})
		x := att.exchange.Load()
		p.Kick()
		select {
		case <-x.Done():
			t.Fatal("an ordinary kick restarted a try that has only begun")
		default:
		}
		h.clock.Advance(h.set.Timing().KickThrottleInterval + 1)
		p.KickAwake()
		ended(t, x, "a kick for a peer that is awake")
		h.sigma1(t, addr1)
		h.clock.Advance(h.set.Timing().KickThrottleInterval + 1)
	}
}
