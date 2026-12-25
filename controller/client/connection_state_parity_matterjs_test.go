// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// A port of matter.js packages/node/test/behavior/system/network/ConnectionStateTest.ts
// at effbe2151.
//
// matter.js commissions a pair on a MockSite and reads the controller's
// peer (subscribedPeer, node-helpers.ts:548-565): lifecycle.connectionState
// and connectionStateChanged. The Go peer is the registry's client.Node of
// the commissioned device (clientPair): Node.ConnectionState and the
// ConnectionStateChanged hook, which every node of the registry gets
// (RegistryConfig.Node.Hooks). loseSubscription
// (ConnectionStateTest.ts:20-27) is Device.Stop and the default
// subscription found inactive on the site's clock.
//
// matter.js emits the protocol peer's establishmentUnresponsive by hand;
// the Go peer's signal is not emitted from outside (client/peer
// unresponsiveDetector), so the port lets it fire as it does in the field:
// the stopped device leaves the sustained subscription's CASE
// re-establishment unanswered until the detector reports it. A repeated
// signal is the detector of the next attempt. The two cases of a peer
// without an address are in connection_state_address_parity_matterjs_test.go.
// The missed Check-In of a registered ICD is one of a device that went silent,
// on the site's clock.
package client_test

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/internal/fabrictestseam"
)

// stateLog records every connection state transition of the registry's
// nodes.
type stateLog struct {
	mu     sync.Mutex
	states []client.ConnectionState
}

func (l *stateLog) record(s client.ConnectionState) {
	l.mu.Lock()
	l.states = append(l.states, s)
	l.mu.Unlock()
}

// since is the transitions after mark.
func (l *stateLog) since(mark int) []client.ConnectionState {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.states[mark:])
}

func (l *stateLog) mark() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.states)
}

// connectedPair is addCommissionedPair with subscribedPeer and the
// transitions recorded.
func connectedPair(t *testing.T) (*clientPair, *stateLog) {
	t.Helper()
	log := &stateLog{}
	cp := newClientPair(t, clientPairOptions{controller: fabrictest.ControllerOptions{
		Observe: func(r *client.Registry) {
			observeHooks(r, nodeHooks{ConnectionStateChanged: log.record})
		},
	}})
	return cp, log
}

// loseSubscription is loseSubscription (ConnectionStateTest.ts:20-27).
func (cp *clientPair) loseSubscription(t *testing.T) {
	t.Helper()
	if err := cp.site.Run(parityCtx(t), cp.pair.Device.Stop); err != nil {
		t.Fatal(err)
	}
	cp.eventually(t, "the subscription inactive", func() bool { return !cp.node.SubscriptionActive() })
	cp.eventually(t, "the node out of Connected", func() bool { return cp.node.ConnectionState() != client.Connected })
}

func (cp *clientPair) state() client.ConnectionState { return cp.node.ConnectionState() }

