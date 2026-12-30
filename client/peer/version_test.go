// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package peer

import (
	"context"
	"testing"
	"testing/synctest"

	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/secure/sessionparams"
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
