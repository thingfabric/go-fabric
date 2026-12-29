// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/internal/versiontest"
)

// heldProbe answers the first armed InterfaceEnabled only once released,
// with what it read before.
type heldProbe struct {
	*simBorderRouter
	arm              chan struct{} // buffered: one token holds one probe
	entered, release chan struct{}
}

func (h *heldProbe) InterfaceEnabled(ctx context.Context) (bool, error) {
	on, err := h.simBorderRouter.InterfaceEnabled(ctx)
	select {
	case <-h.arm:
		close(h.entered)
		<-h.release
	default:
	}
	return on, err
}

// TestThreadExpiryProbeDoesNotOverwriteALaterOne: the link state a second
// expiry read is not replaced by the older reading of the first, whose probe
// returned later.
func TestThreadExpiryProbeDoesNotOverwriteALaterOne(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	br := &heldProbe{simBorderRouter: &simBorderRouter{}, arm: make(chan struct{}, 1), entered: make(chan struct{}), release: make(chan struct{})}
	n, err := NewThreadNetworkCommissioning(ctx, ThreadNetworkCommissioningConfig{Version: versiontest.Profile(), BorderRouter: br})
	if err != nil {
		t.Fatal(err)
	}
	br.arm <- struct{}{}
	first := make(chan struct{})
	go func() {
		defer close(first)
		n.OnFailSafeExpired(ctx, 0) // reads the interface down
	}()
	<-br.entered
	br.mu.Lock()
	br.enabled = true
	br.mu.Unlock()
	n.OnFailSafeExpired(ctx, 0) // reads it up
	close(br.release)
	<-first
	n.mu.Lock()
	defer n.mu.Unlock()
	if !n.enabled {
		t.Error("InterfaceEnabled reads the first expiry's older probe")
	}
}
