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
	"thingfabric.dev/go-fabric/controller/commissioner"
	"thingfabric.dev/go-fabric/fabrictest"
)

// A save that fails after a successful commissioning is returned, not only
// logged: the node is commissioned and started, and the caller learns that
// a restart finds the commissioning unfinished.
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
	// The store takes the note, without which the device is not told, and no
	// save behind it.
	full := func(context.Context, commissioner.Result) error { st.failing.Store(true); return nil }
	err = site.Run(ctx, func(ctx context.Context) error {
		return reg.Commission(ctx, n, client.CommissionOptions{Passcode: pair.Device.Passcode(), OnAttestationFailure: unjudged, BeforeComplete: full})
	})
	if !errors.Is(err, client.ErrNotPersisted) {
		t.Fatalf("Commission = %v, want ErrNotPersisted", err)
	}
	if !n.IsCommissioned() {
		t.Fatal("the node is not commissioned in memory")
	}
	if n.CommissioningUnfinished() {
		t.Fatal("the node is unfinished in memory")
	}
	err = pair.Controller.Restart(ctx)
	st.failing.Store(false)
	if err != nil {
		t.Fatal(err)
	}
	if again := pair.Controller.Registry().Get(n.ID()); again == nil || !again.CommissioningUnfinished() {
		t.Fatal("the restart does not name the node")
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

// failingPair is a commissioned pair whose controller stores on the returned
// store.
func failingPair(t *testing.T) (*clientPair, *failingStore) {
	t.Helper()
	st := &failingStore{Store: &client.MemoryStore{}}
	return newClientPair(t, clientPairOptions{controller: fabrictest.ControllerOptions{
		Registry: func(c *client.RegistryConfig) { c.Store = st },
	}}), st
}

// restartedNode is the node as a restart of the controller loads it.
func (p *clientPair) restartedNode(t *testing.T) *client.Node {
	t.Helper()
	if err := p.pair.Controller.Restart(parityCtx(t)); err != nil {
		t.Fatal(err)
	}
	n := p.pair.Controller.Registry().Get(p.node.ID())
	if n == nil {
		t.Fatal("the node is gone after the restart")
	}
	return n
}

// TestARepeatedCallSavesWhatTheStoreRefused: Disable, Enable and
// SetAutoSubscribe again, once the store works, save the choice they could not
// save before, where the node holds it already.
func TestARepeatedCallSavesWhatTheStoreRefused(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		before, call func(n *client.Node, ctx context.Context) error
		holds        func(n *client.Node) bool
	}{
		"Disable": {nil, (*client.Node).Disable, (*client.Node).Disabled},
		"Enable":  {(*client.Node).Disable, (*client.Node).Enable, func(n *client.Node) bool { return !n.Disabled() }},
		"SetAutoSubscribe": {
			nil, func(n *client.Node, ctx context.Context) error { return n.SetAutoSubscribe(ctx, false) },
			func(n *client.Node) bool { return !n.AutoSubscribe() },
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cp, st := failingPair(t)
			do := func(f func(n *client.Node, ctx context.Context) error) error {
				return cp.site.Run(parityCtx(t), func(ctx context.Context) error { return f(cp.node, ctx) })
			}
			if c.before != nil {
				if err := do(c.before); err != nil {
					t.Fatal(err)
				}
			}
			st.failing.Store(true)
			for range 2 { // the second call says it too
				if err := do(c.call); !errors.Is(err, client.ErrNotPersisted) {
					t.Fatalf("%v, want ErrNotPersisted", err)
				}
			}
			st.failing.Store(false)
			if err := do(c.call); err != nil {
				t.Fatal(err)
			}
			if !c.holds(cp.restartedNode(t)) {
				t.Error("the choice is gone after a restart")
			}
		})
	}
}

// TestARefusedSaveIsMadeAgain: without another call the choice is saved once the
// store works, for a stopped node as well, as a disabled one is.
func TestARefusedSaveIsMadeAgain(t *testing.T) {
	t.Parallel()
	cp, st := failingPair(t)
	st.failing.Store(true)
	if err := cp.node.Disable(parityCtx(t)); !errors.Is(err, client.ErrNotPersisted) {
		t.Fatalf("Disable = %v, want ErrNotPersisted", err)
	}
	cp.advance(t, 90*time.Second) // refused again after a minute
	st.failing.Store(false)
	cp.advance(t, 2*time.Minute)
	st.failing.Store(true) // what the restart's stop would save comes too late
	n := cp.restartedNode(t)
	st.failing.Store(false)
	if !n.Disabled() {
		t.Error("the node is enabled after a restart")
	}
}

