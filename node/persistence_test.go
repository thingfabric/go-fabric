// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node_test

// The exported endpoint-level persistence (issue #117): a host with its
// own assembler persists bridged NodeLabels and scene tables through it,
// across a restart, and the override replaces the facade's own.

import (
	"context"
	"database/sql"
	"log/slog"
	"path/filepath"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/endpoint/sqlitestore"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/store"
	"thingfabric.dev/go-fabric/store/memstore"
	"thingfabric.dev/go-fabric/tlv"
)

const (
	clusterBridgedBasicInformation datatype.ClusterID   = 0x0039
	attrBridgedNodeLabel           datatype.AttributeID = 0x0005
)

func putLabel(s string) func(e *tlv.Encoder, tag tlv.Tag) {
	return func(e *tlv.Encoder, tag tlv.Tag) { e.PutUTF8(tag, s) }
}

// hostNode is a node with Config.Snapshotter over a host assembler built on
// node.NewEndpointState before node.New, its one plug's Spec NodeLabel
// restored from the state as the facade's Aggregator does.
func hostNode(t *testing.T, db *sql.DB) (*node.Node, node.EndpointState) {
	t.Helper()
	ctx := context.Background()
	if err := store.Apply(ctx, db, nil); err != nil {
		t.Fatal(err)
	}
	if err := sqlitestore.Apply(ctx, db); err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.DiscardHandler)
	ep := node.NewEndpointState(store.New(db), logger)
	cfg := minimalConfig(db)
	asm, err := endpoint.New(sqlitestore.New(db), endpoint.Config{
		Version:  versiontest.Profile(),
		VendorID: cfg.ProductDescription.VendorID, ProductID: cfg.ProductDescription.ProductID,
		Persistence: ep,
	}, logger)
	if err != nil {
		t.Fatal(err)
	}
	p := newPlug(t, "plug:1")
	cfg.Snapshotter = func(ctx context.Context) (*endpoint.Topology, error) {
		spec := p.Spec()
		if label, _ := ep.LoadNodeLabel(ctx, spec.StableKey); label != "" {
			spec.NodeLabel = label
		}
		return asm.Assemble(ctx, []endpoint.Snapshot{{Scope: "host", Endpoints: []endpoint.Spec{spec}}})
	}
	return newNode(t, cfg), ep
}

// TestEndpointPersistenceForHostTopology: a NodeLabel a controller writes
// on a host-assembled endpoint and a scene table saved through the
// exported state are read back by a new node over the same store,
// through the host's state and through Node.EndpointState alike.
func TestEndpointPersistenceForHostTopology(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "node.db")
	key := endpoint.StringKey("plug:1")

	n1, ep1 := hostNode(t, openDB(t, path))
	s := paseSession(t, n1)
	id, ok := endpointOf(t, n1, "plug:1")
	if !ok {
		t.Fatal("host endpoint missing")
	}
	if st, err := s.Write(ctx, attr(id, clusterBridgedBasicInformation, attrBridgedNodeLabel), putLabel("Kitchen")); err != nil || st != contract.StatusSuccess {
		t.Fatalf("bridged NodeLabel write = %s, %v", st, err)
	}
	if err := ep1.SaveScenes(ctx, key, []byte("scene-table")); err != nil {
		t.Fatal(err)
	}
	if err := n1.Stop(ctx); err != nil {
		t.Fatal(err)
	}

	n2, ep2 := hostNode(t, openDB(t, path))
	if err := n2.Start(ctx); err != nil {
		t.Fatal(err)
	}
	id2, _ := endpointOf(t, n2, "plug:1")
	if got := n2.Bridge().Topology().FindByID(id2).NodeLabel(); got != "Kitchen" {
		t.Errorf("NodeLabel after the restart %q, want Kitchen", got)
	}
	for name, p := range map[string]node.EndpointState{"host": ep2, "node": n2.EndpointState()} {
		if got, err := p.LoadNodeLabel(ctx, key); err != nil || got != "Kitchen" {
			t.Errorf("%s NodeLabel %q, %v", name, got, err)
		}
		if got, err := p.LoadScenes(ctx, key); err != nil || string(got) != "scene-table" {
			t.Errorf("%s scene table %q, %v", name, got, err)
		}
	}
	// The keys stay the facade's (persist.go).
	for k, want := range map[string]string{"bridged_node_label.plug:1": "Kitchen", "scenes.plug:1": "scene-table"} {
		if v, ok, err := n2.Store().GetSetting(ctx, store.Setting(k)); err != nil || !ok || v != want {
			t.Errorf("setting %s = %q (%v, %v), want %q", k, v, ok, err, want)
		}
	}
}

