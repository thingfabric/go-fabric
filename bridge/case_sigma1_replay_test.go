// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/secure/sigma"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// TestReplayedSigma1UnderOtherKeysEndsNoHandshake: a Sigma1 is sent in the
// clear and binds nothing to the header's source node id or exchange id, so
// a node on the link can send a captured one again under any number of
// other keys. The bytes of a Sigma1 the bridge holds a record of are
// acknowledged and not judged under another key, and neither is a copy that
// carries its initiator random beside another initiator session id: the
// copies begin no handshake, take no record's or adapter's place, and the
// handshake the Sigma1 came from completes.
func TestReplayedSigma1UnderOtherKeysEndsNoHandshake(t *testing.T) {
	t.Run("the same bytes", func(t *testing.T) {
		testReplayedSigma1UnderOtherKeys(t, func(s1 []byte, _ int) []byte { return s1 })
	})
	t.Run("another initiator session id in each", func(t *testing.T) {
		testReplayedSigma1UnderOtherKeys(t, func(s1 []byte, i int) []byte {
			m, err := sigma.UnmarshalSigma1(s1)
			if err != nil {
				t.Fatal(err)
			}
			m.InitiatorSessionID = datatype.SessionID(0x5000 + i)
			return m.Marshal()
		})
	})
}

func testReplayedSigma1UnderOtherKeys(t *testing.T, replayed func(s1 []byte, i int) []byte) {
	t.Helper()
	inBubble(t, func(t *testing.T) {
		r := newUnsecuredRig(t)
		root, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		rootPub := elliptic.Marshal(elliptic.P256(), root.X, root.Y) //nolint:staticcheck // the tests' encoding of the root key
		ipk := newCaseTestIPK(t)
		ours := newCaseTestIdentity(t, 0xBBBB, 1, ipk)
		established := 0
		next := uint16(0x2001)
		provider := NewPerExchangeCaseProvider(func() *CaseAdapter {
			next++
			responder := sigma.ResponderConfig{
				SessionParameters: ownParameters(),
				Identity:          ours, Verifier: caseTestVerifier{}, SessionID: datatype.SessionID(next),
				Resolver: oneFabricResolver{ours: ours, rootPub: rootPub},
			}
			a := NewCaseAdapter(CaseConfig{Responder: responder})
			a.setOnEstablished(func(sigma.Established) error { established++; return nil })
			return a
		})
		provider.OnEvict(r.b.ForgetSigma1Replied)
		r.b.AttachCaseHandlerProvider(provider)

		victim := newPipelinePeer(t, r.b, r.net, 0x1111)
		ini, err := sigma.NewPeerInitiator(sigma.InitiatorConfig{
			Identity: newCaseTestIdentity(t, 0xAAAA, 1, ipk), Verifier: caseTestVerifier{},
			SessionID: 0x1002, PeerNodeID: 0xBBBB, RootPublicKey: rootPub,
		})
		if err != nil {
			t.Fatal(err)
		}
		s1, err := ini.GenerateSigma1()
		if err != nil {
			t.Fatal(err)
		}
		// A Sigma1 that began nothing leaves its initiator random free: one
		// with the random of s1 addressing no fabric here is refused, and s1
		// is judged after it.
		refused, err := sigma.UnmarshalSigma1(s1)
		if err != nil {
			t.Fatal(err)
		}
		refused.DestinationID[0] ^= 1
		stranger := newPipelinePeer(t, r.b, r.net, 0x2222)
		if err := stranger.send(mrp.SCOpcodeSigma1, 0x0301, refused.Marshal(), nil); err != nil {
			t.Fatal(err)
		}
		stranger.recv(mrp.SCOpcodeStatusReport, "the refusal of a Sigma1 addressing no fabric here")

		if err := victim.send(mrp.SCOpcodeSigma1, 0x0300, s1, nil); err != nil {
			t.Fatal(err)
		}
		s2, c2, _ := victim.recv(mrp.SCOpcodeSigma2, "Sigma2")
		s3, err := ini.ProcessSigma2Bytes(s2)
		if err != nil {
			t.Fatal(err)
		}

		attacker := newPipelinePeer(t, r.b, r.net, 0)
		for i := range maxCaseHandshakes {
			attacker.nodeID = datatype.NodeID(0x66600000 + i)
			if err := attacker.send(mrp.SCOpcodeSigma1, datatype.ExchangeID(0x4000+i), replayed(s1, i), nil); err != nil {
				t.Fatalf("replay %d: %v", i, err)
			}
		}
		attacker.none(300*time.Millisecond, "a captured Sigma1 sent again under other keys")
		r.b.mu.RLock()
		records := r.b.sc.recordCount()
		r.b.mu.RUnlock()
		if records != 1 || provider.Active() != 1 {
			t.Fatalf("after %d replays: %d records, %d adapters; want the victim's alone", maxCaseHandshakes, records, provider.Active())
		}
		if err := victim.send(mrp.SCOpcodeSigma3, 0x0300, s3, &c2); err != nil {
			t.Fatalf("the victim's Sigma3: %v", err)
		}
		victim.recv(mrp.SCOpcodeStatusReport, "the victim's success report")
		if established != 1 {
			t.Fatalf("sessions established for the victim: %d, want 1", established)
		}
	})
}

