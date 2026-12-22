// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node

import (
	"context"
	"errors"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/mdns"
	"thingfabric.dev/go-fabric/store"
)

// lateCloseAdvertiser runs onLateClose on its second Close: the node's own
// (stopLocked), after the bridge's Stop — which closed it first and
// stopped the commissioning window's timer — and before the node's
// lifetime ends.
type lateCloseAdvertiser struct {
	*mdns.Noop
	closes      int
	onLateClose func()
}

func (a *lateCloseAdvertiser) Close() error {
	a.closes++
	if a.closes == 2 && a.onLateClose != nil {
		a.onLateClose()
	}
	return a.Noop.Close()
}

// commissionedKeeperNode is a started node on a fake clock whose store
// holds one fabric (no CASE identity: nothing goes on the network), so it
// starts commissioned and without a window; it returns the fabric's index.
func commissionedKeeperNode(t *testing.T, adv Advertiser) (*Node, *clocktest.Fake, datatype.FabricIndex) {
	t.Helper()
	ctx := t.Context()
	cfg := mdnsTestConfig(t)
	if adv != nil { // nil keeps the configuration's own
		cfg.Network.MDNS = MDNSAdvertiser{Advertiser: adv}
	}
	fake := clocktest.New(time.Date(2026, 11, 13, 12, 0, 0, 0, time.UTC))
	cfg.Clock = fake
	db, err := store.OpenSQLite(cfg.Store.(StorePath).Path)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Apply(ctx, db); err != nil {
		t.Fatal(err)
	}
	idx, err := store.New(db).AddFabric(ctx, store.FabricRecord{FabricID: 1, NodeID: 2, VendorID: 0xFFF1, RootPublicKey: make([]byte, 65)})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	n := newMDNSTestNode(t, cfg)
	// The fixture's fabrics carry no CASE identity: Start reports them (ErrStartIncomplete) and runs.
	if err := n.Start(ctx); err != nil && !errors.Is(err, ErrStartIncomplete) {
		t.Fatal(err)
	}
	if n.Window().Open {
		t.Fatal("a node with a stored fabric opened its own window at Start")
	}
	return n, fake, idx
}

// TestReopenPendingAtStopArmsNoWindow: a reopen after the last fabric's
// removal that waits (a fail-safe armed) when Stop begins, and whose wait
// ends after the bridge stopped — between br.Stop, which stopped the
// window's timer, and the end of the node's lifetime — opens no window and
// leaves no timer armed on the stopped node's clock (ADR 0026 P5). That is
// FactoryReset's order: RemoveFabric starts the reopen, then the node
// stops.
func TestReopenPendingAtStopArmsNoWindow(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	adv := &lateCloseAdvertiser{Noop: mdns.NewNoop()}
	n, fake, idx := commissionedKeeperNode(t, adv)
	gc := n.root.failSafe
	if err := gc.ArmFailSafeFor(ctx, 60, 0); err != nil {
		t.Fatal(err)
	}
	if err := n.RemoveFabric(ctx, idx); err != nil {
		t.Fatal(err)
	}
	if !n.reopenPending.Load() {
		t.Fatal("the last fabric's removal left no reopen pending")
	}
	ended := false
	adv.onLateClose = func() {
		// The fail-safe ends and the reopen's next poll comes due while
		// the node is between br.Stop and the end of its lifetime.
		if err := gc.ArmFailSafeFor(ctx, 0, 0); err != nil {
			t.Error(err)
		}
		fake.Advance(reopenPollInterval)
		for n.reopenPending.Load() {
			if ctx.Err() != nil {
				t.Error("the pending reopen did not end")
				return
			}
			runtime.Gosched()
		}
		ended = true
	}
	if err := n.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	if !ended {
		t.Fatal("the advertiser was not closed twice: the reopen did not end during Stop")
	}
	if armed := fake.Armed(); len(armed) != 0 {
		t.Errorf("armed after Stop: %v", armed)
	}
	if w := n.Window(); w.Open {
		t.Errorf("window open after Stop: %+v", w)
	}
}

// TestLateHandlerKeeperDoesNotRaceStop: a handler that still runs when
// Stop's wait for the bridge's handlers gave up (its ctx ended) and that
// starts a keeper goroutine — reopenWhenIdle after a RemoveFabric,
// leaveRadioWhenCommissioned after a CommissioningComplete — while Stop
// waits for keeperWG must not add to keeperWG concurrently with that Wait
// (sync.WaitGroup: an Add from zero must happen before Wait), and starts
// nothing once Stop began. Run with -race: the detector reports the
// unordered Add and Wait.
func TestLateHandlerKeeperDoesNotRaceStop(t *testing.T) {
	t.Parallel()
	n, _, _ := commissionedKeeperNode(t, nil)
	stopped := make(chan struct{})
	hammered := make(chan struct{})
	go func() {
		defer close(hammered)
		for {
			select {
			case <-stopped:
				return
			default:
			}
			n.reopenWhenIdle()
			runtime.Gosched()
		}
	}()
	err := n.Stop(t.Context())
	close(stopped)
	<-hammered
	if err != nil {
		t.Fatal(err)
	}
}

// publishUntilDoneAdvertiser blocks its next Publish once armed until the
// publish's context ends, after closing entered: an announce that only the
// node's lifetime bounds.
type publishUntilDoneAdvertiser struct {
	*mdns.Noop
	armed   atomic.Bool
	entered chan struct{}
}

func (a *publishUntilDoneAdvertiser) Publish(ctx context.Context, svc mdns.Service) error {
	if a.armed.CompareAndSwap(true, false) {
		close(a.entered)
		<-ctx.Done()
		return ctx.Err()
	}
	return a.Noop.Publish(ctx, svc)
}

// TestStopEndsAReopenWaitingOnTheLifetime (review II, R2-P1-dr-req-04): a
// reopen after the last fabric's removal that waits inside the window's
// transition on something only the node's lifetime ends — here the
// announce's publish — does not hold Stop: Stop ends the reopen's wait
// before it waits for the reopen, so it neither opens the window after the
// bridge stopped nor blocks on the keeper lock until a lifetime only Stop
// itself ends.
func TestStopEndsAReopenWaitingOnTheLifetime(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	adv := &publishUntilDoneAdvertiser{Noop: mdns.NewNoop(), entered: make(chan struct{})}
	n, fake, idx := commissionedKeeperNode(t, adv)
	adv.armed.Store(true)
	if err := n.RemoveFabric(ctx, idx); err != nil {
		t.Fatal(err)
	}
	select {
	case <-adv.entered:
	case <-ctx.Done():
		t.Fatal("the reopen never announced the window")
	}
	stopped := make(chan error, 1)
	go func() { stopped <- n.Stop(ctx) }()
	bound, boundCancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer boundCancel()
	select {
	case err := <-stopped:
		if err != nil {
			t.Fatalf("Stop: %v", err)
		}
	case <-bound.Done():
		t.Error("Stop waited for a reopen whose wait only the node's lifetime ends")
		n.cancel() // what Stop never reached: the reopen and Stop return
		<-stopped
	}
	if armed := fake.Armed(); len(armed) != 0 {
		t.Errorf("armed after Stop: %v", armed)
	}
}
