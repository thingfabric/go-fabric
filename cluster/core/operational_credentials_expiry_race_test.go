// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package core_test

import (
	"bytes"
	"context"
	"runtime"
	"strings"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/core"
	opcredsdef "thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	"thingfabric.dev/go-fabric/datatype"
	mstore "thingfabric.dev/go-fabric/store"
	"thingfabric.dev/go-fabric/store/memstore"
)

// stallingStore holds the first write of the armed kind until release is
// closed, after signalling entered: a NOC command caught in its store
// write while the fail-safe expires.
type stallingStore struct {
	restartStore
	mu       sync.Mutex
	armed    string
	entered  chan struct{}
	release  chan struct{}
	disarmed bool
}

func (s *stallingStore) stall(kind string) {
	s.mu.Lock()
	hit := !s.disarmed && s.armed == kind
	if hit {
		s.disarmed = true
	}
	s.mu.Unlock()
	if hit {
		close(s.entered)
		<-s.release
	}
}

func (s *stallingStore) AddFabric(ctx context.Context, rec mstore.FabricRecord, held ...datatype.FabricIndex) (datatype.FabricIndex, error) {
	s.stall("AddFabric")
	return s.restartStore.AddFabric(ctx, rec, held...)
}

func (s *stallingStore) UpdateFabricCredentials(ctx context.Context, fabricIndex datatype.FabricIndex, c mstore.FabricCredentials) error {
	s.stall("UpdateFabricCredentials")
	return s.restartStore.UpdateFabricCredentials(ctx, fabricIndex, c)
}

// expireAgainstNOC runs the fail-safe's expiry on a goroutine of its own and
// returns once it is over (done is closed) or waits for the mutex a NOC
// command holds, read from the goroutine's stack: the wait itself is
// observed, not a time given to it.
func expireAgainstNOC(ctx context.Context, t *testing.T, oc *core.OperationalCredentials) (done <-chan struct{}, waits bool) {
	t.Helper()
	header, ended := make(chan string), make(chan struct{})
	go func() {
		defer close(ended)
		buf := make([]byte, 64)
		head, _, _ := strings.Cut(string(buf[:runtime.Stack(buf, false)]), "[")
		header <- head
		oc.OnFailSafeExpiry(ctx, 0)
	}()
	self := <-header
	buf := make([]byte, 1<<20)
	stacks := func() string {
		for {
			// A full buffer may have cut the goroutine off.
			if n := runtime.Stack(buf, true); n < len(buf) {
				return string(buf[:n])
			}
			buf = make([]byte, 2*len(buf))
		}
	}
	for range 1_000_000 {
		select {
		case <-ended:
			return ended, false
		default:
		}
		for g := range strings.SplitSeq(stacks(), "\n\n") {
			if strings.HasPrefix(g, self+"[") && strings.Contains(g, "sync.(*Mutex).Lock") && !strings.Contains(g, "sync.(*RWMutex)") {
				return ended, true
			}
		}
		runtime.Gosched()
	}
	t.Error("the fail-safe's expiry neither ended nor waited for the command")
	return ended, false
}

// expireDuringStall runs cmd, which stalls in the store, fires the
// fail-safe expiry while it does, and returns once both are done. The
// command is released only once the expiry has either finished — it must
// not, because the NOC command has not recorded what it writes yet — or
// waits for the command ([expireAgainstNOC]): no wall-clock wait decides the
// order.
func expireDuringStall(t *testing.T, st *stallingStore, oc *core.OperationalCredentials, cmd func()) (expiryWaited bool) {
	t.Helper()
	cmdDone := make(chan struct{})
	go func() { defer close(cmdDone); cmd() }()
	<-st.entered
	expiryDone, expiryWaited := expireAgainstNOC(context.Background(), t, oc)
	if !expiryWaited {
		t.Error("the expiry did not wait for the NOC command")
	}
	close(st.release)
	<-cmdDone
	<-expiryDone
	return expiryWaited
}

