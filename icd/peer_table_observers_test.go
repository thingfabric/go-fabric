// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package icd_test

import (
	"log/slog"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/icd"
)

// TestPeerFedObserversRunInOrder: every observer hears of a new peer, in the
// order they were registered, also after one that panics.
func TestPeerFedObserversRunInOrder(t *testing.T) {
	t.Parallel()
	table := icd.NewPeerTable(nil, slog.New(slog.DiscardHandler))
	defer table.Close()
	const observers = 20
	var heard []int
	want := make([]int, 0, observers)
	for i := range observers {
		table.OnPeerFed(func(datatype.NodeID) {
			heard = append(heard, i)
			if i == 3 {
				panic("observer")
			}
		})
		want = append(want, i)
	}
	stop := table.OnPeerFed(func(datatype.NodeID) { t.Error("a stopped observer was called") })
	stop()
	table.AddPeer(icd.Peer{PeerNodeID: 1, Key: make([]byte, 16)}, nil)
	table.AddPeer(icd.Peer{PeerNodeID: 1, Key: make([]byte, 16)}, nil) // no new registration
	if !slices.Equal(heard, want) {
		t.Fatalf("observers ran as %v, want %v", heard, want)
	}
}
