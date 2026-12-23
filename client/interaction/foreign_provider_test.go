// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package interaction_test

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/client/peer"
)

// foreignProvider is a Provider of another package: it states its own
// MaxPathsPerInvoke and counts its Connect calls, over the session p it
// wraps for the exchanges.
type foreignProvider struct {
	interaction.Provider
	maxPaths int
	connects atomic.Int32
}

func (f *foreignProvider) Limits() interaction.PeerLimits {
	return interaction.PeerLimits{MaxPathsPerInvoke: f.maxPaths}
}

func (f *foreignProvider) Connect(ctx context.Context, opts peer.ExchangeOptions) error {
	f.connects.Add(1)
	return f.Provider.Connect(ctx, opts)
}

// TestForeignProviderBatchedAndConnected (go-fabric#77): a provider
// outside the package is batched by the MaxPathsPerInvoke it states and
// is connected before each command is queued. Before, both were
// unexported optional methods a foreign provider could not implement, so
// it counted as one path and was never pre-connected.
func TestForeignProviderBatchedAndConnected(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		// The session reports a single path: only the provider's 2 batches.
		s := newScriptedWith(t, nil)
		p := &foreignProvider{Provider: interaction.SessionProvider(s.mgr, s.session), maxPaths: 2}
		c := interaction.Bind(p, interaction.Config{Clock: s.clock})
		t.Cleanup(func() { c.Close(nil) })
		on := ciInvoke(context.Background(), c, ciPath(1, ciOn), batched())
		toggle := ciInvoke(context.Background(), c, ciPath(1, ciToggle), batched())
		queued(t, c, 2)
		if got := p.connects.Load(); got != 2 {
			t.Fatalf("Connect called %d times before the commands were queued, want 2", got)
		}
		s.clock.Advance(batchWindow)
		req := answerByRef(t, s, s.next(t))
		if got := commandsOf(req); len(got) != 2 {
			t.Fatalf("commands %v in one InvokeRequest, want both", got)
		}
		wantSuccess(t, on, toggle)
	})
}
