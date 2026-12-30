// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package interaction_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/bridge/bridgetest"
	"thingfabric.dev/go-fabric/client/discovery"
	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/client/handshake"
	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/client/peer"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/mdns"
	"thingfabric.dev/go-fabric/secure/channel"
	"thingfabric.dev/go-fabric/secure/mattercert"
	"thingfabric.dev/go-fabric/secure/sessionparams"
	"thingfabric.dev/go-fabric/transport/route"
)

// TestSessionProvider: the session-bound provider
// (DedicatedChannelExchangeProvider, ExchangeProvider.ts:123-165) reports
// reachable and the maximum response time of the session; an exchange on a
// closed session fails. Every secure session has a peer address (peerAddress,
// ExchangeProvider.ts:160-164), a PASE session one without a fabric
// (NodeSession.ts:516-521, FabricIndex.NO_FABRIC); a handshake's unsecured
// session has none.
func TestSessionProvider(t *testing.T) {
	t.Parallel()
	s := newScripted(t)
	p := interaction.SessionProvider(s.mgr, s.session)
	if addr, ok := p.PeerAddress(); !ok || addr != (exchange.PeerAddress{FabricIndex: 1, NodeID: 0x2222}) {
		t.Fatalf("peer address %+v, %v", addr, ok)
	}
	if addr, ok := interaction.SessionProvider(s.mgr, paseLike(t, s)).PeerAddress(); !ok || addr != (exchange.PeerAddress{}) {
		t.Fatalf("peer address of a PASE session %+v, %v; want one without a fabric", addr, ok)
	}
	if addr, ok := interaction.SessionProvider(s.mgr, unsecured(t, s)).PeerAddress(); ok {
		t.Fatalf("an unsecured session has the peer address %+v", addr)
	}
	if !p.VerifyReachability(context.Background()) {
		t.Fatal("base provider answers")
	}
	if p.Session() != s.session || p.Manager() != s.mgr {
		t.Fatal("session or manager")
	}
	c := interaction.Bind(p, interaction.Config{})
	if c.Provider() != p || c.Session() != s.session {
		t.Fatal("Bind")
	}
	local := exchange.IntervalsOf(s.mgr.LocalParameters())
	if got, want := c.MaximumPeerResponseTime(0, false), exchange.MaxPeerResponseTime(nil, false, local, exchange.DefaultExpectedProcessingTime, exchange.Pad{}); got != want {
		t.Fatalf("MaximumPeerResponseTime = %v, want %v", got, want)
	}
	if c.MaximumPeerResponseTime(time.Second, true) <= c.MaximumPeerResponseTime(time.Second, false) {
		t.Fatal("including the sending time does not lengthen the wait")
	}
	s.session.Close()
	if _, err := p.InitiateExchange(context.Background(), peer.ExchangeOptions{}); !errors.Is(err, exchange.ErrSessionClosed) {
		t.Fatalf("exchange on a closed session: %v", err)
	}
}

// paseLike is a secure session of s's manager without a fabric index.
func paseLike(t *testing.T, s *scripted) *exchange.Session {
	t.Helper()
	ps, err := s.mgr.NewSecureSession(exchange.SecureSessionConfig{
		ID: 0x0109, Route: route.FromUDPAddr(peerAddr), PeerParameters: exchange.PeerParameters(nil),
		Channel: channel.Config{EncryptKey: bytes.Repeat([]byte{3}, 16), DecryptKey: bytes.Repeat([]byte{4}, 16), PeerSessionID: 9},
	})
	if err != nil {
		t.Fatal(err)
	}
	return ps
}

// unsecured is the session of a handshake on s's manager.
func unsecured(t *testing.T, s *scripted) *exchange.Session {
	t.Helper()
	us, err := s.mgr.NewUnsecuredSession(route.FromUDPAddr(peerAddr), nil)
	if err != nil {
		t.Fatal(err)
	}
	return us
}

// fakeMDNS is an mDNS socket that sends nowhere and receives nothing.
type fakeMDNS struct{ out chan mdns.QueryResponse }

func (f *fakeMDNS) Send([]byte) error                    { return nil }
func (f *fakeMDNS) Responses() <-chan mdns.QueryResponse { return f.out }
func (f *fakeMDNS) Close() error                         { return nil }

