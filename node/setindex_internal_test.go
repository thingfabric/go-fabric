// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node

import (
	"context"
	"errors"
	"maps"
	"slices"
	"sync/atomic"
	"testing"

	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/endpoint"
	epmem "thingfabric.dev/go-fabric/endpoint/memstore"
	"thingfabric.dev/go-fabric/internal/serialqueue"
	"thingfabric.dev/go-fabric/store/memstore"
	"thingfabric.dev/go-fabric/surface"
)

// indexNode is a node on memory stores, not started.
func indexNode(t *testing.T) *Node {
	t.Helper()
	cfg := mdnsTestConfig(t)
	cfg.Store = StorePorts{Credentials: memstore.New(), Endpoints: epmem.New()}
	return newMDNSTestNode(t, cfg)
}

func indexLight(t *testing.T, key string) *device.OnOffLight {
	t.Helper()
	l, err := device.NewOnOffLight(context.Background(), device.Options{Surface: surface.Policies{Version: surface.Matter16}, StableKey: endpoint.StringKey(key), Name: key})
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func indexBridged(t *testing.T, key string, parts ...string) *device.BridgedNode {
	t.Helper()
	d, err := device.NewBridgedNode(context.Background(), device.Options{Surface: surface.Policies{Version: surface.Matter16}, StableKey: endpoint.StringKey(key), Name: key})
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

// flipEndpoint is a host's own Endpoint: base, and from the time on is
// set also part as its part — a part gained during a batch's fn.
type flipEndpoint struct {
	base, part endpoint.Spec
	on         atomic.Bool
}

func (f *flipEndpoint) Spec() endpoint.Spec {
	s := f.base
	if f.on.Load() {
		s.Parts = []endpoint.Spec{f.part}
	}
	return s
}

// requireIndexInStep fails when the Aggregator holds no index, when it
// holds one built before a move of a device tree (none happened since
// the last lookup in these tests), or when the index it kept in step
// differs from one built from its set as it is.
func requireIndexInStep(t *testing.T, a *Aggregator) {
	t.Helper()
	a.mu.Lock()
	defer a.mu.Unlock()
	kept := a.idx
	if kept == nil {
		t.Fatal("no index kept")
	}
	if now := a.structure.Load(); kept.structure != now {
		t.Fatalf("index of structure %d kept, the node is at %d", kept.structure, now)
	}
	a.idx = nil
	built := a.indexLocked()
	if kept.live != built.live || !maps.Equal(kept.held, built.held) || !maps.Equal(kept.where, built.where) || !maps.Equal(kept.served, built.served) {
		t.Fatalf("index out of step:\nkept  live %d held %v served %v\nbuilt live %d held %v served %v", kept.live, kept.held, kept.served, built.live, built.held, built.served)
	}
	for _, p := range a.parts {
		k, b := kept.partOf(p), built.partOf(p)
		same := slices.EqualFunc(k.slots, b.slots, func(x, y indexSlot) bool {
			return x.live == y.live && x.hasKey == y.hasKey && x.key == y.key && slices.Equal(x.served, y.served)
		})
		if !same || !maps.Equal(k.at, b.at) {
			t.Fatalf("partition %q out of step:\nkept  %v %v\nbuilt %v %v", p.scope, k.slots, k.at, b.slots, b.at)
		}
	}
}

// TestSetIndexKeepsStepWithTheSet (issue #694): the index of the set's
// keys, kept in step by each change of the set, equals one built from
// the set after Adds, Removes, Replaces and Forgets in two partitions, a
// held Add refused at commit, a Replace undone at commit, a hold-back and
// its restore, a retired partition, host endpoints and a part moved into
// a device the set holds.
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
	// A Replace by a host endpoint that gains, during fn, a part the
	// owner serves: undone at commit, l2's light put back.
	flip := &flipEndpoint{base: newP10Plug(t, "l2", false).spec, part: newP10Plug(t, "owner/a", false).spec}
	err = a.Batch(ctx, func(b *Batch) error {
		err := b.Replace(endpoint.StringKey("l2"), flip)
		flip.on.Store(true)
		return err
	})
	if !errors.Is(err, ErrDuplicateKey) {
		t.Fatalf("Replace that gained a served part: %v, want %v", err, ErrDuplicateKey)
	}
	requireIndexInStep(t, a)
	// Held back and restored, as a batch's erasure does.
	restore := a.holdBack([]heldKey{{scope: Scope, key: "l2"}, {scope: Scope, key: "plug"}})
	requireIndexInStep(t, a)
	var drain serialqueue.Drain
	if !restore(ctx, &drain) {
		t.Fatal("nothing restored")
	}
	requireIndexInStep(t, a)
	// A part moved into the held owner (AdmitParts): the index is read
	// again, and the part's key is served.
	if err := owner.AddPart(indexLight(t, "owner/b").Device); err != nil {
		t.Fatal(err)
	}
	if err := a.Add(ctx, indexLight(t, "owner/b")); !errors.Is(err, ErrDuplicateKey) {
		t.Fatalf("Add of a part key moved in: %v, want %v", err, ErrDuplicateKey)
	}
	requireIndexInStep(t, a)
	// A retired partition: the index is dropped and built again.
	if err := a.Partition("gone").Add(ctx, indexLight(t, "g0")); err != nil {
		t.Fatal(err)
	}
	if err := a.Partition("gone").Remove(ctx, endpoint.StringKey("g0")); err != nil {
		t.Fatal(err)
	}
	if err := a.RetirePartition(ctx, "gone"); err != nil {
		t.Fatal(err)
	}
	if err := a.Batch(ctx, func(b *Batch) error { return b.Remove(endpoint.StringKey("l0")) }); err != nil {
		t.Fatal(err)
	}
	requireIndexInStep(t, a)
}

// TestSetIndexTwoEndpointsUnderOneKey: a set that holds one key twice —
// which no call makes — is scanned for it, and once the second endpoint
// leaves, the index answers for the first again.
func TestSetIndexTwoEndpointsUnderOneKey(t *testing.T) {
	t.Parallel()
	n := indexNode(t)
	a := n.Aggregator()
	if err := a.Add(context.Background(), indexLight(t, "before")); err != nil {
		t.Fatal(err)
	}
	first, second := newP10Plug(t, "dup", false), newP10Plug(t, "dup", false)
	a.mu.Lock()
	part := a.partLocked(Scope)
	a.appendLocked(part, first, nil, 0)
	a.appendLocked(part, second, nil, 0)
	if _, _, ok := a.indexLocked().find("dup"); ok {
		t.Error("the index answers for a key two endpoints hold")
	}
	if p, i := a.findLocked("dup"); p != part || i != 1 {
		t.Errorf("findLocked(dup) = %v, %d, want the first at 1", p, i)
	}
	a.deleteLocked(part, 2)
	if p, i, ok := a.indexLocked().find("dup"); !ok || p != part || i != 1 {
		t.Errorf("after the second left: %v, %d, %v, want the first at 1", p, i, ok)
	}
	a.mu.Unlock()
	requireIndexInStep(t, a)
	a.mu.Lock()
	a.deleteLocked(part, 1)
	a.mu.Unlock()
	requireIndexInStep(t, a)
}

// TestSetIndexSeesAPartMovedOutOfAHeldDevice (issue #694): a part moved
// out of a device the set holds, into a device no node holds — before
// the node starts, without the Aggregator's lock — is no longer served:
// the node is told, the index the set built while the owner held it is
// read again, and an Add of the part's new owner takes it.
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

// TestSetIndexStoppedNodeKeepsNoIndex: a stopped node unbound its
// devices, so a move no longer tells it; it keeps no index.
func TestSetIndexStoppedNodeKeepsNoIndex(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	n := indexNode(t)
	a := n.Aggregator()
	owner := indexBridged(t, "owner", "owner/part")
	if err := a.Add(ctx, owner); err != nil {
		t.Fatal(err)
	}
	if err := n.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	if err := indexBridged(t, "fresh").AddPart(owner.Parts()[0]); err != nil {
		t.Fatal(err)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.servesLocked("owner/part") {
		t.Error("a part moved out after Stop is still served")
	}
	if a.idx != nil {
		t.Error("a stopped node keeps an index")
	}
}

// TestSetIndexBatchReadsEachSpecOnce (issue #694): a batch of Adds to a
// set of devices builds the index at most once and reads no device's
// Spec for it beyond the one each Add reads anyway — the bound that
// keeps a declaration linear in its size.
func TestSetIndexBatchReadsEachSpecOnce(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	n := indexNode(t)
	a := n.Aggregator()
	const before, added = 50, 200
	for i := range before {
		if err := a.Add(ctx, indexLight(t, "b"+string(rune('a'+i%26))+string(rune('a'+i/26)))); err != nil {
			t.Fatal(err)
		}
	}
	a.mu.Lock()
	builds, reads := a.indexBuilds, a.indexLocked().specReads
	a.mu.Unlock()
	err := a.Batch(ctx, func(b *Batch) error {
		for i := range added {
			if err := b.Add(indexLight(t, "n"+string(rune('a'+i%26))+string(rune('a'+i/26)))); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.indexBuilds != builds {
		t.Errorf("the batch built the index %d times, want 0", a.indexBuilds-builds)
	}
	if got := a.idx.specReads - reads; got != 0 {
		t.Errorf("the index read %d Specs during the batch, want 0", got)
	}
}