// TestOpcreds_ExpiryDuringAddNOC_RevertsTheFabric: a fail-safe that
// expires while AddNOC is between its fail-safe check and recording the
// fabric as pending still rolls the fabric back — the expiry waits for
// the command instead of finding nothing to revert.
func TestOpcreds_ExpiryDuringAddNOC_RevertsTheFabric(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModePASE})
	st := &stallingStore{restartStore: memstore.New(), armed: "AddFabric", entered: make(chan struct{}), release: make(chan struct{})}
	oc, err := core.NewOperationalCredentials(core.OpcredsConfig{Version: versiontest.Profile(), Store: st, SupportedFabrics: 5, FailSafe: armedFailSafe(0)})
	if err != nil {
		t.Fatal(err)
	}
	req := prepareAddNOC(ctx, t, oc)
	waited := expireDuringStall(t, st, oc, func() { _, _ = oc.MatterInvoke(ctx, 0x06, req) })
	if fabrics, _ := st.ListFabrics(ctx); len(fabrics) != 0 {
		t.Fatalf("the fabric AddNOC installed while the fail-safe expired survived the expiry (expiry waited for AddNOC: %v)", waited)
	}
}

// TestOpcreds_ExpiryDuringUpdateNOC_RestoresTheIdentity: a fail-safe
// that expires while an UpdateNOC runs restores the fabric's former
// identity.
func TestOpcreds_ExpiryDuringUpdateNOC_RestoresTheIdentity(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := &stallingStore{restartStore: memstore.New(), entered: make(chan struct{}), release: make(chan struct{})}
	oc, err := core.NewOperationalCredentials(core.OpcredsConfig{Version: versiontest.Profile(), Store: st, SupportedFabrics: 5, FailSafe: armedFailSafe(0)})
	if err != nil {
		t.Fatal(err)
	}
	_, rootPriv, idx := commissionTestFabric(ctx, t, oc)
	commitForTest(t, oc) // CommissioningComplete
	before, _ := st.GetIdentity(ctx, idx)
	fabCtx := contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: idx, FabricFiltered: true})
	nocRaw := mintUpdateNOC(fabCtx, t, oc, rootPriv, testDefaultFabricID, testDefaultNodeID+7)
	st.mu.Lock()
	st.armed = "UpdateFabricCredentials"
	st.mu.Unlock()
	waited := expireDuringStall(t, st, oc, func() {
		_, _ = oc.MatterInvoke(fabCtx, 0x07, opcredsdef.UpdateNocRequest{NocValue: nocRaw})
	})
	after, _ := st.GetIdentity(ctx, idx)
	if !bytes.Equal(after.NOC, before.NOC) {
		t.Fatalf("the NOC UpdateNOC wrote while the fail-safe expired survived the expiry (expiry waited for UpdateNOC: %v)", waited)
	}
}

// drawnKeyCtx is a request context that runs onDrawn once, on the first
// value it is asked for after the CSRRequest drew the fail-safe's key pair
// (the request's session id, read before the CSR is recorded).
type drawnKeyCtx struct {
	context.Context
	oc      *core.OperationalCredentials
	once    sync.Once
	onDrawn func()
}

func (c *drawnKeyCtx) Value(key any) any {
	if c.oc.CSRKeyPending() {
		c.once.Do(c.onDrawn)
	}
	return c.Context.Value(key)
}

// TestOpcreds_ExpiryDuringCSRRequest_LeavesNoPendingKey: a fail-safe that
// ends while a CSRRequest is between drawing the context's key pair and
// recording its CSR leaves no key pair behind — the end waits for the
// command, as for AddNOC and UpdateNOC (nocMu), and clears what it
// recorded. The fail-safe context and its key pair end together (matter.js
// packages/protocol/src/common/FailsafeContext.ts:61, the FabricBuilder
// created once per context, and :180-189, which builds the CSR and records
// its session and for-update flag in one step).
func TestOpcreds_ExpiryDuringCSRRequest_LeavesNoPendingKey(t *testing.T) {
	t.Parallel()
	st := memstore.New()
	oc, err := core.NewOperationalCredentials(core.OpcredsConfig{Version: versiontest.Profile(), Store: st, SupportedFabrics: 5, FailSafe: armedFailSafe(0)})
	if err != nil {
		t.Fatal(err)
	}
	var expiryDone <-chan struct{}
	waited := false
	ctx := sessionChallengeCtx(&drawnKeyCtx{Context: context.Background(), oc: oc, onDrawn: func() {
		expiryDone, waited = expireAgainstNOC(context.Background(), t, oc)
		if !waited {
			t.Error("the expiry did not wait for CSRRequest")
		}
	}})
	if _, err := oc.MatterInvoke(ctx, 0x04, opcredsdef.CsrRequestRequest{CsrNonce: make([]byte, 32)}); err != nil {
		t.Fatalf("CSRRequest: %v", err)
	}
	<-expiryDone
	if oc.CSRKeyPending() {
		t.Fatalf("a CSR key pair is pending after the fail-safe ended (the end waited for CSRRequest: %v)", waited)
	}
}
