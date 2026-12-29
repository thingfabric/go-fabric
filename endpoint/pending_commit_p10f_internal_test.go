// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package endpoint

import (
	"context"
	"runtime"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestCommitClosesDroppedStatesOutsideCommitMu: the commit releases the
// dropped keys' state after it let go of commitMu. Identify.Close waits
// for its countdown goroutine, which notifies attribute listeners; a
// listener that drives the assembler would wait for commitMu while Close
// waits for it. Here the listener of key "a"'s Identify calls Assemble
// while the commit that drops "a" closes it; the commit returns.
func TestCommitClosesDroppedStatesOutsideCommitMu(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	clk := clocktest.New(time.Unix(0, 0))
	a, err := New(newInternalFakeStore(), Config{Version: versiontest.Profile(), VendorID: 0xFFF1, ProductID: 0x8001, Clock: clk}, nil)
	if err != nil {
		t.Fatal(err)
	}
	withA := []Snapshot{{Scope: "s", Endpoints: []Spec{flowSpec(StringKey("a"), "Flow")}}}
	if _, err := a.Assemble(ctx, withA); err != nil {
		t.Fatal(err)
	}
	a.states.mu.Lock()
	st := a.states.states[StringKey("a")]
	a.states.mu.Unlock()
	identify := st.identifyServer(versiontest.Profile())

	entered, release, reassembled := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	identify.OnAttributeChange(func(context.Context, contract.Change) {
		close(entered)
		<-release
		_, err := a.Assemble(ctx, withA) // keeps "a": this Assemble closes nothing
		reassembled <- err
	})
	if _, err := identify.MatterWrite(ctx, 0x0000, uint16(1)); err != nil {
		t.Fatal(err)
	}
	// The countdown's last tick notifies the listener, which then waits
	// inside the countdown goroutine.
	for waiting := true; waiting; {
		select {
		case <-entered:
			waiting = false
		default:
			clk.Advance(time.Second)
			runtime.Gosched()
		}
	}

	dropA, err := a.AssemblePending(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	committed := make(chan struct{})
	go func() {
		dropA.Commit()
		close(committed)
	}()
	// The commit has removed "a" from the registry — under commitMu — and
	// is on its way to closing it.
	for g10HasState(a, "a") {
		runtime.Gosched()
	}
	close(release)
	<-committed
	if err := <-reassembled; err != nil {
		t.Fatal(err)
	}
}
