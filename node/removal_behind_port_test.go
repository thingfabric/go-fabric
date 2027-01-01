// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/cluster/onoff"
	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/endpoint"
	epmem "thingfabric.dev/go-fabric/endpoint/memstore"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/store/memstore"
)

// heldServer is an OnOff server whose close waits, as behind a host port that does
// not return, until its context ends.
type heldServer struct {
	*onoff.Server
	closing chan struct{}
}

func (s *heldServer) MatterClose(ctx context.Context) error {
	close(s.closing)
	<-ctx.Done()
	return ctx.Err()
}

// heldPlug is a plug served by a heldServer.
type heldPlug struct {
	plug
	held *heldServer
}

func (p *heldPlug) Spec() endpoint.Spec {
	s := p.plug.Spec()
	s.Source = p
	return s
}

func (p *heldPlug) MatterClusterServers() []contract.ClusterServer {
	return []contract.ClusterServer{p.held}
}

// removalBehindPort is a started node that serves a device whose server does not
// close.
func removalBehindPort(t *testing.T) (*node.Node, *heldServer) {
	t.Helper()
	cfg := minimalConfig(nil)
	cfg.Store = node.StorePorts{Credentials: memstore.New(), Endpoints: epmem.New()}
	n := newNode(t, cfg)
	srv, err := onoff.New(onoff.Config{Version: versiontest.Profile(), Features: onoffdef.FeatureLighting})
	if err != nil {
		t.Fatal(err)
	}
	held := &heldServer{Server: srv, closing: make(chan struct{})}
	if err := n.Aggregator().Add(t.Context(), &heldPlug{plug: plug{key: "held"}, held: held}); err != nil {
		t.Fatal(err)
	}
	if err := n.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	return n, held
}

// TestARemovalBehindAHangingPortEnds: the removal of a device whose port does not
// return ends also without a deadline of its own, and the set can be changed again.
func TestARemovalBehindAHangingPortEnds(t *testing.T) {
	t.Parallel()
	n, _ := removalBehindPort(t)
	node.SetServerCloseBudget(n.Aggregator(), 20*time.Millisecond)
	if err := within(t, "the removal", func() error {
		return n.Aggregator().Remove(context.Background(), endpoint.StringKey("held"))
	}); err != nil {
		t.Fatal(err)
	}
	if err := within(t, "the next Add", func() error { return n.Aggregator().Add(context.Background(), newPlug(t, "next")) }); err != nil {
		t.Fatal(err)
	}
	if _, ok := endpointOf(t, n, "next"); !ok {
		t.Error("the added device is not served")
	}
}

// TestAChangeOfTheSetWaitsNoLongerThanItsContext: an Add while a removal is under way
// gives up with its context, and the next change serves what it added.
func TestAChangeOfTheSetWaitsNoLongerThanItsContext(t *testing.T) {
	t.Parallel()
	n, held := removalBehindPort(t)
	node.SetServerCloseBudget(n.Aggregator(), time.Hour)
	removing, stop := context.WithCancel(t.Context())
	removed := make(chan error, 1)
	go func() { removed <- n.Aggregator().Remove(removing, endpoint.StringKey("held")) }()
	<-held.closing
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if err := within(t, "the Add", func() error { return n.Aggregator().Add(ctx, newPlug(t, "late")) }); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Add = %v, want its context's end", err)
	}
	stop()
	if err := <-removed; err != nil {
		t.Errorf("Remove = %v", err)
	}
	// An empty batch is enough: the set is ahead of what is served.
	if err := n.Aggregator().Batch(t.Context(), func(*node.Batch) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if _, ok := endpointOf(t, n, "late"); !ok {
		t.Error("the added device is not served by the next change")
	}
}
