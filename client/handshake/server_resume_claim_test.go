// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package handshake_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/client/handshake"
	"thingfabric.dev/go-fabric/transport/mrp"
	"thingfabric.dev/go-fabric/transport/route"
)

// TestCASEServerResumesARecordOnce: a resumption id serves one resume at a
// time. While one runs, a second Sigma1 with the same id and a random of
// its own takes the full handshake; a resume that made no session gives the
// id back; one whose record could not be replaced keeps it.
func TestCASEServerResumesARecordOnce(t *testing.T) {
	t.Parallel()
	// setup returns a rig with one session, and an open that resumes from
	// a copy of the record that session left.
	setup := func(t *testing.T) (ctx context.Context, r *responderRig, open func() bool) {
		t.Helper()
		r = newResponderRig(t)
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		t.Cleanup(cancel)
		if _, _, err := r.open(ctx, r.nodeFabric); err != nil {
			t.Fatalf("CASE: %v", err)
		}
		r.accepted(t)
		rec, ok, _ := r.nodeStore.FindResumptionRecord(ctx, exchange.PeerAddress{FabricIndex: 3, NodeID: controllerNodeID})
		if !ok {
			t.Fatal("the initiator saved no resumption record")
		}
		return ctx, r, func() bool {
			t.Helper()
			var st handshake.MemoryResumptionStore
			if err := st.SaveResumptionRecord(ctx, rec); err != nil {
				t.Error(err)
			}
			_, resumed, err := handshake.CASE(ctx, r.nodeMgr, route.FromUDPAddr(r.serverAddr), r.nodeFabric, controllerNodeID, handshake.CASEOptions{Resumption: &st})
			if err != nil {
				t.Errorf("CASE: %v", err)
			}
			return resumed
		}
	}
	onResume := func(r *responderRig, f func()) {
		var once sync.Once
		r.serverRec.setHook(func(d []byte) {
			if opcode, _, ok := unsecuredMessage(d); ok && opcode == mrp.SCOpcodeSigma2Resume {
				once.Do(f)
			}
		})
	}

	t.Run("beside another resume", func(t *testing.T) {
		t.Parallel()
		_, r, open := setup(t)
		second := make(chan bool, 1)
		onResume(r, func() { second <- open() })
		if !open() {
			t.Error("the first Sigma1 did not resume")
		}
		if <-second {
			t.Error("a second Sigma1 resumed under an id whose resume was running")
		}
	})
	t.Run("after a resume without a session", func(t *testing.T) {
		t.Parallel()
		ctx, r, open := setup(t)
		failed := make(chan struct{})
		onResume(r, func() {
			for _, s := range r.serverMgr.SessionsFor(nodeAddr) {
				s.Close()
			}
			close(failed)
		})
		open()
		<-failed
		// The responder ends the refused handshake after its answer.
		for !open() {
			if ctx.Err() != nil {
				t.Fatal("the id of a resume that made no session never resumed again")
			}
		}
	})
	t.Run("after a record that was not replaced", func(t *testing.T) {
		t.Parallel()
		_, r, open := setup(t)
		failure := errors.New("disk full")
		r.saveErr.Store(&failure)
		if !open() {
			t.Fatal("the first Sigma1 did not resume")
		}
		r.accepted(t)
		if open() {
			t.Error("a Sigma1 resumed under an id already used, its record still in the store")
		}
	})
}
