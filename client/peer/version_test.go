// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package peer

import (
	"bytes"
	"context"
	"testing"
	"testing/synctest"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/secure/channel"
	"thingfabric.dev/go-fabric/secure/sessionparams"
	"thingfabric.dev/go-fabric/transport/route"
)

// TestSpecificationVersionOfAPeer: a peer's version is the higher of what its
// BasicInformation and its session state, whichever is known, and the session
// parameters of the peer have it. An older firmware put back lowers it: the
// version a former session stated is forgotten, on record too, and the rest of
// that session's parameters stays.
func TestSpecificationVersionOfAPeer(t *testing.T) {
	t.Parallel()
	older, newer := versiontest.Profile(), versiontest.Preview()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, nil)
		p, err := h.set.AddKnownPeer(Descriptor{Address: testAddr, OperationalAddress: udpAddr(addr1)})
		if err != nil {
			t.Fatal(err)
		}
		check := func(when string, want uint32) {
			t.Helper()
			if got := p.SpecificationVersion(); got != want || p.SessionParameters().SpecificationVersion != want {
				t.Errorf("%s: 0x%08X, the parameters 0x%08X, want 0x%08X", when, got, p.SessionParameters().SpecificationVersion, want)
			}
		}
		check("a peer that stated none", 0)
		if p.Version() != older {
			t.Errorf("a peer that stated none is at %s", p.Version().Line())
		}
		var stated uint32
		p.SetSpecificationVersion(func() uint32 { return stated })
		stated = older.SpecificationVersion()
		check("BasicInformation alone", older.SpecificationVersion())

		p.mu.Lock()
		p.desc.ReportedSessionParameters = &sessionparams.Parameters{SpecificationVersion: newer.SpecificationVersion(), SessionIdleInterval: 700}
		p.mu.Unlock()
		check("the session's is higher", newer.SpecificationVersion())
		if p.Version() != newer {
			t.Errorf("the peer is at %s, want %s", p.Version().Line(), newer.Line())
		}
		stated = newer.SpecificationVersion() + 1
		check("BasicInformation's is higher", stated)

		stated = older.SpecificationVersion()
		p.ForgetSpecificationVersion()
		check("an older firmware", stated)
		synctest.Wait()
		saved, err := h.store.LoadPeers(context.Background(), testAddr.FabricIndex)
		if err != nil || len(saved) != 1 || saved[0].ReportedSessionParameters == nil ||
			saved[0].ReportedSessionParameters.SpecificationVersion != 0 || saved[0].ReportedSessionParameters.SessionIdleInterval != 700 {
			t.Errorf("on record %+v, %v", saved, err)
		}
		p.ForgetSpecificationVersion() // nothing left to forget
		check("again", stated)

		p.SetSpecificationVersion(nil)
		check("without its BasicInformation", 0)
	})
}

// TestAForgottenVersionStaysForgottenAtAResumption: a resumed session of a
// peer that states no parameters in the handshake runs with those of the
// resumption record, which still hold the version of the firmware that was
// replaced. The peer takes what a handshake states and nothing of the record,
// so the version does not come back; one the handshake states counts again.
func TestAForgottenVersionStaysForgottenAtAResumption(t *testing.T) {
	t.Parallel()
	older, newer := versiontest.Profile(), versiontest.Preview()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, nil)
		p, err := h.set.AddKnownPeer(Descriptor{
			Address: testAddr, OperationalAddress: udpAddr(addr1),
			ReportedSessionParameters: &sessionparams.Parameters{SpecificationVersion: newer.SpecificationVersion()},
		})
		if err != nil {
			t.Fatal(err)
		}
		p.SetSpecificationVersion(older.SpecificationVersion)
		if p.Version() != newer {
			t.Fatalf("the peer is at %s before, want %s", p.Version().Line(), newer.Line())
		}
		p.ForgetSpecificationVersion()

		record := sessionparams.Parameters{SpecificationVersion: newer.SpecificationVersion(), SessionIdleInterval: 700}
		resumed := func(id uint16, stated *sessionparams.Parameters) *exchange.Session {
			t.Helper()
			key := bytes.Repeat([]byte{byte(id)}, 16)
			s, err := h.mgr.NewSecureSession(exchange.SecureSessionConfig{
				ID:                 datatype.SessionID(id),
				Route:              route.FromUDPAddr(udpAddr(addr1)),
				Channel:            channel.Config{EncryptKey: key, DecryptKey: key, LocalNodeID: 1, PeerNodeID: testNode, PeerSessionID: datatype.SessionID(id)},
				PeerParameters:     exchange.PeerParameters(&record),
				ReportedParameters: stated,
				Resumed:            true,
				FabricIndex:        testAddr.FabricIndex,
			})
			if err != nil {
				t.Fatal(err)
			}
			if h.set.Adopt(s) != p {
				t.Fatal("the peer does not hold the session")
			}
			synctest.Wait()
			return s
		}
		s := resumed(1, nil)
		if p.NewestSession() != s || s.Parameters().SpecificationVersion != newer.SpecificationVersion() {
			t.Fatal("the peer has no session with the record's parameters")
		}
		if p.Version() != older || p.SessionParameters().SpecificationVersion != older.SpecificationVersion() {
			t.Errorf("after a resumption that states nothing the peer is at %s, want %s", p.Version().Line(), older.Line())
		}
		resumed(2, &record)
		if p.Version() != newer {
			t.Errorf("after a handshake that states %s the peer is at %s", newer.Line(), p.Version().Line())
		}
	})
}
