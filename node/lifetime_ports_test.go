// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package node_test

import (
	"context"
	"sync"
	"testing"

	basicdef "thingfabric.dev/go-fabric/cluster/spec/basicinformation"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/store"
)

// lifetimeStore records the surface the context of each event-number
// ceiling write and each CASE resumption record save carried.
type lifetimeStore struct {
	store.Port
	mu       sync.Mutex
	ceilings []string
	records  []string
}

func (s *lifetimeStore) SetMetadataCounter(ctx context.Context, key string, value uint64) error {
	s.mu.Lock()
	s.ceilings = append(s.ceilings, surfaceOf(ctx))
	s.mu.Unlock()
	return s.Port.SetMetadataCounter(ctx, key, value)
}

func (s *lifetimeStore) UpsertResumption(ctx context.Context, rec store.ResumptionRecord) error {
	s.mu.Lock()
	s.records = append(s.records, surfaceOf(ctx))
	s.mu.Unlock()
	return s.Port.UpsertResumption(ctx, rec)
}

// take returns the surfaces recorded since the last take.
func (s *lifetimeStore) take() (ceilings, records []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ceilings, records = s.ceilings, s.records
	s.ceilings, s.records = nil, nil
	return ceilings, records
}

// TestNodeLifetimePortsCarryNewValues (issue 814): the store writes the
// node makes for its own lifetime — the event-number ceiling, the
// resumption record a CASE handshake saves — run under node.New's values
// rather than context.Background.
func TestNodeLifetimePortsCarryNewValues(t *testing.T) {
	st := &lifetimeStore{}
	site := quietSite(t)
	p := site.CommissionedPair(fabrictest.PairOptions{Device: fabrictest.Topology{
		Configure: func(cfg *node.Config) {
			ports := cfg.Store.(node.StorePorts)
			if st.Port == nil {
				st.Port = ports.Credentials
			}
			ports.Credentials = st
			cfg.Store = ports
		},
	}})
	ctx := parityCtx(t)
	if err := p.Device.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	st.take()
	// node.New runs again with the host's context; the new run's first
	// event writes the ceiling, and a read opens a new CASE session.
	if err := p.Device.Start(context.WithValue(ctx, surfaceKey{}, "daemon")); err != nil {
		t.Fatal(err)
	}
	if _, err := fabrictest.Read(ctx, p, client.AttributePath{Endpoint: 0, Cluster: basicdef.ClusterID, Attribute: basicdef.AttrVendorName}); err != nil {
		t.Fatal(err)
	}
	if err := site.Eventually(ctx, "a resumption record saved", func() bool {
		st.mu.Lock()
		defer st.mu.Unlock()
		return len(st.records) > 0
	}); err != nil {
		t.Fatal(err)
	}
	ceilings, records := st.take()
	for what, got := range map[string][]string{"ceiling write": ceilings, "resumption record save": records} {
		for _, s := range got {
			if s != "daemon" {
				t.Errorf("%s surfaces %q, want node.New's %q", what, got, "daemon")
				break
			}
		}
	}
	if len(ceilings) == 0 {
		t.Fatal("no event-number ceiling was written")
	}
}
