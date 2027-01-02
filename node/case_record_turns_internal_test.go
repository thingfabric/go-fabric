// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node

import (
	"bytes"
	"context"
	"crypto/rand"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"

	"thingfabric.dev/go-fabric/datatype"
	obs "thingfabric.dev/go-fabric/internal/observe"
	"thingfabric.dev/go-fabric/secure/sigma"
	"thingfabric.dev/go-fabric/store"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// noTurnLeft fails when the node remembers a peer with no handshake left.
func noTurnLeft(t *testing.T, r *recordRig) {
	t.Helper()
	turns := &r.fx.ids.recordTurns
	turns.mu.Lock()
	defer turns.mu.Unlock()
	if n := len(turns.peers); n != 0 {
		t.Errorf("%d peers remembered with no handshake left", n)
	}
}

// pendingID is the resumption id the handshake of session id is to save.
func pendingID(t *testing.T, est *caseEstablishment, id uint16) []byte {
	t.Helper()
	est.mu.Lock()
	defer est.mu.Unlock()
	p := est.entries[datatype.SessionID(id)]
	if p == nil {
		t.Fatalf("session %d is not establishing", id)
	}
	return bytes.Clone(p.rec.ResumptionID)
}

// TestAnEarlierResumesRecordNeverReplacesALaterOnes: the order of a peer's
// records is that of the handshakes' installs, whichever of them is a
// resumption and whichever completes last, and the id the resume presented is
// given back also when its own record is left out.
func TestAnEarlierResumesRecordNeverReplacesALaterOnes(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ resumeFirst, laterCompletesFirst bool }{
		"a resume, then a full handshake, the resume confirmed last":   {resumeFirst: true, laterCompletesFirst: true},
		"a resume, then a full handshake, confirmed in order":          {resumeFirst: true},
		"a full handshake, then a resume, the full one completed last": {laterCompletesFirst: true},
		"a full handshake, then a resume, completed in order":          {},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRecordRig(t)
			held := r.established(t)
			begin := func(resume bool) (uint16, *caseEstablishment) {
				if !resume {
					return r.full(t)
				}
				op, id, est := r.resume(t, held)
				if mrp.SCOpcode(op) != mrp.SCOpcodeSigma2Resume {
					t.Fatalf("the resume was answered with opcode %#x", op)
				}
				return id, est
			}
			first, firstEst := begin(tc.resumeFirst)
			second, secondEst := begin(!tc.resumeFirst)
			want := pendingID(t, secondEst, second)
			finish := func(id uint16, est *caseEstablishment) {
				if !est.complete(datatype.SessionID(id), true) {
					t.Fatalf("session %d was not established", id)
				}
			}
			if tc.laterCompletesFirst {
				finish(second, secondEst)
				finish(first, firstEst)
			} else {
				finish(first, firstEst)
				finish(second, secondEst)
			}
			if got, ok := r.record(t); !ok || !bytes.Equal(got.ResumptionID, want) {
				t.Errorf("the peer's record is %x, want the later handshake's %x", got.ResumptionID, want)
			}
			if r.fx.ids.claims.claim(held.ResumptionID) == nil {
				t.Error("the presented id is still claimed")
			}
			noTurnLeft(t, r)
		})
	}
}

