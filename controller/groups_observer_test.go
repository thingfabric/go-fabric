// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package controller_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/store"
)

// TestSetGroupKeyObserverClosesTheController (review II, R2-P6-conc-2301,
// N-rw3ctl-1): a groupcast observer the host registered on Groups() runs
// inside SetGroupKey's Reload. When it closes the controller and then calls
// a gated accessor, Close and the accessor return, and so does SetGroupKey.
// Before, SetGroupKey held the closed gate's read lock across Reload, so
// Close waited for the write lock behind the observer that waited for it.
func TestSetGroupKeyObserverClosesTheController(t *testing.T) {
	t.Parallel()
	_, _, c := siteController(t, fabrictest.Topology{}, nil)
	closed := make(chan error, 1)
	var once sync.Once
	c.Groups().OnGroupcastChanged(func(context.Context, datatype.FabricIndex) {
		once.Do(func() {
			// Before, this Close waited for the gate's write lock behind
			// SetGroupKey's read lock, held across Reload: the test hung to
			// its timeout.
			go func() { closed <- c.Close(context.Background()) }()
			if err := <-closed; err != nil {
				t.Errorf("Close from the observer: %v", err)
			}
			if nodes := c.Nodes(); nodes != nil {
				t.Errorf("Nodes after Close = %v, want nil", nodes)
			}
		})
	})
	keySet := store.GroupKeySet{GroupKeySetID: 0x01A1, SecurityPolicy: store.SecurityPolicyTrustFirst, EpochKey0: make([]byte, 16), EpochStart0: 1}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	if err := c.SetGroupKey(ctx, keySet, 0x0101); err != nil {
		t.Fatalf("SetGroupKey: %v", err)
	}
}
