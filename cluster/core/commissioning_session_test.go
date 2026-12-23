// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core_test

import (
	"context"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/store/memstore"
)

// recordingSession is a [contract.CommissioningSession] that records the
// adoptions OperationalCredentials makes on it, and counts the calls of the
// completion's session closer GeneralCommissioning was wired with.
type recordingSession struct {
	mu      sync.Mutex
	adopted []datatype.FabricIndex
	closes  int
}

func (s *recordingSession) AdoptFabric(fabric datatype.FabricIndex) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.adopted = append(s.adopted, fabric)
	return nil
}

func (s *recordingSession) closePASESessions() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closes++
}

func (s *recordingSession) calls() (adopted []datatype.FabricIndex, closes int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]datatype.FabricIndex(nil), s.adopted...), s.closes
}

// TestCommissioningServersCallTheSessionOwner (#131): the root's
// commissioning servers reach the session's owner themselves, not the
// dispatcher through their responses — OperationalCredentials moves the
// session onto the fabric a successful AddNOC installed through the
// command's context (contract.CommissioningSession), GeneralCommissioning
// clears the PASE sessions when a CommissioningComplete succeeds through
// the closer it was wired with (contract.GeneralCommissioningServer), and
// neither calls for a command that fails: a refused CommissioningComplete (over PASE,
// without a fail-safe, a failed commit) leaves the commissioning channel
// alone.
func TestCommissioningServersCallTheSessionOwner(t *testing.T) {
	t.Parallel()
	st := &clearFailingStore{Store: memstore.New()}
	r := newFailSafeRig(t, st, st, nil, nil)
	sess := &recordingSession{}
	r.gc.SetCommissioningCompleteSessionCloserForTest(sess.closePASESessions)
	ctx := contract.WithCommissioningSession(context.Background(), sess)

	if _, err := r.gc.MatterInvoke(ctx, 0x04, nil); err != nil {
		t.Fatal(err)
	}
	if _, closes := sess.calls(); closes != 0 {
		t.Fatalf("a CommissioningComplete without a fail-safe closed the PASE sessions")
	}

	idx := r.armAndAddNOC(ctx, t)
	if adopted, _ := sess.calls(); len(adopted) != 1 || adopted[0] != idx {
		t.Fatalf("AddNOC adopted %v, want the fabric it installed (%d)", adopted, idx)
	}

	if _, err := r.gc.MatterInvoke(contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModePASE, Fabric: idx, FabricFiltered: true}), 0x04, nil); err != nil {
		t.Fatal(err)
	}
	st.fail.Store(true)
	if r.commissioningComplete(ctx, t, idx) {
		t.Fatal("CommissioningComplete answered success over a failing store")
	}
	if _, closes := sess.calls(); closes != 0 {
		t.Fatalf("a refused CommissioningComplete closed the PASE sessions %d time(s)", closes)
	}
	st.fail.Store(false)
	if !r.commissioningComplete(ctx, t, idx) {
		t.Fatal("CommissioningComplete failed")
	}
	if _, closes := sess.calls(); closes != 1 {
		t.Fatalf("a successful CommissioningComplete closed the PASE sessions %d time(s), want once", closes)
	}
	if adopted, _ := sess.calls(); len(adopted) != 1 {
		t.Fatalf("adopted %v: only AddNOC adopts", adopted)
	}
}
