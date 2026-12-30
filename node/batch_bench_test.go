// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node_test

// Benchmark of a declaration: one [node.Aggregator.Batch] that adds n
// OnOffLight devices with 200-byte stable keys to a started node on
// memory stores — the shape of go-fabric-server's /bridge declare
// (issue #694). Each iteration starts a fresh node and builds fresh
// devices outside the timer; the timer covers the Batch call: the Adds,
// the commit and the reassembly. live is how many of the n are wrapped
// in a host's own Endpoint type (hostLight), whose Spec the node reads at
// every lookup of a served key: none, one, or all of them. Under -short
// (make bench-smoke) the sweep registers its smallest size only.

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/endpoint"
	epmem "thingfabric.dev/go-fabric/endpoint/memstore"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/store/memstore"
	"thingfabric.dev/go-fabric/surface"
)

// benchBatchKeyLen is the length of a benchmark device's stable key.
const benchBatchKeyLen = 200

// benchBatchKey is the i-th device's key: benchBatchKeyLen bytes, the
// index at its end, so two keys differ only in their last bytes.
func benchBatchKey(i int) string {
	s := strconv.Itoa(i)
	return strings.Repeat("k", benchBatchKeyLen-len(s)) + s
}

// hostLight is a host's own Endpoint type around a device, as a host
// that keeps its own wrapper declares one: its Spec is the device's.
type hostLight struct{ l *device.OnOffLight }

func (h hostLight) Spec() endpoint.Spec { return h.l.Spec() }

func BenchmarkAggregatorBatchDeclare(b *testing.B) {
	sizes := []int{256, 512, 1024, 2048, 8192}
	if testing.Short() {
		sizes = sizes[:1]
	}
	for _, n := range sizes {
		for _, live := range []string{"none", "one", "all"} {
			if live == "all" && n > 2048 {
				// Every lookup of a served key reads every live Spec:
				// quadratic, minutes at 8192.
				continue
			}
			b.Run(fmt.Sprintf("devices=%d/live=%s", n, live), benchBatchDeclare(n, live))
		}
	}
}

// benchBatchDeclare is the benchmark of one size and one live share.
func benchBatchDeclare(n int, live string) func(b *testing.B) {
	return func(b *testing.B) { runBatchDeclare(b, n, live) }
}

func runBatchDeclare(b *testing.B, n int, live string) {
	b.Helper()
	ctx := context.Background()
	for b.Loop() {
		b.StopTimer()
		cfg := minimalConfig(nil)
		cfg.Store = node.StorePorts{Credentials: memstore.New(), Endpoints: epmem.New()}
		nd, err := node.New(ctx, cfg)
		if err != nil {
			b.Fatal(err)
		}
		if err := nd.Start(ctx); err != nil {
			b.Fatal(err)
		}
		eps := make([]node.Endpoint, n)
		for i := range eps {
			l, err := device.NewOnOffLight(context.Background(), device.Options{Surface: surface.Policies{Version: surface.Matter16}, StableKey: endpoint.StringKey(benchBatchKey(i)), Name: "light " + strconv.Itoa(i)})
			if err != nil {
				b.Fatal(err)
			}
			eps[i] = l
			if live == "all" || live == "one" && i == n/2 {
				eps[i] = hostLight{l}
			}
		}
		b.StartTimer()
		err = nd.Aggregator().Batch(ctx, func(bt *node.Batch) error {
			for _, ep := range eps {
				if err := bt.Add(ep); err != nil {
					return err
				}
			}
			return nil
		})
		b.StopTimer()
		if err != nil {
			b.Fatal(err)
		}
		if got := len(nd.Aggregator().Endpoints()); got != n {
			b.Fatalf("served %d endpoints, want %d", got, n)
		}
		_ = nd.Stop(ctx)
		b.StartTimer()
	}
}