// TestAnInitiatorsRecordTakesItsTurn: a handshake the node began itself takes a turn
// as well: one of the peer's that was installed before it and completes after it leaves
// its record, and one installed after it replaces it.
func TestAnInitiatorsRecordTakesItsTurn(t *testing.T) {
	t.Parallel()
	r := newRecordRig(t)
	provider := caseInitiatorProvider(r.st, r.sessions, r.fx.ids, slog.New(slog.DiscardHandler), nil)
	initiated := func() []byte {
		init, err := provider(context.Background(), 1, r.fx.peer.NodeID)
		if err != nil {
			t.Fatal(err)
		}
		res := sigma.InitiatorResult{PeerNodeID: r.fx.peer.NodeID, PeerSessionID: 0x2002, ResumptionID: make([]byte, 16), SharedSecret: make([]byte, 32)}
		for _, b := range [][]byte{res.Keys.I2RKey[:], res.Keys.R2IKey[:], res.ResumptionID} {
			_, _ = rand.Read(b)
		}
		want := bytes.Clone(res.ResumptionID)
		if err := init.OnEstablished(context.Background(), res, nil); err != nil {
			t.Fatal(err)
		}
		return want
	}
	earlier, earlierEst := r.full(t)
	want := initiated()
	if !earlierEst.complete(datatype.SessionID(earlier), true) {
		t.Fatal("the peer's handshake was not established")
	}
	if got, ok := r.record(t); !ok || !bytes.Equal(got.ResumptionID, want) {
		t.Errorf("the peer's record is %x, want the initiated handshake's %x", got.ResumptionID, want)
	}
	if got := r.established(t); bytes.Equal(got.ResumptionID, want) {
		t.Error("a later handshake of the peer did not replace the record")
	}
	noTurnLeft(t, r)
}

// TestAFailedHandshakeLeavesNoTurn: a handshake that ends without an established
// session gives its turn back and holds up no other one's record: its Success could
// not be sent, its session was closed meanwhile, or another one took its place.
func TestAFailedHandshakeLeavesNoTurn(t *testing.T) {
	t.Parallel()
	for name, end := range map[string]func(r *recordRig, id datatype.SessionID, est *caseEstablishment){
		"reported failed": func(_ *recordRig, id datatype.SessionID, est *caseEstablishment) { est.complete(id, false) },
		"closed while establishing": func(r *recordRig, id datatype.SessionID, est *caseEstablishment) {
			est.mu.Lock()
			entry := est.entries[id].entry
			est.mu.Unlock()
			r.sessions.CloseEntry(entry)
			est.complete(id, true)
		},
		"replaced under its id": func(_ *recordRig, id datatype.SessionID, est *caseEstablishment) {
			est.mu.Lock()
			next := &pendingCASE{entry: est.entries[id].entry}
			est.mu.Unlock()
			est.put(next)
			est.complete(id, false)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRecordRig(t)
			earlier, earlierEst := r.full(t)
			want := pendingID(t, earlierEst, earlier)
			failed, failedEst := r.full(t)
			end(r, datatype.SessionID(failed), failedEst)
			if !earlierEst.complete(datatype.SessionID(earlier), true) {
				t.Fatal("the earlier handshake was not established")
			}
			if got, ok := r.record(t); !ok || !bytes.Equal(got.ResumptionID, want) {
				t.Errorf("the peer's record is %x, want %x", got.ResumptionID, want)
			}
			noTurnLeft(t, r)
		})
	}
}

// TestAPanickingHostCallbackKeepsNoTurn: an OnSessionOpened that panics, and whose
// panic is recovered above, leaves the established session's record saved, the turn
// ended and the id the resume presented given back.
func TestAPanickingHostCallbackKeepsNoTurn(t *testing.T) {
	t.Parallel()
	r := newRecordRig(t)
	held := r.established(t)
	_, id, est := r.resume(t, held)
	want := pendingID(t, est, id)
	est.onOpened = func(datatype.SessionID) { panic("the host panicked") }
	func() {
		defer func() {
			if recover() == nil {
				t.Error("the panic did not reach the caller")
			}
		}()
		est.complete(datatype.SessionID(id), true)
	}()
	if got, ok := r.record(t); !ok || !bytes.Equal(got.ResumptionID, want) {
		t.Errorf("the peer's record is %x, want %x", got.ResumptionID, want)
	}
	noTurnLeft(t, r)
	r.fx.ids.claims.mu.Lock()
	defer r.fx.ids.claims.mu.Unlock()
	if n := len(r.fx.ids.claims.held); n != 0 {
		t.Errorf("%d presented ids still claimed", n)
	}
}

