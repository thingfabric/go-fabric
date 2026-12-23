// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package operational

import (
	"fmt"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/secure/channel"
	"thingfabric.dev/go-fabric/transport/message"
)

// teardownLog records, in order, what a teardown does with one session:
// the graceful notice, the eviction, the close observers, the PASE close
// hook, the re-announcement and the peer that is gone. An entry ends in
// "+keys" while the session can still seal a message.
type teardownLog struct {
	victim *Entry
	seen   []string
}

func (l *teardownLog) add(id datatype.SessionID, what string) {
	if l.victim == nil || id != l.victim.sessionID {
		return
	}
	l.note(what)
}

func (l *teardownLog) note(what string) {
	if l.victim == nil {
		return
	}
	if _, err := l.victim.session.Encrypt(&message.Header{}, nil); err == nil {
		what += "+keys"
	}
	l.seen = append(l.seen, what)
}

func (l *teardownLog) hook(m *Manager) {
	own(m, Owner{
		SendCloseSession: func(id datatype.SessionID, _ *channel.Session) { l.add(id, "notice") },
		PASEClosed:       func(id datatype.SessionID) { l.add(id, "pase-closed") },
		Reannounce:       func(f datatype.FabricIndex) { l.note(fmt.Sprintf("reannounce:%d", f)) },
	})
	m.OnSessionEvicted(func(id datatype.SessionID, c EvictionCause) { l.add(id, "evicted:"+c.String()) })
	m.OnSessionClose(func(id datatype.SessionID) { l.add(id, "closed") })
	m.OnPeerGone(func(_ datatype.FabricIndex, _ datatype.NodeID, c PeerGoneCause) { l.note("gone:" + c.String()) })
}

// TestManagerTeardownMatrix pins which effects each way a session ends has,
// and their order: the peer's notice while the keys live, the eviction and
// its cause, the close observers, the re-announcement and the lost peer.
// The subsets differ on purpose — a fabric's removal announces nothing, a
// lost peer gets no notice, the per-peer cap closes without one — so a
// merge of the teardown sites has this table to keep.
func TestManagerTeardownMatrix(t *testing.T) {
	t.Parallel()
	const (
		fabric = datatype.FabricIndex(1)
		local  = datatype.NodeID(0xB0B)
		peer   = datatype.NodeID(0xA11)
	)
	secret := []byte("0123456789abcdef")
	caseSession := func(t *testing.T, m *Manager) *Entry {
		t.Helper()
		e, err := openSigmaFresh(m, fabric, local, peer, closeParityKeys(0))
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	paseOne := func(t *testing.T, m *Manager) *Entry {
		t.Helper()
		e, err := openPaseFresh(m, 0, 0, 0x2000, secret)
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	// fillPeer opens the peer's further sessions up to its cap.
	fillPeer := func(t *testing.T, m *Manager) {
		t.Helper()
		for range MaxSessionsPerPeer - 1 {
			caseSession(t, m).MarkActiveRx()
		}
	}
	for _, tc := range []struct {
		name string
		open func(t *testing.T, m *Manager) *Entry
		end  func(t *testing.T, m *Manager, e *Entry)
		want []string
	}{
		{"Close", caseSession, func(t *testing.T, m *Manager, e *Entry) {
			t.Helper()
			if err := m.Close(e.sessionID); err != nil {
				t.Fatal(err)
			}
		}, []string{"closed", "reannounce:1", "gone:closed"}},
		{"Close, PASE", paseOne, func(t *testing.T, m *Manager, e *Entry) {
			t.Helper()
			if err := m.Close(e.sessionID); err != nil {
				t.Fatal(err)
			}
		}, []string{"closed", "pase-closed", "reannounce:0"}},
		{"CloseEntry", caseSession, func(t *testing.T, m *Manager, e *Entry) {
			t.Helper()
			if !m.CloseEntry(e) {
				t.Fatal("not closed")
			}
		}, []string{"closed", "reannounce:1", "gone:closed"}},
		{"CloseAllGraceful", caseSession, func(_ *testing.T, m *Manager, _ *Entry) {
			m.CloseAllGraceful(time.Time{})
		}, []string{"notice+keys", "closed"}},
		{"CloseFabric", caseSession, func(_ *testing.T, m *Manager, _ *Entry) {
			m.CloseFabric(fabric)
		}, []string{"closed"}},
		{"CloseFabricExcept", caseSession, func(_ *testing.T, m *Manager, _ *Entry) {
			m.CloseFabricExcept(fabric, 0)
		}, []string{"closed"}},
		{"ClosePASESessions", paseOne, func(_ *testing.T, m *Manager, _ *Entry) {
			m.ClosePASESessions()
		}, []string{"closed", "pase-closed"}},
		{"ClosePeerLostBefore", caseSession, func(_ *testing.T, m *Manager, _ *Entry) {
			m.ClosePeerLostBefore(fabric, peer, m.RegistrationCount())
		}, []string{"closed", "reannounce:1", "gone:lost"}},
		{"per-peer cap at an established install", caseSession, func(t *testing.T, m *Manager, _ *Entry) {
			t.Helper()
			fillPeer(t, m)
			s, err := m.AllocateStake()
			if err != nil {
				t.Fatal(err)
			}
			if _, err := openBare(m, s.ID, CASESession{FabricIndex: fabric, LocalNodeID: local, PeerNodeID: peer, Keys: closeParityKeys(9)}, false, false); err != nil {
				t.Fatal(err)
			}
		}, []string{"evicted:evicted-per-peer", "closed"}},
		{"per-peer cap at CompleteEstablishment", caseSession, func(t *testing.T, m *Manager, _ *Entry) {
			t.Helper()
			fillPeer(t, m)
			caseSession(t, m)
		}, []string{"evicted:evicted-per-peer", "closed"}},
		{"full table", caseSession, func(t *testing.T, m *Manager, _ *Entry) {
			t.Helper()
			FillTableForTest(t, m, fabric)
			if _, err := m.AllocateStake(); err != nil {
				t.Fatal(err)
			}
		}, []string{"notice+keys", "evicted:evicted-table-full", "closed", "reannounce:1", "gone:closed"}},
		{"idle reaper", caseSession, func(_ *testing.T, m *Manager, _ *Entry) {
			time.Sleep(2 * time.Minute)
			m.reapIdle(time.Minute)
		}, []string{"notice+keys", "evicted:idle", "closed", "reannounce:1", "gone:closed"}},
		{"displaced by a CASE install", caseSession, func(t *testing.T, m *Manager, e *Entry) {
			t.Helper()
			if _, err := openBare(m, e.sessionID, CASESession{FabricIndex: fabric, LocalNodeID: local, PeerNodeID: peer + 1, Keys: closeParityKeys(9)}, false, false); err != nil {
				t.Fatal(err)
			}
		}, []string{"notice+keys", "closed"}},
		{"displaced by a PASE install", caseSession, func(t *testing.T, m *Manager, e *Entry) {
			t.Helper()
			if _, err := openBarePASE(m, e.sessionID, PASESession{PeerSessionID: 0x2000, SharedSecret: secret}); err != nil {
				t.Fatal(err)
			}
		}, []string{"notice+keys", "closed"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				m := NewManager()
				log := &teardownLog{}
				log.hook(m)
				log.victim = tc.open(t, m)
				tc.end(t, m, log.victim)
				if !slices.Equal(log.seen, tc.want) {
					t.Errorf("the session's end did %v, want %v", log.seen, tc.want)
				}
				if _, err := log.victim.session.Encrypt(&message.Header{}, nil); err == nil {
					t.Error("the session ended with its keys")
				}
			})
		})
	}
}