// fakePersistence records what the facade hands it.
type fakePersistence struct {
	mu     sync.Mutex
	labels map[string]string
	scenes map[string][]byte
}

func (f *fakePersistence) LoadScenes(_ context.Context, key endpoint.SourceKey) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.scenes[key.String()], nil
}

func (f *fakePersistence) SaveScenes(_ context.Context, key endpoint.SourceKey, table []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.scenes[key.String()] = table
	return nil
}

func (f *fakePersistence) SaveNodeLabel(_ context.Context, key endpoint.SourceKey, label string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.labels[key.String()] = label
	return nil
}

func (f *fakePersistence) LoadNodeLabel(_ context.Context, key endpoint.SourceKey) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.labels[key.String()], nil
}

// TestEndpointStateOverrideRestoresAndSaves: Config.EndpointState is what
// the facade's own assembler and Aggregator use — the label it holds is
// restored, a controller's write reaches it, the store stays untouched —
// and what Node.EndpointState returns.
func TestEndpointStateOverrideRestoresAndSaves(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := &fakePersistence{labels: map[string]string{"plug:1": "Hall"}, scenes: map[string][]byte{}}
	cfg := minimalConfig(openDB(t, filepath.Join(t.TempDir(), "node.db")))
	cfg.EndpointState = fake
	n := newNode(t, cfg)
	if n.EndpointState() != node.EndpointState(fake) {
		t.Error("EndpointState is not the override")
	}
	if err := n.Aggregator().Add(ctx, newPlug(t, "plug:1")); err != nil {
		t.Fatal(err)
	}
	s := paseSession(t, n)
	id, _ := endpointOf(t, n, "plug:1")
	if got := n.Bridge().Topology().FindByID(id).NodeLabel(); got != "Hall" {
		t.Errorf("restored NodeLabel %q, want the override's Hall", got)
	}
	if st, err := s.Write(ctx, attr(id, clusterBridgedBasicInformation, attrBridgedNodeLabel), putLabel("Office")); err != nil || st != contract.StatusSuccess {
		t.Fatalf("bridged NodeLabel write = %s, %v", st, err)
	}
	if got, _ := fake.LoadNodeLabel(ctx, endpoint.StringKey("plug:1")); got != "Office" {
		t.Errorf("override saw label %q, want Office", got)
	}
	if _, ok, _ := n.Store().GetSetting(ctx, store.Setting("bridged_node_label.plug:1")); ok {
		t.Error("the facade's store was written beside the override")
	}
}

// hostState is a host's own EndpointState (here the facade's, wrapped).
type hostState struct{ node.EndpointState }

// TestEndpointStateOverride: Config.EndpointState is what Node.EndpointState
// returns, and what the facade's assembler saves a controller's label to.
func TestEndpointStateOverride(t *testing.T) {
	t.Parallel()
	own := &hostState{node.NewEndpointState(memstore.New(), nil)}
	cfg := minimalConfig(openDB(t, filepath.Join(t.TempDir(), "node.db")))
	cfg.EndpointState = own
	n := newNode(t, cfg)
	if n.EndpointState() != node.EndpointState(own) {
		t.Error("EndpointState is not the override")
	}
}
