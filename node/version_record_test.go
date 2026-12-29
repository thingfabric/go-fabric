// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node_test

import (
	"context"
	"sync/atomic"
	"testing"

	epmem "thingfabric.dev/go-fabric/endpoint/memstore"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/store"
	"thingfabric.dev/go-fabric/store/memstore"
)

const versionRecord = "basic_information.matter_version"

// versionRefusingStore refuses the writes that hold the node's Matter version
// while refuse is set.
type versionRefusingStore struct {
	store.Port
	refuse  atomic.Bool
	refused atomic.Int32
}

func (s *versionRefusingStore) SetSettings(ctx context.Context, values map[store.SettingKey]string) error {
	if _, ok := values[store.Setting(versionRecord)]; ok && s.refuse.Load() {
		s.refused.Add(1)
		return errSettingRefused
	}
	return s.Port.SetSettings(ctx, values)
}

// TestVersionRecordRefused: a node at another version than its store's raises
// the root's ConfigurationVersion once, however often the store refuses the
// record; each later announcement of the run repeats the write alone, and
// once it is taken the next start finds nothing changed. The version the store
// held before is one whose surface is the same, so that nothing but the version
// raises: a changed surface shares the write and, refused, is announced again.
func TestVersionRecordRefused(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, eps := &versionRefusingStore{Port: memstore.New()}, epmem.New()
	start := func() *node.Node {
		t.Helper()
		cfg := minimalConfig(nil)
		cfg.Store = node.StorePorts{Credentials: st, Endpoints: eps}
		n := newNode(t, cfg)
		if err := n.Start(ctx); err != nil {
			t.Fatal(err)
		}
		return n
	}
	recorded := func() string {
		t.Helper()
		v, _, err := st.GetSetting(ctx, store.Setting(versionRecord))
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	first := start()
	before, own, was := rootVersion(t, first), recorded(), "1.5.1"
	if err := first.Stop(ctx); err != nil {
		t.Fatal(err)
	}

	if err := st.SetSetting(ctx, store.Setting(versionRecord), was); err != nil {
		t.Fatal(err)
	}
	st.refuse.Store(true)
	n := start()
	raised := rootVersion(t, n)
	if raised <= before || recorded() != was {
		t.Fatalf("ConfigurationVersion %d after %d, the record %q: want it raised and the record %q", raised, before, recorded(), was)
	}
	announce := func(key string, refusals int32) {
		t.Helper()
		if err := n.Aggregator().Add(ctx, newPlug(t, key)); err != nil {
			t.Fatal(err)
		}
		if got := rootVersion(t, n); got != raised {
			t.Errorf("a repeated write moved ConfigurationVersion from %d to %d", raised, got)
		}
		if got := st.refused.Load(); got != refusals {
			t.Errorf("%d writes refused, want %d", got, refusals)
		}
	}
	announce("plug:1", 2)
	st.refuse.Store(false)
	announce("plug:2", 2)
	if got := recorded(); got != own {
		t.Errorf("the record is %q, want %q", got, own)
	}
	if err := n.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	if got := rootVersion(t, start()); got != raised {
		t.Errorf("ConfigurationVersion %d after the next start, want the raised %d", got, raised)
	}
}