// peerSet is a peer set over s's manager whose fabric 1 is a bridgetest
// fabric.
func peerSet(t *testing.T, s *scripted) *peer.Set {
	t.Helper()
	c := bridgetest.Dial(t, "127.0.0.1:9", bridgetest.Options{Passcode: 20202021, FabricID: 0x0F0B, NodeID: 0x2222, Seed: 3})
	id := c.ControllerIdentity(0x1111)
	id.FabricIndex = 1
	v, err := mattercert.NewVerifier(c.RootPublicKey())
	if err != nil {
		t.Fatal(err)
	}
	fabric := handshake.Fabric{Identity: &id, RootPublicKey: c.RootPublicKey(), Verifier: v}
	names := discovery.NewNames(&fakeMDNS{out: make(chan mdns.QueryResponse)}, nil)
	// The peer reports no medium: its "unknown" profile is the fast one, so
	// the scripted clock, which does not run, holds no cooldown.
	templates := peer.DefaultTemplates()
	templates.Unknown = templates.Fast
	set, err := peer.NewSet(peer.Context{
		Exchanges: s.mgr, Names: names, Clock: s.clock,
		Fabrics:  func(a exchange.PeerAddress) (handshake.Fabric, bool) { return fabric, a.FabricIndex == 1 },
		Networks: peer.NewNetworkProfiles(s.clock, &templates, nil),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		set.Close(context.Background())
		_ = names.Close()
	})
	return set
}

// TestPeerProvider: the peer provider (PeerExchangeProvider.ts:20-157)
// names the peer's address, runs an exchange on its newest session, and
// with RequireExistingSession fails without one instead of connecting.
func TestPeerProvider(t *testing.T) {
	t.Parallel()
	s := newScripted(t)
	set := peerSet(t, s)
	session, err := s.mgr.NewSecureSession(exchange.SecureSessionConfig{
		ID: 0x0102, Route: route.FromUDPAddr(peerAddr), FabricIndex: 1,
		Channel:        channel.Config{EncryptKey: bytes.Repeat([]byte{1}, 16), DecryptKey: bytes.Repeat([]byte{2}, 16), LocalNodeID: 0x1111, PeerNodeID: 0x2222, PeerSessionID: 0x7102},
		PeerParameters: exchange.PeerParameters(nil),
	})
	if err != nil {
		t.Fatal(err)
	}
	p := set.Adopt(session)
	if p == nil {
		t.Fatal("session not adopted")
	}
	c := interaction.ForPeer(p, interaction.Config{})
	prov := c.Provider()
	if addr, ok := prov.PeerAddress(); !ok || addr != p.Address() || prov.Manager() != s.mgr || c.Session() != session {
		t.Fatalf("peer address %+v, session %v", addr, c.Session())
	}
	if prov.Limits().ResponseTime(0, true) <= prov.Limits().ResponseTime(0, false) {
		t.Fatal("provider answers")
	}
	x, err := prov.InitiateExchange(context.Background(), peer.ExchangeOptions{RequireExistingSession: true})
	if err != nil || x.Session() != session {
		t.Fatalf("exchange %v, %v", x, err)
	}
	x.Close()
	session.Close()
	if _, err := prov.InitiateExchange(context.Background(), peer.ExchangeOptions{RequireExistingSession: true}); !errors.Is(err, peer.ErrNoSession) {
		t.Fatalf("without a session: %v", err)
	}
	if prov.VerifyReachability(context.Background()) {
		t.Fatal("a peer without a session verified reachable")
	}
}

