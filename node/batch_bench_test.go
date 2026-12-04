// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package node_test

// Benchmark of a declaration: one [node.Aggregator.Batch] that adds n
// OnOffLight devices with 200-byte stable keys to a started node on
// memory stores — the shape of go-fabric-server's /bridge declare
// (issue #694). Each iteration starts a fresh node and builds fresh
// devices outside the timer; the timer covers the Batch call: the Adds,
// the commit and the reassembly.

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
)

// benchBatchKeyLen is the length of a benchmark device's stable key.
const benchBatchKeyLen = 200

// benchBatchKey is the i-th device's key: benchBatchKeyLen bytes, the
// index at its end, so two keys differ only in their last bytes.
func benchBatchKey(i int) string {
	s := strconv.Itoa(i)
	return strings.Repeat("k", benchBatchKeyLen-len(s)) + s
}

func BenchmarkAggregatorBatchDeclare(b *testing.B) {
	for _, n := range []int{256, 512, 1024, 2048, 8192} {
		b.Run(fmt.Sprintf("devices=%d", n), func(b *testing.B) {
			if testing.Short() && n > 256 {
				// make bench-smoke: the smallest size proves it runs.
				b.Skip("-short: the smallest size only")
			}
			ctx := context.Background()
			for b.Loop() {
				b.StopTimer()
				cfg := minimalConfig(nil)
				cfg.Store = node.Store{Credentials: memstore.New(), Endpoints: epmem.New()}
				nd, err := node.New(ctx, cfg)
				if err != nil {
					b.Fatal(err)
				}
				if err := nd.Start(ctx); err != nil {
					b.Fatal(err)
				}
				lights := make([]*device.OnOffLight, n)
				for i := range lights {
					key := benchBatchKey(i)
					if lights[i], err = device.NewOnOffLight(device.Options{StableKey: endpoint.StringKey(key), Name: "light " + strconv.Itoa(i)}); err != nil {
						b.Fatal(err)
					}
				}
				b.StartTimer()
				err = nd.Aggregator().Batch(ctx, func(bt *node.Batch) error {
					for _, l := range lights {
						if err := bt.Add(l); err != nil {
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
		})
	}
}
