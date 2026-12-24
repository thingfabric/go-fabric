// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package link

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/datatype"
)

// TestAcquireLeavesNothing: an acquire that does not get all its nodes holds
// none of them, whether its context ended or its report of the wait panicked.
func TestAcquireLeavesNothing(t *testing.T) {
	t.Parallel()
	none := func(datatype.NodeID) {}
	for name, waiting := range map[string]func(context.CancelFunc) func(datatype.NodeID){
		"cancelled": func(cancel context.CancelFunc) func(datatype.NodeID) {
			return func(datatype.NodeID) { cancel() }
		},
		"the report panics": func(context.CancelFunc) func(datatype.NodeID) {
			return func(datatype.NodeID) { panic("report") }
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var l nodeLocks
			release, _, err := l.acquire(t.Context(), []datatype.NodeID{2}, none)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			func() {
				defer func() { _ = recover() }()
				if _, id, err := l.acquire(ctx, []datatype.NodeID{3, 1, 2}, waiting(cancel)); id != 2 || !errors.Is(err, context.Canceled) {
					t.Errorf("acquire: node %v, %v", id, err)
				}
			}()
			release()
			if len(l.held) != 0 {
				t.Errorf("%d nodes still held", len(l.held))
			}
		})
	}
}