// TestMaximumPeerResponseTimeCarriesLocalPad: with a local MRP margin
// configured, the interaction's MaximumPeerResponseTime — the
// subscription liveness timeout's term — pads our own retransmissions,
// as matter.js passes localAdditionalMrpDelay and localFixedMrpBackoff
// (PeerExchangeProvider.ts:146-156, ExchangeManager.ts:607-620).
func TestMaximumPeerResponseTimeCarriesLocalPad(t *testing.T) {
	t.Parallel()
	m, err := exchange.NewManager(&fakeConn{ch: make(chan []byte, 16)}, exchange.Config{
		Version: versiontest.Profile(),
		Clock:   newFakeClock(), LocalAdditionalMrpDelay: time.Second, LocalFixedMrpBackoff: 200 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close(context.Background()) })
	key := bytes.Repeat([]byte{0x11}, 16)
	s, err := m.NewSecureSession(exchange.SecureSessionConfig{
		ID: 0x0102, Route: route.FromUDPAddr(peerAddr), FabricIndex: 1,
		Channel: channel.Config{EncryptKey: key, DecryptKey: key, LocalNodeID: 0x1111, PeerNodeID: 0x2222, PeerSessionID: 0x7102},
	})
	if err != nil {
		t.Fatal(err)
	}
	c := interaction.Bind(interaction.SessionProvider(m, s), interaction.Config{})
	local := exchange.IntervalsOf(m.LocalParameters())
	pad := exchange.Pad{Additional: time.Second, Fixed: 200 * time.Millisecond}
	got := c.MaximumPeerResponseTime(interaction.SubscriptionProcessingTime, false)
	if want := exchange.MaxPeerResponseTime(nil, false, local, interaction.SubscriptionProcessingTime, pad); got != want {
		t.Fatalf("MaximumPeerResponseTime = %v, want the padded %v", got, want)
	}
	if got <= exchange.MaxPeerResponseTime(nil, false, local, interaction.SubscriptionProcessingTime, exchange.Pad{}) {
		t.Fatal("the local pad does not lengthen the wait")
	}
}

// TestConfigNetworkIsTheExchangeDefault: [interaction.Config].Network is
// the network of an exchange whose request names none, on the direct path
// as on the batched one, and a request's own network wins — matter.js
// `request.network ?? this.#network` (ClientInteraction.ts:1275 at
// 2fc8945be).
func TestConfigNetworkIsTheExchangeDefault(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newScriptedWith(t, &sessionparams.Parameters{MaxPathsPerInvoke: 10})
		p, networks := interaction.RecordNetworks(interaction.SessionProvider(s.mgr, s.session))
		c := interaction.Bind(p, interaction.Config{Clock: s.clock, Network: peer.NetworkFast})
		t.Cleanup(func() { c.Close(nil) })
		plain := ciInvoke(context.Background(), c, ciPath(1, ciOn), interaction.InvokeOptions{NoBatch: true})
		ciRefLess(t, s, s.next(t))
		wantSuccess(t, plain)
		own := ciInvoke(context.Background(), c, ciPath(1, ciOff), interaction.InvokeOptions{NoBatch: true, ClientRequest: interaction.ClientRequest{Network: peer.NetworkUnlimited}})
		ciRefLess(t, s, s.next(t))
		wantSuccess(t, own)
		if got := networks(); len(got) != 2 || got[0] != peer.NetworkFast || got[1] != peer.NetworkUnlimited {
			t.Fatalf("exchange networks %q, want [fast unlimited]", got)
		}
	})
}

// TestPeerExchangeAfterTheSlot: the session of an exchange is the one the
// peer has when the network profile's slot comes, and the slot comes back
// whatever becomes of the exchange.
func TestPeerExchangeAfterTheSlot(t *testing.T) {
	t.Parallel()
	type result struct {
		x   *exchange.Exchange
		err error
	}
	for _, tc := range []struct {
		name     string
		existing bool
		// second: another session is there when the slot comes.
		second bool
		want   error
	}{
		{"the newest session", false, true, nil},
		{"the newest session, an existing one required", true, true, nil},
		{"none, an existing one required", true, false, peer.ErrNoSession},
		{"none: connected again", false, false, context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := newScripted(t)
			set := peerSet(t, s)
			session := func(id uint16) *exchange.Session {
				t.Helper()
				se, err := s.mgr.NewSecureSession(exchange.SecureSessionConfig{
					ID: datatype.SessionID(id), Route: route.FromUDPAddr(peerAddr), FabricIndex: 1,
					Channel:        channel.Config{EncryptKey: bytes.Repeat([]byte{1}, 16), DecryptKey: bytes.Repeat([]byte{2}, 16), LocalNodeID: 0x1111, PeerNodeID: 0x2222, PeerSessionID: datatype.SessionID(id)},
					PeerParameters: exchange.PeerParameters(nil),
				})
				if err != nil {
					t.Fatal(err)
				}
				return se
			}
			first := session(0x0102)
			p := set.Adopt(first)
			slots := p.Network().Semaphore
			held := make([]*peer.Slot, peer.DefaultTemplates().Fast.Exchanges)
			for i := range held {
				var err error
				if held[i], err = slots.Obtain(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := make(chan result, 1)
			go func() {
				x, err := interaction.PeerProvider(p).InitiateExchange(ctx, peer.ExchangeOptions{RequireExistingSession: tc.existing, ConnectionTimeout: -1})
				done <- result{x, err}
			}()
			until(t, func() bool { return slots.Count() == 1 })
			var second *exchange.Session
			if tc.second {
				second = session(0x0103)
				set.Adopt(second)
			}
			first.Close()
			held[0].Close()
			if errors.Is(tc.want, context.Canceled) {
				// The connection's Sigma1; it holds the slot the exchange
				// gave back.
				select {
				case <-s.conn.ch:
				case r := <-done:
					t.Fatalf("returned %v, %v without connecting again", r.x, r.err)
				case <-time.After(10 * time.Second):
					t.Fatal("no connection")
				}
				if n := slots.Running(); n != len(held) {
					t.Errorf("%d slots held while connecting, want %d", n, len(held))
				}
				cancel()
			}
			r := <-done
			if !errors.Is(r.err, tc.want) {
				t.Fatalf("err %v, want %v", r.err, tc.want)
			}
			if tc.want == nil {
				if r.x.Session() != second {
					t.Error("the exchange is not on the newest session")
				}
				if n := slots.Running(); n != len(held) {
					t.Errorf("%d slots held with the exchange open, want %d", n, len(held))
				}
				r.x.Close()
			}
			set.Close(t.Context()) // ends the connection, which outlives the call
			until(t, func() bool { return slots.Running() == len(held)-1 })
		})
	}
}

// until polls cond for at most ten seconds.
func until(t *testing.T, cond func() bool) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); !cond(); time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("timed out")
		}
	}
}