// TestConnectionStateParityMatterJS ports eleven of the thirteen cases of the
// describe "ConnectionState" (ConnectionStateTest.ts:56-281).
func TestConnectionStateParityMatterJS(t *testing.T) {
	// ConnectionStateTest.ts:61-68.
	t.Run("reports Connected with an active subscription", func(t *testing.T) {
		cp, _ := connectedPair(t)
		if cp.state() != client.Connected {
			t.Errorf("state %v, want Connected", cp.state())
		}
	})

	// ConnectionStateTest.ts:70-79.
	t.Run("transitions to Reconnecting when the subscription is lost", func(t *testing.T) {
		cp, _ := connectedPair(t)
		cp.loseSubscription(t)
		if cp.state() != client.Reconnecting {
			t.Errorf("state %v, want Reconnecting", cp.state())
		}
	})

	// ConnectionStateTest.ts:81-94.
	t.Run("transitions to WaitingForDeviceDiscovery on an establishment-unresponsive signal", func(t *testing.T) {
		cp, _ := connectedPair(t)
		cp.loseSubscription(t)
		if cp.state() != client.Reconnecting {
			t.Fatalf("state %v after the loss, want Reconnecting", cp.state())
		}
		cp.eventually(t, "WaitingForDeviceDiscovery", func() bool { return cp.state() == client.WaitingForDeviceDiscovery })
	})

	// ConnectionStateTest.ts:96-117.
	t.Run("emits connectionStateChanged once per transition and is idempotent under repeated signals", func(t *testing.T) {
		cp, log := connectedPair(t)
		mark := log.mark()
		cp.loseSubscription(t)
		// The state is visible before the hook has run (recompute releases
		// mu, then calls it), so the log, not the state, is what to wait for.
		cp.eventually(t, "the Reconnecting transition in the log", func() bool { return len(log.since(mark)) >= 1 })
		if got := log.since(mark); got[0] != client.Reconnecting {
			t.Fatalf("transitions %v after the loss, want [Reconnecting] first", got)
		}
		want := []client.ConnectionState{client.Reconnecting, client.WaitingForDeviceDiscovery}
		cp.eventually(t, "the WaitingForDeviceDiscovery transition in the log", func() bool { return slices.Equal(log.since(mark), want) })
		// The next unanswered establishments signal again; the latch
		// emits nothing more.
		cp.advance(t, 2*time.Minute)
		if got := log.since(mark); !slices.Equal(got, want) {
			t.Errorf("transitions %v after repeated signals, want %v", got, want)
		}
	})

	// ConnectionStateTest.ts:119-142.
	t.Run("recovers WaitingForDeviceDiscovery -> Reconnecting -> Connected", func(t *testing.T) {
		cp, log := connectedPair(t)
		cp.loseSubscription(t)
		cp.eventually(t, "WaitingForDeviceDiscovery", func() bool { return cp.state() == client.WaitingForDeviceDiscovery })
		mark := log.mark()
		if err := cp.site.Run(parityCtx(t), cp.pair.Device.Start); err != nil {
			t.Fatal(err)
		}
		cp.eventually(t, "the subscription active again", cp.node.SubscriptionActive)
		cp.eventually(t, "Connected", func() bool { return cp.state() == client.Connected })
		// The state is visible before the hooks have run (recompute
		// releases mu, then calls them, the controller's own observers
		// first), so the log is what to wait for.
		cp.eventually(t, "the Connected transition in the log", func() bool {
			got := log.since(mark)
			return len(got) > 0 && got[len(got)-1] == client.Connected
		})
		got := log.since(mark)
		if !slices.Contains(got, client.Reconnecting) || got[len(got)-1] != client.Connected {
			t.Errorf("transitions %v, want Reconnecting on the way and Connected last", got)
		}
	})

	// ConnectionStateTest.ts:144-159.
	t.Run("transitions to Disconnected when disabled", func(t *testing.T) {
		cp, log := connectedPair(t)
		mark := log.mark()
		cp.run(t, func(ctx context.Context) error { return cp.node.Disable(ctx) })
		if cp.state() != client.Disconnected {
			t.Errorf("state %v, want Disconnected", cp.state())
		}
		if got := log.since(mark); !slices.Equal(got, []client.ConnectionState{client.Disconnected}) {
			t.Errorf("transitions %v, want [Disconnected] and no Reconnecting flash", got)
		}
	})

	// ConnectionStateTest.ts:161-171.
	t.Run("transitions to Disconnected when the node is stopped", func(t *testing.T) {
		cp, _ := connectedPair(t)
		cp.run(t, func(ctx context.Context) error { return cp.node.Stop(ctx) })
		if cp.state() != client.Disconnected {
			t.Errorf("state %v, want Disconnected", cp.state())
		}
	})

	// ConnectionStateTest.ts:173-181.
	t.Run("transitions to Disconnected when its controller goes offline", func(t *testing.T) {
		cp, _ := connectedPair(t)
		cp.run(t, func(context.Context) error {
			cp.pair.Controller.Close()
			return nil
		})
		if cp.state() != client.Disconnected {
			t.Errorf("state %v, want Disconnected", cp.state())
		}
	})

	// ConnectionStateTest.ts:183-198. The controller restarts on its stores;
	// the registry restores the node without starting it (no AutoStart).
	t.Run("reports Disconnected for a known peer that has not been started", func(t *testing.T) {
		cp, _ := connectedPair(t)
		id := cp.node.ID()
		if err := cp.pair.Controller.Restart(parityCtx(t)); err != nil {
			t.Fatal(err)
		}
		n := cp.pair.Controller.Registry().Get(id)
		if n == nil {
			t.Fatal("the restarted registry does not know the node")
		}
		if n.ConnectionState() != client.Disconnected {
			t.Errorf("state %v, want Disconnected", n.ConnectionState())
		}
	})

	// ConnectionStateTest.ts:200-216. matter.js deletes the protocol peer's
	// sessions without a word on the wire; the Go peer's are given up with a
	// cause (Peer.Disconnect, matter.js Peer.disconnect's force close). The
	// state falls on the session loss alone; the sustained subscription
	// re-establishes afterwards, so the assertion is the first transition.
	t.Run("drops out of Connected when the last operational session is lost", func(t *testing.T) {
		cp, log := connectedPair(t)
		mark := log.mark()
		cp.run(t, func(ctx context.Context) error {
			addr, _ := cp.node.PeerAddress()
			fabrictestseam.ControllerOf(cp.pair.Controller).Peers().Get(addr).Disconnect(ctx, context.Canceled)
			return nil
		})
		cp.eventually(t, "a transition", func() bool { return len(log.since(mark)) > 0 })
		if got := log.since(mark); got[0] != client.Reconnecting {
			t.Errorf("transitions %v, want Reconnecting first", got)
		}
	})

	// ConnectionStateTest.ts:265-280. matter.js emits checkInMissed by hand;
	// here the device goes silent and the Check-In is missed on the site's
	// clock. The sustained subscription waits for the sleeping peer, so no
	// session is attempted and no unresponsive establishment sets the state.
	// With its session lost before, or still there: the miss counts against the
	// one the peer kept silent on.
	for name, lost := range map[string]bool{"": true, ", its session still there": false} {
		t.Run("transitions to WaitingForDeviceDiscovery when a registered ICD misses its check-in"+name, func(t *testing.T) {
			log := &stateLog{}
			p := newICDPair(t, icdPairOptions{cfg: icdLITConfig(true), forceLIT: true, controller: fabrictest.ControllerOptions{
				Observe: func(r *client.Registry) { observeHooks(r, nodeHooks{ConnectionStateChanged: log.record}) },
			}})
			p.settleAutoRegistration(t)
			p.advance(t, time.Minute) // the peer is asleep
			mark, missed, unresponsive := log.mark(), &counter{}, &counter{}
			var activeAtMiss atomic.Bool
			p.icd().OnCheckInMissed(func(ctx context.Context) {
				activeAtMiss.Store(p.node.SubscriptionActive())
				missed.inc(ctx)
			})
			addr, _ := p.node.PeerAddress()
			peer := fabrictestseam.ControllerOf(p.pair.Controller).Peers().Get(addr)
			peer.OnEstablishmentUnresponsive(func() { unresponsive.inc(context.Background()) })

			p.silence(true)
			if lost {
				p.run(t, func(ctx context.Context) error {
					peer.Disconnect(ctx, context.Canceled)
					return nil
				})
				p.settle(t)
				if p.state() != client.Reconnecting || missed.get() != 0 {
					t.Fatalf("state %v with %d missed after the subscription was lost, want Reconnecting and none", p.state(), missed.get())
				}
			}
			p.advance(t, silentPastWindow)
			if missed.get() != 1 || unresponsive.get() != 0 {
				t.Fatalf("%d missed, %d unresponsive establishments; want one and none", missed.get(), unresponsive.get())
			}
			// A miss that finds the subscription active would leave the node
			// Connected.
			if activeAtMiss.Load() {
				t.Error("the subscription was active when its Check-In was missed")
			}
			p.eventually(t, "the WaitingForDeviceDiscovery transition in the log", func() bool {
				got := log.since(mark)
				return len(got) > 0 && got[len(got)-1] == client.WaitingForDeviceDiscovery
			})
			if got, held := log.since(mark), len(peer.Sessions()) > 0; len(got) == 0 || got[len(got)-1] != client.WaitingForDeviceDiscovery || held == lost ||
				lost && !slices.Equal(got, []client.ConnectionState{client.Reconnecting, client.WaitingForDeviceDiscovery}) {
				t.Errorf("transitions %v with a session: %v; want WaitingForDeviceDiscovery last, after Reconnecting when the session was lost", got, held)
			}
			if !lost {
				return
			}
			// The session the Check-In of the peer leads to ends it
			// (#onSessionEstablished, NetworkClient.ts:414-417).
			p.silence(false)
			p.wakeDevice(t)
			p.eventually(t, "Connected", func() bool { return p.state() == client.Connected })
		})
	}
}
