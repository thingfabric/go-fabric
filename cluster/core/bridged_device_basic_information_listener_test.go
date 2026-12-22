// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core_test

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/cluster/core"
	bdbidef "thingfabric.dev/go-fabric/cluster/spec/bridgeddevicebasicinformation"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

// flipEvents records the ReachableChanged values in the order they arrive.
type flipEvents struct {
	mu     sync.Mutex
	values []bool
}

func (e *flipEvents) MatterEmitEvent(_ context.Context, _ datatype.EndpointNumber, _ datatype.ClusterID, _ datatype.EventID, data any, _ contract.EventPriority) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.values = append(e.values, data.(bdbidef.ReachableChangedEvent).ReachableNewValue)
}

// TestBridgedListenerMayCallTheServer: a change listener runs with no lock
// of the server's held, so it may call the setter it was told by. The events
// keep the order of the changes.
func TestBridgedListenerMayCallTheServer(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	for _, tc := range []struct {
		name  string
		call  func(b *core.BridgedDeviceBasicInformation)
		label string
		flips []bool
	}{
		{"SetReachable", func(b *core.BridgedDeviceBasicInformation) { b.SetReachable(ctx, false) }, "again", []bool{false, true}},
		{"SetNodeLabel", func(b *core.BridgedDeviceBasicInformation) { _, _ = b.SetNodeLabel(ctx, "first") }, "again", []bool{false}},
		{"MatterWrite", func(b *core.BridgedDeviceBasicInformation) { _, _ = b.MatterWrite(ctx, bdbidef.AttrNodeLabel, "first") }, "again", []bool{false}},
		{"SetHostName", func(b *core.BridgedDeviceBasicInformation) { b.SetHostName(ctx, "first") }, "again", []bool{false}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cfg := validBridgedConfig()
			cfg.Reachable, cfg.NodeLabelStated = true, true
			b, err := core.NewBridgedDeviceBasicInformation(cfg)
			if err != nil {
				t.Fatal(err)
			}
			events := &flipEvents{}
			b.SetMatterEventEmitter(events)
			var told atomic.Bool
			b.OnAttributeChange(func(ctx context.Context, _ contract.Change) {
				if told.Swap(true) {
					return
				}
				b.SetReachable(ctx, !b.Reachable())
				_, _ = b.SetNodeLabel(ctx, "again")
			})
			done := make(chan struct{})
			go func() {
				defer close(done)
				tc.call(b)
			}()
			select {
			case <-done:
			case <-time.After(10 * time.Second):
				t.Fatal("the setter waits for the lock its own caller holds")
			}
			if got := b.NodeLabel(); got != tc.label {
				t.Errorf("NodeLabel %q, want %q", got, tc.label)
			}
			if !slices.Equal(events.values, tc.flips) {
				t.Errorf("ReachableChanged %v, want %v", events.values, tc.flips)
			}
		})
	}
}
