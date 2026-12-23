// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package operational

// The supersession hooks of one establishment run before those of the
// next. matter.js emits them synchronously inside the establishment
// (packages/protocol/src/session/SessionManager.ts:750-769 at effbe2151,
// #sessionEstablished), on one thread, so two establishments never
// interleave their emits; here two goroutines can, between the computation
// under the table's lock and the hook. No matter.js `it(` covers it
// (single-threaded); the ported cases are TestSessionManagerSupersession.

import (
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/datatype"
)

// establishBeside establishes n1 and, while the first supersession hook of it
// runs, n2 on another goroutine; told is every hook call in its order.
// viaCompletion installs both establishing and completes them
// ([Manager.CompleteEstablishment]) instead of installing them established. The
// hook gives n2 raceWindow to come to its end, which one that has to wait for n1
// does not reach.
func establishBeside(t *testing.T, m *Manager, n1, n2 datatype.SessionID, viaCompletion bool) (told []supersession) {
	t.Helper()
	const raceWindow = 200 * time.Millisecond
	establish := func(id datatype.SessionID) {
		e, err := openBare(m, id, supersedingSession(id), false, viaCompletion)
		if err != nil {
			t.Errorf("open %#x: %v", id, err)
			return
		}
		if viaCompletion && !m.CompleteEstablishment(e) {
			t.Errorf("complete %#x: not established", id)
		}
	}
	n2Done := make(chan struct{})
	var mu sync.Mutex
	var once sync.Once
	stop := m.OnSessionSuperseded(func(older, newer datatype.SessionID) {
		if newer == n1 {
			once.Do(func() {
				go func() {
					defer close(n2Done)
					establish(n2)
				}()
				select {
				case <-n2Done:
				case <-time.After(raceWindow):
				}
			})
		}
		mu.Lock()
		told = append(told, supersession{older, newer})
		mu.Unlock()
	})
	defer stop()
	establish(n1)
	<-n2Done
	return told
}

// supersedingSession is a session that supersedes every other of its kind.
func supersedingSession(id datatype.SessionID) CASESession {
	return CASESession{
		FabricIndex: sessionManagerFabric, LocalNodeID: datatype.NodeID(sessionManagerLocal),
		PeerNodeID: datatype.NodeID(establishingPeer), PeerSessionID: id, Keys: closeParityKeys(byte(id & 0xFF)),
	}
}

// TestSupersessionHooksInEstablishmentOrder: every hook of an establishment
// comes before those of the next one, so a subscription they move ends on the
// newest session — also when the first establishment is over the per-peer cap
// and evicts the session the subscription was on.
func TestSupersessionHooksInEstablishmentOrder(t *testing.T) {
	t.Parallel()
	for name, viaCompletion := range map[string]bool{"installed established": false, "completed": true} {
		for _, older := range []datatype.SessionID{2, MaxSessionsPerPeer} {
			t.Run(fmt.Sprintf("%s/%d older sessions", name, older), func(t *testing.T) {
				t.Parallel()
				m, _ := newEstablishingManager(t)
				var want []supersession
				const n1, n2 = 0x10, 0x11
				for id := datatype.SessionID(1); id <= older; id++ {
					if _, err := openBare(m, id, supersedingSession(id), false, false); err != nil {
						t.Fatal(err)
					}
					want = append(want, supersession{id, n1})
				}
				// The cap leaves n1 and the most recent of the older ones.
				for id := max(1, older+2, MaxSessionsPerPeer) - MaxSessionsPerPeer; id <= older; id++ {
					if id == 0 {
						continue
					}
					want = append(want, supersession{id, n2})
				}
				want = append(want, supersession{n1, n2})
				told := establishBeside(t, m, n1, n2, viaCompletion)
				if !slices.Equal(told, want) {
					t.Errorf("told %v, want %v", told, want)
				}
				on := datatype.SessionID(1) // the subscription's session
				for _, s := range told {
					if s.older == on {
						on = s.newer
					}
				}
				if on != n2 {
					t.Errorf("a subscription on the oldest session ends on %#x, want %#x", on, n2)
				}
			})
		}
	}
}
