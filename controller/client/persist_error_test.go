// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package client_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/client/discovery"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/fabrictest"
)

// A save that fails after a successful commissioning is returned, not only
// logged: the node is commissioned and started, and the caller learns that
// a restart would lose it (review #1).
func TestCommissionReturnsTheFailedSave(t *testing.T) {
	t.Parallel()
	site := quietSite(t)
	st := &failingStore{Store: &client.MemoryStore{}}
	pair := site.UncommissionedPair(fabrictest.PairOptions{Controller: fabrictest.ControllerOptions{
		Registry: func(c *client.RegistryConfig) { c.Store = st },
	}})
	ctx := parityCtx(t)
	found, err := pair.Controller.Discover(ctx, discovery.ByLongDiscriminator(pair.Device.Discriminator()), time.Minute)
	if err != nil || len(found) == 0 {
		t.Fatalf("discover: %v, %d found", err, len(found))
	}
	reg := pair.Controller.Registry()
	n, err := reg.ForDevice(ctx, found[0], "")
	if err != nil {
		t.Fatal(err)
	}
	st.failing.Store(true)
	err = site.Run(ctx, func(ctx context.Context) error {
		return reg.Commission(ctx, n, client.CommissionOptions{Passcode: pair.Device.Passcode(), OnAttestationFailure: unjudged})
	})
	st.failing.Store(false)
	if !errors.Is(err, client.ErrNotPersisted) {
		t.Fatalf("Commission = %v, want ErrNotPersisted", err)
	}
	if !n.IsCommissioned() {
		t.Fatal("the node is not commissioned in memory")
	}
}

// A settings mutator returns the failed save and keeps its change.
func TestDisableReturnsTheFailedSave(t *testing.T) {
	t.Parallel()
	st := &failingStore{Store: &client.MemoryStore{}}
	cp := newClientPair(t, clientPairOptions{controller: fabrictest.ControllerOptions{
		Registry: func(c *client.RegistryConfig) { c.Store = st },
	}})
	st.failing.Store(true)
	err := cp.node.Disable(parityCtx(t))
	st.failing.Store(false)
	if !errors.Is(err, client.ErrNotPersisted) {
		t.Fatalf("Disable = %v, want ErrNotPersisted", err)
	}
	if !errors.Is(cp.node.Start(parityCtx(t)), client.ErrDisabled) {
		t.Fatal("the node is not disabled in memory")
	}
}
