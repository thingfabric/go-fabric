// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"
	"net"
	"slices"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/secure/operational"
)

// registryObserverRig is a bridge (not started) and an operational.Manager
// with one CASE session whose route the bridge holds.
type registryObserverRig struct {
	b    *Bridge
	mgr  *operational.Manager
	addr net.Addr
}

func newRegistryObserverRig(t *testing.T) *registryObserverRig {
	t.Helper()
	b, err := New(wbEmptySnapshotter, newFakeAdvertiser(), Config{Version: versiontest.Profile(), Listen: "127.0.0.1:0"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return &registryObserverRig{
		b:    b,
		mgr:  operational.NewManager(),
		addr: &net.UDPAddr{IP: net.ParseIP("fd00::1"), Port: 5540},
	}
}

// open installs a CASE session and the bridge's route for it.
func (r *registryObserverRig) open(t *testing.T) datatype.SessionID {
	t.Helper()
	e, err := openSigmaFresh(r.mgr, 1, 0x10, 0x20, peerLossKeys(t))
	if err != nil {
		t.Fatal(err)
	}
	r.b.routes.storePeer(e.SessionID(), routeOf(r.addr))
	return e.SessionID()
}

func (r *registryObserverRig) routed(id datatype.SessionID) bool {
	_, ok := r.b.routes.loadPeer(id)
	return ok
}

// TestAttachSessionRegistryObservesClosesInRegistrationOrder pins the
// self-wiring of [Bridge.SessionClosed]: AttachSessionRegistry registers it
// as one close observer of the registry, between the observers registered
// before the attach and those registered after it — the order the node
// facade relies on (subscriptions, then the bridge, then its events).
func TestAttachSessionRegistryObservesClosesInRegistrationOrder(t *testing.T) {
	t.Parallel()
	r := newRegistryObserverRig(t)
	var (
		mu    sync.Mutex
		steps []string
	)
	record := func(step string) {
		mu.Lock()
		steps = append(steps, step)
		mu.Unlock()
	}
	id := r.open(t)
	var observable SessionCloseObservable = r.mgr
	observable.OnSessionClose(func(got datatype.SessionID) {
		if got == id && r.routed(id) {
			record("before:route-held")
		}
	})
	r.b.AttachSessionRegistry(r.mgr)
	r.mgr.OnSessionClose(func(got datatype.SessionID) {
		if got == id && !r.routed(id) {
			record("after:route-dropped")
		}
	})
	if err := r.mgr.Close(id); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if want := []string{"before:route-held", "after:route-dropped"}; !slices.Equal(steps, want) {
		t.Fatalf("steps = %v, want %v", steps, want)
	}
}

// TestAttachSessionRegistryReleasesItsObserver pins that a detach, a
// replacing attach and Stop remove the bridge's close observer from the
// registry it was registered with: a close after them no longer reaches
// the bridge.
func TestAttachSessionRegistryReleasesItsObserver(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		release func(r *registryObserverRig)
	}{
		{"detach", func(r *registryObserverRig) { r.b.AttachSessionRegistry(nil) }},
		{"replace", func(r *registryObserverRig) { r.b.AttachSessionRegistry(operational.NewManager()) }},
		{"Stop", func(r *registryObserverRig) {
			_ = r.b.Stop(context.Background())
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r := newRegistryObserverRig(t)
			r.b.AttachSessionRegistry(r.mgr)
			c.release(r)
			id := r.open(t)
			if err := r.mgr.Close(id); err != nil {
				t.Fatal(err)
			}
			if !r.routed(id) {
				t.Fatal("a close after the release reached the bridge")
			}
		})
	}

	t.Run("attached", func(t *testing.T) {
		t.Parallel()
		r := newRegistryObserverRig(t)
		r.b.AttachSessionRegistry(r.mgr)
		id := r.open(t)
		if err := r.mgr.Close(id); err != nil {
			t.Fatal(err)
		}
		if r.routed(id) {
			t.Fatal("a close of the attached registry did not reach the bridge")
		}
	})
}