// TestCaseProviderEvictsOnlyForAHandshakeThatBegan: a provider at its bound
// judges a new Sigma1 on an adapter that takes nobody's place; only once
// that Sigma1 began a handshake does the least recently used adapter go,
// and an adapter whose Sigma1 began nothing leaves without evicting
// anybody.
func TestCaseProviderEvictsOnlyForAHandshakeThatBegan(t *testing.T) {
	t.Parallel()
	var evicted []HandshakeKey
	p := NewPerExchangeCaseProvider(func() *CaseAdapter {
		return NewCaseAdapter(CaseConfig{Responder: sigma.ResponderConfig{SessionParameters: ownParameters(), SessionID: 0x2000}})
	})
	p.OnEvict(func(k HandshakeKey) { evicted = append(evicted, k) })
	clk := clocktest.New(time.Unix(1_700_000_000, 0))
	p.SetClock(clk)
	key := func(i int) HandshakeKey {
		return HandshakeKey{InitiatorNodeID: datatype.NodeID(0x1000 + i), ExchangeID: 1}
	}
	for i := range maxCaseHandshakes {
		clk.Advance(time.Millisecond)
		p.Resolve(key(i)).(*CaseAdapter).place.began()
	}
	// A Sigma1 that begins nothing: its adapter is judged and leaves.
	clk.Advance(time.Millisecond)
	refused := p.Resolve(key(maxCaseHandshakes)).(*CaseAdapter)
	if len(evicted) != 0 {
		t.Fatalf("an adapter being judged evicted %v", evicted)
	}
	refused.handshakeFailed()
	if got := p.Active(); got != maxCaseHandshakes || len(evicted) != 1 || evicted[0] != key(maxCaseHandshakes) {
		t.Fatalf("after a Sigma1 that began nothing: %d adapters, evictions %v; want %d and only its own", got, evicted, maxCaseHandshakes)
	}
	// One that begins a handshake takes the least recently used place.
	clk.Advance(time.Millisecond)
	p.Resolve(key(maxCaseHandshakes + 1)).(*CaseAdapter).place.began()
	if got := p.Active(); got != maxCaseHandshakes || len(evicted) != 2 || evicted[1] != key(0) {
		t.Fatalf("after a Sigma1 that began a handshake: %d adapters, evictions %v; want %d and the oldest gone", got, evicted, maxCaseHandshakes)
	}
}

// TestCaseProviderLifetimeRunsFromTheHandshake: an adapter's lifetime runs
// from the Sigma1 that began its handshake; a later Resolve of its key — a
// Sigma1 on a completed key that begins nothing — does not extend it, so
// repeated ones do not keep the record and its window alive.
func TestCaseProviderLifetimeRunsFromTheHandshake(t *testing.T) {
	t.Parallel()
	p := NewPerExchangeCaseProvider(func() *CaseAdapter {
		return NewCaseAdapter(CaseConfig{Responder: sigma.ResponderConfig{SessionParameters: ownParameters(), SessionID: 0x2000}})
	})
	clk := clocktest.New(time.Unix(1_700_000_000, 0))
	p.SetClock(clk)
	k := HandshakeKey{InitiatorNodeID: 0x1000, ExchangeID: 1}
	p.Resolve(k).(*CaseAdapter).place.began()
	for range 5 {
		clk.Advance(20 * time.Second)
		p.Resolve(k)
	}
	p.reap(time.Minute)
	if got := p.Active(); got != 0 {
		t.Fatalf("an adapter Resolve kept for 100 s past its handshake's start survived a 60 s reap: %d adapters", got)
	}
}

// TestCaseProviderForgetReportsTheEviction: Forget ends the handshake's
// state outside the provider as the reaper does — the eviction hook runs —
// so the router's record, its unsecured window and a connection's hold go
// with the adapter.
func TestCaseProviderForgetReportsTheEviction(t *testing.T) {
	t.Parallel()
	var evicted []HandshakeKey
	p := NewPerExchangeCaseProvider(func() *CaseAdapter {
		return NewCaseAdapter(CaseConfig{Responder: sigma.ResponderConfig{SessionParameters: ownParameters(), SessionID: 0x2000}})
	})
	p.OnEvict(func(k HandshakeKey) { evicted = append(evicted, k) })
	k := HandshakeKey{InitiatorNodeID: 0x1000, ExchangeID: 1}
	p.Resolve(k)
	p.Forget(k)
	p.Forget(k) // nothing held: nothing reported
	if len(evicted) != 1 || evicted[0] != k {
		t.Fatalf("evictions reported by Forget: %v, want %v once", evicted, k)
	}
}

// markOfHash is the mark of a payload that does not decode as a Sigma1, for
// a test that drives the router's table with a hash alone.
func markOfHash(hash [32]byte) sigma1Mark { return sigma1Mark{hash: hash, once: hash} }
