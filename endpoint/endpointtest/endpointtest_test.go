// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package endpointtest_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/endpoint/endpointtest"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// recorder is a testing.TB that records failures instead of failing.
type recorder struct {
	testing.TB
	errs []string
}

func (r *recorder) Helper() {}

func (r *recorder) Errorf(format string, args ...any) {
	r.errs = append(r.errs, fmt.Sprintf(format, args...))
}

func TestAssertDeviceTypeConformance(t *testing.T) {
	t.Parallel()
	topology, err := endpointtest.NewEmptySnapshotter()(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// The root and the Aggregator carry no servers: every mandatory one is
	// missing, starting with Base's Descriptor.
	r := &recorder{TB: t}
	found := endpointtest.AssertDeviceTypeConformance(r, topology)
	if len(found) == 0 || len(r.errs) != len(found) || !strings.HasPrefix(r.errs[0], "device type violation: endpoint 0: missing RootNode") {
		t.Fatalf("errors = %v for %d violations", r.errs, len(found))
	}

	// Tolerating every one of them passes; a stale tolerance fails.
	tolerate := make([]string, 0, len(found)+1)
	for i := range found {
		tolerate = append(tolerate, fmt.Sprintf("%d/%s", found[i].Endpoint, found[i].Key()))
	}
	r = &recorder{TB: t}
	endpointtest.AssertDeviceTypeConformance(r, topology, append(tolerate, "5/missing Nothing")...)
	if len(r.errs) != 1 || !strings.Contains(r.errs[0], `"5/missing Nothing" no longer occurs`) {
		t.Errorf("errors = %v", r.errs)
	}

	r = &recorder{TB: t}
	if got := endpointtest.AssertDeviceTypeConformance(r, &endpoint.Topology{Version: versiontest.Profile()}); len(got) != 0 || len(r.errs) != 0 {
		t.Errorf("an empty topology: %v / %v", got, r.errs)
	}
}

// TestEveryFabricListsEveryIndex: the fabric source a test's Binding
// servers take lists the indexes 1 to 254, once each.
func TestEveryFabricListsEveryIndex(t *testing.T) {
	t.Parallel()
	got, err := endpointtest.EveryFabric.ListFabrics(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 254 {
		t.Fatalf("%d fabrics, want 254", len(got))
	}
	for i, f := range got {
		if int(f.FabricIndex) != i+1 {
			t.Fatalf("entry %d is fabric %d, want %d", i, f.FabricIndex, i+1)
		}
	}
	if c := endpointtest.AssemblerConfig(); c.Fabrics != endpointtest.EveryFabric {
		t.Error("the assembler config does not carry EveryFabric")
	}
}
