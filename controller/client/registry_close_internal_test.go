// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package client

import (
	"context"
	"testing"
	"time"
)

// TestRegistryCloseEndsAReactionWaitingOnItsContext (review II,
// R2-P6-err-2309): a leave reaction deletes its node on the registry's
// context; a node whose stop is held waits there until that context ends.
// Close ends the context before it waits for the reactions, so both
// return.
func TestRegistryCloseEndsAReactionWaitingOnItsContext(t *testing.T) {
	t.Parallel()
	h := newRegHarness(t)
	r := h.registry(t, nil)
	holding := make(chan struct{})
	r.goWork(func() {
		close(holding)
		<-r.ctx.Done() // the reaction's n.Close(r.ctx) of a node whose stop is held
	})
	<-holding
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second) // names the failure only
	defer cancel()
	if err := r.Close(ctx); err != nil {
		t.Fatalf("Close = %v: it waited for the reaction before it ended the reaction's context", err)
	}
}
