// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/cluster/spec"
	basicinfo "thingfabric.dev/go-fabric/cluster/spec/basicinformation"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/endpoint"
	epmem "thingfabric.dev/go-fabric/endpoint/memstore"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/store"
	"thingfabric.dev/go-fabric/store/memstore"
)

// TestSnapshotStoreUnderWriteLoad (#763): snapshots of a running node's
// store taken while a second controller commissions it, a controller
// writes its NodeLabel and the node persists subscriptions never make one
// of those writes fail, and each snapshot, renamed into place, starts a
// node with the fabrics, the operational keys and the endpoint numbers of
// its moment.
func TestSnapshotStoreUnderWriteLoad(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	site := fabrictest.NewSite(t, fabrictest.Options{StoreOnDisk: true})
	// plug:2 is removed below: the live numbers have a gap, so a node
	// that allocated afresh would number the rest otherwise.
	plugs := make([]node.Endpoint, 0, 4)
	for _, k := range []string{"plug:1", "plug:2", "plug:3", "plug:4"} {
		plugs = append(plugs, newPlug(t, k))
	}
	keys := []string{"plug:1", "plug:3", "plug:4"}
	dev := site.AddDevice(fabrictest.Topology{Bridged: plugs})
	pairA, err := site.AddController(fabrictest.ControllerOptions{}).Commission(ctx, dev, fabrictest.CommissionOptions{})
	if err != nil {
		t.Fatalf("commission A: %v", err)
	}
	if err := dev.OpenWindow(ctx, 3*time.Minute); err != nil {
		t.Fatalf("open a window for B: %v", err)
	}
	ctrlB := site.AddController(fabrictest.ControllerOptions{FabricID: 2})
	live := dev.Node()
	if err := dev.Act(func(n *node.Node) error { return n.Aggregator().Remove(ctx, endpoint.StringKey("plug:2")) }); err != nil {
		t.Fatalf("remove plug:2: %v", err)
	}

	var (
		wg    sync.WaitGroup
		mu    sync.Mutex
		errs  []error
		snaps []string
	)
	fail := func(err error) {
		mu.Lock()
		errs = append(errs, err)
		mu.Unlock()
	}
	stop := make(chan struct{})
	saved := make(chan struct{})
	taken := make(chan struct{})
	dir := t.TempDir()
	// The snapshots and the persisted subscriptions take turns: one save,
	// then one snapshot, and so on, beside the commissioning and the label
	// writes, until maxSnaps snapshots are taken. Two loops back to back —
	// a writer saving without a pause, snapshots without a gap — kept the
	// rollback-journal file's lock taken almost without a break; on a
	// loaded machine the commissioning's writes then waited past the busy
	// timeout, a wall-clock wait under which the site's fake clock moved on
	// (review C-M): a test of the scheduler, not of the claim that a
	// snapshot fails no write. In turns, each write of the load waits for
	// one snapshot or one save at most.
	const maxSnaps = 12
	wg.Add(2)
	go func() { // the snapshots
		defer wg.Done()
		for i := range maxSnaps {
			select {
			case <-stop:
				return
			case <-saved:
			}
			path := filepath.Join(dir, fmt.Sprintf("snap-%d.db", i))
			if err := live.SnapshotStore(ctx, path); err != nil {
				fail(fmt.Errorf("SnapshotStore %d: %w", i, err))
				return
			}
			mu.Lock()
			snaps = append(snaps, path)
			mu.Unlock()
			select {
			case <-stop:
				return
			case taken <- struct{}{}:
			}
		}
	}()
	go func() { // persisted subscriptions, as the node saves them
		defer wg.Done()
		for id := uint32(1); ; id++ {
			if err := live.Store().SaveServerSubscription(ctx, id%8+1, 1, 112233, []byte{byte(id)}); err != nil {
				fail(fmt.Errorf("SaveServerSubscription: %w", err))
				return
			}
			select {
			case <-stop:
				return
			case saved <- struct{}{}:
			}
			select {
			case <-stop:
				return
			case <-taken:
			}
		}
	}()
	if _, err := ctrlB.Commission(ctx, dev, fabrictest.CommissionOptions{}); err != nil {
		fail(fmt.Errorf("commission B: %w", err))
	}
	for i := range 5 {
		label := attrPath(0, basicinfo.ClusterID, basicinfo.AttrNodeLabel)
		if err := fabrictest.Write(ctx, pairA, label, spec.String(fmt.Sprintf("label-%d", i))); err != nil {
			fail(fmt.Errorf("write NodeLabel %d: %w", i, err))
		}
	}
	close(stop)
	wg.Wait()
	if len(errs) > 0 {
		t.Fatalf("errors under the snapshots: %v", errors.Join(errs...))
	}
	final := filepath.Join(dir, "final.db")
	if err := live.SnapshotStore(ctx, final); err != nil {
		t.Fatalf("SnapshotStore after the load: %v", err)
	}
	snaps = append(snaps, final)

	liveFabrics, err := live.Store().ListFabrics(ctx)
	if err != nil || len(liveFabrics) != 2 {
		t.Fatalf("live fabrics = %d, %v; want 2", len(liveFabrics), err)
	}
	liveKeys := map[datatype.FabricIndex][]byte{}
	for _, f := range liveFabrics {
		id, err := live.Store().GetIdentity(ctx, f.FabricIndex)
		if err != nil {
			t.Fatal(err)
		}
		liveKeys[f.FabricIndex] = id.PrivateKey
	}
	liveEndpoints := map[string]datatype.EndpointNumber{}
	for _, k := range keys {
		ep, ok := dev.EndpointOf(k)
		if !ok {
			t.Fatalf("live node serves no %s", k)
		}
		liveEndpoints[k] = ep
	}
	if liveEndpoints["plug:1"]+1 >= liveEndpoints["plug:3"] || liveEndpoints["plug:3"] >= liveEndpoints["plug:4"] {
		t.Fatalf("live endpoint numbers %v: want plug:1 < plug:3 < plug:4 with a gap after plug:1", liveEndpoints)
	}
	// A node is started on at most a dozen of them, evenly spread, and on
	// the final one.
	step := max(1, len(snaps)/12)
	perCount := map[int]int{}
	for i, snap := range snaps {
		if i%step != 0 && i != len(snaps)-1 {
			continue
		}
		// The adoption a host makes at start: the snapshot renamed into
		// place before node.New.
		adopted := filepath.Join(t.TempDir(), "node.db")
		if err := os.Rename(snap, adopted); err != nil {
			t.Fatal(err)
		}
		cfg := minimalConfig(nil)
		cfg.Store = node.StorePath{Path: adopted}
		n, err := node.New(ctx, cfg)
		if err != nil {
			t.Fatalf("snapshot %d: New: %v", i, err)
		}
		fabrics, err := n.Store().ListFabrics(ctx)
		if err != nil || len(fabrics) < 1 || len(fabrics) > 2 || fabrics[0].FabricIndex != liveFabrics[0].FabricIndex {
			t.Errorf("snapshot %d: fabrics = %+v, %v; want fabric A, and B once committed", i, fabrics, err)
		}
		perCount[len(fabrics)]++
		if i == len(snaps)-1 && len(fabrics) != 2 {
			t.Errorf("final snapshot: %d fabrics, want 2", len(fabrics))
		}
		for _, f := range fabrics {
			id, err := n.Store().GetIdentity(ctx, f.FabricIndex)
			if err != nil || !bytes.Equal(id.PrivateKey, liveKeys[f.FabricIndex]) {
				t.Errorf("snapshot %d: fabric %d key differs from the live one (%v)", i, f.FabricIndex, err)
			}
		}
		// In the reverse order: a number the store did not keep would
		// differ from the live one for each of them.
		for _, k := range []string{"plug:4", "plug:3", "plug:1"} {
			if err := n.Aggregator().Add(ctx, newPlug(t, k)); err != nil {
				t.Fatal(err)
			}
		}
		if err := n.Start(ctx); err != nil {
			t.Fatalf("snapshot %d: Start: %v", i, err)
		}
		bridged := n.Bridge().Topology().Bridged()
		if len(bridged) != len(keys) {
			t.Errorf("snapshot %d: %d bridged endpoints, want %d", i, len(bridged), len(keys))
		}
		for _, ep := range bridged {
			if want, ok := liveEndpoints[ep.SourceKey.String()]; !ok || ep.ID != want {
				t.Errorf("snapshot %d: %s on endpoint %d, want %d", i, ep.SourceKey, ep.ID, want)
			}
		}
		if err := n.Stop(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("%d snapshots; the started ones by fabric count: %v", len(snaps), perCount)
}

// TestSnapshotStoreSealed (#763): the snapshot of a sealed StorePath node
// starts a node under the same sealer with the secret, and refuses
// another sealer (node.ErrUnseal).
func TestSnapshotStoreSealed(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	sealer := func(seed byte) node.Sealer {
		s, err := node.NewAESGCMSealer(bytes.Repeat([]byte{seed}, 32))
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	cfg := minimalConfig(nil)
	cfg.Store = node.StorePath{Path: filepath.Join(t.TempDir(), "node.db"), Sealer: sealer(1)}
	n := newNode(t, cfg)
	const secret store.SecretSetting = "netcomm.wifi.networks"
	if err := n.Store().SetSetting(ctx, secret, `[{"ssid":"home"}]`); err != nil {
		t.Fatal(err)
	}
	snap := filepath.Join(t.TempDir(), "node.db")
	if err := n.SnapshotStore(ctx, snap); err != nil {
		t.Fatalf("SnapshotStore: %v", err)
	}
	start := func(s node.Sealer) (*node.Node, error) {
		cfg := minimalConfig(nil)
		cfg.Store = node.StorePath{Path: snap, Sealer: s}
		return node.New(ctx, cfg)
	}
	if m, err := start(sealer(2)); !errors.Is(err, node.ErrUnseal) {
		if m != nil {
			_ = m.Stop(context.Background())
		}
		t.Errorf("New on the snapshot under another sealer: %v, want node.ErrUnseal", err)
	}
	m, err := start(sealer(1))
	if err != nil {
		t.Fatalf("New on the snapshot under the same sealer: %v", err)
	}
	defer func() { _ = m.Stop(context.Background()) }()
	if v, ok, err := m.Store().GetSetting(ctx, secret); err != nil || !ok || v != `[{"ssid":"home"}]` {
		t.Errorf("the secret in the snapshot: %q %v %v", v, ok, err)
	}
}

// TestSnapshotStoreRefusals (#763): a node whose state is not one SQLite
// database of its own is ErrSnapshotUnsupported, a StorePath node after
// Stop is ErrStopped, a StoreDB node after Stop still copies the host's
// handle, the store's own file is store.ErrSnapshotTarget and an ended
// ctx is its error.
func TestSnapshotStoreRefusals(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	target := filepath.Join(t.TempDir(), "backup.db")
	unsupported := map[string]func(dir string) node.Store{
		"StorePorts": func(string) node.Store {
			return node.StorePorts{Credentials: memstore.New(), Endpoints: epmem.New()}
		},
		"credentials override": func(dir string) node.Store {
			return node.StorePath{Path: filepath.Join(dir, "node.db"), Credentials: memstore.New()}
		},
		"endpoints override": func(dir string) node.Store {
			return node.StorePath{Path: filepath.Join(dir, "node.db"), Endpoints: epmem.New()}
		},
	}
	for name, st := range unsupported {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cfg := minimalConfig(nil)
			cfg.Store = st(t.TempDir())
			n := newNode(t, cfg)
			if err := n.SnapshotStore(ctx, filepath.Join(t.TempDir(), "backup.db")); !errors.Is(err, node.ErrSnapshotUnsupported) {
				t.Errorf("SnapshotStore = %v, want ErrSnapshotUnsupported", err)
			}
		})
	}

	path := filepath.Join(t.TempDir(), "node.db")
	cfg := minimalConfig(nil)
	cfg.Store = node.StorePath{Path: path}
	n := newNode(t, cfg)
	if err := n.SnapshotStore(ctx, path); !errors.Is(err, store.ErrSnapshotTarget) {
		t.Errorf("SnapshotStore onto the store's file = %v, want store.ErrSnapshotTarget", err)
	}
	cancelled, cancelNow := context.WithCancel(ctx)
	cancelNow()
	if err := n.SnapshotStore(cancelled, target); !errors.Is(err, context.Canceled) {
		t.Errorf("SnapshotStore under a cancelled ctx = %v, want context.Canceled", err)
	}
	if err := n.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	if err := n.SnapshotStore(ctx, target); !errors.Is(err, node.ErrStopped) {
		t.Errorf("SnapshotStore after Stop on StorePath = %v, want ErrStopped", err)
	}

	db := openDB(t, filepath.Join(t.TempDir(), "host.db"))
	m := newNode(t, minimalConfig(db))
	if err := m.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	if err := m.SnapshotStore(ctx, target); err != nil {
		t.Errorf("SnapshotStore after Stop on StoreDB = %v, want the host's handle copied", err)
	}
}
