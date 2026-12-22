// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package controller_test

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/controller/client/sqlstore"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/node"
)

// renameDevice changes the paired device's NodeLabel, which the device
// reports to a standing subscription (node.Node.SetNodeLabel), so a
// report carrying it reaches the controller and runs its Changed hook
// whether the default subscription stood before the change or primes
// after it. SoftwareVersion, which these tests changed before, was not
// reported to a standing subscription until N-flake-1 (its setter
// advanced the DataVersion and notified no subscription), so it reached
// the controller only in a priming report; on a loaded machine the
// subscription stood first and the hook never ran. The tests keep the
// rename, which never depended on that.
func renameDevice(t *testing.T, dev *fabrictest.Device) {
	t.Helper()
	if err := dev.Act(func(n *node.Node) error {
		return n.SetNodeLabel(t.Context(), "renamed")
	}); err != nil {
		t.Fatal(err)
	}
}

// TestEraseWaitsForTheNodesStop (review II, R2-P1-ctl-02): an Erase whose
// context ends while a host hook holds a node's report queue erases
// nothing and says so; once the hook returned, Erase waits for the node's
// stop and erases, and no row of the node comes back afterwards. Before,
// Erase deleted the rows right after the Close that returned early, and
// the queue's final flush wrote them again when the hook returned.
func TestEraseWaitsForTheNodesStop(t *testing.T) {
	t.Parallel()
	var armed atomic.Bool
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	releaseOnce := sync.OnceFunc(func() { close(release) })
	var nodes *sqlstore.Store
	site, dev, c, n := sitePairObserved(t, fabrictest.Topology{}, func(cfg *controller.Config) {
		nodes = sqlstore.New(cfg.DB)
		// The store is written by the queue's final flush, not by a timer
		// that might run while the hook is held.
		cfg.Node.FlushInterval = time.Hour
	}, func(r *client.Registry) {
		r.OnNodeChanged(func(context.Context, *client.Node) {
			if !armed.Load() {
				return
			}
			select {
			case entered <- struct{}{}:
				<-release
			default:
			}
		})
	})
	t.Cleanup(releaseOnce) // a failing test still lets the queue end

	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	armed.Store(true)
	renameDevice(t, dev)
	if err := site.Run(ctx, func(ctx context.Context) error {
		select {
		case <-entered:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}); err != nil {
		t.Fatalf("the report's hook never ran: %v", err)
	}

	// The hook holds the queue; an Erase whose context has ended cannot
	// wait for the node's stop.
	ended, end := context.WithCancel(t.Context())
	end()
	if err := c.Erase(ended); err == nil {
		t.Fatal("Erase with the node still stopping returned nil")
	}
	if ids, err := nodes.NodeIDs(context.Background()); err != nil || len(ids) == 0 {
		t.Fatalf("stored nodes after the Erase that could not wait: %v (%v), want the paired one kept", ids, err)
	}

	// The hook returns; Erase now waits for the stop and erases.
	releaseOnce()
	if err := site.Run(ctx, c.Erase); err != nil {
		t.Fatalf("Erase after the hook returned: %v", err)
	}
	if ids, err := nodes.NodeIDs(context.Background()); err != nil || len(ids) != 0 {
		t.Fatalf("stored nodes right after the Erase: %v (%v), want none", ids, err)
	}
	// Whatever the node's queue had left has run: a second Close of the
	// node waits for its stop.
	if err := site.Run(ctx, n.Close); err != nil {
		t.Fatal(err)
	}
	if ids, err := nodes.NodeIDs(context.Background()); err != nil || len(ids) != 0 {
		t.Fatalf("erased node rows came back: %v (%v)", ids, err)
	}
}

// TestConcurrentErasesOfAStoppingNode (review II, rework of R2-P1-ctl-02):
// two Erase calls that run at once after a Close left a node stopping run
// one after the other — the registry Close left is read and cleared under
// a lock — and both return nil; the node's rows are gone. Before, both
// read and cleared it unguarded (a data race under -race) and their store
// erases ran at once (one scrub blocked by the other's reader).
func TestConcurrentErasesOfAStoppingNode(t *testing.T) {
	t.Parallel()
	var armed atomic.Bool
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	releaseOnce := sync.OnceFunc(func() { close(release) })
	var nodes *sqlstore.Store
	site, dev, c, _ := sitePairObserved(t, fabrictest.Topology{}, func(cfg *controller.Config) {
		nodes = sqlstore.New(cfg.DB)
		cfg.Node.FlushInterval = time.Hour
	}, func(r *client.Registry) {
		r.OnNodeChanged(func(context.Context, *client.Node) {
			if !armed.Load() {
				return
			}
			select {
			case entered <- struct{}{}:
				<-release
			default:
			}
		})
	})
	t.Cleanup(releaseOnce)

	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	armed.Store(true)
	renameDevice(t, dev)
	if err := site.Run(ctx, func(ctx context.Context) error {
		select {
		case <-entered:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}); err != nil {
		t.Fatalf("the report's hook never ran: %v", err)
	}
	// A Close that cannot wait leaves the node stopping.
	ended, end := context.WithCancel(t.Context())
	end()
	if err := c.Close(ended); err == nil {
		t.Fatal("Close with the node still stopping returned nil")
	}
	releaseOnce()
	if err := site.Run(ctx, func(ctx context.Context) error {
		errs := make(chan error, 2)
		for range 2 {
			go func() { errs <- c.Erase(ctx) }()
		}
		for range 2 {
			if err := <-errs; err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("concurrent Erase: %v", err)
	}
	if ids, err := nodes.NodeIDs(context.Background()); err != nil || len(ids) != 0 {
		t.Fatalf("stored nodes after the Erases: %v (%v), want none", ids, err)
	}
}

// TestEraseDuringAnotherClose (review II, rework2): an Erase whose own
// Close is a second one that returns on its ended context while the first
// Close still waits for a node's stop erases nothing and says so; once the
// first Close returned, Erase erases, and no row comes back.
func TestEraseDuringAnotherClose(t *testing.T) {
	t.Parallel()
	var armed atomic.Bool
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	releaseOnce := sync.OnceFunc(func() { close(release) })
	var nodes *sqlstore.Store
	site, dev, c, n := sitePairObserved(t, fabrictest.Topology{}, func(cfg *controller.Config) {
		nodes = sqlstore.New(cfg.DB)
		cfg.Node.FlushInterval = time.Hour
	}, func(r *client.Registry) {
		r.OnNodeChanged(func(context.Context, *client.Node) {
			if !armed.Load() {
				return
			}
			select {
			case entered <- struct{}{}:
				<-release
			default:
			}
		})
	})
	t.Cleanup(releaseOnce)

	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	armed.Store(true)
	renameDevice(t, dev)
	if err := site.Run(ctx, func(ctx context.Context) error {
		select {
		case <-entered:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}); err != nil {
		t.Fatalf("the report's hook never ran: %v", err)
	}
	// The first Close waits for the node's stop, which the hook holds.
	firstClose := make(chan error, 1)
	go func() { firstClose <- c.Close(ctx) }()
	if err := site.Eventually(ctx, "the first Close", func() bool { return controller.CloseBegun(c) }); err != nil {
		t.Fatal(err)
	}
	ended, end := context.WithCancel(t.Context())
	end()
	if err := c.Erase(ended); err == nil {
		t.Fatal("Erase during another Close returned nil")
	}
	if ids, err := nodes.NodeIDs(context.Background()); err != nil || len(ids) == 0 {
		t.Fatalf("stored nodes after the Erase during another Close: %v (%v), want the paired one kept", ids, err)
	}
	releaseOnce()
	select {
	case err := <-firstClose:
		if err != nil {
			t.Fatalf("the first Close: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("the first Close did not return")
	}
	if err := site.Run(ctx, c.Erase); err != nil {
		t.Fatalf("Erase after the first Close: %v", err)
	}
	if err := site.Run(ctx, n.Close); err != nil {
		t.Fatal(err)
	}
	if ids, err := nodes.NodeIDs(context.Background()); err != nil || len(ids) != 0 {
		t.Fatalf("stored nodes after the Erase: %v (%v), want none", ids, err)
	}
}

// TestSecondCloseWaitsForTheNodesStop (R2-P5-apinode-14): a Close after one
// that returned with a node still stopping waits for that stop within its
// own ctx — ctx's error while the node's hook holds its queue, nil once it
// returned. Before, every later Close returned nil at once.
func TestSecondCloseWaitsForTheNodesStop(t *testing.T) {
	t.Parallel()
	var armed atomic.Bool
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	releaseOnce := sync.OnceFunc(func() { close(release) })
	site, dev, c, _ := sitePairObserved(t, fabrictest.Topology{}, func(cfg *controller.Config) {
		cfg.Node.FlushInterval = time.Hour
	}, func(r *client.Registry) {
		r.OnNodeChanged(func(context.Context, *client.Node) {
			if !armed.Load() {
				return
			}
			select {
			case entered <- struct{}{}:
				<-release
			default:
			}
		})
	})
	t.Cleanup(releaseOnce)

	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	armed.Store(true)
	renameDevice(t, dev)
	if err := site.Run(ctx, func(ctx context.Context) error {
		select {
		case <-entered:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}); err != nil {
		t.Fatalf("the report's hook never ran: %v", err)
	}
	ended, end := context.WithCancel(t.Context())
	end()
	if err := c.Close(ended); err == nil {
		t.Fatal("the first Close with the node still stopping returned nil")
	}
	// The first Close has returned: a second one with time left waits
	// for the stop, and returns its context's error when the stop does
	// not come.
	short, cancelShort := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancelShort()
	if err := c.Close(short); err == nil {
		t.Fatal("a second Close with the node still stopping returned nil")
	}
	releaseOnce()
	if err := site.Run(ctx, c.Close); err != nil {
		t.Fatalf("a Close after the node's hook returned: %v", err)
	}
}
