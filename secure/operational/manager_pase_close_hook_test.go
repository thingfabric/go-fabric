// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package operational_test

import (
	"errors"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/secure/operational"
	"thingfabric.dev/go-fabric/secure/sigma"
)

// TestOwnerPASEClosed pins the function the bridge takes for the
// commissioning re-advertisement: it fires once per closed session that
// was established via PASE — after the OnSessionClose observers, whatever
// closed it, and still after AddNOC adopted the session onto a fabric —
// and never for a CASE session. matter.js's DeviceAdvertiser keys the
// same decision on `session.isPase` in its `sessions.deleted` observer
// (packages/protocol/src/protocol/DeviceAdvertiser.ts:131-162 at
// effbe2151).
func TestOwnerPASEClosed(t *testing.T) {
	t.Parallel()
	secret := make([]byte, 16)
	for i := range secret {
		secret[i] = byte(i + 3)
	}
	var keys sigma.SessionKeys
	for i := range keys.I2RKey {
		keys.I2RKey[i] = byte(i + 1)
		keys.R2IKey[i] = byte(i + 40)
	}
	type calls struct {
		mu    sync.Mutex
		order []string
		pase  []uint16
	}
	wire := func(t *testing.T) (m *operational.Manager, c *calls, release func()) {
		t.Helper()
		m = operational.NewManager()
		c = &calls{}
		m.OnSessionClose(func(datatype.SessionID) {
			c.mu.Lock()
			c.order = append(c.order, "close")
			c.mu.Unlock()
		})
		release, err := m.Own(operational.Owner{PASEClosed: func(id datatype.SessionID) {
			c.mu.Lock()
			c.order = append(c.order, "pase")
			c.pase = append(c.pase, uint16(id))
			c.mu.Unlock()
		}})
		if err != nil {
			t.Fatal(err)
		}
		return m, c, release
	}

	t.Run("a closed PASE session fires it after the close hook", func(t *testing.T) {
		t.Parallel()
		m, c, _ := wire(t)
		pase, err := openPaseFresh(m, 1, 2, 0, secret)
		if err != nil {
			t.Fatalf("OpenFromPase: %v", err)
		}
		if err := m.Close(pase.SessionID()); err != nil {
			t.Fatalf("Close: %v", err)
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		if len(c.pase) != 1 || datatype.SessionID(c.pase[0]) != pase.SessionID() {
			t.Fatalf("PASE hook ids = %v, want [%d]", c.pase, pase.SessionID())
		}
		if len(c.order) != 2 || c.order[0] != "close" || c.order[1] != "pase" {
			t.Fatalf("hook order = %v, want [close pase]", c.order)
		}
	})

	t.Run("a session adopted onto a fabric by AddNOC still fires it when the fabric closes", func(t *testing.T) {
		t.Parallel()
		m, c, _ := wire(t)
		pase, err := openPaseFresh(m, 1, 2, 0, secret)
		if err != nil {
			t.Fatalf("OpenFromPase: %v", err)
		}
		if err := m.AdoptFabricIndex(pase.SessionID(), 2); err != nil {
			t.Fatalf("AdoptFabricIndex: %v", err)
		}
		m.CloseFabric(2)
		c.mu.Lock()
		defer c.mu.Unlock()
		if len(c.pase) != 1 || datatype.SessionID(c.pase[0]) != pase.SessionID() {
			t.Fatalf("PASE hook ids after CloseFabric = %v, want [%d]", c.pase, pase.SessionID())
		}
	})

	t.Run("a CASE session never fires it", func(t *testing.T) {
		t.Parallel()
		m, c, _ := wire(t)
		cs, err := openSigmaFresh(m, 2, 100, 200, keys)
		if err != nil {
			t.Fatalf("OpenFromSigma: %v", err)
		}
		if err := m.Close(cs.SessionID()); err != nil {
			t.Fatalf("Close: %v", err)
		}
		m.CloseFabric(2)
		c.mu.Lock()
		defer c.mu.Unlock()
		if len(c.pase) != 0 {
			t.Fatalf("PASE hook ids for a CASE session = %v, want none", c.pase)
		}
		if len(c.order) != 1 || c.order[0] != "close" {
			t.Fatalf("hook order = %v, want [close]", c.order)
		}
	})

	t.Run("one owner at a time, told nothing once released", func(t *testing.T) {
		t.Parallel()
		m, c, release := wire(t)
		if _, err := m.Own(operational.Owner{}); !errors.Is(err, operational.ErrOwned) {
			t.Fatalf("a second Own = %v, want ErrOwned", err)
		}
		release()
		if m.ClosePASESessions() != 0 {
			t.Fatal("sessions closed before any opened")
		}
		pase, err := openPaseFresh(m, 1, 2, 0, secret)
		if err != nil {
			t.Fatalf("OpenFromPase: %v", err)
		}
		if n := m.ClosePASESessions(); n != 1 {
			t.Fatalf("ClosePASESessions = %d, want 1 (%d)", n, pase.SessionID())
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		if len(c.pase) != 0 {
			t.Fatalf("PASE hook ids after clearing = %v, want none", c.pase)
		}
	})
}
