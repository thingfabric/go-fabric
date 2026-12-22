// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package client

import (
	"context"
	"testing"
)

// TestFireAnswersANilContext: an observer is told under a non-nil context
// even when the event's work has none — the background one, as the
// cluster side's notify seams answer a nil ctx (review #811 LOW-3).
func TestFireAnswersANilContext(t *testing.T) {
	t.Parallel()
	n, _, _ := testNode(t, &MemoryStore{})
	var got context.Context
	defer n.OnDecommissioned(func(ctx context.Context) { got = ctx })()
	fire(nil, n, "decommissioned", &n.on.decommissioned, &n.all.decommissioned, struct{}{}) //nolint:staticcheck // the nil ctx under test
	if got == nil {
		t.Fatal("the observer was told under a nil context")
	}
}
