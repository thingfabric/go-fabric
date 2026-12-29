// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node_test

import (
	"context"
	"errors"
	"testing"

	bdbidef "thingfabric.dev/go-fabric/cluster/spec/bridgeddevicebasicinformation"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/surface"
)

// The UniqueIDs the module derives for the keys "a" and "z".
const (
	uidOfA = "a462093237fe5f50d3bf47118578f01a"
	uidOfZ = "6cd9fca5a8c1272eb148739b0173b9f3"
)

// uidLamp is a lamp under key that states uid; "" states none.
func uidLamp(t *testing.T, key, uid string) *device.Device {
	t.Helper()
	var stated []device.Declaration
	if uid != "" {
		stated = append(stated, bdbidef.Declare{Initial: bdbidef.Patch{UniqueId: &uid}})
	}
	d, err := device.New(context.Background(), device.OnOffLightType(versiontest.Profile()), device.Options{Surface: surface.Policies{Version: surface.Matter16}, StableKey: endpoint.StringKey(key)}, stated...)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// uidNode is a node that holds devices; it is started when start is set.
func uidNode(t *testing.T, start bool, devices ...*device.Device) *node.Node {
	t.Helper()
	n := newNode(t, minimalConfig(openDB(t, t.TempDir()+"/node.db")))
	for _, d := range devices {
		if err := n.Aggregator().Add(context.Background(), d); err != nil {
			t.Fatal(err)
		}
	}
	if start {
		if err := n.Start(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	return n
}

// TestAddRefusesASharedUniqueID: a device whose UniqueID a device of the
// node serves is refused where it is added, as one with its key is, before
// and after the start and in whatever partition. The set does not take it,
// so the next device is added and served.
func TestAddRefusesASharedUniqueID(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for name, tc := range map[string]struct{ first, second string }{
		"stated twice":            {"own", "own"},
		"the first one's derived": {"", uidOfA},
	} {
		for _, start := range []bool{false, true} {
			n := uidNode(t, start, uidLamp(t, "a", tc.first))
			for _, part := range []*node.Partition{n.Aggregator().Partition(node.Scope), n.Aggregator().Partition("p")} {
				if err := part.Add(ctx, uidLamp(t, "b", tc.second)); !errors.Is(err, node.ErrUniqueIDShared) {
					t.Errorf("%s, started %v: Add: %v, want ErrUniqueIDShared", name, start, err)
				}
				if got := len(part.Endpoints()); part == n.Aggregator().Partition("p") && got != 0 {
					t.Errorf("%s, started %v: the set took the refused device", name, start)
				}
			}
			if err := n.Aggregator().Add(ctx, uidLamp(t, "c", "")); err != nil {
				t.Errorf("%s, started %v: the next device: %v", name, start, err)
			}
			if !start {
				if err := n.Start(ctx); err != nil {
					t.Fatalf("%s: Start: %v", name, err)
				}
			}
			for key, want := range map[string]bool{"a": true, "b": false, "c": true} {
				if _, held := endpointOf(t, n, key); held != want {
					t.Errorf("%s, started %v: %s is served: %v, want %v", name, start, key, held, want)
				}
			}
		}
	}
}

// TestAddRefusesTheLaterOfASharedUniqueID: the device that comes later is
// refused, also when it states nothing and the earlier one stated the value
// its key derives.
func TestAddRefusesTheLaterOfASharedUniqueID(t *testing.T) {
	t.Parallel()
	n := uidNode(t, true, uidLamp(t, "b", uidOfA))
	if err := n.Aggregator().Add(context.Background(), uidLamp(t, "a", "")); !errors.Is(err, endpoint.ErrUniqueIDShared) {
		t.Errorf("Add: %v, want ErrUniqueIDShared", err)
	}
	if _, held := endpointOf(t, n, "b"); !held {
		t.Error("the device added first is not served any more")
	}
}

// TestBatchJudgesUniqueIDsAtItsEnd: of two devices with one UniqueID added in
// a batch the later is refused, by its call, and the rest is served; a
// UniqueID that a device leaves in the batch is free, whatever the order of
// the calls.
func TestBatchJudgesUniqueIDsAtItsEnd(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	n := uidNode(t, true)
	err := n.Aggregator().Batch(ctx, func(b *node.Batch) error {
		return errors.Join(b.Add(uidLamp(t, "x", "own")), b.Add(uidLamp(t, "y", "own")), b.Add(uidLamp(t, "z", "")))
	})
	var failed *node.BatchError
	if !errors.As(err, &failed) || !errors.Is(err, endpoint.ErrUniqueIDShared) || failed.Reassembly != nil ||
		len(failed.Calls) != 1 || failed.Calls[0].Key.String() != "y" {
		t.Fatalf("Batch: %v, want the Add of y refused with ErrUniqueIDShared", err)
	}
	for key, want := range map[string]bool{"x": true, "y": false, "z": true} {
		if _, held := endpointOf(t, n, key); held != want {
			t.Errorf("%s is served: %v, want %v", key, held, want)
		}
	}

	x := endpoint.StringKey("x")
	if err := n.Aggregator().Batch(ctx, func(b *node.Batch) error {
		return errors.Join(b.Add(uidLamp(t, "y", "own")), b.Remove(x))
	}); err != nil {
		t.Errorf("Add before the Remove that frees its UniqueID: %v", err)
	}
	if err := n.Aggregator().Remove(ctx, endpoint.StringKey("y")); err != nil {
		t.Fatal(err)
	}
	if err := n.Aggregator().Add(ctx, uidLamp(t, "x", "own")); err != nil {
		t.Errorf("Add after the Remove that freed its UniqueID: %v", err)
	}
	if err := n.Aggregator().Replace(ctx, x, uidLamp(t, "x", "own")); err != nil {
		t.Errorf("Replace by a device with the same UniqueID: %v", err)
	}
	if err := n.Aggregator().Replace(ctx, x, uidLamp(t, "x", uidOfZ)); !errors.Is(err, endpoint.ErrUniqueIDShared) {
		t.Errorf("Replace by a device with another one's UniqueID: %v, want ErrUniqueIDShared", err)
	}
}

// TestAddRefusesASharedUniqueIDOfAHostsOwnType: an endpoint of a host's own
// type is judged as a device is, on either side; so is a UniqueID that is the
// one of the node's OTA provider endpoint, whose key is reserved.
func TestAddRefusesASharedUniqueIDOfAHostsOwnType(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	own := func(key, uid string) node.Endpoint {
		spec := newPlug(t, key).Spec()
		spec.BridgedBasicInformation.UniqueId = &uid
		return ifaceEndpoint{s: &spec}
	}
	n := uidNode(t, true)
	if err := n.Aggregator().Add(ctx, own("x", "own")); err != nil {
		t.Fatal(err)
	}
	provider := endpoint.Spec{StableKey: endpoint.StringKey("go-fabric:ota-provider")}
	for name, ep := range map[string]node.Endpoint{
		"a device":                 uidLamp(t, "y", "own"),
		"another of the type":      own("y", "own"),
		"the OTA provider's value": uidLamp(t, "y", provider.UniqueID([16]byte{})),
	} {
		if err := n.Aggregator().Add(ctx, ep); !errors.Is(err, endpoint.ErrUniqueIDShared) {
			t.Errorf("%s: Add: %v, want ErrUniqueIDShared", name, err)
		}
	}
	if err := n.Aggregator().Replace(ctx, endpoint.StringKey("x"), own("x", "own")); err != nil {
		t.Errorf("Replace by one with the same UniqueID: %v", err)
	}
	if err := n.Aggregator().Add(ctx, own("y", "another")); err != nil {
		t.Errorf("Add with a UniqueID of its own: %v", err)
	}
}
