// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package node

import (
	"context"
	"errors"
	"maps"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/endpoint"
	epmem "thingfabric.dev/go-fabric/endpoint/memstore"
	"thingfabric.dev/go-fabric/store/memstore"
)

// indexNode is a node on memory stores, not started.
func indexNode(t *testing.T) *Node {
	t.Helper()
	cfg := mdnsTestConfig(t)
	cfg.Store = Store{Credentials: memstore.New(), Endpoints: epmem.New()}
	return newMDNSTestNode(t, cfg)
}

func indexLight(t *testing.T, key string) *device.OnOffLight {
	t.Helper()
	l, err := device.NewOnOffLight(device.Options{StableKey: endpoint.StringKey(key), Name: key})
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func indexBridged(t *testing.T, key string, parts ...string) *device.BridgedNode {
	t.Helper()
	d, err := device.NewBridgedNode(device.Options{StableKey: endpoint.StringKey(key), Name: key})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range parts {
		if err := d.AddPart(indexLight(t, p).Device); err != nil {
			t.Fatal(err)
		}
	}
	return d
}

// requireIndexInStep fails when the index the Aggregator kept in step
// differs from one built from its set as it is.
func requireIndexInStep(t *testing.T, a *Aggregator) {
	t.Helper()
	a.mu.Lock()
	defer a.mu.Unlock()
	kept := a.indexLocked()
	a.idx = nil
	built := a.indexLocked()
	if kept.live != built.live || !maps.Equal(kept.held, built.held) || !maps.Equal(kept.where, built.where) || !maps.Equal(kept.served, built.served) {
		t.Fatalf("index out of step:\nkept  live %d held %v served %v\nbuilt live %d held %v served %v", kept.live, kept.held, kept.served, built.live, built.held, built.served)
	}
	for _, p := range a.parts {
		k, b := kept.partOf(p), built.partOf(p)
		same := slices.EqualFunc(k.slots, b.slots, func(x, y indexSlot) bool {
			return x.live == y.live && x.key == y.key && slices.Equal(x.served, y.served)
		})
		if !same || !maps.Equal(k.at, b.at) {
			t.Fatalf("partition %q out of step:\nkept  %v %v\nbuilt %v %v", p.scope, k.slots, k.at, b.slots, b.at)
		}
	}
}

// TestSetIndexKeepsStepWithTheSet (issue #694): the index of the set's
// keys, kept in step by each change a batch makes, equals one built from
// the set after Adds, Removes, Replaces and Forgets in two partitions, a
// held Add refused at commit, a host's own endpoint and a part moved
// into a device the set holds.
func TestSetIndexKeepsStepWithTheSet(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	n := indexNode(t)
	a := n.Aggregator()
	owner := indexBridged(t, "owner", "owner/a")
	err := a.Batch(ctx, func(b *Batch) error {
		errs := make([]error, 0, 8)
		for _, k := range []string{"l0", "l1", "l2", "l3", "l4", "l5"} {
			errs = append(errs, b.Add(indexLight(t, k)))
		}
		errs = append(errs, b.Add(owner), b.Add(newP10Plug(t, "plug", false)))
		return errors.Join(errs...)
	})
	if err != nil {
		t.Fatal(err)
	}
	requireIndexInStep(t, a)
	if err := a.Partition("other").Add(ctx, indexLight(t, "o0")); err != nil {
		t.Fatal(err)
	}
	requireIndexInStep(t, a)
	err = a.Batch(ctx, func(b *Batch) error {
		return errors.Join(
			b.Remove(endpoint.StringKey("l1")),
			b.Replace(endpoint.StringKey("l3"), indexLight(t, "l3")),
			b.Forget(endpoint.StringKey("l4")),
			b.Add(indexLight(t, "l6")),
		)
	})
	if err != nil {
		t.Fatal(err)
	}
	requireIndexInStep(t, a)
	// A part key the owner serves: held, refused at commit.
	if err := a.Add(ctx, indexBridged(t, "x", "owner/a")); !errors.Is(err, ErrDuplicateKey) {
		t.Fatalf("Add of a served part key: %v, want %v", err, ErrDuplicateKey)
	}
	requireIndexInStep(t, a)
	// A part moved into the held owner (AdmitParts): the index is read
	// again, and the part's key is served.
	if err := owner.AddPart(indexLight(t, "owner/b").Device); err != nil {
		t.Fatal(err)
	}
	requireIndexInStep(t, a)
	if err := a.Add(ctx, indexLight(t, "owner/b")); !errors.Is(err, ErrDuplicateKey) {
		t.Fatalf("Add of a part key moved in: %v, want %v", err, ErrDuplicateKey)
	}
	if err := a.Batch(ctx, func(b *Batch) error { return b.Remove(endpoint.StringKey("l0")) }); err != nil {
		t.Fatal(err)
	}
	requireIndexInStep(t, a)
}

// TestSetIndexSeesAPartMovedOutOfAHeldDevice (issue #694): a part moved
// out of a device the set holds, into a device no node holds — before
// the node starts, without the Aggregator's lock — is no longer served:
// the index the set built while the owner held it is read again, and an
// Add of the part's new owner takes it.
func TestSetIndexSeesAPartMovedOutOfAHeldDevice(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	n := indexNode(t)
	a := n.Aggregator()
	owner := indexBridged(t, "owner", "owner/part")
	if err := a.Add(ctx, owner); err != nil {
		t.Fatal(err)
	}
	a.mu.Lock()
	if !a.servesLocked("owner/part") {
		t.Fatal("owner/part not served before the move")
	}
	a.mu.Unlock()
	fresh := indexBridged(t, "fresh")
	if err := fresh.AddPart(owner.Parts()[0]); err != nil {
		t.Fatal(err)
	}
	if err := a.Add(ctx, fresh); err != nil {
		t.Fatalf("Add of the part's new owner: %v", err)
	}
	requireIndexInStep(t, a)
}