// TestACommissionedNodesRecordIsSavedLater: a record the store refused while a
// node was commissioned is stored once the store works, so a restart knows the
// node.
func TestACommissionedNodesRecordIsSavedLater(t *testing.T) {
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
	n, err := pair.Controller.Registry().ForDevice(ctx, found[0], "")
	if err != nil {
		t.Fatal(err)
	}
	// The store takes the note of the commissioning and refuses what follows it.
	full := func(context.Context, commissioner.Result) error { st.failing.Store(true); return nil }
	err = site.Run(ctx, func(ctx context.Context) error {
		return pair.Controller.Registry().Commission(ctx, n, client.CommissionOptions{Passcode: pair.Device.Passcode(), OnAttestationFailure: unjudged, BeforeComplete: full})
	})
	st.failing.Store(false)
	if !errors.Is(err, client.ErrNotPersisted) {
		t.Fatalf("Commission = %v, want ErrNotPersisted", err)
	}
	cp := &clientPair{site: site, pair: pair, node: n}
	cp.advance(t, 90*time.Second)
	st.failing.Store(true)
	again := cp.restartedNode(t)
	st.failing.Store(false)
	if !again.IsCommissioned() || again.CommissioningUnfinished() {
		t.Error("the controller does not know the node as commissioned after a restart")
	}
}

// TestAnEndedCommissioningIsNotSavedLater: what the store refused of a
// commissioning that ended — its note, or the record behind a refused hook —
// is not written once the store works again, so a restart does not take the
// device for one of ours.
func TestAnEndedCommissioningIsNotSavedLater(t *testing.T) {
	t.Parallel()
	refused := errors.New("the host refused")
	for _, tc := range []struct {
		name string
		// full: the store refuses from before the note on, otherwise from the
		// host's hook on, which then refuses.
		full bool
		want error
	}{
		{"the note is refused", true, client.ErrStoreRefused},
		{"the host refuses after the note", false, refused},
	} {
		t.Run(tc.name, func(t *testing.T) {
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
			n, err := pair.Controller.Registry().ForDevice(ctx, found[0], "")
			if err != nil {
				t.Fatal(err)
			}
			st.failing.Store(tc.full)
			hook := func(context.Context, commissioner.Result) error { st.failing.Store(true); return refused }
			err = site.Run(ctx, func(ctx context.Context) error {
				return pair.Controller.Registry().Commission(ctx, n, client.CommissionOptions{Passcode: pair.Device.Passcode(), OnAttestationFailure: unjudged, BeforeComplete: hook})
			})
			st.failing.Store(false)
			if !errors.Is(err, tc.want) {
				t.Fatalf("Commission = %v, want %v", err, tc.want)
			}
			if errors.Is(err, client.ErrNotPersisted) {
				t.Errorf("Commission = %v: ErrNotPersisted, of a node that is not commissioned", err)
			}
			cp := &clientPair{site: site, pair: pair, node: n}
			cp.advance(t, 90*time.Second)
			// What the restart itself would still save does not count.
			st.failing.Store(true)
			again := cp.restartedNode(t)
			st.failing.Store(false)
			if again.IsCommissioned() || again.CommissioningUnfinished() {
				t.Errorf("after a restart the node is commissioned: %v, unfinished: %v", again.IsCommissioned(), again.CommissioningUnfinished())
			}
		})
	}
}

// TestForgetReturnsTheFailedSave: a registration whose clear the store refused is
// reported, and a second Forget saves the clear: a restart would bring the
// registration back.
func TestForgetReturnsTheFailedSave(t *testing.T) {
	t.Parallel()
	st := &failingStore{Store: &client.MemoryStore{}}
	p := newICDPair(t, icdPairOptions{cfg: icdLITConfig(true), forceLIT: true, controller: fabrictest.ControllerOptions{
		Registry: func(c *client.RegistryConfig) { c.Store = st },
	}})
	p.settleAutoRegistration(t)
	if err := p.do(t, func(ctx context.Context) error { return p.node.SetAutoSubscribe(ctx, false) }); err != nil {
		t.Fatal(err)
	}
	forget := func() error { return p.do(t, func(ctx context.Context) error { return p.icd().Forget(ctx) }) }
	st.failing.Store(true)
	for range 2 {
		if err := forget(); !errors.Is(err, client.ErrNotPersisted) {
			t.Fatalf("Forget = %v, want ErrNotPersisted", err)
		}
	}
	st.failing.Store(false)
	if err := forget(); err != nil {
		t.Fatal(err)
	}
	if p.restartedNode(t).ICD().Registered() {
		t.Error("the registration is back after a restart")
	}
}
