// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/internal/versiontest"
)

// cancelAwareBorderRouter answers the interface read as an error under
// an ended ctx, as a provider that honours its caller's ctx may.
type cancelAwareBorderRouter struct{ *simBorderRouter }

func (b cancelAwareBorderRouter) InterfaceEnabled(ctx context.Context) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	return b.simBorderRouter.InterfaceEnabled(ctx)
}

// TestThreadRefreshEntersTheHostsContext: Refresh is a host entry — a
// cancelled ctx does not turn the border router's read into "disabled"
// and report a change that did not happen.
func TestThreadRefreshEntersTheHostsContext(t *testing.T) {
	t.Parallel()
	br := &simBorderRouter{active: threadDataset, attached: true, enabled: true}
	n, err := NewThreadNetworkCommissioning(context.Background(), ThreadNetworkCommissioningConfig{Version: versiontest.Profile(), BorderRouter: cancelAwareBorderRouter{br}})
	if err != nil {
		t.Fatal(err)
	}
	heard := threadChangeListener(t, n)
	n.Refresh(context.Background())
	heard.take()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	n.Refresh(ctx)
	if got := heard.take(); len(got) != 0 {
		t.Errorf("a Refresh under a cancelled ctx reported %v, want nothing moved", got)
	}
}
