// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node_test

import (
	"context"
	"errors"
	"runtime"
	"testing"
	"time"

	levelcontroldef "thingfabric.dev/go-fabric/cluster/spec/levelcontrol"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/endpoint"
	epmem "thingfabric.dev/go-fabric/endpoint/memstore"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/store/memstore"
)

// heldCallback is a node with a light whose queued change callback is inside the
// host's code until release closes; it then asks the Aggregator for its set.
func heldCallback(t *testing.T) (n *node.Node, d *dimmable, release chan struct{}, endpoints <-chan int) {
	t.Helper()
	cfg := minimalConfig(nil)
	cfg.Store = node.StorePorts{Credentials: memstore.New(), Endpoints: epmem.New()}
	n = newNode(t, cfg)
	d = newDimmable(t, nil, false)
	release = make(chan struct{})
	entered, asked := make(chan struct{}, 1), make(chan int, 1)
	d.light.OnChangedAsync(levelcontroldef.ClusterID, func(context.Context, contract.Change) {
		select {
		case entered <- struct{}{}:
		default:
			return
		}
		<-release
		asked <- len(n.Aggregator().Endpoints())
	})
	if err := n.Aggregator().Add(t.Context(), d.light); err != nil {
		t.Fatal(err)
	}
	if err := n.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := d.hostSet(77); err != nil {
		t.Fatal(err)
	}
	<-entered
	return n, d, release, asked
}

// within runs fn and fails the test when it does not return.
func within(t *testing.T, what string, fn func() error) error {
	t.Helper()
	limit, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- fn() }()
	select {
	case err := <-done:
		return err
	case <-limit.Done():
		t.Fatalf("%s does not return", what)
		return nil
	}
}

// TestADeviceIsAddedAgainWhileItsCallbacksDrain: an Add of the same Device beside its
// removal neither waits for the removed device's callbacks nor holds the Aggregator
// up, and a callback that asks the Aggregator gets its answer.
func TestADeviceIsAddedAgainWhileItsCallbacksDrain(t *testing.T) {
	t.Parallel()
	n, d, release, asked := heldCallback(t)
	removed := make(chan error, 1)
	go func() { removed <- n.Aggregator().Remove(t.Context(), endpoint.StringKey("light")) }()
	if err := within(t, "the Add beside the removal", func() error {
		for { // until the removal unbound the device
			err := n.Aggregator().Add(t.Context(), d.light)
			if err == nil || t.Context().Err() != nil {
				return err
			}
			runtime.Gosched()
		}
	}); err != nil {
		t.Fatal(err)
	}
	close(release)
	if got := within(t, "the callback", func() error {
		if c := <-asked; c != 1 {
			return errors.New("the callback does not find the device added again")
		}
		return nil
	}); got != nil {
		t.Error(got)
	}
	if err := within(t, "the removal", func() error { return <-removed }); err != nil {
		t.Errorf("Remove = %v", err)
	}
}

// TestARemovalThatGivesUpOnACallbackSaysSo: the device is gone when the removal's
// context ends beside a callback that does not return, and the error names that.
func TestARemovalThatGivesUpOnACallbackSaysSo(t *testing.T) {
	t.Parallel()
	n, _, release, _ := heldCallback(t)
	defer close(release)
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	err := within(t, "Remove", func() error { return n.Aggregator().Remove(ctx, endpoint.StringKey("light")) })
	be, ok := errors.AsType[*node.BatchError](err)
	if !ok || be.Callbacks == nil || be.Reassembly != nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Remove = %v, want the callbacks it did not wait out", err)
	}
	if got := len(n.Aggregator().Endpoints()); got != 0 {
		t.Errorf("%d endpoints, want the device gone", got)
	}
}