// TestRecordTurnsUnderConcurrency: whatever the scheduling, what the writes of one
// peer's handshakes leave is the newest turn's, no write runs beside another of that
// peer, and no peer waits for another's.
func TestRecordTurnsUnderConcurrency(t *testing.T) {
	t.Parallel()
	const handshakes = 64
	var turns recordTurns
	blocked := turns.begin(1, 1)
	release, held := make(chan struct{}), make(chan struct{})
	var blockedDone sync.WaitGroup
	blockedDone.Go(func() {
		_ = blocked.take(func() error {
			close(held)
			<-release
			return nil
		})
		blocked.end()
	})
	<-held

	var (
		wg     sync.WaitGroup
		stored uint64 // guarded by the peer's turn alone: -race sees a second writer
	)
	list := make([]*recordTurn, handshakes)
	for i := range list {
		list[i] = turns.begin(1, 2)
	}
	for _, turn := range list {
		wg.Go(func() {
			defer turn.end()
			if err := turn.take(func() error { stored = turn.seq; return nil }); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if want := list[handshakes-1].seq; stored != want {
		t.Errorf("turn %d stored last, want %d", stored, want)
	}
	close(release)
	blockedDone.Wait()
	if len(turns.peers) != 0 {
		t.Errorf("%d peers remembered", len(turns.peers))
	}
}

// blindResumptions is the rig's store, whose lookups of a record by its id panic while
// broken is set.
type blindResumptions struct {
	*failingUpserts
	broken atomic.Bool
}

func (b *blindResumptions) GetResumptionByID(ctx context.Context, id []byte) (store.ResumptionRecord, error) {
	if b.broken.Load() {
		panic("the store is broken")
	}
	return b.failingUpserts.GetResumptionByID(ctx, id)
}

// TestAnInstallThatPanicsLeavesNothing: host code that panics while a resume's session is
// installed, before its pending record is kept or after, leaves no session, no turn and
// no claim, and the record resumes again.
func TestAnInstallThatPanicsLeavesNothing(t *testing.T) {
	t.Parallel()
	for name, arm := range map[string]func(r *recordRig) (disarm func()){
		"before the record is kept": func(r *recordRig) func() {
			st := &blindResumptions{failingUpserts: r.st}
			r.fx.ids.resumptions = st
			// The responder's own two lookups come first: armed once the session is open.
			r.fx.ids.testAfterStake = func() { st.broken.Store(true) }
			return func() { st.broken.Store(false); r.fx.ids.testAfterStake = nil }
		},
		"after it": func(r *recordRig) func() {
			r.fx.ids.testAfterAdmit = func() { panic("the host's logger") }
			return func() { r.fx.ids.testAfterAdmit = nil }
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRecordRig(t)
			held := r.established(t)
			sessions := r.sessions.Occupancy()
			disarm := arm(r)
			if _, _, _, err := r.tryResume(t, held); !obs.Panicked(err) {
				t.Fatalf("the resume answered %v, want the host's panic", err)
			}
			if got := r.sessions.Occupancy(); got != sessions {
				t.Errorf("session table %+v, want it as before, %+v", got, sessions)
			}
			noTurnLeft(t, r)
			if r.fx.ids.claims.holder(held.ResumptionID) != nil {
				t.Error("the presented id is still claimed")
			}
			disarm()
			if op, _, _ := r.resume(t, held); mrp.SCOpcode(op) != mrp.SCOpcodeSigma2Resume {
				t.Errorf("the next resume answered with opcode %#x", op)
			}
		})
	}
}

// TestAClaimEndsOnlyItself: a claim given back twice does not free the id a later resume
// claimed in between.
func TestAClaimEndsOnlyItself(t *testing.T) {
	t.Parallel()
	var c resumeClaims
	id := bytes.Repeat([]byte{0x5a}, 16)
	first := c.claim(id)
	c.release(first)
	second := c.claim(id)
	c.release(first)
	if second == nil || c.holder(id) != second || c.claim(id) != nil {
		t.Error("the second release of a claim freed the id another holds")
	}
	c.release(second)
	if c.claim(id) == nil {
		t.Error("the id is held although its claim ended")
	}
}