// TestPathLimitsOfThePeer: a read or a subscription with more paths than the
// peer is known to take says so in the log; what the peer states goes before
// the default (PeerExchangeProvider.ts:35-41, ClientInteraction.ts:334-337,
// :1033-1036 at 2fc8945be).
func TestPathLimitsOfThePeer(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		stated      *peer.PathLimits
		read, subsc int // the limits that hold
	}{
		{"nothing known", nil, interaction.DefaultReadPathsSupported, interaction.DefaultSubscribePathsSupported},
		{"nothing stated", &peer.PathLimits{}, interaction.DefaultReadPathsSupported, interaction.DefaultSubscribePathsSupported},
		{"both stated", &peer.PathLimits{Read: 12, Subscribe: 5}, 12, 5},
		{"one stated", &peer.PathLimits{Subscribe: 20}, interaction.DefaultReadPathsSupported, 20},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := newScripted(t)
			p, err := peerSet(t, s).AddKnownPeer(peer.Descriptor{Address: exchange.PeerAddress{FabricIndex: 1, NodeID: 0x2222}})
			if err != nil {
				t.Fatal(err)
			}
			if tc.stated != nil {
				p.SetPathLimits(func() peer.PathLimits { return *tc.stated })
			}
			var log bytes.Buffer
			c := interaction.ForPeer(p, interaction.Config{Logger: slog.New(slog.NewTextHandler(&log, nil)), Subscriptions: interaction.NewSubscriptions(interaction.SubscriptionsConfig{})})
			existing := interaction.ClientRequest{RequireExistingSession: true} // the request ends before it is sent
			told := func(event string, send func(paths []im.ConcreteAttributePath) error, limit int) {
				t.Helper()
				for _, n := range []int{limit, limit + 1} {
					log.Reset()
					if err := send(make([]im.ConcreteAttributePath, n)); !errors.Is(err, peer.ErrNoSession) {
						t.Fatalf("%d paths: %v", n, err)
					}
					if got := strings.Contains(log.String(), event); got != (n > limit) {
						t.Errorf("%d paths, limit %d: %s in the log is %v", n, limit, event, got)
					}
				}
			}
			told("interaction.read_paths", func(paths []im.ConcreteAttributePath) error {
				_, err := c.Read(t.Context(), interaction.ReadRequest{ClientRequest: existing, Attributes: paths})
				return err
			}, tc.read)
			told("interaction.subscribe_paths", func(paths []im.ConcreteAttributePath) error {
				_, err := c.Subscribe(t.Context(), interaction.SubscribeRequest{ClientRequest: existing, Attributes: paths})
				return err
			}, tc.subsc)
		})
	}
}
