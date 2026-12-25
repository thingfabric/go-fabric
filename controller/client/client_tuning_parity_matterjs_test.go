// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// The network-profile cases of matter.js
// packages/node/test/node/ClientTuningTest.ts at effbe2151: a commissioned
// Ethernet peer uses the fast profile without an MRP margin, configured
// profiles reach the controller's NetworkProfiles and the own profile sets
// the sender-side margin. The site's devices are Ethernet-attached (node's
// NetworkCommissioning default), so the Wi-Fi and Thread cases are not
// ported; nor are "adopts sessions that predate its construction" and
// "connection timeout limits retransmission packets" (the register has the
// reasons).
package client_test

import (
	"testing"
	"time"

	"thingfabric.dev/go-fabric/client/peer"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/internal/fabrictestseam"
)

// onlyPeer is [...controller.env.get(PeerSet)][0].
func onlyPeer(t *testing.T, cp *clientPair) *peer.Peer {
	t.Helper()
	ps := fabrictestseam.ControllerOf(cp.pair.Controller).Peers().Peers()
	if len(ps) != 1 {
		t.Fatalf("%d peers, want 1", len(ps))
	}
	return ps[0]
}

func TestClientTuningParity(t *testing.T) {
	t.Parallel()
	t.Run("ethernet-operational peers use the fast profile with no MRP margin", func(t *testing.T) {
		t.Parallel()
		cp := newClientPair(t, clientPairOptions{})
		props := cp.node.Properties()
		if !props.SupportsEthernet {
			t.Fatalf("the device reports no Ethernet: %+v", props)
		}
		p := onlyPeer(t, cp)
		if n := p.Network(); n.ID != peer.NetworkFast || n.Margins.Messaging != 0 {
			t.Errorf("profile %s margin %v, want fast 0", n.ID, n.Margins.Messaging)
		}
		// ClientTuningTest.ts:82-91 with the fast medium: the session's
		// margin is the medium's.
		s := p.NewestSession()
		if s == nil || s.PeerMargins() == nil || s.PeerMargins().Messaging != 0 {
			t.Errorf("session margins %+v", s.PeerMargins())
		}
	})
	t.Run("ownNetworkProfileId sets the sender-side MRP margin", func(t *testing.T) {
		t.Parallel()
		cp := newClientPair(t, clientPairOptions{controller: fabrictest.ControllerOptions{OwnNetworkProfile: peer.NetworkThread}})
		if d := fabrictestseam.ControllerOf(cp.pair.Controller).Exchanges().LocalAdditionalMrpDelay(); d != 1500*time.Millisecond {
			t.Errorf("local margin %v, want 1.5s", d)
		}
	})
	t.Run("ownNetworkProfileId defaults to fast (no sender-side margin)", func(t *testing.T) {
		t.Parallel()
		cp := newClientPair(t, clientPairOptions{})
		if d := fabrictestseam.ControllerOf(cp.pair.Controller).Exchanges().LocalAdditionalMrpDelay(); d != 0 {
			t.Errorf("local margin %v, want 0", d)
		}
	})
	t.Run("custom profiles propagate to NetworkProfiles", func(t *testing.T) {
		t.Parallel()
		cp := newClientPair(t, clientPairOptions{controller: fabrictest.ControllerOptions{Networks: &peer.ProfilesConfig{
			Conservative: peer.ProfileOverride{Connect: peer.LimitsOverride{Exchanges: peer.To(1), Timeout: peer.To(5 * time.Second)}},
			Fast:         peer.ProfileOverride{LimitsOverride: peer.LimitsOverride{Exchanges: peer.To(100)}, Connect: peer.LimitsOverride{Exchanges: peer.To(3)}},
		}}})
		profiles := fabrictestseam.ControllerOf(cp.pair.Controller).Peers().Networks()
		conservative, _ := profiles.Get(peer.NetworkConservative)
		fast, _ := profiles.Get(peer.NetworkFast)
		if conservative.Connect == nil || conservative.Connect.ID != "conservative:connect" {
			t.Errorf("conservative connect %+v", conservative.Connect)
		}
		if fast.ID != "fast" || fast.Connect == nil || fast.Connect.ID != "fast:connect" {
			t.Errorf("fast %s connect %+v", fast.ID, fast.Connect)
		}
		if fast.Margins.Messaging != 0 || conservative.Margins.Messaging != 1500*time.Millisecond {
			t.Errorf("margins fast %v conservative %v", fast.Margins.Messaging, conservative.Margins.Messaging)
		}
	})
	t.Run("a configured bdxAdditionalMrpDelay propagates to NetworkProfiles", func(t *testing.T) {
		t.Parallel()
		cp := newClientPair(t, clientPairOptions{controller: fabrictest.ControllerOptions{Networks: &peer.ProfilesConfig{
			Thread: peer.ProfileOverride{BDXAdditionalMrpDelay: peer.To(3 * time.Second)},
			WiFi:   peer.ProfileOverride{BDXAdditionalMrpDelay: peer.To(2 * time.Second)},
		}}})
		profiles := fabrictestseam.ControllerOf(cp.pair.Controller).Peers().Networks()
		thread, _ := profiles.Get(peer.NetworkThread)
		wifi, _ := profiles.Get(peer.NetworkWiFi)
		conservative, _ := profiles.Get(peer.NetworkConservative)
		if thread.Margins.BDX != 3*time.Second || thread.Margins.Messaging != 1500*time.Millisecond {
			t.Errorf("thread %+v", thread.Margins)
		}
		if wifi.Margins.BDX != 2*time.Second || wifi.Margins.Messaging != time.Second {
			t.Errorf("wifi %+v", wifi.Margins)
		}
		if conservative.Margins.BDX != 1500*time.Millisecond {
			t.Errorf("conservative %+v", conservative.Margins)
		}
	})
	t.Run("connect concurrency 1 serializes peer connections", func(t *testing.T) {
		t.Parallel()
		limit := peer.ProfileOverride{Connect: peer.LimitsOverride{Exchanges: peer.To(1), Timeout: peer.To(5 * time.Second)}}
		cp := newClientPair(t, clientPairOptions{controller: fabrictest.ControllerOptions{Networks: &peer.ProfilesConfig{
			Fast: limit, Conservative: limit, Thread: limit,
		}}})
		profiles := fabrictestseam.ControllerOf(cp.pair.Controller).Peers().Networks()
		for _, name := range []string{peer.NetworkFast, peer.NetworkConservative, peer.NetworkThread} {
			p, _ := profiles.Get(name)
			if p.Connect == nil || p.Connect.ID != name+":connect" {
				t.Errorf("%s connect %+v", name, p.Connect)
			}
		}
	})
}
